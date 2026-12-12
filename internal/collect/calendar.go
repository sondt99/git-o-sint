package collect

import (
	"fmt"
	"sort"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// What the contribution calendar's days add up to.
//
// The days themselves ride along on the query the contributions collector
// already makes for each year, so they cost nothing. What they are worth is
// in the arithmetic: a run of days worked without a break, a month with
// nothing in it, how much of the work falls on a weekend.
//
// Every number here is one the days add up to, and nothing more is claimed.
// "Worked weekends" is a reading of a person; "31% of contributions fall on
// a Saturday or Sunday, by the UTC date GitHub stamps on them" is a
// measurement, and only the second kind is written.

// calendarDate reports whether a string is a day as GitHub writes one.
func calendarDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil && len(s) == 10
}

// calendarDays turns the day map into the ordered rows a report holds.
func calendarDays(days map[string]int) []model.CalendarDay {
	out := make([]model.CalendarDay, 0, len(days))
	for date, count := range days {
		out = append(out, model.CalendarDay{Date: date, Count: count})
	}
	// Oldest first, which is how a heat map is drawn and how a run of days
	// is counted.
	sort.Slice(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return out
}

// calendarFacts is what the days add up to. Every field is a count or a
// date, and none of them is an interpretation.
type calendarFacts struct {
	// Days is how many days the calendar covers, and Active how many of
	// them carry at least one contribution.
	Days, Active int
	First, Last  string
	Total        int

	// Streak is the longest run of consecutive active days, Quiet the
	// longest run of inactive ones between the first and last active day.
	Streak, Quiet           int
	StreakFrom, StreakTo    string
	QuietFrom, QuietTo      string
	BusiestDay              string
	BusiestCount            int
	WeekendDays             int
	WeekendContributions    int
	WeekendActive           int
	WeekdayContributionsSum int
}

// calendarSummary walks the days once and reads off everything above.
//
// The quiet run is measured only between the first and last active day. The
// months before an account wrote anything are not a quiet spell: they are
// months it did not exist, or was not using the account, and counting them
// would make every new account look like it had stopped.
func calendarSummary(days []model.CalendarDay) calendarFacts {
	var f calendarFacts
	if len(days) == 0 {
		return f
	}
	f.Days = len(days)
	f.First, f.Last = days[0].Date, days[len(days)-1].Date

	firstActive, lastActive := -1, -1
	for i, d := range days {
		if d.Count > 0 {
			if firstActive < 0 {
				firstActive = i
			}
			lastActive = i
		}
	}

	run, runFrom := 0, ""
	quiet, quietFrom := 0, ""
	for i, d := range days {
		f.Total += d.Count
		if d.Count > 0 {
			f.Active++
			if d.Count > f.BusiestCount {
				f.BusiestCount, f.BusiestDay = d.Count, d.Date
			}
		}
		// Weekday from the date itself, in UTC, which is what GitHub
		// stamped. A late Friday night in one zone is a Saturday in
		// another, so this is a rhythm and never a timetable.
		if when, err := time.Parse("2006-01-02", d.Date); err == nil {
			if wd := when.Weekday(); wd == time.Saturday || wd == time.Sunday {
				f.WeekendDays++
				f.WeekendContributions += d.Count
				if d.Count > 0 {
					f.WeekendActive++
				}
			} else {
				f.WeekdayContributionsSum += d.Count
			}
		}

		if d.Count > 0 {
			if run == 0 {
				runFrom = d.Date
			}
			run++
			if run > f.Streak {
				f.Streak, f.StreakFrom, f.StreakTo = run, runFrom, d.Date
			}
		} else {
			run = 0
		}

		// The quiet run only counts between the first and last active day.
		if firstActive >= 0 && i > firstActive && i < lastActive && d.Count == 0 {
			if quiet == 0 {
				quietFrom = d.Date
			}
			quiet++
			if quiet > f.Quiet {
				f.Quiet, f.QuietFrom, f.QuietTo = quiet, quietFrom, d.Date
			}
		} else if d.Count > 0 {
			quiet = 0
		}
	}
	return f
}

// calendarReport writes the days and says what they add up to. It is called
// by the contributions collector, so it costs no step of its own.
func calendarReport(t *Task, collector string, days map[string]int, bad int, missing []string) {
	rows := calendarDays(days)
	if len(rows) == 0 {
		// Nothing is said here. A scan with no token has no GraphQL at all
		// and the contributions collector has already said so, and saying
		// it twice would read as two different things being missing.
		return
	}
	t.SetCalendar(rows)
	f := calendarSummary(rows)

	stats := []model.Stat{
		{Label: "Days of contribution calendar", Value: f.Days,
			Note: fmt.Sprintf("%s to %s, as GitHub dates them. The counts are GitHub's own and include private contributions where the account shows them, so a day's count is activity and not a number of public commits", f.First, f.Last)},
		{Label: "Days with a contribution", Value: f.Active,
			Note: fmt.Sprintf("of %d days observed", f.Days)},
	}
	if f.Streak > 0 {
		stats = append(stats, model.Stat{Label: "Longest run of consecutive days", Value: f.Streak,
			Note: fmt.Sprintf("%s to %s", f.StreakFrom, f.StreakTo)})
	}
	if f.Quiet > 0 {
		stats = append(stats, model.Stat{Label: "Longest quiet run", Value: f.Quiet,
			Note: fmt.Sprintf("%s to %s, counted only between the first and last active day: the months before an account starts are not a quiet spell", f.QuietFrom, f.QuietTo)})
	}
	if f.BusiestCount > 0 {
		stats = append(stats, model.Stat{Label: "Busiest single day", Text: f.BusiestDay, Value: f.BusiestCount})
	}
	if f.Total > 0 && f.WeekendDays > 0 {
		stats = append(stats, model.Stat{
			Label: "Contributions on a Saturday or Sunday", Value: f.WeekendContributions,
			Note: fmt.Sprintf("%d%% of %d, by the UTC date GitHub stamps on a day. A late evening in one time zone is the next day in another, so this is a rhythm and not a timetable",
				percentOf(f.WeekendContributions, f.Total), f.Total)})
	}
	t.AddStats(stats...)

	if bad > 0 {
		t.Warn(collector, "%d day(s) of the contribution calendar came back with a date or a count that could not be read, so the days below are short of that many", bad)
	}
	if len(missing) > 0 {
		t.Warn(collector, "%d window(s) answered without a contribution calendar (%s), so the days below do not cover them", len(missing), joinUpTo(missing, 3))
	}
}

// percentOf is a whole percentage, rounded to nearest, with no division by
// zero.
func percentOf(part, whole int) int {
	if whole <= 0 {
		return 0
	}
	return (part*200 + whole) / (whole * 2)
}

// joinUpTo lists a few values and says how many more there were.
func joinUpTo(in []string, n int) string {
	if len(in) <= n {
		return joinComma(in)
	}
	return fmt.Sprintf("%s and %d more", joinComma(in[:n]), len(in)-n)
}

func joinComma(in []string) string {
	out := ""
	for i, v := range in {
		if i > 0 {
			out += ", "
		}
		out += v
	}
	return out
}
