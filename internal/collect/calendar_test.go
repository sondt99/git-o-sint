package collect

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// mustDate parses a day the tests state, which are all literals here.
func mustDate(s string) time.Time {
	at, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return at
}

// cal builds days from a run of counts starting at a date.
func cal(from string, counts ...int) []model.CalendarDay {
	out := make([]model.CalendarDay, 0, len(counts))
	day := mustDate(from)
	for _, n := range counts {
		out = append(out, model.CalendarDay{Date: day.Format("2006-01-02"), Count: n})
		day = day.AddDate(0, 0, 1)
	}
	return out
}

func TestCalendarDateAcceptsOnlyADay(t *testing.T) {
	for _, ok := range []string{"2026-12-12", "2024-02-29", "1970-01-01"} {
		if !calendarDate(ok) {
			t.Errorf("calendarDate(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "2026-12-12T00:00:00Z", "2026-13-01", "2026-02-30", "26-12-12", "2026-12-12 ", "not a date"} {
		if calendarDate(bad) {
			t.Errorf("calendarDate(%q) = true", bad)
		}
	}
}

func TestCalendarSummaryOfAnOrdinaryYear(t *testing.T) {
	// A Monday, so the weekdays are known: 2026-01-05 is a Monday.
	days := cal("2026-01-05",
		1, 2, 3, 0, 0, // Mon to Fri, with Thu and Fri quiet
		4, 5, // Sat, Sun
		0, 0, 0, 0, 0, 0, 0, // a quiet week
		9, // the busiest day
	)
	f := calendarSummary(days)
	if f.Days != 15 || f.Active != 6 {
		t.Errorf("days = %d, active = %d", f.Days, f.Active)
	}
	if f.First != "2026-01-05" || f.Last != "2026-01-19" {
		t.Errorf("span = %s to %s", f.First, f.Last)
	}
	if f.Total != 24 {
		t.Errorf("total = %d, want 24", f.Total)
	}
	// Mon, Tue, Wed is three, and so is Sat, Sun plus nothing: the longest
	// is the three weekdays, which came first.
	if f.Streak != 3 || f.StreakFrom != "2026-01-05" || f.StreakTo != "2026-01-07" {
		t.Errorf("streak = %d from %s to %s", f.Streak, f.StreakFrom, f.StreakTo)
	}
	if f.Quiet != 7 || f.QuietFrom != "2026-01-12" || f.QuietTo != "2026-01-18" {
		t.Errorf("quiet = %d from %s to %s", f.Quiet, f.QuietFrom, f.QuietTo)
	}
	if f.BusiestDay != "2026-01-19" || f.BusiestCount != 9 {
		t.Errorf("busiest = %s with %d", f.BusiestDay, f.BusiestCount)
	}
	// Two Saturdays and two Sundays in fifteen days from a Monday.
	if f.WeekendDays != 4 || f.WeekendContributions != 9 {
		t.Errorf("weekend: %d days, %d contributions", f.WeekendDays, f.WeekendContributions)
	}
}

// TestCalendarQuietRunIgnoresTheTimeBeforeTheAccountStarted: months before
// an account wrote anything are not a quiet spell, and counting them would
// make every new account look as though it had stopped.
func TestCalendarQuietRunIgnoresTheTimeBeforeTheAccountStarted(t *testing.T) {
	days := cal("2026-01-01", 0, 0, 0, 0, 0, 1, 0, 0, 1, 0, 0, 0)
	f := calendarSummary(days)
	if f.Quiet != 2 || f.QuietFrom != "2026-01-07" {
		t.Errorf("quiet = %d from %s, want only the gap between the two active days", f.Quiet, f.QuietFrom)
	}
	// And the days after the last active one are not one either.
	if f.QuietTo != "2026-01-08" {
		t.Errorf("quiet ends %s", f.QuietTo)
	}
}

func TestCalendarSummaryOfTheEdges(t *testing.T) {
	if got := calendarSummary(nil); got.Days != 0 || got.Streak != 0 {
		t.Errorf("no days = %+v", got)
	}
	if got := calendarSummary(cal("2026-01-01", 0, 0, 0)); got.Active != 0 || got.Streak != 0 || got.Quiet != 0 {
		t.Errorf("no active day = %+v: there is no run and no quiet spell between two days that never came", got)
	}
	one := calendarSummary(cal("2026-01-01", 5))
	if one.Streak != 1 || one.Active != 1 || one.BusiestCount != 5 || one.Quiet != 0 {
		t.Errorf("a single day = %+v", one)
	}
	// A tie on the busiest day keeps the first, so two scans agree.
	tie := calendarSummary(cal("2026-01-01", 5, 5))
	if tie.BusiestDay != "2026-01-01" {
		t.Errorf("a tie chose %s", tie.BusiestDay)
	}
	// A leap day is a day like any other.
	leap := calendarSummary(cal("2024-02-28", 1, 1, 1))
	if leap.Streak != 3 || leap.Last != "2024-03-01" {
		t.Errorf("across a leap day: streak %d, last %s", leap.Streak, leap.Last)
	}
}

func TestCalendarDaysAreOrderedAndDeduplicated(t *testing.T) {
	rows := calendarDays(map[string]int{"2026-01-03": 2, "2026-01-01": 1, "2026-01-02": 0})
	want := []model.CalendarDay{{Date: "2026-01-01", Count: 1}, {Date: "2026-01-02"}, {Date: "2026-01-03", Count: 2}}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("days = %+v, want %+v", rows, want)
	}
	// A day with nothing is kept: a gap is information, and the page draws
	// a heat map from these.
	if len(calendarDays(map[string]int{"2026-01-01": 0})) != 1 {
		t.Errorf("a day with no contribution was dropped")
	}
	if got := calendarDays(nil); len(got) != 0 {
		t.Errorf("no days = %+v", got)
	}
}

func TestPercentOfRoundsAndNeverDividesByZero(t *testing.T) {
	for _, tc := range []struct{ part, whole, want int }{
		{0, 0, 0}, {5, 0, 0}, {1, 3, 33}, {2, 3, 67}, {1, 2, 50}, {0, 10, 0}, {10, 10, 100},
	} {
		if got := percentOf(tc.part, tc.whole); got != tc.want {
			t.Errorf("percentOf(%d, %d) = %d, want %d", tc.part, tc.whole, got, tc.want)
		}
	}
}

func TestCalendarReportSaysWhatTheDaysAddUpTo(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	task.Begin("contribs")
	days := map[string]int{}
	for _, d := range cal("2026-01-05", 1, 2, 3, 0, 0, 4, 5) {
		days[d.Date] = d.Count
	}
	calendarReport(task, "contribs", days, 0, nil)
	report := task.Report()

	if len(report.Calendar) != 7 {
		t.Fatalf("%d days stored", len(report.Calendar))
	}
	if s, ok := statOf(report, "Days with a contribution"); !ok || s.Value != 5 {
		t.Errorf("active days = %+v", s)
	}
	if s, _ := statOf(report, "Longest run of consecutive days"); s.Value != 3 {
		t.Errorf("streak = %d", s.Value)
	}
	if s, ok := statOf(report, "Contributions on a Saturday or Sunday"); !ok || s.Value != 9 {
		t.Errorf("weekend = %+v", s)
	} else if !strings.Contains(s.Note, "UTC date") || !strings.Contains(s.Note, "not a timetable") {
		t.Errorf("the weekend note reads as a timetable: %q", s.Note)
	}
	// The counts are GitHub's and include private contributions, which the
	// report must say wherever they are used.
	if s, _ := statOf(report, "Days of contribution calendar"); !strings.Contains(s.Note, "include private contributions") {
		t.Errorf("the note does not say what a day's count is: %q", s.Note)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("a complete calendar warned about something: %v", report.Warnings)
	}
}

func TestCalendarReportRecordsWhatItCouldNotRead(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	task.Begin("contribs")
	calendarReport(task, "contribs", map[string]int{"2026-01-01": 1}, 3, []string{"2019", "2020", "2021", "2022"})
	report := task.Report()
	if !hasGap(report, "contribs", "3 day(s) of the contribution calendar came back with a date or a count that could not be read") {
		t.Errorf("unreadable days are not recorded: %v", gapsOf(report, "contribs"))
	}
	if !hasGap(report, "contribs", "4 window(s) answered without a contribution calendar (2019, 2020, 2021 and 1 more)") {
		t.Errorf("windows with no calendar are not recorded: %v", gapsOf(report, "contribs"))
	}
}

// TestCalendarReportSaysNothingWhenThereAreNoDays: a scan with no token has
// no GraphQL at all and the contributions collector has already said so.
// Saying it again would read as two different things being missing.
func TestCalendarReportSaysNothingWhenThereAreNoDays(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	task.Begin("contribs")
	calendarReport(task, "contribs", nil, 0, nil)
	report := task.Report()
	if len(report.Calendar) != 0 || len(report.Warnings) != 0 || len(report.Stats) != 0 {
		t.Errorf("a scan with no calendar said something: %d days, %v, %d stats", len(report.Calendar), report.Warnings, len(report.Stats))
	}
}

func TestJoinUpTo(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		n    int
		want string
	}{
		{nil, 3, ""},
		{[]string{"a"}, 3, "a"},
		{[]string{"a", "b", "c"}, 3, "a, b, c"},
		{[]string{"a", "b", "c", "d"}, 3, "a, b, c and 1 more"},
		{[]string{"a", "b", "c", "d", "e"}, 2, "a, b and 3 more"},
	} {
		if got := joinUpTo(tc.in, tc.n); got != tc.want {
			t.Errorf("joinUpTo(%v, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}
