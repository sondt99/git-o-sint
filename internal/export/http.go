package export

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/reqbody"
)

// maxRenderBody bounds a posted report. A deep scan of a prolific account is a
// few megabytes of JSON; this leaves generous room without letting a client
// hold the server's memory hostage.
const maxRenderBody = 64 << 20

// ServeRendered renders a report the caller already holds.
//
// The web front end keeps the report in the page and posts it here to get a
// Markdown or CSV file back. That keeps one renderer for every surface: the
// CLI, the local server and a hosted function all run this same code, so a
// file downloaded from the page can never disagree with one the CLI wrote.
// The handler is stateless, which is also what lets it run as a serverless
// function with no memory of the scan that produced the report.
func ServeRendered(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")

	if r.Method != http.MethodPost {
		renderFail(w, http.StatusMethodNotAllowed, "post a report to render it")
		return
	}
	// The page gzips the report it posts. The same number bounds what is
	// read off the wire and what it may inflate to.
	posted, err := reqbody.Open(w, r, maxRenderBody, maxRenderBody)
	if err != nil {
		renderFail(w, http.StatusBadRequest, "the posted report could not be read: "+err.Error())
		return
	}
	defer posted.Close()
	var report model.Report
	if err := json.NewDecoder(posted).Decode(&report); err != nil {
		code := http.StatusBadRequest
		if reqbody.TooLarge(err) {
			code = http.StatusRequestEntityTooLarge
		}
		renderFail(w, code, "the posted report could not be read: "+err.Error())
		return
	}
	// The page may be holding a report from before a deploy, or one a user
	// loaded from an old file.
	report.Upgrade()

	// The target ends up inside a response header, and it arrives from the
	// client, so it is reduced to the characters a GitHub login can contain.
	name := "gosint-" + fileSafe(report.Target)

	switch strings.ToLower(r.URL.Query().Get("format")) {
	case "csv":
		section := CSVSection(r.URL.Query().Get("section"))
		if !KnownSection(section) {
			renderFail(w, http.StatusBadRequest, "unknown table: "+string(section))
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-`+string(section)+`.csv"`)
		_ = CSV(w, &report, section)
	case "md", "markdown", "":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.md"`)
		_ = Markdown(w, &report)
	default:
		renderFail(w, http.StatusBadRequest, "format must be md or csv")
	}
}

// KnownSection reports whether s names a table CSV can write. A caller that
// takes the name from a request checks it here first: the name goes into a
// file name, and CSV on an unknown name writes nothing.
func KnownSection(s CSVSection) bool {
	for _, known := range Sections() {
		if known == s {
			return true
		}
	}
	return false
}

func fileSafe(s string) string {
	var b strings.Builder
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteRune(c)
		}
		if b.Len() >= 39 {
			break
		}
	}
	if b.Len() == 0 {
		return "report"
	}
	return b.String()
}

func renderFail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
