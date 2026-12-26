package commands

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const (
	repeatFlagUsage = `How often it repeats: "every day", "every weekday", "every week", "every friday", "every 2 weeks", "every month", "every month on the last friday", "every year"`
	repeatHint      = `Use "every day", "every weekday", "every week", "every friday", "every other week", "every 3 weeks", "every month", "every month on the 15th", "every month on the last friday", "every 3 months" or "every year"`
)

// repeatRule is what --repeat says, before it is held against the date the
// repeating starts from. Basecamp takes the weekday or day of the month from
// that date, so one named in the rule can only confirm it.
type repeatRule struct {
	unit     string // day, weekday, week, month or year
	interval int    // every this many weeks or months

	weekday  *time.Weekday
	instance int // which of its weekday in the month: 1-4, or -1 for the last
	monthDay int
}

var (
	repeatPattern   = regexp.MustCompile(`^(?:(?:every|each) )?(?:(other|\d+) )?([a-z]+)(?: on (?:the )?(.+))?$`)
	monthDayPattern = regexp.MustCompile(`^(\d{1,2})(?:st|nd|rd|th)?$`)

	repeatShorthands = map[string]string{"daily": "day", "weekly": "week", "monthly": "month", "yearly": "year", "annually": "year"}
	repeatInstances  = map[string]int{"first": 1, "1st": 1, "second": 2, "2nd": 2, "third": 3, "3rd": 3, "fourth": 4, "4th": 4, "last": -1}
)

// parseRepeat reads a --repeat value. Several weekdays are refused though the
// API can store them: Basecamp's web form can't show them, and saves them as
// every day of the week.
func parseRepeat(input string) (repeatRule, error) {
	invalid := func() (repeatRule, error) {
		return repeatRule{}, output.ErrUsageHint(fmt.Sprintf("Can't read --repeat %q", input), repeatHint)
	}

	normalized := strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(input), "-", " ")), " ")
	match := repeatPattern.FindStringSubmatch(normalized)
	if match == nil {
		return invalid()
	}
	count, unit, on := match[1], match[2], match[3]

	rule := repeatRule{interval: 1}
	if long, ok := repeatShorthands[unit]; ok {
		unit = long
	}
	if day, ok := weekdayNamed(unit); ok {
		if on != "" || (count != "" && count != "other") {
			return invalid()
		}
		unit, rule.weekday = "week", &day
	}
	if count != "" {
		unit = strings.TrimSuffix(unit, "s")
		if unit != "week" && unit != "month" {
			return invalid()
		}
		rule.interval = 2
		if count != "other" {
			n, err := strconv.Atoi(count)
			if err != nil || n < 2 || n > 12 {
				return repeatRule{}, output.ErrUsageHint(fmt.Sprintf("Can't repeat every %s %ss", count, unit),
					"Basecamp repeats every 2 to 12 weeks or months")
			}
			rule.interval = n
		}
	}
	if !slices.Contains([]string{"day", "weekday", "week", "month", "year"}, unit) {
		return invalid()
	}
	rule.unit = unit

	switch {
	case on == "":
		return rule, nil
	case unit == "week":
		day, ok := weekdayNamed(on)
		if !ok {
			return invalid()
		}
		rule.weekday = &day
		return rule, nil
	case unit == "month":
		if day := monthDayPattern.FindStringSubmatch(on); day != nil {
			rule.monthDay, _ = strconv.Atoi(day[1])
			if rule.monthDay < 1 || rule.monthDay > 31 {
				return invalid()
			}
			return rule, nil
		}
		which, name, _ := strings.Cut(on, " ")
		day, ok := weekdayNamed(name)
		if rule.instance = repeatInstances[which]; rule.instance == 0 || !ok {
			return invalid()
		}
		rule.weekday = &day
		return rule, nil
	}
	return invalid()
}

func weekdayNamed(name string) (time.Weekday, bool) {
	for day := time.Sunday; day <= time.Saturday; day++ {
		full := strings.ToLower(day.String())
		if name == full || name == full[:3] {
			return day, true
		}
	}
	return 0, false
}

// startingOn gives the pattern Basecamp stores for a rule that repeats from
// start. A rule naming another day than start's is refused: Basecamp would
// repeat on start's day without a word.
func (r repeatRule) startingOn(start time.Time) (basecamp.TodoRepetitionPattern, error) {
	var pattern basecamp.TodoRepetitionPattern

	mismatch := func(want string) error {
		return output.ErrUsageHint(
			fmt.Sprintf("Can't repeat on %s: the repeating starts on %s", want, start.Format("Monday, 2006-01-02")),
			"Basecamp repeats from the date it starts on, so start it on a day it should repeat")
	}
	if r.weekday != nil && *r.weekday != start.Weekday() {
		return pattern, mismatch(r.weekday.String())
	}
	if r.instance != 0 && !isWeekInstance(start, r.instance) {
		which := map[int]string{1: "first", 2: "second", 3: "third", 4: "fourth", -1: "last"}[r.instance]
		return pattern, mismatch(fmt.Sprintf("the %s %s of the month", which, r.weekday))
	}
	if r.monthDay != 0 && r.monthDay != start.Day() {
		return pattern, mismatch(fmt.Sprintf("day %d of the month", r.monthDay))
	}

	switch r.unit {
	case "day":
		pattern.Frequency = basecamp.RecurrenceFrequencyEveryDay
	case "weekday":
		pattern.Frequency = basecamp.RecurrenceFrequencyEveryWeekday
	case "year":
		pattern.Frequency = basecamp.RecurrenceFrequencyEveryYear
	case "week":
		switch r.interval {
		case 1:
			pattern.Frequency = basecamp.RecurrenceFrequencyEveryWeek
		case 2:
			pattern.Frequency = basecamp.RecurrenceFrequencyEveryOtherWeek
		default:
			pattern.Frequency = basecamp.RecurrenceFrequencyCustomWeek
			pattern.WeekInterval = &r.interval
		}
	case "month":
		if r.instance != 0 {
			pattern.WeekInstance = &r.instance
		}
		switch {
		case r.interval > 1:
			pattern.Frequency = basecamp.RecurrenceFrequencyCustomMonth
			pattern.MonthInterval = &r.interval
			if r.instance == 0 {
				pattern.Days = []int{start.Day()}
			}
		case r.instance != 0:
			pattern.Frequency = basecamp.RecurrenceFrequencyEveryMonth
		default:
			pattern.Frequency = basecamp.RecurrenceFrequencyEveryDayOfMonth
		}
	}
	return pattern, nil
}

// checkRepeatUntil refuses an end date that leaves nothing to repeat, which
// Basecamp answers by dropping the repeating without an error.
func checkRepeatUntil(pattern basecamp.TodoRepetitionPattern, start, until time.Time) error {
	occurrences := 0
	for day := start; !day.After(until); day = day.AddDate(0, 0, 1) {
		if repeatsOn(pattern, start, day) {
			if occurrences++; occurrences == 2 {
				return nil
			}
		}
	}
	return output.ErrUsageHint(
		fmt.Sprintf("It wouldn't repeat: starting %s, the next time is after %s", start.Format(time.DateOnly), until.Format(time.DateOnly)),
		"Give a later --repeat-until")
}

func repeatsOn(pattern basecamp.TodoRepetitionPattern, start, day time.Time) bool {
	weeks := int(day.Sub(start).Hours()) / (24 * 7)
	months := (day.Year()-start.Year())*12 + int(day.Month()) - int(start.Month())

	switch pattern.Frequency {
	case basecamp.RecurrenceFrequencyEveryDay:
		return len(pattern.Days) == 0 || slices.Contains(pattern.Days, int(day.Weekday()))
	case basecamp.RecurrenceFrequencyEveryWeekday:
		return day.Weekday() != time.Saturday && day.Weekday() != time.Sunday
	case basecamp.RecurrenceFrequencyEveryWeek:
		return day.Weekday() == start.Weekday()
	case basecamp.RecurrenceFrequencyEveryOtherWeek:
		return day.Weekday() == start.Weekday() && weeks%2 == 0
	case basecamp.RecurrenceFrequencyCustomWeek:
		return day.Weekday() == start.Weekday() && weeks%max(derefInt(pattern.WeekInterval), 1) == 0
	case basecamp.RecurrenceFrequencyEveryDayOfMonth:
		return day.Day() == start.Day()
	case basecamp.RecurrenceFrequencyEveryMonth:
		instance := derefInt(pattern.WeekInstance)
		if instance == 0 {
			instance = 1
		}
		return day.Weekday() == start.Weekday() && isWeekInstance(day, instance)
	case basecamp.RecurrenceFrequencyCustomMonth:
		if months%max(derefInt(pattern.MonthInterval), 1) != 0 {
			return false
		}
		if pattern.WeekInstance != nil {
			return day.Weekday() == start.Weekday() && isWeekInstance(day, *pattern.WeekInstance)
		}
		return slices.Contains(pattern.Days, day.Day())
	case basecamp.RecurrenceFrequencyEveryYear:
		return day.Month() == start.Month() && (day.Day() == start.Day() || (isMonthEnd(day) && isMonthEnd(start)))
	}
	return true
}

// isWeekInstance reports whether day is the nth of its weekday in its month,
// or the last one for -1.
func isWeekInstance(day time.Time, n int) bool {
	if n == -1 {
		return day.AddDate(0, 0, 7).Month() != day.Month()
	}
	return (day.Day()-1)/7+1 == n
}

func isMonthEnd(day time.Time) bool {
	return day.AddDate(0, 0, 1).Month() != day.Month()
}
