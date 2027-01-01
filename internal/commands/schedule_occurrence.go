package commands

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// occurrenceFlags are the options that change one date of a repeating event,
// or that date and every later one.
type occurrenceFlags struct {
	date   string
	future bool
	repeat string
	until  string

	// account and urlDate are what the event's URL names, when it was given as
	// a URL.
	account string
	urlDate string
	// timeZone names the event's time zone, which Basecamp doesn't give.
	timeZone string

	// Set by validate. on is zero when the update is not of an occurrence, and
	// zone is nil without timeZone.
	on        time.Time
	zone      *time.Location
	rule      *repeatRule
	untilDate time.Time
}

func (f *occurrenceFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.date, "date", "", "For a repeating event: the date to change (YYYY-MM-DD)")
	cmd.Flags().StringVar(&f.date, "occurrence", "", "The date to change (alias for --date)")
	cmd.Flags().BoolVar(&f.future, "future", false, "With --date: change every later date too")
	cmd.Flags().StringVar(&f.repeat, "repeat", "", "With --future: how often it repeats from --date on, e.g. \"every other week\" (default: as now)")
	cmd.Flags().StringVar(&f.until, "repeat-until", "", "With --future: last date it can repeat on (default: as now)")
	cmd.Flags().StringVar(&f.timeZone, "time-zone", "", "With --future: the time zone the event already repeats in, e.g. America/Chicago; needed only when the day it moves to depends on it")
}

// target reads the event and, from an occurrence's URL, the date to change.
func (f *occurrenceFlags) target(arg string) (entryID, projectID string, err error) {
	if urlarg.IsURL(arg) {
		if parsed := urlarg.Parse(arg); parsed != nil {
			f.account = parsed.AccountID
			if parsed.OccurrenceDate != "" {
				f.urlDate = parsed.OccurrenceDate
				if f.date == "" {
					f.date = f.urlDate
				}
				return parsed.RecordingID, parsed.ProjectID, nil
			}
		}
	}
	return extractWithProject(arg)
}

// checkAccount refuses an event of another account, whose ID would name
// something else in this one.
func (f *occurrenceFlags) checkAccount(app *appctx.App) error {
	if f.account != "" && !accountIDsEqual(f.account, app.Config.AccountID) {
		return output.ErrUsage(fmt.Sprintf("URL is for account %s, but this session uses account %s", f.account, app.Config.AccountID))
	}
	return nil
}

// validate checks what the flags alone decide, before anything is read or sent.
func (f *occurrenceFlags) validate(cmd *cobra.Command) error {
	if f.date == "" {
		for _, flag := range []string{"date", "occurrence", "future", "repeat", "repeat-until", "time-zone"} {
			if cmd.Flags().Changed(flag) {
				return output.ErrUsageHint(fmt.Sprintf("--%s needs a date of the repeating event", flag), "Name it with --date, e.g. --date 2026-06-01")
			}
		}
		return nil
	}

	var err error
	if f.on, err = time.Parse("20060102", f.date); err != nil {
		if f.on, err = time.Parse(time.DateOnly, dateparse.Parse(f.date)); err != nil {
			return output.ErrUsage(fmt.Sprintf("Invalid --date: %q is not a date (2026-06-01)", f.date))
		}
	}
	if f.urlDate != "" && f.urlDate != f.on.Format("20060102") {
		return output.ErrUsageHint(fmt.Sprintf("The URL names another date (%s) than --date (%s)", f.urlDate, f.on.Format(time.DateOnly)),
			"Pass one of them, or the same date in both")
	}
	if cmd.Flags().Changed("notify") {
		return output.ErrUsage("--notify doesn't apply to a repeating event: Basecamp notifies nobody about a change to its dates")
	}
	for _, flag := range []string{"repeat", "repeat-until"} {
		if cmd.Flags().Changed(flag) && !f.future {
			return output.ErrUsageHint(fmt.Sprintf("--%s needs --future", flag), "One date alone doesn't repeat. Add --future to change it and every later one")
		}
	}
	if cmd.Flags().Changed("time-zone") {
		if !f.future {
			return output.ErrUsage("--time-zone needs --future: one date alone doesn't repeat")
		}
		if f.zone, err = loadTimeZone(f.timeZone); err != nil {
			return output.ErrUsageHint(fmt.Sprintf("Invalid --time-zone: %q is not a time zone", f.timeZone), "Use an IANA name such as America/Chicago or Europe/London")
		}
	}
	if cmd.Flags().Changed("repeat") {
		rule, err := parseRepeat(f.repeat)
		if err != nil {
			return err
		}
		f.rule = &rule
	}
	if cmd.Flags().Changed("repeat-until") {
		if f.untilDate, err = time.Parse(time.DateOnly, dateparse.Parse(f.until)); err != nil {
			return output.ErrUsage(fmt.Sprintf("Invalid --repeat-until: %q is not a date (2026-12-31)", f.until))
		}
	}
	return nil
}

// given reports whether the update is of an occurrence.
func (f *occurrenceFlags) given() bool { return !f.on.IsZero() }

// changesRepeat reports whether the flags alone change something.
func (f *occurrenceFlags) changesRepeat() bool { return f.rule != nil || !f.untilDate.IsZero() }

// read reads the occurrence, which every change starts from.
func (f *occurrenceFlags) read(cmd *cobra.Command, app *appctx.App, entryID int64, scopeArgs string) (*basecamp.ScheduleEntry, error) {
	occurrence, err := app.Account().Schedules().GetEntryOccurrence(cmd.Context(), entryID, f.on.Format(time.DateOnly))
	if err != nil {
		if basecamp.AsError(err).Code == basecamp.CodeNotFound {
			return nil, &output.Error{
				Code:    output.CodeNotFound,
				Message: fmt.Sprintf("No date %s in schedule entry #%d", f.on.Format(time.DateOnly), entryID),
				Hint:    fmt.Sprintf("See when it repeats with: basecamp schedule show %d%s", entryID, scopeArgs),
			}
		}
		return nil, convertSDKError(err)
	}
	if !isRecurring(occurrence) || occurrence.RecurrenceSchedule == nil {
		return nil, output.ErrUsageHint(
			fmt.Sprintf("Schedule entry #%d doesn't repeat", entryID),
			fmt.Sprintf("Update it without a date: basecamp schedule update %d --project %s%s", occurrence.ID, recordProject(occurrence.Bucket), scopeArgs))
	}
	return occurrence, nil
}

// request is the whole occurrence as it should be: Basecamp clears what the
// request leaves out, so each field the update doesn't set is sent as read.
func (f *occurrenceFlags) request(read *basecamp.ScheduleEntry, update *basecamp.UpdateScheduleEntryRequest) (*basecamp.ReplaceScheduleEntryOccurrenceRequest, error) {
	req := &basecamp.ReplaceScheduleEntryOccurrenceRequest{
		Summary:            read.Summary,
		Description:        richtext.CollapseAttachments(read.Description),
		StartsAt:           occurrenceTime(read.StartsAt.Time, read.AllDay),
		EndsAt:             occurrenceTime(read.EndsAt.Time, read.AllDay),
		AllDay:             read.AllDay,
		URL:                read.JoinURL,
		Highlighted:        read.Highlighted,
		ApplyEditsToFuture: f.future,
	}
	for _, person := range read.Participants {
		req.ParticipantIDs = append(req.ParticipantIDs, person.ID)
	}
	setIf(&req.Summary, update.Summary)
	setIf(&req.Description, update.Description)
	setIf(&req.StartsAt, update.StartsAt)
	setIf(&req.EndsAt, update.EndsAt)
	setIf(&req.AllDay, update.AllDay)
	setIf(&req.URL, update.URL)
	setIf(&req.Highlighted, update.Highlighted)
	setIf(&req.ParticipantIDs, update.ParticipantIDs)

	if req.AllDay != read.AllDay && (update.StartsAt == nil || update.EndsAt == nil) {
		return nil, output.ErrUsage("Changing --all-day needs --starts-at and --ends-at too")
	}
	if !req.AllDay && (isBareDate(req.StartsAt) || isBareDate(req.EndsAt)) {
		return nil, output.ErrUsageHint("A timed event needs times for its start and end", "Add --all-day, or pass times such as 2026-06-01T09:00:00-05:00")
	}
	starts, ends := parseOccurrenceTime(req.StartsAt), parseOccurrenceTime(req.EndsAt)
	if ends.Before(starts) {
		return nil, output.ErrUsageHint(fmt.Sprintf("It would end (%s) before it starts (%s)", req.EndsAt, req.StartsAt), "Pass both --starts-at and --ends-at")
	}
	if !f.future {
		return req, nil
	}
	start, err := f.startDate(read, req, starts)
	if err != nil {
		return nil, err
	}
	return req, f.repeatFrom(start, read.RecurrenceSchedule, req)
}

// startDate is the calendar date the changed occurrence starts on in the
// event's own time zone. Basecamp doesn't name that zone, but it gives the
// local time the event repeats at, which tells how far it is from UTC on the
// date read. Across a daylight saving change that can differ on the new date,
// so a start near midnight whose day depends on it needs --time-zone.
func (f *occurrenceFlags) startDate(read *basecamp.ScheduleEntry, req *basecamp.ReplaceScheduleEntryOccurrenceRequest, starts time.Time) (time.Time, error) {
	if req.AllDay {
		if f.zone != nil {
			return time.Time{}, output.ErrUsage("--time-zone doesn't apply to an all-day event")
		}
		return calendarDate(starts), nil
	}
	if read.AllDay {
		// It would repeat in a zone Basecamp neither gives nor takes here, UTC
		// for an event made through the API, so on another day or hour.
		return time.Time{}, output.ErrUsageHint("Can't give a repeating all-day event times from a date on: Basecamp doesn't say which time zone it would repeat in",
			"Change one date without --future, or end this event with --repeat-until and create a timed one with basecamp schedule create")
	}

	repeat := read.RecurrenceSchedule
	local := f.on.Add(time.Duration(repeat.Hour)*time.Hour + time.Duration(repeat.Minute)*time.Minute)
	offset := local.Sub(read.StartsAt.Truncate(time.Minute)) // the repeat has no seconds
	if f.zone != nil {
		if offset != utcOffset(read.StartsAt.Time, f.zone) {
			return time.Time{}, output.ErrUsage(fmt.Sprintf("--time-zone %s isn't the event's: it repeats at %02d:%02d, which is another time there", f.timeZone, repeat.Hour, repeat.Minute))
		}
		return calendarDate(starts.In(f.zone)), nil
	}

	date := calendarDate(starts.UTC().Add(offset))
	if starts.Equal(read.StartsAt.Time) {
		return date, nil
	}
	// No zone's clocks change by more than two hours.
	for _, other := range []time.Duration{offset - 2*time.Hour, offset + 2*time.Hour} {
		if maybe := calendarDate(starts.UTC().Add(other)); !maybe.Equal(date) {
			return time.Time{}, output.ErrUsageHint(
				fmt.Sprintf("Can't tell whether it would start on %s or %s in the event's own time zone", date.Format(time.DateOnly), maybe.Format(time.DateOnly)),
				"Name that time zone with --time-zone, e.g. America/Chicago")
		}
	}
	return date, nil
}

func calendarDate(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func utcOffset(t time.Time, zone *time.Location) time.Duration {
	_, seconds := t.In(zone).Zone()
	return time.Duration(seconds) * time.Second
}

// repeatFrom sets how the event repeats from start on: as it does now, unless
// the flags say otherwise.
func (f *occurrenceFlags) repeatFrom(start time.Time, now *basecamp.RecurrenceSchedule, req *basecamp.ReplaceScheduleEntryOccurrenceRequest) error {
	pattern := basecamp.TodoRepetitionPattern{
		Frequency: now.Frequency, Days: now.Days,
		WeekInstance: now.WeekInstance, WeekInterval: now.WeekInterval, MonthInterval: now.MonthInterval,
	}
	switch {
	case f.rule != nil:
		var err error
		if pattern, err = f.rule.startingOn(start); err != nil {
			return err
		}
	case !repeatsOn(pattern, start, start):
		return output.ErrUsageHint(
			fmt.Sprintf("The event doesn't repeat on %s, the day it would move to", start.Format("Monday, 2006-01-02")),
			"Say how it repeats from there on, e.g. --repeat \"every week\"")
	}

	until := now.EndDate
	if !f.untilDate.IsZero() {
		until = f.untilDate.Format(time.DateOnly)
	}
	if until != "" && until < start.Format(time.DateOnly) {
		return output.ErrUsageHint(
			fmt.Sprintf("The event would start on %s, after the last date it can repeat on (%s)", start.Format(time.DateOnly), until),
			"Give a later --repeat-until")
	}
	if untilDate, err := time.Parse(time.DateOnly, until); err == nil && f.rule != nil {
		if err := checkRepeatUntil(pattern, start, untilDate); err != nil {
			return err
		}
	}

	recurrence := basecamp.ScheduleEntryRecurrence(pattern)
	req.RecurrenceSchedule, req.RecursUntil = &recurrence, until
	return nil
}

// apply sends the change and reports what became of the event.
func (f *occurrenceFlags) apply(cmd *cobra.Command, app *appctx.App, entryID int64, read *basecamp.ScheduleEntry, req *basecamp.ReplaceScheduleEntryOccurrenceRequest, scopeArgs, diagnostic string) error {
	date := f.on.Format(time.DateOnly)
	series, occurrence, err := f.otherSubscribers(cmd.Context(), app, entryID, read, req)
	if err != nil {
		return err
	}
	entry, err := app.Account().Schedules().ReplaceEntryOccurrence(cmd.Context(), entryID, date, req)
	if err != nil {
		failure := output.AsError(convertSDKError(err))
		if mayHaveBeenSaved(err) {
			// A saved change moved the date to an event with an ID not known
			// here, so only the whole schedule shows it.
			failure.Hint = "The change may have been saved, and saving it twice can duplicate the event. Before trying again, see what is on the schedule: " + scheduleEntriesCmd(cmd.Context(), app, read) + scopeArgs
			failure.Retryable = false
		}
		return failure
	}

	project := recordProject(entry.Bucket)
	summary := fmt.Sprintf("Changed %s of repeating schedule entry #%d", date, entryID)
	notice := fmt.Sprintf("That date is now an event of its own, #%d. The dates before it stay as they were, and those after it go on repeating under a new ID.", entry.ID)
	if entry.ID == entryID {
		notice = fmt.Sprintf("#%d is now only the first date. The later dates go on repeating under a new ID.", entry.ID)
	}
	if f.future {
		summary = fmt.Sprintf("Changed repeating schedule entry #%d from %s on", entryID, date)
		notice = ""
		if entry.ID != entryID {
			notice = fmt.Sprintf("Those dates are now schedule entry #%d. The dates before %s stay as they were in #%d.", entry.ID, date, entryID)
		}
		if entry.RecurrenceSchedule == nil {
			notice += " It no longer repeats: no later date is left."
		}
		if len(series)+len(occurrence) > 0 {
			kept := map[int64][]int64{entry.ID: series}
			if entry.RecurrenceSchedule != nil {
				if failed := keepOnFirstDate(cmd.Context(), app, entry, occurrence, kept, scopeArgs); failed != "" {
					diagnostic = strings.TrimSpace(diagnostic + " " + failed)
				}
			} else {
				// What was the date's own is now the event's.
				all := slices.Concat(series, occurrence)
				slices.Sort(all)
				kept[entry.ID] = slices.Compact(all)
			}
			if failed := resubscribe(cmd.Context(), app, kept, scopeArgs); failed != "" {
				diagnostic = strings.TrimSpace(diagnostic + " " + failed)
			}
		}
		if entry.RecurrenceSchedule != nil {
			notice += " Later dates someone has already opened keep only the participants as subscribers."
		}
	}

	opts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp schedule show %d --project %s%s", entry.ID, project, scopeArgs),
				Description: "View the changed event",
			},
			output.Breadcrumb{
				Action:      "entries",
				Cmd:         scheduleEntriesCmd(cmd.Context(), app, entry) + scopeArgs,
				Description: "View all entries",
			},
		),
	}
	if diagnostic != "" {
		opts = append(opts, output.WithDiagnostic(strings.TrimSpace(notice+" "+diagnostic)))
	} else if notice != "" {
		opts = append(opts, output.WithNotice(strings.TrimSpace(notice)))
	}
	return app.OK(entry, opts...)
}

// otherSubscribers are the people subscribed to the event, and to the date
// read, without taking part. Basecamp makes the participants the only
// subscribers of what a change to every later date applies to.
func (f *occurrenceFlags) otherSubscribers(ctx context.Context, app *appctx.App, entryID int64, read *basecamp.ScheduleEntry, req *basecamp.ReplaceScheduleEntryOccurrenceRequest) (series, occurrence []int64, err error) {
	if !f.future {
		return nil, nil, nil
	}
	participants := slices.Clone(req.ParticipantIDs)
	for _, person := range read.Participants {
		participants = append(participants, person.ID)
	}
	if series, err = subscribersExcept(ctx, app, entryID, participants); err == nil {
		occurrence, err = subscribersExcept(ctx, app, read.ID, participants)
	}
	if err != nil {
		failure := output.AsError(convertSDKError(err))
		failure.Message = "Nothing was changed: couldn't read who is subscribed to the event, to keep them subscribed: " + failure.Message
		return nil, nil, failure
	}
	return series, occurrence, nil
}

func subscribersExcept(ctx context.Context, app *appctx.App, recordingID int64, except []int64) ([]int64, error) {
	var ids []int64
	for page, seen := 1, 0; ; page++ {
		subscription, err := app.Account().Subscriptions().Get(ctx, recordingID, &basecamp.SubscriptionGetOptions{Page: page})
		if err != nil {
			return nil, err
		}
		for _, person := range subscription.Subscribers {
			if !slices.Contains(except, person.ID) {
				ids = append(ids, person.ID)
			}
		}
		seen += len(subscription.Subscribers)
		if len(subscription.Subscribers) == 0 || seen >= subscription.Count {
			return ids, nil
		}
	}
}

// keepOnFirstDate adds to kept the people subscribed to the date changed, under
// the ID it has now: a change of day makes it another recording.
func keepOnFirstDate(ctx context.Context, app *appctx.App, entry *basecamp.ScheduleEntry, people []int64, kept map[int64][]int64, scopeArgs string) string {
	if len(people) == 0 {
		return ""
	}
	date := entry.RecurrenceSchedule.StartDate
	first, err := app.Account().Schedules().GetEntryOccurrence(ctx, entry.ID, date)
	if err != nil {
		return fmt.Sprintf("The change is saved, but people who were subscribed to the date itself (%s) no longer are. To subscribe them again, get its ID with basecamp schedule show %d --date %s%s and pass it to basecamp subscriptions add.",
			idList(people), entry.ID, date, scopeArgs)
	}
	kept[first.ID] = people
	return ""
}

func idList(ids []int64) string {
	return strings.Trim(strings.Join(strings.Fields(fmt.Sprint(ids)), ","), "[]")
}

// resubscribe subscribes people again, by recording, which notifies nobody. The
// change is saved by then, so a failure is told with the command that repairs it.
func resubscribe(ctx context.Context, app *appctx.App, people map[int64][]int64, scopeArgs string) string {
	var failed []string
	for _, recordingID := range slices.Sorted(maps.Keys(people)) {
		ids := people[recordingID]
		if len(ids) == 0 {
			continue
		}
		if _, err := app.Account().Subscriptions().Update(ctx, recordingID, &basecamp.UpdateSubscriptionRequest{Subscriptions: ids}); err != nil {
			failed = append(failed, fmt.Sprintf("basecamp subscriptions add %d %s%s", recordingID, idList(ids), scopeArgs))
		}
	}
	if failed == nil {
		return ""
	}
	return "The change is saved, but people who were subscribed without taking part no longer are. To subscribe them again: " + strings.Join(failed, " ; ")
}

// mayHaveBeenSaved reports whether a failed change could still have reached
// Basecamp: no answer came, one came that can't be read, or its server failed.
// Every answer that says it was refused carries its status.
func mayHaveBeenSaved(err error) bool {
	sdkErr := basecamp.AsError(err)
	unread := sdkErr.HTTPStatus == 0 && sdkErr.Code == basecamp.CodeAPI
	return unread || sdkErr.Code == basecamp.CodeNetwork || sdkErr.HTTPStatus >= 500
}

func setIf[T any](field, value *T) {
	if value != nil {
		*field = *value
	}
}

func occurrenceTime(t time.Time, allDay bool) string {
	if allDay {
		return t.Format(time.DateOnly)
	}
	return t.Format(time.RFC3339Nano)
}

// parseOccurrenceTime reads a time validateScheduleTimestamp accepted.
func parseOccurrenceTime(value string) time.Time {
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t
	}
	t, _ := time.Parse(time.DateOnly, value)
	return t
}
