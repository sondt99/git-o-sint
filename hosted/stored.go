package hosted

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/pgstore"
)

// This file is everything the deployment does with the shared database: it
// opens it, decides whether a finished scan may be kept, and serves what was
// kept at /api/stored.
//
// Three rules shape it, and none of them is negotiable.
//
//   - The connection string is a credential. It reaches this process in one
//     environment variable, is handed to pgstore and is never read anywhere
//     else. Every message built from a database error goes through
//     pgstore.Safe, because the transport writes the address it was asking
//     into its own error text and those errors reach a visitor.
//   - Storing must never cost a visitor their scan. A database that is down,
//     asleep or absent changes nothing about what a scan returns: the report
//     comes back with a note saying the copy was not kept, and that is all.
//   - Nothing is stored unless the owner said so. An empty list stores
//     nothing, which is the safe end of the choice issue #41 leaves open.

const (
	// The connection string arrives under pgstore.EnvURL and is read in one
	// place, below. Nothing here spells it out again.
	//
	// publishVar holds the logins that may be stored and published.
	publishVar = "GOSINT_PUBLISH"
	// publishAllVar switches that list off and stores every finished scan.
	// It exists so the owner can open the deployment up without a release.
	publishAllVar = "GOSINT_PUBLISH_ALL"
	// adminTokenVar holds the bearer token the removal route asks for. With
	// no token configured the route refuses everything.
	adminTokenVar = "GOSINT_ADMIN_TOKEN"
	// hostedWriteVar lets a scan run from the page be stored. It is off
	// unless it is set, for a reason worth spelling out: see hostedMayWrite.
	hostedWriteVar = "GOSINT_HOSTED_WRITE"
)

const (
	// openTimeout bounds opening the store, which is one request to check
	// that the database answers plus the migration step. A serverless
	// function has its own wall clock and must not spend it waiting here.
	openTimeout = 30 * time.Second
	// storedTimeout bounds one read or write made for a visitor.
	storedTimeout = 20 * time.Second
	// publishedShown is how many published accounts the cover lists.
	publishedShown = 50
	// scansShown is how many of an account's kept scans are listed. The
	// store keeps at most ten of each, so this never cuts anything off.
	scansShown = 20
)

// How long an answer from here may be held, and by whom. Issue #45, from
// what was measured on the live deployment:
//
//	/api/stored?login=X&id=N   public, max-age=600
//	/api/stored?login=X        no-store
//
// The second is the one every reader of /{login} hits, and it was the one
// that was not cached, so a thousand readers were a thousand database reads
// of a 1.8 MB row for an answer that changes a few times a day. It was
// no-store because it can change, which is a reason for a short life, not
// for none.
//
// What is sent, and why only Cache-Control:
//
//   - The newest scan of a published account: a minute fresh, then stale for
//     ten more while the edge fetches a new copy in the background. Nobody
//     sees anything older than a minute without the edge already asking for
//     the next one.
//   - One scan by its own id: that answer never changes, so it keeps the ten
//     minutes it already had.
//   - The two listings: small, public, and the same for everybody.
//
// Vercel's edge takes its instruction from Cache-Control when nothing more
// specific is set, which was measured on the deployment rather than assumed:
// the by-id answer above came back x-vercel-cache: MISS and then HIT with
// age: 1, from a response carrying nothing but `public, max-age=600`. Its
// documentation says the edge consumes stale-while-revalidate and does not
// pass it on, so a browser sees `public, max-age=60` and the edge does the
// revalidating. CDN-Cache-Control and s-maxage exist for telling the edge
// something different from the browser, and there is nothing different to
// tell here: every reader of a published page gets the same document, and
// one header that says so is one fewer thing to keep in step.
//
// Nothing here sends Vary. The edge already keys on Accept and
// Accept-Encoding by itself, and a Vary on anything a visitor controls, a
// token header or a cookie, would give nearly every request its own cache
// entry and undo the whole of this.
const (
	// freshNewest is the newest scan of a published account, and the two
	// listings: all three can change when somebody publishes.
	freshNewest = "public, max-age=60, stale-while-revalidate=600"
	// freshByID is one scan asked for by its own id, which never changes
	// again. Only its account's published flag and display name can, and
	// the ETag covers those.
	freshByID = "public, max-age=600"
	// freshNever is everything else: an account nobody published, every
	// refusal, every 404, and the removal route. A page carrying noindex is
	// one nobody decided to publish, and the difference between a public
	// document and one that is not has to be in the headers and not only in
	// the robots meta.
	freshNever = "no-store"
)

// scanStore is what this package needs of the shared database, and nothing
// more. It is an interface rather than *pgstore.Store for one reason: the
// transport underneath pgstore speaks to one host over HTTPS and cannot be
// pointed at a server that exists only in a test, so without this seam the
// handlers here could only be tested against a real database.
type scanStore interface {
	Save(ctx context.Context, r *model.Report) (pgstore.Saved, error)
	SetPublished(ctx context.Context, login string, published bool) error
	Latest(ctx context.Context, login string) (pgstore.ScanInfo, *model.Report, error)
	One(ctx context.Context, login string, id int64) (pgstore.ScanInfo, *model.Report, error)
	// Head says which scan a read would return, and whether the account is
	// published, without reading the report. It is what makes a 304 cheap:
	// the whole point of answering one is not to touch the megabytes.
	Head(ctx context.Context, login string, id int64) (pgstore.ScanHead, error)
	// MarkRead records that a scan of this account was read. The store makes
	// it cost nothing more than once a day, and a failure is nothing: a read
	// that was not written down is still a read.
	MarkRead(ctx context.Context, in pgstore.ScanInfo) error
	ListScans(ctx context.Context, login string, limit int) ([]pgstore.ScanInfo, error)
	ListProfiles(ctx context.Context, limit int, publishedOnly bool) ([]pgstore.Profile, error)
	Delete(ctx context.Context, login string) error
}

var (
	storeOnce   sync.Once
	storeHandle *pgstore.Store
	storeErr    error
)

// sharedStore opens the database once per process and keeps the result, the
// failure included.
//
// Caching the failure is the point: a serverless instance serves many
// requests, and an instance that cannot reach the database would otherwise
// spend a connect timeout on every one of them. A new instance tries again,
// which is the retry this needs.
//
// The request's own context is deliberately not used. A visitor who closes
// the tab while the first scan of a cold instance is being stored would
// otherwise cancel the open, and every later request served by that instance
// would believe the database is unreachable.
func sharedStore(context.Context) (scanStore, error) {
	storeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), openTimeout)
		defer cancel()
		s, err := pgstore.Open(ctx, os.Getenv(pgstore.EnvURL))
		if err != nil {
			storeErr = err
			return
		}
		// The schema is brought up on the first successful open rather than
		// by a deployment step: there is no step to hang it on, and Migrate
		// does nothing at all once the database is current.
		if err := s.Migrate(ctx); err != nil {
			s.Close()
			storeErr = err
			return
		}
		storeHandle = s
	})
	// Returned as nil and not as a nil handle in an interface: a typed nil in
	// an interface is not nil, and every caller here tests the error first
	// anyway, so the only thing that would do is turn a clear failure into a
	// panic somewhere further down.
	if storeErr != nil {
		return nil, storeErr
	}
	return storeHandle, nil
}

// storeFor is sharedStore, as a variable so a test can point the handlers at
// a database that exists only in the test. The same seam as sessionFor.
var storeFor = sharedStore

// storingOff reports whether an error from storeFor means this deployment
// simply keeps nothing. It is never a failure anyone is shown: a deployment
// with no database behaves exactly as one that was never given storage.
func storingOff(err error) bool { return errors.Is(err, pgstore.ErrNotConfigured) }

// policy says what may happen to a finished scan of one account.
type policy struct {
	// keep is true when the scan may be written to the database at all.
	keep bool
	// publish is true when the account's page may be listed and indexed.
	publish bool
}

// publishPolicy answers issue #41 for one login, from the environment alone.
//
// The default is the safe end of that question: an account is stored only
// when the owner named it, and naming it is also what publishes it. An empty
// or unset list stores nothing, so a deployment nobody configured publishes
// nobody's dossier at a stable address.
//
// GOSINT_PUBLISH_ALL stores every finished scan without publishing any of
// them: they are readable by anyone who knows the login, carry noindex, and
// are not on the list the cover shows. Publishing stays a decision somebody
// made by name.
func publishPolicy(login string) policy {
	login = strings.TrimSpace(login)
	if !ValidTarget(login) {
		return policy{}
	}
	for _, named := range strings.Split(os.Getenv(publishVar), ",") {
		if strings.EqualFold(strings.TrimSpace(named), login) {
			return policy{keep: true, publish: true}
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(publishAllVar))) {
	case "1", "true", "yes":
		return policy{keep: true}
	}
	return policy{}
}

// keepScan writes a finished scan to the shared database, if this deployment
// stores anything and this account is one it stores.
//
// It can fail in any number of ways and none of them may fail the scan. A
// report that was not kept comes back with a note saying so: a note and not
// a gap, because nothing is missing from the report itself. Reading it as a
// gap would tell a reader the scan fell short when it did not.
//
// The visitor is charged nothing for this. The scan they just ran already
// cost them their share of the deployment's allowance, and storing it spends
// no GitHub quota at all.
// hostedMayWrite reports whether a scan run from the page may be stored at
// all. It is off unless the owner turns it on.
//
// A scan on this deployment runs a collector at a time, and the page holds
// the report between steps and hands it back with the next one. Step cleans
// what comes back of everything a collector could turn into a request, but
// cleaning is not checking: nothing on this side can tell a report a scan
// produced from one a visitor wrote. With this on, anyone who can reach the
// page can put whatever they like under a stored account's name, and
// /{login} is an address that reads as what this tool found.
//
// So the trustworthy way to fill the store is `gosint publish`, run by
// somebody holding the connection string, against a scan their own machine
// ran. That path is always open. This one is a convenience, and the owner
// turns it on knowing what it costs.
func hostedMayWrite() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(hostedWriteVar))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func keepScan(ctx context.Context, report *model.Report) {
	rule := publishPolicy(report.Target)
	if !rule.keep {
		return
	}
	// The store is reached for first, so that a deployment with no database
	// at all says nothing to anybody: storing is off there, and an off
	// switch is not news.
	s, err := storeFor(ctx)
	if err != nil {
		if !storingOff(err) {
			notKept(report, err)
		}
		return
	}
	if !hostedMayWrite() {
		// Said in the report, because an owner who named this account, and
		// has a database, is owed the reason nothing was stored.
		report.AddNotice(model.KindNote, "hosted",
			"this scan was not kept on this deployment: a scan run from the page is handed back by the browser between steps, so it cannot be told apart from one somebody wrote, and this deployment keeps only the scans pushed to it with gosint publish")
		return
	}
	// With the page allowed to write, the report arriving here is partly
	// client supplied. Step cleans it of everything a collector could turn
	// into a request; this is the one check storing adds. A real scan cannot
	// get past its first collector without a profile record, so a report
	// with none, or one naming another account, was not produced by a scan
	// of this account and is not kept under its name. It is a check and not
	// a proof: see hostedMayWrite.
	if report.Profile == nil || !strings.EqualFold(report.Profile.Login, report.Target) {
		report.AddNotice(model.KindNote, "hosted",
			"this scan was not kept on this deployment: a report with no profile record for the account it names is not one this deployment stores")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, storedTimeout)
	defer cancel()
	if _, err := s.Save(ctx, report); err != nil {
		if errors.Is(err, pgstore.ErrFull) {
			// Its own words, because the full store is the one failure here
			// that somebody can do something about, and nothing was lost: the
			// scan is in front of the visitor and the store is as it was.
			report.AddNotice(model.KindNote, "hosted",
				"this scan was not kept on this deployment: the store for kept scans is full, so it keeps the accounts it already has and takes no new ones. "+
					"Nothing was removed to make room and nothing is missing from the report itself. "+
					"Whoever runs this deployment can make room with `gosint publish --prune`, which lists what would go and removes only what they say, or raise "+
					pgstore.EnvMaxMB+" if the database has room to spare")
			return
		}
		notKept(report, err)
		return
	}
	if rule.publish {
		// A failure here leaves the scan stored and unpublished, which is the
		// safe way round: the page carries noindex until it is published.
		if err := s.SetPublished(ctx, report.Target, true); err != nil {
			report.AddNotice(model.KindNote, "hosted",
				"this scan was kept on this deployment but its page was not marked as published, so it is not listed and carries noindex: "+pgstore.Safe(err))
		}
	}
}

func notKept(report *model.Report, err error) {
	report.AddNotice(model.KindNote, "hosted",
		"this scan was not kept on this deployment: "+pgstore.Safe(err)+
			". Nothing is missing from the report itself, and there will be no stored copy of it to read later")
}

// StoredScan is one stored scan as the page reads it: the report in the shape
// the page already renders, and beside it the things only the store knows.
//
// The date is here and not left to the report alone because it is the whole
// difference between this and a live scan. A stored report is a photograph,
// and a reader who takes it for the present is being misled by it.
type StoredScan struct {
	Mode  string `json:"mode"`
	Login string `json:"login"`
	ID    int64  `json:"id"`
	// ScannedAt is when the scan itself finished, not when it was written.
	ScannedAt time.Time `json:"scanned_at"`
	StoredAt  time.Time `json:"stored_at"`
	// Published says whether this page may be listed and indexed. The page
	// sets its robots meta from it, so the default has to be false.
	Published   bool         `json:"published"`
	Anonymous   bool         `json:"anonymous"`
	Gaps        int          `json:"gaps"`
	DisplayName string       `json:"display_name,omitempty"`
	Report      model.Report `json:"report"`
}

// StoredList is the listing of accounts this deployment publishes.
type StoredList struct {
	Mode     string            `json:"mode"`
	Profiles []pgstore.Profile `json:"profiles"`
}

// Stored serves /api/stored.
//
//	GET    /api/stored                      the accounts this deployment publishes
//	GET    /api/stored?login=<login>        the newest stored scan of that account
//	GET    /api/stored?login=<login>&id=<n> one particular stored scan
//	DELETE /api/stored?login=<login>        removes the account and every scan of it
//
// Nothing here spends GitHub quota, so nothing here is charged against the
// visitor's share of the deployment's allowance: that limit exists to share
// out a GitHub allowance, and a read of the database spends none of it.
func Stored(w http.ResponseWriter, r *http.Request) {
	setHeaders(w)
	// A dossier served at a stable address is exactly what a crawler should
	// not index on its own initiative. The page carries the same decision in
	// its robots meta; this covers the JSON a crawler could reach directly.
	w.Header().Set("X-Robots-Tag", "noindex")
	switch r.Method {
	case http.MethodGet:
		storedRead(w, r)
	case http.MethodDelete:
		storedRemove(w, r)
	default:
		fail(w, http.StatusMethodNotAllowed, "use GET to read a stored scan, or DELETE to remove one")
	}
}

func storedRead(w http.ResponseWriter, r *http.Request) {
	login := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("login"), "@"))
	if login == "" {
		storedProfiles(w, r)
		return
	}
	if !ValidTarget(login) {
		fail(w, http.StatusBadRequest, "login must be a valid GitHub username")
		return
	}
	if r.URL.Query().Has("scans") {
		storedScans(w, r, login)
		return
	}
	var id int64
	if raw := strings.TrimSpace(r.URL.Query().Get("id")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			fail(w, http.StatusBadRequest, "id must be the number of a stored scan")
			return
		}
		id = n
	}

	s, err := storeFor(r.Context())
	if err != nil {
		if storingOff(err) {
			// Said the same way as an account that was never scanned, because
			// from the reader's side it is the same thing: there is nothing
			// here to read. An empty report would read as an account with
			// nothing to find, which is a different claim altogether.
			notStored(w, login)
			return
		}
		fail(w, http.StatusServiceUnavailable, "the store for kept scans could not be reached: "+pgstore.Safe(err))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storedTimeout)
	defer cancel()

	// A reader who says what they already hold is answered without the
	// report being read at all: the head of the scan is three small columns,
	// and the report behind it is 1.8 MB to fetch, inflate and send. The
	// question is only asked of a reader who asked it, so the ordinary first
	// read is still one query.
	if want := r.Header.Get("If-None-Match"); want != "" {
		switch head, headErr := s.Head(ctx, login, id); {
		case errors.Is(headErr, pgstore.ErrNoRow):
			notStored(w, login)
			return
		case headErr != nil:
			// Not an answer and not a failure the reader needs: the full read
			// below says the same thing in its own words if it fails too.
		case head.Published && matchesETag(want, storedETag(head)):
			// The same headers the answer it stands in for would carry, so a
			// 304 never tells a reader to stop holding what they have.
			cacheAs(w, freshFor(id, true))
			w.Header().Set("ETag", storedETag(head))
			// Nothing is written down about this read: see MarkRead. A reader
			// told their copy is current never reached the report, so
			// counting it would make a page look read when the store did no
			// work for it.
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	var (
		info   pgstore.ScanInfo
		report *model.Report
	)
	if id > 0 {
		info, report, err = s.One(ctx, login, id)
	} else {
		info, report, err = s.Latest(ctx, login)
	}
	switch {
	case errors.Is(err, pgstore.ErrNoRow):
		notStored(w, login)
		return
	case err != nil:
		fail(w, http.StatusServiceUnavailable, "that stored scan could not be read: "+pgstore.Safe(err))
		return
	case report == nil:
		fail(w, http.StatusServiceUnavailable, "that stored scan could not be read back")
		return
	}

	if info.Published {
		// A published page is a public document and is answered as one. An
		// account nobody published keeps the no-store this deployment answers
		// with by default, and gets no ETag either: there is no copy for a
		// reader to hold, so there is nothing for them to ask about.
		cacheAs(w, freshFor(id, true))
		w.Header().Set("ETag", storedETag(info.Head()))
	}
	// The report is on its way, so this read is one the store did work for.
	// It costs a small write at most once a day for each account, and a
	// failure is not the reader's business: see pgstore.MarkRead.
	_ = s.MarkRead(ctx, info)
	writeJSON(w, StoredScan{
		Mode: "stored", Login: info.Login, ID: info.ID,
		ScannedAt: info.FinishedAt, StoredAt: info.CreatedAt,
		Published: info.Published, Anonymous: info.Anonymous,
		Gaps: info.Gaps, DisplayName: info.DisplayName, Report: *report,
	})
}

// freshFor is how long one answer about a stored scan may be held. An id of
// zero is the newest scan, which changes when somebody publishes a new one.
func freshFor(id int64, published bool) string {
	switch {
	case !published:
		return freshNever
	case id > 0:
		return freshByID
	default:
		return freshNewest
	}
}

// cacheAs sets the one cache header this package sends. It is a function so
// that every route goes through the same place and the default stays
// no-store wherever nothing says otherwise.
func cacheAs(w http.ResponseWriter, value string) {
	w.Header().Set("Cache-Control", value)
}

// storedETag names one answer about a stored scan.
//
// It is built from which scan it is and the revision of the account row,
// which moves whenever a scan is written, a page is published or taken back,
// or a display name changes: those are the account's own fields that an
// answer carries beside the report. The published flag is in it as well,
// though the revision already moves with it, because the flag decides
// whether the answer may be held at all and a tag that says so cannot be
// matched across that change by accident.
//
// It is strong, not weak: the bytes really are the same answer. And it is
// quoted, because an entity tag that is not quoted is not one.
func storedETag(head pgstore.ScanHead) string {
	flag := "u"
	if head.Published {
		flag = "p"
	}
	return fmt.Sprintf(`"%d-%s-%d"`, head.ID, flag, head.Revision)
}

// matchesETag reads an If-None-Match header the way a cache sends one: a list
// of tags, any of which may match, or "*" for "whatever you have".
//
// A tag the reader made up, or a header that is not a list of tags at all,
// simply does not match, and the answer is the whole scan. Nothing here is
// parsed strictly enough to refuse: a malformed header is a reader asking
// for something that is not there, not an error to report.
func matchesETag(header, want string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if part == "*" {
			return true
		}
		// A cache may send back a tag it holds as weak. The comparison a 304
		// needs is the weak one, which ignores that marker.
		part = strings.TrimPrefix(part, "W/")
		if part == want {
			return true
		}
	}
	return false
}

// notStored is the answer for a login this deployment holds nothing for. It
// is a 404 that says so in words, and never an empty report: a reader handed
// an empty report would take it for an account with nothing to find.
func notStored(w http.ResponseWriter, login string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code":  "not_scanned",
		"login": login,
		"error": login + " has not been scanned here. This address serves scans this deployment kept, " +
			"and there is none for that account: it is not a report of an account with nothing to find.",
	})
}

// StoredScans is the list of scans kept for one account, newest first, with
// no report in any of them.
type StoredScans struct {
	Mode  string             `json:"mode"`
	Login string             `json:"login"`
	Scans []pgstore.ScanInfo `json:"scans"`
}

// storedScans answers which scans of an account are kept.
//
// Without it a reader can open the newest scan and a scan whose number they
// already know, and has no way to learn that number: the older scans are
// there and unreachable, which is worse than not keeping them, because the
// page would show one photograph and give no sign that others exist.
func storedScans(w http.ResponseWriter, r *http.Request, login string) {
	s, err := storeFor(r.Context())
	if err != nil {
		if storingOff(err) {
			// An empty list, not a failure: a deployment that keeps nothing
			// has no scans of this account, which is a true answer.
			writeJSON(w, StoredScans{Mode: "stored", Login: login, Scans: []pgstore.ScanInfo{}})
			return
		}
		fail(w, http.StatusServiceUnavailable, "the store for kept scans could not be reached: "+pgstore.Safe(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storedTimeout)
	defer cancel()
	scans, err := s.ListScans(ctx, login, scansShown)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the kept scans of that account could not be listed: "+pgstore.Safe(err))
		return
	}
	if scans == nil {
		scans = []pgstore.ScanInfo{}
	}
	// The same rule as the scan itself: the list of a published account's
	// kept scans is part of a public page and may be held for a short while,
	// and an account nobody published is no-store here too. The account's
	// own flag rides on each row, so the newest one answers it; an empty
	// list belongs to no published account and is not cached.
	if len(scans) > 0 && scans[0].Published {
		cacheAs(w, freshNewest)
	}
	writeJSON(w, StoredScans{Mode: "stored", Login: login, Scans: scans})
}

func storedProfiles(w http.ResponseWriter, r *http.Request) {
	s, err := storeFor(r.Context())
	if err != nil {
		// A deployment that keeps nothing publishes nobody, which is a list
		// and not a failure. The page draws nothing and says nothing.
		if storingOff(err) {
			writeJSON(w, StoredList{Mode: "stored", Profiles: []pgstore.Profile{}})
			return
		}
		fail(w, http.StatusServiceUnavailable, "the store for kept scans could not be reached: "+pgstore.Safe(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storedTimeout)
	defer cancel()
	profiles, err := s.ListProfiles(ctx, publishedShown, true)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "the published accounts could not be listed: "+pgstore.Safe(err))
		return
	}
	if profiles == nil {
		profiles = []pgstore.Profile{}
	}
	// Everything in this listing is published by definition, so the whole
	// answer is public and takes the same short life as the newest scan: it
	// changes when somebody publishes, which is the same moment.
	cacheAs(w, freshNewest)
	writeJSON(w, StoredList{Mode: "stored", Profiles: profiles})
}

// storedRemove is the removal route issue #41 requires. It really deletes:
// the account row goes and the foreign key takes every scan of it.
//
// What it answers is never cached, by this handler and by the edge twice
// over: it is a DELETE and it carries an Authorization header, and Vercel's
// cache takes neither. What a removal cannot do is reach back into caches
// that already hold the page, and there is no purge to call from here, so the
// copies it leaves behind are bounded by the lives chosen above: a removed
// account's newest scan can still be served for up to a minute fresh and ten
// more while the edge fetches the 404 that replaces it, and one scan by its
// id for up to ten minutes. That is the price of the whole of issue #45, it
// is written down in the README, and it is why those numbers are minutes and
// not hours.
func storedRemove(w http.ResponseWriter, r *http.Request) {
	want := strings.TrimSpace(os.Getenv(adminTokenVar))
	if want == "" {
		// Not "unauthorized": there is no token that would work, and saying
		// so saves whoever is asking from trying to find one.
		fail(w, http.StatusForbidden, "removal is not configured on this deployment")
		return
	}
	got := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer "))
	// Constant time, so the answer cannot be used to read the token back one
	// character at a time.
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		fail(w, http.StatusUnauthorized, "removal needs the deployment's own token")
		return
	}
	login := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("login"), "@"))
	if !ValidTarget(login) {
		fail(w, http.StatusBadRequest, "login must be a valid GitHub username")
		return
	}

	s, err := storeFor(r.Context())
	if err != nil {
		if storingOff(err) {
			notStored(w, login)
			return
		}
		fail(w, http.StatusServiceUnavailable, "the store for kept scans could not be reached: "+pgstore.Safe(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storedTimeout)
	defer cancel()
	switch err := s.Delete(ctx, login); {
	case errors.Is(err, pgstore.ErrNoRow):
		notStored(w, login)
	case err != nil:
		fail(w, http.StatusServiceUnavailable, "that account could not be removed: "+pgstore.Safe(err))
	default:
		writeJSON(w, map[string]any{"removed": login})
	}
}
