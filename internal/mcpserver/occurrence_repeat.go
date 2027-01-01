package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

var repeatFrequencies = []basecamp.RecurrenceFrequency{
	basecamp.RecurrenceFrequencyEveryDay,
	basecamp.RecurrenceFrequencyEveryWeekday,
	basecamp.RecurrenceFrequencyEveryWeek,
	basecamp.RecurrenceFrequencyEveryOtherWeek,
	basecamp.RecurrenceFrequencyEveryMonth,
	basecamp.RecurrenceFrequencyEveryDayOfMonth,
	basecamp.RecurrenceFrequencyEveryYear,
	basecamp.RecurrenceFrequencyCustomWeek,
	basecamp.RecurrenceFrequencyCustomMonth,
}

// refuseUnusableRepeat stops a change to every later date of a recurring event
// whose pattern Basecamp can't use: it saves the change all the same, most often
// as an event that no longer repeats. A null pattern asks for just that. What doesn't
// apply to the frequency is let through, as Basecamp ignores it and the pattern
// it gives back has it.
func refuseUnusableRepeat(params map[string]any) error {
	if !appliesToFuture(params) || params["recurrence_schedule"] == nil {
		return nil
	}
	if err := checkRepeat(params["recurrence_schedule"], params["recurs_until"]); err != nil {
		return fmt.Errorf("nothing was changed: %w. Basecamp wouldn't repeat the event as asked, and may end it there; to end it, send null for recurrence_schedule", err)
	}
	return nil
}

func checkRepeat(schedule, until any) error {
	var repeat basecamp.ScheduleEntryRecurrence
	sent, err := json.Marshal(schedule)
	if err == nil {
		err = json.Unmarshal(sent, &repeat)
	}
	if err != nil {
		return errors.New("recurrence_schedule must be an object with a frequency, and numbers for days, week_instance, week_interval and month_interval")
	}

	monthly := repeat.Frequency == basecamp.RecurrenceFrequencyCustomMonth
	switch {
	case !slices.Contains(repeatFrequencies, repeat.Frequency):
		return fmt.Errorf("recurrence_schedule has no frequency Basecamp knows (%q); use one of %v", repeat.Frequency, repeatFrequencies)
	case repeat.Frequency == basecamp.RecurrenceFrequencyCustomWeek && !between(repeat.WeekInterval, 2, 12):
		return errors.New("recurrence_schedule needs a week_interval from 2 to 12 for custom_week")
	case monthly && !between(repeat.MonthInterval, 2, 12):
		return errors.New("recurrence_schedule needs a month_interval from 2 to 12 for custom_month")
	case (monthly || repeat.Frequency == basecamp.RecurrenceFrequencyEveryMonth) && repeat.WeekInstance != nil &&
		!slices.Contains([]int{-1, 1, 2, 3, 4}, *repeat.WeekInstance):
		return errors.New("recurrence_schedule needs a week_instance from 1 to 4, or -1 for the last week")
	case monthly && repeat.WeekInstance == nil && (len(repeat.Days) != 1 || !daysBetween(repeat.Days, 1, 31)):
		// Basecamp keeps several, and repeats on the first alone.
		return errors.New("recurrence_schedule needs days with one day of the month, 1 to 31, for custom_month without a week_instance")
	case (repeat.Frequency == basecamp.RecurrenceFrequencyEveryDay || repeat.Frequency == basecamp.RecurrenceFrequencyEveryWeekday) &&
		repeat.Days != nil && !daysBetween(repeat.Days, 0, 6):
		return fmt.Errorf("recurrence_schedule needs days of the week, 0 (Sunday) to 6, for %s, or no days", repeat.Frequency)
	}

	if until == nil || until == "" {
		return nil
	}
	date, _ := until.(string)
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return errors.New("recurs_until must be a date such as 2026-12-31, or null to repeat with no end")
	}
	return nil
}

func between(n *int, lowest, highest int) bool {
	return n != nil && *n >= lowest && *n <= highest
}

func daysBetween(days []int, lowest, highest int) bool {
	return len(days) > 0 && len(days) <= 7 && slices.Min(days) >= lowest && slices.Max(days) <= highest
}
