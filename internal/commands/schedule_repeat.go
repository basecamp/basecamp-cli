package commands

import (
	"context"
	"fmt"
	"time"
	_ "time/tzdata" // --time-zone must resolve where the system has no zone data, as on Windows

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// scheduleRepeatFlags are the options that make a new event repeat.
type scheduleRepeatFlags struct {
	repeat   string
	until    string
	timeZone string

	// Set by validate.
	rule      *repeatRule
	untilDate time.Time
}

func (f *scheduleRepeatFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.repeat, "repeat", "", repeatFlagUsage)
	cmd.Flags().StringVar(&f.until, "repeat-until", "", "Last date it can repeat on (natural language or YYYY-MM-DD)")
	cmd.Flags().StringVar(&f.timeZone, "time-zone", "", "Time zone a timed event repeats in, e.g. America/Chicago (default: yours in Basecamp)")
}

// validate checks what the flags alone decide, before anything is read or sent.
func (f *scheduleRepeatFlags) validate(cmd *cobra.Command, startsAt, endsAt string, allDay bool) error {
	if !cmd.Flags().Changed("repeat") {
		for _, flag := range []string{"repeat-until", "time-zone"} {
			if cmd.Flags().Changed(flag) {
				return output.ErrUsageHint(fmt.Sprintf("--%s needs --repeat", flag), "Say how often the event repeats, e.g. --repeat \"every week\"")
			}
		}
		return nil
	}

	rule, err := parseRepeat(f.repeat)
	if err != nil {
		return err
	}
	f.rule = &rule

	if cmd.Flags().Changed("repeat-until") {
		if f.untilDate, err = time.Parse(time.DateOnly, dateparse.Parse(f.until)); err != nil {
			return output.ErrUsage(fmt.Sprintf("Invalid --repeat-until: %q is not a date (2026-12-31)", f.until))
		}
	}

	if cmd.Flags().Changed("time-zone") {
		if allDay {
			return output.ErrUsage("--time-zone applies to timed events, not to --all-day ones")
		}
		if _, err := loadTimeZone(f.timeZone); err != nil {
			return output.ErrUsageHint(fmt.Sprintf("Invalid --time-zone: %q is not a time zone", f.timeZone), "Use an IANA name such as America/Chicago or Europe/London")
		}
	}

	// Sent as a timed event, a bare date is midnight UTC, which repeats on
	// the day before anywhere west of it.
	if !allDay && (isBareDate(startsAt) || isBareDate(endsAt)) {
		return output.ErrUsageHint("A repeating event needs --all-day, or times for its start and end", "Add --all-day, or pass times such as 2026-06-01T09:00:00-05:00")
	}
	return nil
}

// apply puts the recurrence on the request. A timed event repeats by the
// calendar of a time zone, so the day its pattern is checked against is the
// start's day there: 01:00 UTC on a Saturday is a Friday event in Chicago.
func (f *scheduleRepeatFlags) apply(cmd *cobra.Command, app *appctx.App, req *basecamp.CreateScheduleEntryRequest) error {
	if f.rule == nil {
		return nil
	}

	allDay := req.AllDay != nil && *req.AllDay
	timeZone := f.timeZone
	if !allDay && timeZone == "" {
		var err error
		if timeZone, err = profileTimeZone(cmd.Context(), app); err != nil {
			return err
		}
	}

	start, err := repeatStartDate(req.StartsAt, timeZone, allDay)
	if err != nil {
		return err
	}
	pattern, err := f.rule.startingOn(start)
	if err != nil {
		return err
	}
	if !f.untilDate.IsZero() {
		if err := checkRepeatUntil(pattern, start, f.untilDate); err != nil {
			return err
		}
		req.RecursUntil = f.untilDate.Format(time.DateOnly)
	}

	recurrence := basecamp.ScheduleEntryRecurrence(pattern)
	req.RecurrenceSchedule = &recurrence
	if !allDay {
		req.TimeZoneName = timeZone
	}
	return nil
}

// repeatStartDate is the calendar date an event starts on, in timeZone unless
// it is all-day.
func repeatStartDate(startsAt, timeZone string, allDay bool) (time.Time, error) {
	if date, err := time.Parse(time.DateOnly, startsAt); err == nil {
		return date, nil
	}
	start, err := time.Parse(time.RFC3339, startsAt)
	if err != nil {
		return time.Time{}, validateScheduleTimestamp("starts-at", startsAt)
	}
	if !allDay {
		loc, err := loadTimeZone(timeZone)
		if err != nil {
			return time.Time{}, output.ErrUsageHint(fmt.Sprintf("Can't tell which day the event starts on: your Basecamp time zone %q is unknown", timeZone), "Pass --time-zone, e.g. America/Chicago")
		}
		start = start.In(loc)
	}
	return time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC), nil
}

func profileTimeZone(ctx context.Context, app *appctx.App) (string, error) {
	me, err := app.Account().People().Me(ctx)
	if err != nil {
		return "", convertSDKError(err)
	}
	return me.TimeZone, nil
}

// loadTimeZone refuses the two names time.LoadLocation takes that name no zone
// to Basecamp: "" (UTC) and "Local".
func loadTimeZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("%q is not a time zone", name)
	}
	return time.LoadLocation(name)
}

func isBareDate(value string) bool {
	_, err := time.Parse(time.DateOnly, value)
	return err == nil
}
