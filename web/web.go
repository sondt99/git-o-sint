// Package web serves the report as a local single page application.
//
// It is deliberately dependency free: the assets are embedded in the binary
// and the front end is plain JavaScript. The server holds no collection logic,
// it only drives the same scan runner the CLI and the TUI use.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/git-o-sint/hosted"
	"github.com/sondt99/git-o-sint/internal/export"
	"github.com/sondt99/git-o-sint/internal/ghclient"
	"github.com/sondt99/git-o-sint/internal/model"
	"github.com/sondt99/git-o-sint/internal/scan"
	"github.com/sondt99/git-o-sint/internal/store"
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

// Serve starts the HTTP server and blocks until ctx is cancelled.
func Serve(ctx context.Context, cfg Config) error {
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:7788"
	}
	s := &server{cfg: cfg}

	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.FS(sub)))
	if cfg.Hosted {
		// Exactly the handlers the serverless entrypoints under api/ call.
		mux.HandleFunc("/api/meta", hosted.Meta)
		mux.HandleFunc("/api/scan", hosted.Scan)
		mux.HandleFunc("/api/step", hosted.Step)
		mux.HandleFunc("/api/render", hosted.Render)
	} else {
		mux.HandleFunc("/api/meta", s.handleMeta)
		mux.HandleFunc("/api/scan", s.handleScan)
		mux.HandleFunc("/api/report", s.handleReport)
		mux.HandleFunc("/api/export", s.handleExport)
		mux.HandleFunc("/api/render", export.ServeRendered)
		mux.HandleFunc("/api/runs", s.handleRuns)
		mux.HandleFunc("/api/run", s.handleRun)
		mux.HandleFunc("/api/quota", s.handleQuota)
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("web: listen on %s: %w", cfg.Addr, err)
	}
	srv := &http.Server{Handler: localOnly(mux), ReadHeaderTimeout: 10 * time.Second}

	url := "http://" + ln.Addr().String()
	if cfg.Announce {
		fmt.Printf("\n  git-o-sint web UI\n  %s\n\n", url)
	} else {
		fmt.Printf("git-o-sint listening on %s\n", url)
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
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err == nil {
			if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() {
				http.Error(w, "git-o-sint only serves loopback clients", http.StatusForbidden)
				return
			}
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
		"whoami":     s.cfg.Client.Whoami(r.Context()),
	})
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
	blob, err := s.cfg.Store.LoadRun(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	var rep model.Report
	if err := json.Unmarshal(blob, &rep); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	s.last = &rep
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, rep)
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
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-`+section+`.csv"`)
		_ = export.CSV(w, rep, export.CSVSection(section))
	default:
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.md"`)
		_ = export.Markdown(w, rep)
	}
}
