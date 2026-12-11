package hosted

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/gosint/internal/scan"
)

// A hosted deployment answered every request, without limit. A visitor who
// brings their own token spends their own GitHub allowance and is nobody
// else's problem. A visitor who does not spends something shared: GitHub's
// allowance for callers with no token, which is 60 requests an hour for
// everyone leaving through the same address, or, if the owner gave the
// deployment a token, the owner's own allowance. A handful of scans by one
// visitor left none for anyone else.
//
// So requests that run a collector without a token of the visitor's own are
// counted per visitor address, over an hour, and refused past a limit.
//
// Where the count is kept decides how good the limit is, and a serverless
// function has nowhere of its own:
//
//   - In the process, always. An instance that stays warm serves many
//     requests, so this stops the ordinary case, one visitor scanning again
//     and again. It does not hold across instances or a cold start, and is
//     not claimed to.
//   - In a key value store, when the deployment has one attached. Then the
//     count is shared by every instance and the limit is exact. It is found
//     through the environment variables the platform sets for an attached
//     store, so attaching one is all the setup there is.
//
// The second path is written to the store's documented REST interface and
// tested against a stand in for it. It has not been run against a live
// store.

const (
	// visitorWindow is the period the count covers.
	visitorWindow = time.Hour
	// visitorScans is how many whole scans the default limit allows a
	// visitor in that period.
	visitorScans = 6
	// storeTimeout bounds a call to the key value store. The limit must not
	// be what makes a scan slow, and a store that does not answer is treated
	// as a store that is not there.
	storeTimeout = 2 * time.Second
)

// visitorLimit is how many collector runs one visitor may spend an hour on
// the deployment's shared allowance. GOSINT_VISITOR_RUNS overrides it, and 0
// turns the limit off, which is right for a deployment that only its owner
// can reach.
func visitorLimit() int {
	if v := strings.TrimSpace(os.Getenv("GOSINT_VISITOR_RUNS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return visitorScans * len(scan.Names())
}

// bringsOwnToken reports whether the request carries a token of the
// visitor's own. The deployment's token, read from its environment, does not
// count: a scan made on it is exactly what the limit is for.
func bringsOwnToken(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("X-GitHub-Token")) != "" ||
		strings.TrimSpace(r.Header.Get("Authorization")) != ""
}

// visitor is the address a request came from, as far as it can be known.
//
// Behind the platform's proxy the connection comes from the proxy, and the
// visitor's address is in a header the proxy writes over whatever the client
// sent. Those headers are believed only when the platform says it is there:
// anywhere else a client could set them and be a new visitor on every
// request.
func visitor(r *http.Request) string {
	if os.Getenv("VERCEL") != "" {
		if ip := strings.TrimSpace(r.Header.Get("X-Real-Ip")); ip != "" {
			return ip
		}
		if first, _, _ := strings.Cut(r.Header.Get("X-Forwarded-For"), ","); strings.TrimSpace(first) != "" {
			return strings.TrimSpace(first)
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// counter keeps the per visitor counts.
type counter struct {
	mu     sync.Mutex
	window int64
	spent  map[string]int
	now    func() time.Time
	// store is the shared count, nil when the deployment has none.
	store *kvStore
}

var visitors = newCounter()

func newCounter() *counter {
	return &counter{spent: make(map[string]int), now: time.Now, store: kvFromEnv()}
}

// spend charges cost runs to a visitor and returns how many they have spent
// in the current window, that charge included, and how long the window has
// left. The shared store is asked first. If it has none, or does not answer,
// the count in this process is the answer: a store that is down must neither
// open the limit nor close the deployment.
func (c *counter) spend(ctx context.Context, who string, cost int) (spent int, left time.Duration) {
	now := c.now()
	window := now.Unix() / int64(visitorWindow.Seconds())
	left = time.Unix((window+1)*int64(visitorWindow.Seconds()), 0).Sub(now)
	// The address is hashed so that neither the map nor the store holds a
	// list of who visited. A hash of an address is not anonymous, since
	// there are few enough addresses to try them all. It only keeps
	// addresses out of plain sight.
	sum := sha256.Sum256([]byte(who))
	key := hex.EncodeToString(sum[:16])

	c.mu.Lock()
	if window != c.window {
		c.window, c.spent = window, make(map[string]int)
	}
	c.spent[key] += cost
	local := c.spent[key]
	c.mu.Unlock()

	if c.store != nil {
		if shared, err := c.store.add(ctx, fmt.Sprintf("gosint:runs:%d:%s", window, key), cost, 2*visitorWindow); err == nil {
			// The larger of the two, so that a store reset under a warm
			// instance does not hand the allowance back.
			if shared > local {
				return shared, left
			}
		}
	}
	return local, left
}

// admit decides whether a request may run cost collectors. It writes the
// refusal itself and reports false when the request must not go on.
func admit(w http.ResponseWriter, r *http.Request, cost int) bool {
	limit := visitorLimit()
	if limit <= 0 || bringsOwnToken(r) {
		return true
	}
	spent, left := visitors.spend(r.Context(), visitor(r), cost)
	if spent <= limit {
		return true
	}
	minutes := int(left.Minutes()) + 1
	// Said in whole scans when the limit allows at least one. An owner who
	// sets it lower gets the plain number, not "about 0 scans".
	allowance := fmt.Sprintf("%d collector run(s)", limit)
	if scans := limit / len(scan.Names()); scans >= 1 {
		allowance = fmt.Sprintf("about %d scan(s)", scans)
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(left.Seconds())+1))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]string{
		// The page tells this refusal from GitHub's own rate limit by the
		// code: after this one, every further step would be refused too.
		"code": "visitor_limit",
		"error": fmt.Sprintf("This server lets each visitor make %s an hour on its own GitHub allowance, "+
			"which everyone using it shares, and this address has used that up. It starts again in %d minute(s). "+
			"A scan made with your own GitHub token spends your own allowance and is not limited here.",
			allowance, minutes),
	})
	return false
}

// kvStore is a key value store reached over the REST interface that Upstash
// Redis serves, which is also what a store attached on Vercel speaks.
type kvStore struct {
	url, token string
	http       *http.Client
}

// kvFromEnv finds an attached store by the variables the platform sets for
// one. Either naming is accepted. With neither present there is no store,
// and nothing here makes a request.
func kvFromEnv() *kvStore {
	for _, names := range [][2]string{
		{"KV_REST_API_URL", "KV_REST_API_TOKEN"},
		{"UPSTASH_REDIS_REST_URL", "UPSTASH_REDIS_REST_TOKEN"},
	} {
		url, token := strings.TrimSpace(os.Getenv(names[0])), strings.TrimSpace(os.Getenv(names[1]))
		if strings.HasPrefix(url, "https://") && token != "" {
			return &kvStore{url: strings.TrimRight(url, "/"), token: token, http: &http.Client{Timeout: storeTimeout}}
		}
	}
	return nil
}

// add increases a counter by n, makes sure it expires, and returns its new
// value. Both commands go in one request.
func (s *kvStore) add(ctx context.Context, key string, n int, ttl time.Duration) (int, error) {
	body, err := json.Marshal([][]string{
		{"INCRBY", key, strconv.Itoa(n)},
		{"EXPIRE", key, strconv.Itoa(int(ttl.Seconds()))},
	})
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+"/pipeline", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("key value store answered %d", resp.StatusCode)
	}
	var results []struct {
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return 0, err
	}
	if len(results) == 0 || results[0].Error != "" {
		return 0, fmt.Errorf("key value store refused the count")
	}
	var value int
	if err := json.Unmarshal(results[0].Result, &value); err != nil {
		return 0, err
	}
	return value, nil
}
