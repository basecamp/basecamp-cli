package commands

import (
	"fmt"
	"strconv"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewTimelineCmd creates the timeline command for viewing activity feeds.
func NewTimelineCmd() *cobra.Command {
	var project string
	var person string
	var limit int
	var page int
	var all bool
	var days timelineDays

	cmd := &cobra.Command{
		Use:   "timeline [me]",
		Short: "View activity timeline",
		Long: `View activity timelines for the account, a project, or a person.

By default, shows one day of the account-wide activity feed: today, or the day
given with --date. To cover several days, give the first with --since and the
last with --until, up to three months apart; without --until, the range runs
through today. Days, today and yesterday included, start and end at midnight UTC.
Shows the latest 100 events unless you pass --limit, or --all for every event of
the day or range. To read a busy range in pieces, use --page 1, --page 2 and so on.

Use --in to view a specific project's timeline.
Use "me" or --person to view a person's activity timeline.
Those two don't take dates: they start at the latest event, and --all
fetches their whole history.`,
		Annotations: map[string]string{"agent_notes": "Account-wide by default, and then one day: today, or --date YYYY-MM-DD. For several days, use --since YYYY-MM-DD --until YYYY-MM-DD (both included, up to three months apart) with --all, or only the latest 100 events come back. If the notice counts thousands, read --page 1, 2, 3 and so on instead of --all, until a page comes back empty. In a range that includes today, new activity can make an event appear twice: skip repeated ids, or end the range yesterday. --in <project> and --person <id> don't take dates; there --all is the whole history."},
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTimeline(cmd, args, project, person, days, limit, page, all)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID or name (alias for --project)")
	cmd.Flags().StringVar(&person, "person", "", "Person ID or name")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of events to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all events (no limit); the account-wide feed still covers only the day or range asked for")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch only this page, starting at 1 (use --all for every page)")
	cmd.Flags().StringVar(&days.date, "date", "", "Day of the account-wide feed to read (YYYY-MM-DD, today, yesterday)")
	cmd.Flags().StringVar(&days.since, "since", "", "First day of a range of the account-wide feed to read (YYYY-MM-DD, today, yesterday)")
	cmd.Flags().StringVar(&days.until, "until", "", "Last day of the range, included; needs --since (default today)")

	return cmd
}

func validateTimelinePagination(limit, page int, all bool) error {
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page < 0 {
		return output.ErrUsage("--page must be 1 or more")
	}
	return nil
}

func timelineListOpts(limit, page int, all bool) *basecamp.TimelineListOptions {
	opts := &basecamp.TimelineListOptions{}
	if all {
		opts.Limit = -1
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}
	return opts
}

// timelineDays holds the flags that pick the days of the account-wide feed.
type timelineDays struct {
	date, since, until string
}

func (d timelineDays) given() bool {
	return d.date != "" || d.since != "" || d.until != ""
}

// options parses the flags into the day or range to read. Basecamp decides
// whether a range is too long.
func (d timelineDays) options(now time.Time) (*basecamp.ProgressOptions, error) {
	if d.date != "" && (d.since != "" || d.until != "") {
		return nil, output.ErrUsage("--date reads one day; it can't be combined with --since or --until")
	}
	if d.until != "" && d.since == "" {
		return nil, output.ErrUsageHint("--until needs --since", "Use --since for the first day of the range, or --date to read one day.")
	}

	opts := &basecamp.ProgressOptions{}
	var err error
	if opts.Date, err = timelineDay("--date", d.date, now); err != nil {
		return nil, err
	}
	if opts.Since, err = timelineDay("--since", d.since, now); err != nil {
		return nil, err
	}
	if opts.Until, err = timelineDay("--until", d.until, now); err != nil {
		return nil, err
	}
	if !opts.Until.IsZero() && opts.Since.After(opts.Until) {
		return nil, output.ErrUsage(fmt.Sprintf("--since %s is after --until %s", opts.Since, opts.Until))
	}
	return opts, nil
}

// timelineDay parses a day given to flag. Basecamp reads a day it can't parse as today,
// so anything that isn't a date is refused here, as is a future day, which
// has no activity; dateparse reads a weekday name as the next one. The feed's
// days are UTC, so today and yesterday are too, and match the feed read
// without --date. UTC's tomorrow is allowed, since it's already today on
// machines ahead of UTC.
func timelineDay(flag, date string, now time.Time) (basecamp.Date, error) {
	if date == "" {
		return basecamp.Date{}, nil
	}
	now = now.UTC()
	day, err := basecamp.ParseDate(dateparse.ParseFrom(date, now))
	if err != nil || day.IsZero() {
		return basecamp.Date{}, output.ErrUsageHint(fmt.Sprintf("invalid %s %q", flag, date), "Use YYYY-MM-DD, today or yesterday.")
	}
	if day.After(basecamp.DateOf(now).AddDays(1)) {
		return basecamp.Date{}, output.ErrUsageHint(fmt.Sprintf("%s %s is in the future", flag, day), "The activity feed has nothing after today.")
	}
	return day, nil
}

func runTimeline(cmd *cobra.Command, args []string, project, person string, days timelineDays, limit, page int, all bool) error {
	if err := validateTimelinePagination(limit, page, all); err != nil {
		return err
	}
	// An empty day is refused, not read as today: it's usually a script's unset
	// variable.
	for flag, day := range map[string]string{"date": days.date, "since": days.since, "until": days.until} {
		if day == "" && cmd.Flags().Changed(flag) {
			return output.ErrUsageHint(fmt.Sprintf("--%s is empty", flag), "Use YYYY-MM-DD, today or yesterday.")
		}
	}
	if days.given() && (project != "" || person != "" || len(args) > 0) {
		return output.ErrUsage("--date, --since and --until read the account-wide feed; Basecamp doesn't filter project or person timelines by day")
	}
	progress, err := days.options(time.Now())
	if err != nil {
		return err
	}

	app := appctx.FromContext(cmd.Context())
	scope := newFollowUpScope(app)

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Validate positional argument - only "me" is supported
	if len(args) > 0 && args[0] != "me" {
		return output.ErrUsageHint(
			fmt.Sprintf("invalid argument %q", args[0]),
			"Only \"me\" is supported as a positional argument. Use --person <name> for other people.",
		)
	}

	// Check for mutually exclusive flags
	if person != "" && project != "" {
		return output.ErrUsage("--person and --project are mutually exclusive")
	}

	// Determine which timeline to show based on args and flags
	// Priority: positional "me" > --person flag > --project flag > default (account-wide)

	opts := timelineListOpts(limit, page, all)
	scopeArgs := scope.args(app.Config.AccountID)

	// Check for "me" positional argument
	if len(args) > 0 && args[0] == "me" {
		return runPersonTimeline(cmd, "me", opts, scopeArgs)
	}

	// Check for --person flag
	if person != "" {
		return runPersonTimeline(cmd, person, opts, scopeArgs)
	}

	// Check for --project flag
	if project != "" {
		return runProjectTimeline(cmd, project, opts, scopeArgs)
	}

	// Default: account-wide activity feed
	progress.Limit, progress.Page = opts.Limit, opts.Page
	result, err := app.Account().Timeline().Progress(cmd.Context(), progress)
	if err != nil {
		return convertSDKError(err)
	}

	summary, earlier := describeProgress(progress, len(result.Events))
	earlier.Cmd += scopeArgs
	breadcrumbs := append(nextTimelinePage(progressCommand(progress)+scopeArgs, page, result.Meta), earlier)

	respOpts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(append(breadcrumbs,
			output.Breadcrumb{
				Action:      "project",
				Cmd:         "basecamp timeline --in <project>" + scopeArgs,
				Description: "View project timeline",
			},
			output.Breadcrumb{
				Action:      "person",
				Cmd:         "basecamp timeline me" + scopeArgs,
				Description: "View your activity",
			},
		)...),
	}

	if notice := output.TruncationNoticeWithTotal(len(result.Events), result.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(result.Events, respOpts...)
}

// nextTimelinePage points from a page read with --page to the one after it, if
// there is one.
func nextTimelinePage(command string, page int, meta basecamp.ListMeta) []output.Breadcrumb {
	if page == 0 || !meta.Truncated {
		return nil
	}
	return []output.Breadcrumb{{
		Action:      "next",
		Cmd:         fmt.Sprintf("%s --page %d", command, page+1),
		Description: "View the next page",
	}}
}

// progressCommand is the command that reads the same day or range again.
func progressCommand(progress *basecamp.ProgressOptions) string {
	command := "basecamp timeline"
	if !progress.Date.IsZero() {
		command += fmt.Sprintf(" --date %s", progress.Date)
	}
	if !progress.Since.IsZero() {
		command += fmt.Sprintf(" --since %s", progress.Since)
	}
	if !progress.Until.IsZero() {
		command += fmt.Sprintf(" --until %s", progress.Until)
	}
	return command
}

// describeProgress sums up the day or range that was read, and points to the
// day before it.
func describeProgress(progress *basecamp.ProgressOptions, count int) (string, output.Breadcrumb) {
	var summary string
	first := progress.Date
	switch {
	case !progress.Until.IsZero():
		summary = fmt.Sprintf("%d events from %s through %s", count, progress.Since, progress.Until)
		first = progress.Since
	case !progress.Since.IsZero():
		summary = fmt.Sprintf("%d events since %s", count, progress.Since)
		first = progress.Since
	case !progress.Date.IsZero():
		summary = fmt.Sprintf("%d events on %s", count, progress.Date)
	default:
		// Undated, the day is today in UTC as Basecamp's clock has it, so leave
		// the day unnamed, and the day before it, rather than guess from this one.
		return fmt.Sprintf("%d events today", count),
			output.Breadcrumb{Action: "earlier", Cmd: "basecamp timeline --date <YYYY-MM-DD>", Description: "View an earlier day"}
	}
	return summary, output.Breadcrumb{
		Action:      "previous",
		Cmd:         fmt.Sprintf("basecamp timeline --date %s", first.AddDays(-1)),
		Description: "View the day before",
	}
}

func runProjectTimeline(cmd *cobra.Command, project string, opts *basecamp.TimelineListOptions, scopeArgs string) error {
	app := appctx.FromContext(cmd.Context())

	// Resolve project name to ID
	resolvedProjectID, projectName, err := app.Names.ResolveProject(cmd.Context(), project)
	if err != nil {
		return err
	}

	projectIDInt, err := strconv.ParseInt(resolvedProjectID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid project ID")
	}

	timelineResult, err := app.Account().Timeline().ProjectTimeline(cmd.Context(), projectIDInt, opts)
	if err != nil {
		return convertSDKError(err)
	}

	// A numeric ID resolves without a name; the events carry their project's
	if projectName == "" && len(timelineResult.Events) > 0 && timelineResult.Events[0].Bucket != nil {
		projectName = timelineResult.Events[0].Bucket.Name
	}

	summary := fmt.Sprintf("%d events in %s", len(timelineResult.Events), projectName)
	if projectName == "" {
		summary = fmt.Sprintf("%d events in project #%s", len(timelineResult.Events), resolvedProjectID)
	}

	respOpts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(append(
			nextTimelinePage("basecamp timeline --in "+resolvedProjectID+scopeArgs, opts.Page, timelineResult.Meta),
			output.Breadcrumb{
				Action:      "account",
				Cmd:         "basecamp timeline" + scopeArgs,
				Description: "View today's account-wide timeline",
			},
			output.Breadcrumb{
				Action:      "project",
				Cmd:         fmt.Sprintf("basecamp project show %s", resolvedProjectID) + scopeArgs,
				Description: "View project details",
			},
		)...),
	}

	if notice := output.TruncationNoticeWithTotal(len(timelineResult.Events), timelineResult.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(timelineResult.Events, respOpts...)
}

func runPersonTimeline(cmd *cobra.Command, personArg string, opts *basecamp.TimelineListOptions, scopeArgs string) error {
	app := appctx.FromContext(cmd.Context())

	// Resolve person name/ID
	resolvedPersonID, personName, err := app.Names.ResolvePerson(cmd.Context(), personArg)
	if err != nil {
		return err
	}

	personID, err := strconv.ParseInt(resolvedPersonID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid person ID")
	}

	result, err := app.Account().Timeline().PersonProgress(cmd.Context(), personID, opts)
	if err != nil {
		return convertSDKError(err)
	}

	// Use name from result if available, otherwise use resolved name
	displayName := personName
	if result.Person != nil && result.Person.Name != "" {
		displayName = result.Person.Name
	}

	summary := fmt.Sprintf("%d events for %s", len(result.Events), displayName)
	if displayName == "" {
		summary = fmt.Sprintf("%d events for person #%s", len(result.Events), resolvedPersonID)
	}

	respOpts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(append(
			nextTimelinePage("basecamp timeline --person "+resolvedPersonID+scopeArgs, opts.Page, result.Meta),
			output.Breadcrumb{
				Action:      "account",
				Cmd:         "basecamp timeline" + scopeArgs,
				Description: "View today's account-wide timeline",
			},
			output.Breadcrumb{
				Action:      "person",
				Cmd:         fmt.Sprintf("basecamp people show %s", resolvedPersonID) + scopeArgs,
				Description: "View person details",
			},
		)...),
	}

	if notice := output.TruncationNoticeWithTotal(len(result.Events), result.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(result.Events, respOpts...)
}
