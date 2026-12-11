// Package web serves the report as a local single page application.
//
// It is deliberately dependency free: the assets are embedded in the binary
// and the front end is plain JavaScript. The server holds no collection logic,
// it only drives the same scan runner the CLI and the TUI use.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/gosint/hosted"
	"github.com/sondt99/gosint/internal/collect"
	"github.com/sondt99/gosint/internal/diff"
	"github.com/sondt99/gosint/internal/export"
	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/history"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/scan"
	"github.com/sondt99/gosint/internal/store"
)

//go:embed assets
var assets embed.FS

const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// Config configures the server.
type Config struct {
	Addr          string
	Client        *ghclient.Client
	Store         *store.Store
	InitialTarget string
	Options       scan.Options
	Version       string
	Announce      bool
	// Hosted serves the stateless interface a serverless deployment runs,
	// from this machine. It exists so that path can be exercised, and
	// debugged, without deploying anything.
	Hosted bool
}

type server struct {
	cfg Config

	mu      sync.RWMutex
	last    *model.Report
	running bool
}

// routes builds the handler: the page, the API behind it, and the check that
// keeps both to this machine. It is apart from Serve so that it can be
// exercised without opening a port.
func (s *server) routes() (http.Handler, error) {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	files := http.FileServer(http.FS(sub))
	if s.cfg.Hosted {
		// The deployment serves the page at /{login} through a rewrite in
		// vercel.json, which exists only there. This is the same route, so
		// that path can be walked, and debugged, without deploying anything.
		mux.Handle("/", pageAtLogin(sub, files))
		// Exactly the handlers the serverless entrypoints under api/ call.
		mux.HandleFunc("/api/meta", hosted.Meta)
		mux.HandleFunc("/api/scan", hosted.Scan)
		mux.HandleFunc("/api/step", hosted.Step)
		mux.HandleFunc("/api/repo", hosted.RepoHistory)
		mux.HandleFunc("/api/render", hosted.Render)
		mux.HandleFunc("/api/stored", hosted.Stored)
	} else {
		mux.Handle("/", files)
		mux.HandleFunc("/api/meta", s.handleMeta)
		mux.HandleFunc("/api/scan", s.handleScan)
		mux.HandleFunc("/api/repo", s.handleRepoHistory)
		mux.HandleFunc("/api/report", s.handleReport)
		mux.HandleFunc("/api/export", s.handleExport)
		mux.HandleFunc("/api/render", export.ServeRendered)
		mux.HandleFunc("/api/runs", s.handleRuns)
		mux.HandleFunc("/api/run", s.handleRun)
		mux.HandleFunc("/api/diff", s.handleDiff)
		mux.HandleFunc("/api/quota", s.handleQuota)
	}
	return localOnly(mux), nil
}

// pageAtLogin serves the page itself for a path that is a GitHub login and
// nothing else, so /{login} renders the newest stored scan of that account
// (issue #42). The page reads the path and asks /api/stored for it.
//
// The order matters and is the same order the deployment uses: a real file
// wins, so the assets are served as they are, and only a path with no file
// behind it is considered. /api/ never reaches here, because the mux routes
// those paths to their own handlers first. A path that is not a possible
// login falls through to the file server, which answers 404 as before.
func pageAtLogin(assets fs.FS, files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, serves := loginPath(r.URL.Path); !serves {
			files.ServeHTTP(w, r)
			return
		}
		if _, err := fs.Stat(assets, strings.TrimPrefix(r.URL.Path, "/")); err == nil {
			files.ServeHTTP(w, r)
			return
		}
		page, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			http.Error(w, "the page is not in this build", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The page is a stored dossier here, and whether it may be indexed is
		// a decision the page makes from what /api/stored says. Nothing is
		// cached in between.
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(page)
	})
}

// loginPath reads /{login} and /{login}/{id}, the two addresses a stored scan
// is served at. It returns the login, the scan id when one was given, and
// whether the path is one of those two at all.
//
// It is the Go half of the same rule the page applies in the browser and the
// deployment applies in its rewrite. GitHub's own rule for a login: one to
// thirty nine characters, letters and digits, single hyphens between them.
func loginPath(path string) (login string, id int64, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || len(parts) > 2 {
		return "", 0, false
	}
	if !hosted.ValidTarget(parts[0]) {
		return "", 0, false
	}
	if len(parts) == 2 {
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n <= 0 {
			return "", 0, false
		}
		id = n
	}
	return parts[0], id, true
}

// Serve starts the HTTP server and blocks until ctx is cancelled.
func Serve(ctx context.Context, cfg Config) error {
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:7788"
	}
	s := &server{cfg: cfg}
	handler, err := s.routes()
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("web: listen on %s: %w", cfg.Addr, err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	address := "http://" + ln.Addr().String()
	if cfg.Announce {
		fmt.Printf("\n  gosint web UI\n  %s\n\n", address)
	} else {
		fmt.Printf("gosint listening on %s\n", address)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// localOnly refuses non loopback callers. This tool aggregates personal data,
// so the default must never be a service exposed to a network.
// localOnly keeps the server to the person sitting at this machine.
//
// Three checks, because "the connection came from loopback" is not enough on
// its own. The browser on this machine is also a loopback client, and it will
// carry a request here for any page it has open:
//
//  1. The connection must come from a loopback address.
//  2. The Host header must name a loopback address. A hostile page can point
//     a domain of its own at 127.0.0.1 and then read this server's answers as
//     if they were its own (DNS rebinding). Such a request arrives over
//     loopback with the attacker's domain in Host, and is refused here.
//  3. A request to the API must not come from another site. Without this a
//     page could start scans on the visitor's GitHub allowance, or post to
//     the renderer, without being able to read the answer.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() {
				http.Error(w, "gosint only serves loopback clients", http.StatusForbidden)
				return
			}
		}
		if !loopbackName(r.Host) {
			http.Error(w, "gosint only answers to a loopback address", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && crossSite(r) {
			http.Error(w, "gosint does not take requests from other sites", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		// The page renders text that scanned accounts control. With this
		// policy, an escaping mistake still cannot become a running script
		// or a javascript: link, and nothing can be sent to another origin.
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		next.ServeHTTP(w, r)
	})
}

// loopbackName reports whether a Host header names this machine: localhost
// or a loopback address, on any port. The port is not checked, so the page
// still works through a forwarded port.
func loopbackName(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// crossSite reports whether a browser says the request was made by a page
// from somewhere else. A request with neither header is not from a browser
// page at all (curl, a script), and is let through: the checks above already
// tie it to this machine.
func crossSite(r *http.Request) bool {
	// "none" is a person typing the address or following a bookmark.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return true
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		return err != nil || !strings.EqualFold(u.Host, r.Host)
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) handleMeta(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		// The front end branches on this: "local" streams progress over server
		// sent events and can run a full deep scan, "hosted" cannot.
		"mode":       "local",
		"version":    s.cfg.Version,
		"target":     s.cfg.InitialTarget,
		"collectors": scan.Names(),
		"has_report": s.last != nil,
		"running":    s.running,
		// The page offers the repository history form when this is set. Both
		// modes serve it, from the same collector.
		"repo_history": true,
		"whoami":       s.cfg.Client.Whoami(r.Context()),
	})
}

// handleRepoHistory serves GET /api/repo?repo=owner/name[&author=login]: one
// repository's commit history, read and kept the way `gosint repo` does it,
// so the page and the command line cannot tell two stories.
func (s *server) handleRepoHistory(w http.ResponseWriter, r *http.Request) {
	full := strings.TrimSpace(r.URL.Query().Get("repo"))
	if !collect.ValidRepoName(full) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repo must be a repository, written as owner/name"})
		return
	}
	author := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("author"), "@"))
	if author != "" && !hosted.ValidTarget(author) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "author must be a valid GitHub username"})
		return
	}

	// The run is opened before the read, as a scan's is, so a read that never
	// finishes leaves a row saying so rather than no trace at all.
	var runID int64
	keep := s.cfg.Store != nil
	if keep {
		id, err := s.cfg.Store.StartRunKind(full, store.KindRepoHistory)
		if err != nil {
			keep = false
		}
		runID = id
	}
	history, err := collect.ReadRepoHistory(r.Context(), s.cfg.Client, full,
		collect.RepoHistoryOptions{Author: author}, nil)
	if err != nil {
		code := http.StatusBadGateway
		if msg := err.Error(); strings.Contains(msg, "no public repository") || strings.Contains(msg, "is a private repository") {
			code = http.StatusNotFound
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	if keep {
		// A history that could not be kept is still a history. The reader is
		// told which run it is only when there is one.
		if err := s.cfg.Store.FinishRun(runID, history); err != nil {
			runID = 0
		}
	} else {
		runID = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{"mode": "local", "run_id": runID, "history": history})
}

func (s *server) handleQuota(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.cfg.Client.RateSnapshot())
}

func (s *server) handleReport(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	rep := s.last
	s.mu.RUnlock()
	if rep == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no report yet, run a scan"})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// handleScan streams progress as server sent events, then the final report.
func (s *server) handleScan(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	if target == "" {
		target = s.cfg.InitialTarget
	}
	if target == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "target is required"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a scan is already running"})
		return
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	send := func(event string, payload any) {
		blob, err := json.Marshal(payload)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, blob)
		flusher.Flush()
	}

	opts := s.cfg.Options
	if v := r.URL.Query().Get("deep"); v != "" {
		opts.Collect.Deep = v == "1" || v == "true"
	}

	// A typed nil pointer stored in an interface is not nil, so the store is
	// attached only when it actually exists.
	runner := &scan.Runner{
		Client: s.cfg.Client,
		OnEvent: func(e scan.Event) {
			msg := e.Message
			if e.Err != nil {
				msg = "failed: " + e.Err.Error()
			}
			send("progress", map[string]any{
				"collector": e.Collector, "message": msg, "done": e.Done, "total": e.Total,
				"error": e.Err != nil,
			})
		},
	}

	if s.cfg.Store != nil {
		runner.Store = s.cfg.Store
	}

	send("progress", map[string]any{"collector": "runner", "message": "starting scan of " + target, "done": 0, "total": len(scan.Names())})

	report, err := runner.Run(r.Context(), target, opts)
	if err != nil {
		send("failed", map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	s.last = &report
	s.mu.Unlock()

	send("quota", s.cfg.Client.RateSnapshot())
	send("report", report)
	send("done", map[string]string{"target": target})
}

func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	runs, err := s.cfg.Store.ListRuns(r.URL.Query().Get("target"), 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *server) handleRun(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "cache disabled"})
		return
	}
	id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id must be an integer"})
		return
	}
	rep, err := history.Load(s.cfg.Store, id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	s.last = rep
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, rep)
}

// handleDiff serves GET /api/diff?to=<run>[&from=<run>]: what changed up to
// one stored scan. With no "from" it is compared against the scan before it,
// which is the question the page asks: what is new since last time.
//
// The answer is the same result `gosint diff` prints as JSON, from the same
// code, so the page and the command line cannot tell two stories.
func (s *server) handleDiff(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Store == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the cache is off, so no earlier scan is stored"})
		return
	}
	toID, err := strconv.ParseInt(r.URL.Query().Get("to"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to must be a run id"})
		return
	}
	runs, err := s.cfg.Store.AllRuns()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	var older, newer store.RunInfo
	if raw := r.URL.Query().Get("from"); raw != "" {
		fromID, convErr := strconv.ParseInt(raw, 10, 64)
		if convErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "from must be a run id"})
			return
		}
		if older, newer, err = history.Named(runs, "", fromID, toID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	} else {
		var ok bool
		if newer, ok = history.Find(runs, toID); !ok || !newer.Complete {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "that scan is not stored"})
			return
		}
		if older, ok = history.Previous(runs, newer); !ok {
			// Not an error: an account scanned once has nothing before it.
			writeJSON(w, http.StatusOK, map[string]any{"previous": nil})
			return
		}
	}
	res, err := history.Compare(s.cfg.Store, older, newer)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// The written account goes with the data. Every sentence of it, down to
	// which changes may be claimed and which may not, is worded in one place,
	// and the page prints that wording instead of composing its own.
	var text bytes.Buffer
	if err := diff.Markdown(&text, res); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"previous": older, "diff": res, "markdown": text.String()})
}

func (s *server) handleExport(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	rep := s.last
	s.mu.RUnlock()
	if rep == nil {
		http.Error(w, "no report yet", http.StatusNotFound)
		return
	}
	format := r.URL.Query().Get("format")
	section := r.URL.Query().Get("section")
	if section == "" {
		section = "repos"
	}
	name := "gosint-" + rep.Target

	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.json"`)
		_ = export.JSON(w, rep)
	case "ndjson":
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.ndjson"`)
		_ = export.NDJSON(w, rep)
	case "csv":
		// The section comes from the request and goes into a file name, and
		// an unknown one used to answer 200 with an empty file, which reads
		// as "that section held nothing".
		if !export.KnownSection(export.CSVSection(section)) {
			http.Error(w, "unknown table: "+section, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-`+section+`.csv"`)
		_ = export.CSV(w, rep, export.CSVSection(section))
	default:
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.md"`)
		_ = export.Markdown(w, rep)
	}
}
