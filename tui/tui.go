// Package tui is the terminal face of the tool. It holds no collection logic:
// it drives the same scan runner the CLI and the web server use, and renders
// the same typed records.
package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/sondt99/gosint/internal/export"
	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/scan"
	"github.com/sondt99/gosint/internal/store"
)

// Config configures the terminal UI.
type Config struct {
	Client  *ghclient.Client
	Store   *store.Store
	Target  string
	Options scan.Options
	Version string
}

// Run starts the terminal UI and blocks until the user quits.
func Run(ctx context.Context, cfg Config) error {
	m := newModel(ctx, cfg)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx))
	_, err := p.Run()
	return err
}

type phase int

const (
	phaseInput phase = iota
	phaseScanning
	phaseReport
)

type pane struct {
	key   string
	title string
}

var panes = []pane{
	{"summary", "Summary"},
	{"advisories", "Advisories"},
	{"orgs", "Orgs"},
	{"repos", "Repos"},
	{"packages", "Packages"},
	{"contribs", "Contributions"},
	{"commits", "Commits"},
	{"removed", "Removed"},
	{"prs", "Pull requests"},
	{"issues", "Issues"},
	{"releases", "Releases"},
	{"emails", "Emails"},
	{"relations", "Relations"},
	{"starred", "Starred"},
	{"activity", "Activity"},
	{"mentions", "Mentions"},
	{"web", "Web"},
	{"discussions", "Discussions"},
	{"identities", "Identities"},
	{"elsewhere", "Elsewhere"},
	{"snapshots", "Archive"},
	{"keys", "Keys"},
	{"warnings", "Gaps"},
}

type progressMsg scan.Event
type doneMsg struct {
	report model.Report
	err    error
}
type tickMsg time.Time

type uiModel struct {
	ctx context.Context
	cfg Config

	phase  phase
	width  int
	height int

	input  string
	events chan scan.Event
	result chan doneMsg
	log    []string
	spin   int

	report model.Report
	active int
	offset int
	filter string
	typing bool

	status string
	err    error
}

func newModel(ctx context.Context, cfg Config) *uiModel {
	m := &uiModel{
		ctx:    ctx,
		cfg:    cfg,
		input:  cfg.Target,
		width:  100,
		height: 30,
		events: make(chan scan.Event, 256),
		result: make(chan doneMsg, 1),
	}
	if cfg.Target != "" {
		m.phase = phaseScanning
	}
	return m
}

func (m *uiModel) Init() tea.Cmd {
	if m.phase == phaseScanning {
		return tea.Batch(m.startScan(), waitEvent(m.events), waitDone(m.result), tickCmd())
	}
	return nil
}

func (m *uiModel) startScan() tea.Cmd {
	target := strings.TrimSpace(m.input)
	return func() tea.Msg {
		go func() {
			// A typed nil pointer stored in an interface is not nil, so the
			// store is attached only when it actually exists.
			runner := &scan.Runner{
				Client: m.cfg.Client,
				OnEvent: func(e scan.Event) {
					select {
					case m.events <- e:
					default:
					}
				},
			}
			if m.cfg.Store != nil {
				runner.Store = m.cfg.Store
			}
			rep, err := runner.Run(m.ctx, target, m.cfg.Options)
			m.result <- doneMsg{report: rep, err: err}
		}()
		return nil
	}
}

func waitEvent(ch chan scan.Event) tea.Cmd {
	return func() tea.Msg { return progressMsg(<-ch) }
}

func waitDone(ch chan doneMsg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}

func tickCmd() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *uiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil

	case tickMsg:
		if m.phase == phaseScanning {
			m.spin++
			return m, tickCmd()
		}
		return m, nil

	case progressMsg:
		line := fmt.Sprintf("%-12s %s", msg.Collector, msg.Message)
		if msg.Err != nil {
			line = fmt.Sprintf("%-12s %s", msg.Collector, "failed: "+msg.Err.Error())
		}
		m.log = append(m.log, line)
		if len(m.log) > 400 {
			m.log = m.log[len(m.log)-400:]
		}
		return m, waitEvent(m.events)

	case doneMsg:
		m.report = msg.report
		m.err = msg.err
		m.phase = phaseReport
		m.offset = 0
		if msg.err != nil {
			m.status = "scan failed: " + msg.err.Error()
		} else {
			m.status = fmt.Sprintf("scanned %s in %s", msg.report.Target,
				msg.report.FinishedAt.Sub(msg.report.StartedAt).Round(time.Second))
		}
		return m, nil

	case tea.KeyMsg:
		return m.onKey(msg)
	}
	return m, nil
}

func (m *uiModel) onKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.typing {
		switch k.Type {
		case tea.KeyEnter, tea.KeyEsc:
			m.typing = false
		case tea.KeyBackspace:
			if len(m.filter) > 0 {
				m.filter = m.filter[:len(m.filter)-1]
			}
		case tea.KeyRunes:
			m.filter += string(k.Runes)
		}
		m.offset = 0
		return m, nil
	}

	switch m.phase {
	case phaseInput:
		switch k.Type {
		case tea.KeyEnter:
			if strings.TrimSpace(m.input) == "" {
				return m, nil
			}
			m.phase = phaseScanning
			m.log = nil
			return m, tea.Batch(m.startScan(), waitEvent(m.events), waitDone(m.result), tickCmd())
		case tea.KeyBackspace:
			if len(m.input) > 0 {
				m.input = m.input[:len(m.input)-1]
			}
		case tea.KeyRunes:
			m.input += string(k.Runes)
		case tea.KeyCtrlC, tea.KeyEsc:
			return m, tea.Quit
		}
		return m, nil

	case phaseScanning:
		if k.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		return m, nil
	}

	switch k.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "tab", "l", "right":
		m.active = (m.active + 1) % len(panes)
		m.offset, m.filter = 0, ""
	case "shift+tab", "h", "left":
		m.active = (m.active - 1 + len(panes)) % len(panes)
		m.offset, m.filter = 0, ""
	case "j", "down":
		m.offset++
	case "k", "up":
		if m.offset > 0 {
			m.offset--
		}
	case "g":
		m.offset = 0
	case "G":
		m.offset = 1 << 20
	case "pgdown", " ":
		m.offset += m.reportBodyHeight()
	case "pgup":
		m.offset -= m.reportBodyHeight()
		if m.offset < 0 {
			m.offset = 0
		}
	case "/":
		m.typing, m.filter = true, ""
	case "r":
		m.phase = phaseScanning
		m.log = nil
		m.input = m.report.Target
		return m, tea.Batch(m.startScan(), waitEvent(m.events), waitDone(m.result), tickCmd())
	case "n":
		m.phase = phaseInput
		m.input = ""
	case "e":
		m.status = m.writeExport("md")
	case "E":
		m.status = m.writeExport("json")
	}
	return m, nil
}

func (m *uiModel) writeExport(format string) string {
	if m.report.Target == "" {
		return "nothing to export yet"
	}
	name := fmt.Sprintf("gosint-%s.%s", m.report.Target, format)
	f, err := os.Create(name)
	if err != nil {
		return "export failed: " + err.Error()
	}
	defer f.Close()
	if format == "json" {
		err = export.JSON(f, &m.report)
	} else {
		err = export.Markdown(f, &m.report)
	}
	if err != nil {
		return "export failed: " + err.Error()
	}
	return "wrote " + name
}

var (
	cAccent   = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#58a6ff"}
	cMuted    = lipgloss.AdaptiveColor{Light: "#656d76", Dark: "#8b949e"}
	cOK       = lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#3fb950"}
	cWarn     = lipgloss.AdaptiveColor{Light: "#9a6700", Dark: "#d29922"}
	cBad      = lipgloss.AdaptiveColor{Light: "#cf222e", Dark: "#f85149"}
	cInferred = lipgloss.AdaptiveColor{Light: "#8250df", Dark: "#bc8cff"}

	sTitle    = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sMuted    = lipgloss.NewStyle().Foreground(cMuted)
	sHead     = lipgloss.NewStyle().Bold(true).Foreground(cMuted)
	sTabOn    = lipgloss.NewStyle().Bold(true).Foreground(cAccent).Underline(true)
	sTabOff   = lipgloss.NewStyle().Foreground(cMuted)
	sOK       = lipgloss.NewStyle().Foreground(cOK)
	sWarn     = lipgloss.NewStyle().Foreground(cWarn)
	sBad      = lipgloss.NewStyle().Foreground(cBad)
	sInferred = lipgloss.NewStyle().Foreground(cInferred)
)

// bodyHeight is the room for the scan log: the screen less its title, spacing
// and footer.
func (m *uiModel) bodyHeight() int {
	h := m.height - 6
	if h < 5 {
		h = 5
	}
	return h
}

// reportBodyHeight is the room for a section's lines once the section bar has
// taken the rows it needs. The bar wraps, so on a narrow terminal it is
// several rows tall and the body gives them up.
func (m *uiModel) reportBodyHeight() int {
	h := m.height - 5 - len(m.tabRows())
	if h < 3 {
		h = 3
	}
	return h
}

// tabRows lays the section bar out over as many rows as the width needs.
//
// It used to be one row cut off at the edge of the terminal. With fifteen
// sections that hid the last five at 140 columns and more than half at 80,
// and the one that fell off first was the list of where the scan fell short.
//
// The selected section is bracketed as well as coloured, so it can be told
// apart with colour switched off, and a section takes the same width whether
// it is selected or not, so moving the selection never reflows the bar.
func (m *uiModel) tabRows() []string {
	limit := maxInt(10, m.width-2)
	var rows []string
	var row strings.Builder
	used := 0
	for i, p := range panes {
		label := p.title
		if c := m.paneCount(p.key); c > 0 {
			label = fmt.Sprintf("%s %d", p.title, c)
		}
		cell := sTabOff.Render(" " + label + " ")
		if i == m.active {
			cell = sTabOn.Render("[" + label + "]")
		}
		w := len([]rune(label)) + 2
		if used > 0 && used+w > limit {
			rows = append(rows, row.String())
			row.Reset()
			used = 0
		}
		row.WriteString(cell)
		used += w
	}
	if used > 0 {
		rows = append(rows, row.String())
	}
	return rows
}

func (m *uiModel) View() string {
	switch m.phase {
	case phaseInput:
		return m.viewInput()
	case phaseScanning:
		return m.viewScanning()
	default:
		return m.viewReport()
	}
}

func (m *uiModel) viewInput() string {
	var b strings.Builder
	b.WriteString("\n  " + sTitle.Render("gosint") + sMuted.Render("  "+m.cfg.Version) + "\n\n")
	b.WriteString("  GitHub reconnaissance from a single username. No AI, only deterministic probes.\n\n")
	b.WriteString("  username: " + m.input + "█\n\n")
	b.WriteString(sMuted.Render("  enter to scan, esc to quit") + "\n")
	return b.String()
}

func (m *uiModel) viewScanning() string {
	frames := []string{"|", "/", "-", "\\"}
	var b strings.Builder
	b.WriteString("\n  " + sTitle.Render("scanning "+strings.TrimSpace(m.input)) + " " +
		frames[m.spin%len(frames)] + "\n\n")
	start := 0
	if len(m.log) > m.bodyHeight() {
		start = len(m.log) - m.bodyHeight()
	}
	for _, line := range m.log[start:] {
		style := sMuted
		switch {
		case strings.Contains(line, "failed"):
			style = sBad
		case strings.Contains(line, "done in"):
			style = sOK
		}
		b.WriteString("  " + style.Render(line) + "\n")
	}
	b.WriteString("\n" + sMuted.Render("  ctrl+c to abort") + "\n")
	return b.String()
}

func (m *uiModel) viewReport() string {
	var b strings.Builder

	title := m.report.Target
	if p := m.report.Profile; p != nil && p.Name != "" {
		title += "  " + p.Name
	}
	b.WriteString(" " + sTitle.Render("gosint") + "  " + title + "\n")

	for _, row := range m.tabRows() {
		b.WriteString(" " + truncate(row, m.width-2) + "\n")
	}
	b.WriteString(sMuted.Render(" "+strings.Repeat("-", maxInt(10, m.width-2))) + "\n")

	lines := m.paneLines(panes[m.active].key)
	if m.filter != "" {
		q := strings.ToLower(m.filter)
		kept := lines[:0:0]
		for i, l := range lines {
			if i < 2 || strings.Contains(strings.ToLower(l), q) {
				kept = append(kept, l)
			}
		}
		lines = kept
	}
	h := m.reportBodyHeight()
	if m.offset > maxInt(0, len(lines)-h) {
		m.offset = maxInt(0, len(lines)-h)
	}
	end := minInt(len(lines), m.offset+h)
	for _, l := range lines[m.offset:end] {
		b.WriteString(" " + truncate(l, m.width-2) + "\n")
	}
	for i := end - m.offset; i < h; i++ {
		b.WriteString("\n")
	}

	// Most needed first: the footer is cut at the edge of a narrow terminal,
	// and what goes missing should be the export keys, not how to leave.
	foot := " q quit  tab sections  j/k scroll  / filter  r rescan  n new  e md  E json"
	if m.filter != "" || m.typing {
		foot = " filter: " + m.filter + "█   esc to stop filtering"
	}
	if m.status != "" {
		foot += sMuted.Render("   " + m.status)
	}
	pos := fmt.Sprintf(" %d/%d ", minInt(m.offset+h, len(lines)), len(lines))
	b.WriteString(sMuted.Render(truncate(foot, maxInt(10, m.width-len(pos)-1))) + sMuted.Render(pos))
	return b.String()
}

func (m *uiModel) paneCount(key string) int {
	r := &m.report
	switch key {
	case "advisories":
		return len(r.Advisories)
	case "orgs":
		return len(r.Orgs)
	case "repos":
		return len(r.Repos)
	case "contribs":
		return len(r.Contribs)
	case "commits":
		return len(r.Commits)
	case "prs":
		return len(r.PRs)
	case "releases":
		return len(r.Releases)
	case "emails":
		return len(r.Emails)
	case "relations":
		return len(r.Relations)
	case "starred":
		return len(r.Starred)
	case "activity":
		return len(r.Activity)
	case "mentions":
		return len(r.Mentions)
	case "discussions":
		return len(r.Discussions)
	case "issues":
		return len(r.Issues)
	case "elsewhere":
		return len(r.Presence)
	case "packages":
		return len(r.Packages)
	case "removed":
		return len(r.Removed)
	case "snapshots":
		return len(r.Snapshots)
	case "web":
		return len(r.WebMentions)
	case "identities":
		return len(r.Identities)
	case "keys":
		return len(r.Keys)
	case "warnings":
		// Only the gaps are counted. Notes and what was left out on purpose
		// are listed in the pane, but a number on the tab should mean
		// "places this report may be missing data" and nothing else.
		return r.Gaps()
	}
	return 0
}

func (m *uiModel) paneLines(key string) []string {
	r := &m.report
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }

	switch key {
	case "summary":
		if m.err != nil {
			add("%s", sBad.Render("scan failed: "+m.err.Error()))
			return out
		}
		var rows [][2]string
		if p := r.Profile; p != nil {
			rows = [][2]string{
				{"login", p.Login}, {"account id", fmt.Sprint(p.ID)}, {"name", p.Name},
				{"company", p.Company}, {"location", p.Location}, {"blog", p.Blog},
				{"public email", p.Email}, {"bio", oneLine(p.Bio)},
				{"joined", p.CreatedAt.Format("2006-01-02")},
			}
		}
		// What the account says about itself beyond the profile record is
		// read by another collector, so it can be here when the profile is
		// not. The labels and the wording are the Markdown report's.
		for _, f := range export.ExtrasFacts(r.Extras) {
			rows = append(rows, [2]string{strings.ToLower(f.Label), oneLine(f.Value)})
		}
		if len(rows) > 0 {
			for _, kv := range rows {
				if strings.TrimSpace(kv[1]) != "" {
					add("  %-22s %s", kv[0], kv[1])
				}
			}
			add("")
		}
		if len(r.Stats) > 0 {
			add("%s", sHead.Render("  METRICS"))
			for _, s := range r.Stats {
				// A counter can carry a word as well as a number, such as a
				// language or a time zone. Without it "Commits made at 281"
				// says nothing.
				label := s.Label
				if s.Text != "" {
					label += " " + s.Text
				}
				line := fmt.Sprintf("  %-34s %10s", label, humanInt(s.Value))
				if s.Note != "" {
					line += sMuted.Render("  " + s.Note)
				}
				add("%s", line)
			}
			add("")
		}
		if n := r.Gaps(); n > 0 {
			add("%s", sWarn.Render(fmt.Sprintf("  %d recorded gap(s), see the gaps pane", n)))
		}

	case "advisories":
		add("%s", sHead.Render(fmt.Sprintf("  %-22s %-16s %-9s %-34s %s", "GHSA", "CVE", "SEVERITY", "REPOSITORY", "ROLE")))
		for _, a := range r.Advisories {
			sev := a.Severity
			style := sMuted
			switch strings.ToLower(sev) {
			case "critical", "high":
				style = sBad
			case "medium":
				style = sWarn
			}
			add("  %-22s %-16s %s %-34s %s", a.GHSAID, a.CVEID,
				style.Render(fmt.Sprintf("%-9s", sev)), trimRepo(a.Repository), a.TargetRole)
		}

	case "orgs":
		add("%s", sHead.Render(fmt.Sprintf("  %-24s %-12s %7s  %s", "ORG", "MEMBERSHIP", "REPOS", "CONFIDENCE")))
		for _, o := range r.Orgs {
			c := string(o.Prov.Confidence)
			if o.Prov.Confidence == model.Inferred {
				c = sInferred.Render("inferred")
			}
			add("  %-24s %-12s %7d  %s", o.Login, o.Membership, o.RepoCount, c)
		}
		add("")
		add("%s", sMuted.Render("  inferred means the target commits into that org without publicly listing it"))

	case "repos":
		rs := append([]model.Repo(nil), r.Repos...)
		sort.Slice(rs, func(i, j int) bool { return rs[i].Stars > rs[j].Stars })
		add("%s", sHead.Render(fmt.Sprintf("  %-46s %-12s %8s  %-14s %s", "REPOSITORY", "RELATION", "STARS", "LANGUAGE", "PUSHED")))
		for _, v := range rs {
			flags := ""
			if v.Fork {
				flags += " fork"
			}
			if v.Archived {
				flags += " archived"
			}
			add("  %-46s %-12s %8s  %-14s %s%s", v.FullName, v.Relation, humanInt(v.Stars),
				v.Language, dayOf(v.PushedAt), sMuted.Render(flags))
		}

	case "contribs":
		add("%s", sHead.Render(fmt.Sprintf("  %6s %9s %8s %8s %8s %10s", "YEAR", "COMMITS", "PRS", "REVIEWS", "ISSUES", "PRIVATE")))
		var priv int
		for _, c := range r.Contribs {
			flag := ""
			if c.Saturated {
				flag = sWarn.Render("  saturated")
			}
			add("  %6d %9s %8s %8s %8s %10s%s", c.Year, humanInt(c.Commits), humanInt(c.PRs),
				humanInt(c.Reviews), humanInt(c.Issues), humanInt(c.PrivateContributions), flag)
			priv += c.PrivateContributions
		}
		if priv > 0 {
			add("")
			add("%s", sMuted.Render(fmt.Sprintf("  %s private contributions are a count only. GitHub never exposes which repos they are.", humanInt(priv))))
		}

	case "commits":
		add("%s", sHead.Render(fmt.Sprintf("  %-10s %-34s %-11s %-28s %s", "SHA", "REPOSITORY", "DATE", "EMAIL", "SUBJECT")))
		for _, c := range r.Commits {
			sha := c.SHA
			if len(sha) > 8 {
				sha = sha[:8]
			}
			mark := " "
			if c.Signed() {
				mark = sOK.Render("*")
			}
			add("  %-8s%s %-34s %-11s %-28s %s", sha, mark, c.Repo, dayOf(c.AuthoredAt),
				c.AuthorEmail, oneLine(c.Message))
		}

	case "prs":
		add("%s", sHead.Render(fmt.Sprintf("  %-38s %7s %-9s %-11s %s", "REPOSITORY", "NUMBER", "STATE", "CREATED", "TITLE")))
		for _, p := range r.PRs {
			state := p.State
			if p.Merged {
				state = sOK.Render("merged")
			}
			add("  %-38s %7d %-9s %-11s %s", p.Repo, p.Number, state, dayOf(p.CreatedAt), oneLine(p.Title))
		}

	case "releases":
		add("%s", sHead.Render(fmt.Sprintf("  %-40s %-22s %-11s %s", "REPOSITORY", "TAG", "PUBLISHED", "NAME")))
		for _, v := range r.Releases {
			add("  %-40s %-22s %-11s %s", v.Repo, v.TagName, dayOf(v.PublishedAt), oneLine(v.Name))
		}

	case "emails":
		add("%s", sHead.Render(fmt.Sprintf("  %-40s %8s  %-26s %s", "ADDRESS", "SEEN", "SOURCES", "NAMES")))
		for _, e := range r.Emails {
			kinds := map[string]bool{}
			var ks []string
			for _, s := range e.Sources {
				if !kinds[s.Kind] {
					kinds[s.Kind] = true
					ks = append(ks, s.Kind)
				}
			}
			tag := ""
			if e.NoReply {
				tag = sMuted.Render(" noreply")
			}
			add("  %-40s %8d  %-26s %s%s", e.Address, e.Count, strings.Join(ks, ","),
				strings.Join(e.Names, ", "), tag)
		}

	case "relations":
		add("%s", sMuted.Render("  score = weighted sum of measured interactions. raw counts kept so you can recompute it."))
		add("%s", sMuted.Render("  weights: co-author 12, mutual follow 10, PR into their repo 6, review 6, shared repo 5, shared org 4, follow 3, thread 2, star 1"))
		add("")
		add("%s", sHead.Render(fmt.Sprintf("  %4s %-22s %7s %-11s %6s %6s %6s %6s %7s %s",
			"RANK", "ACCOUNT", "SCORE", "STRENGTH", "COAUTH", "REPOS", "PRS", "ORGS", "STARS", "FOLLOW")))
		for _, v := range r.Relations {
			sig := map[string]int{}
			for _, s := range v.Signals {
				sig[s.Kind] = s.Count
			}
			follow := ""
			switch {
			case v.Mutual:
				follow = sOK.Render("mutual")
			case v.Follows:
				follow = "target follows"
			case v.FollowedBy:
				follow = "follows target"
			}
			strength := v.Strength()
			switch strength {
			case "strong":
				strength = sOK.Render(fmt.Sprintf("%-11s", strength))
			case "moderate":
				strength = sWarn.Render(fmt.Sprintf("%-11s", strength))
			default:
				strength = sMuted.Render(fmt.Sprintf("%-11s", strength))
			}
			add("  %4d %-22s %7.0f %s %6d %6d %6d %6d %7d %s",
				v.Rank, v.Login, v.Score, strength, sig["co_author"], sig["co_contributor"],
				sig["pr_into_their_repo"], sig["shared_org"], sig["starred_their_repos"], follow)
		}

	case "starred":
		add("%s", sHead.Render(fmt.Sprintf("  %-46s %-11s %-14s %s", "REPOSITORY", "STARRED", "LANGUAGE", "STARS")))
		for _, s := range r.Starred {
			add("  %-46s %-11s %-14s %s", s.Repo, dayOf(s.StarredAt), s.Language, humanInt(s.Stars))
		}

	case "activity":
		if n := len(r.Activity); n > 0 {
			add("%s", sMuted.Render(fmt.Sprintf("  a window, not a history: %d events from %s to %s",
				n, dayOf(r.Activity[n-1].At), dayOf(r.Activity[0].At))))
			add("")
		}
		add("%s", sHead.Render(fmt.Sprintf("  %-11s %-34s %s", "WHEN", "WHAT", "REPOSITORY")))
		for _, a := range r.Activity {
			what := a.Kind
			if a.Detail != "" {
				what += ": " + a.Detail
			}
			add("  %-11s %-34s %s", dayOf(a.At), what, a.Repo)
		}

	case "mentions":
		if len(r.Mentions) > 0 {
			add("%s", sMuted.Render("  public threads, opened by someone else, in which this account is named"))
			add("")
		}
		add("%s", sHead.Render(fmt.Sprintf("  %-11s %-12s %-36s %-18s %s", "UPDATED", "KIND", "THREAD", "OPENED BY", "TITLE")))
		for _, m := range r.Mentions {
			kind := strings.ReplaceAll(m.Kind, "_", " ")
			if m.Prov.Confidence == model.Inferred {
				kind = sInferred.Render(fmt.Sprintf("%-12s", kind))
			}
			add("  %-11s %-12s %-36s %-18s %s", dayOf(m.UpdatedAt), kind,
				fmt.Sprintf("%s#%d", m.Repo, m.Number), m.Author, oneLine(m.Title))
			if m.Excerpt != "" {
				add("%s", sMuted.Render("              "+oneLine(m.Excerpt)))
			}
		}

	case "discussions":
		add("%s", sHead.Render(fmt.Sprintf("  %-11s %-10s %-36s %-18s %s", "UPDATED", "ROLE", "DISCUSSION", "OPENED BY", "TITLE")))
		for _, v := range r.Discussions {
			add("  %-11s %-10s %-36s %-18s %s", dayOf(v.UpdatedAt), v.Role,
				fmt.Sprintf("%s#%d", v.Repo, v.Number), v.Author, oneLine(v.Title))
		}

	case "issues":
		for i, g := range export.IssuesByRole(r.Issues) {
			if i > 0 {
				add("")
			}
			add("%s", sHead.Render(fmt.Sprintf("  %s (%d)", strings.ToUpper(g.Title), len(g.Issues))))
			add("%s", sHead.Render(fmt.Sprintf("  %-11s %-36s %-8s %-18s %s", "UPDATED", "ISSUE", "STATE", "OPENED BY", "TITLE")))
			for _, v := range g.Issues {
				add("  %-11s %-36s %-8s %-18s %s", dayOf(export.IssueMoment(v)),
					fmt.Sprintf("%s#%d", oneLine(v.Repo), v.Number), oneLine(v.State), oneLine(v.Author), oneLine(v.Title))
			}
		}

	case "elsewhere":
		if len(r.Presence) > 0 {
			add("%s", sMuted.Render("  accounts and pages outside GitHub tied to this account, strongest tie first."))
			add("%s", sMuted.Render("  LEAD: nothing was checked, a shared name at most. check it before you use it."))
			add("")
			add("%s", sHead.Render(fmt.Sprintf("  %-9s %-14s %-28s %s", "", "PLATFORM", "ACCOUNT", "NAME AND ADDRESS")))
		}
		for _, v := range export.PresenceByStrength(r.Presence) {
			// The mark is a word, so a lead can be told from a finding with
			// colour switched off, and it is the first thing on the row, so
			// it is still there when a narrow terminal cuts the row short.
			mark, tie := "", sMuted
			switch {
			case export.IsLead(v):
				mark, tie = sWarn.Render(fmt.Sprintf("%-9s", "LEAD")), sWarn
			case v.Prov.Confidence == model.Inferred:
				mark = sInferred.Render(fmt.Sprintf("%-9s", "inferred"))
			}
			who := oneLine(v.Handle)
			rest := strings.TrimSpace(oneLine(v.Name) + "  " + oneLine(v.URL))
			if who == "" {
				who, rest = oneLine(v.URL), oneLine(v.Name)
			}
			add("  %-9s %-14s %-28s %s", mark, oneLine(v.Platform), who, rest)
			// Why the row is here, in words, under every row: the list is no
			// use to a reader who has to remember what each basis means.
			why := export.BasisWords(v.Basis)
			if via := oneLine(v.Via); via != "" {
				why += ". read from " + via
			}
			if detail := oneLine(v.Detail); detail != "" {
				why += ". " + detail
			}
			add("%s", tie.Render("            "+oneLine(why)))
		}

	case "packages":
		if len(r.Packages) > 0 {
			add("%s", sMuted.Render("  published from this account's repositories, by registry. a publisher and a"))
			add("%s", sMuted.Render("  maintainer are names on that registry, which are not GitHub accounts."))
			add("")
			add("%s", sHead.Render(fmt.Sprintf("  %-10s %-30s %-10s %-30s %-11s %s", "REGISTRY", "PACKAGE", "VERSION", "BUILT FROM", "UPDATED", "MAINTAINERS")))
		}
		for _, v := range export.PackagesByRegistry(r.Packages) {
			// With no repository behind it the tie is the publishing account,
			// and a blank here would read as "not looked up".
			from := oneLine(v.Repo)
			if from == "" {
				from = "by its publisher " + oneLine(v.Publisher)
			}
			tag := ""
			if v.Prov.Confidence == model.Inferred {
				tag = sInferred.Render("  inferred")
			}
			add("  %-10s %-30s %-10s %-30s %-11s %s%s", oneLine(v.Registry), oneLine(v.Name), oneLine(v.Version),
				from, dayOf(v.UpdatedAt), oneLine(strings.Join(v.Maintainers, ", ")), tag)
		}

	case "removed":
		if len(r.Removed) > 0 {
			add("%s", sMuted.Render("  commits a later push took out of a branch: a force push, an amend or a reset."))
			add("%s", sMuted.Render("  one may have been rewritten and pushed again under another id."))
			add("")
			add("%s", sHead.Render(fmt.Sprintf("  %-11s %-11s %-9s %-34s %s", "REMOVED", "WRITTEN", "SHA", "REPOSITORY", "BRANCH")))
		}
		for _, v := range export.NewestFirst(r.Removed, func(v model.RemovedCommit) time.Time { return v.RemovedAt }) {
			add("  %-11s %-11s %-9s %-34s %s", dayOf(v.RemovedAt), dayOf(v.AuthoredAt), oneLine(export.ShortID(v.SHA)), oneLine(v.Repo), oneLine(v.Ref))
			// What the commit said and who wrote it go on a line of their
			// own. On the row above they fell off the edge of any terminal
			// narrower than 130 columns, and they are the point of the row.
			by := oneLine(export.RemovedAuthor(v))
			if by != "" {
				by = "  by " + by
			}
			if v.AuthorEmail != "" {
				by += "  " + oneLine(v.AuthorEmail)
			}
			add("              %s%s", oneLine(v.Message), sMuted.Render(by))
		}

	case "snapshots":
		if len(r.Snapshots) > 0 {
			add("%s", sMuted.Render("  copies of the profile page kept by a web archive, newest first."))
			add("%s", sMuted.Render("  EARLIER: taken before this account existed, so the name may be someone else's."))
			add("")
			add("%s", sHead.Render(fmt.Sprintf("  %-11s %-8s %-28s %s", "ARCHIVED", "", "NAME SHOWN THEN", "ADDRESS")))
		}
		for _, v := range export.NewestFirst(r.Snapshots, func(v model.Snapshot) time.Time { return v.At }) {
			mark := ""
			if v.Prov.Confidence == model.Inferred {
				mark = sInferred.Render(fmt.Sprintf("%-8s", "EARLIER"))
			}
			add("  %-11s %-8s %-28s %s", dayOf(v.At), mark, oneLine(v.Name), oneLine(v.URL))
		}

	case "web":
		if len(r.WebMentions) > 0 {
			add("%s", sMuted.Render("  pages outside GitHub that link to this account or to one of its repositories."))
			add("")
			add("%s", sHead.Render(fmt.Sprintf("  %-11s %-12s %7s %9s  %-32s %s", "POSTED", "SITE", "POINTS", "COMMENTS", "LINKS TO", "TITLE")))
		}
		for _, v := range export.NewestFirst(r.WebMentions, func(v model.WebMention) time.Time { return v.CreatedAt }) {
			// A count of zero is left blank: the record cannot tell a page
			// nobody voted on from a site that has no votes to count.
			points, comments := "", ""
			if v.Points > 0 {
				points = humanInt(v.Points)
			}
			if v.Comments > 0 {
				comments = humanInt(v.Comments)
			}
			add("  %-11s %-12s %7s %9s  %-32s %s%s", dayOf(v.CreatedAt), oneLine(v.Site), points, comments,
				oneLine(trimRepo(v.Link)), oneLine(v.Title), sMuted.Render("  "+oneLine(v.URL)))
		}

	case "identities":
		add("%s", sHead.Render(fmt.Sprintf("  %-24s %-12s %-34s %s", "LOGIN", "PIVOT", "VIA", "CONFIDENCE")))
		for _, i := range r.Identities {
			c := string(i.Prov.Confidence)
			if i.Prov.Confidence == model.Inferred {
				c = sInferred.Render("inferred")
			}
			add("  %-24s %-12s %-34s %s", i.Login, i.Pivot, i.Via, c)
		}
		add("")
		add("%s", sMuted.Render("  every one of these is a lead. a profile address is self declared, and a name can be shared."))

	case "keys":
		add("%s", sHead.Render(fmt.Sprintf("  %-6s %-16s %-44s %s", "KIND", "ALGORITHM", "FINGERPRINT", "EMAILS")))
		for _, k := range r.Keys {
			add("  %-6s %-16s %-44s %s", k.Kind, k.Algorithm, k.Fingerprint, strings.Join(k.Emails, ", "))
		}

	case "warnings":
		groups := r.GroupedWarnings()
		if len(groups) == 0 {
			add("%s", sOK.Render("  the scan recorded no gaps and no notes"))
			break
		}
		if r.Gaps() == 0 {
			add("%s", sOK.Render("  no gaps: nothing below means a section is missing data"))
			add("")
		}
		for i, g := range groups {
			if i > 0 {
				add("")
			}
			add("%s", sHead.Render(fmt.Sprintf("  %s (%d)", strings.ToUpper(g.Title), len(g.Warnings))))
			add("%s", sMuted.Render("  "+g.Meaning))
			// Only a gap is coloured as a warning. The other two kinds are
			// not something the reader has to act on.
			style := sMuted
			if g.Kind == model.KindGap {
				style = sWarn
			}
			for _, w := range g.Warnings {
				add("  %s %s", style.Render(fmt.Sprintf("%-12s", w.Collector)), w.Message)
			}
		}
	}

	if len(out) == 0 {
		out = append(out, sMuted.Render("  nothing collected for this pane"))
	}
	return out
}

func trimRepo(u string) string {
	return strings.TrimPrefix(strings.TrimPrefix(u, "https://github.com/"), "http://github.com/")
}

func dayOf(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

// oneLine is the first line of a piece of text from the report, with every
// control character taken out. The text is chosen by the account being
// scanned or by a site that names it, and a terminal obeys what it is sent:
// an escape sequence in a package description or a page title could clear the
// screen, move the cursor over another row, or write to the clipboard.
func oneLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func humanInt(v int) string {
	s := fmt.Sprint(v)
	if v < 1000 {
		return s
	}
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	return strings.Join(append([]string{s}, parts...), ",")
}

// truncate cuts a line to w columns. The line may already be styled, so the
// cut has to understand escape sequences: dropping runes off the end, as this
// once did, can stop in the middle of one, and a terminal handed half a colour
// code swallows the text that follows it.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
