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
	var date string

	cmd := &cobra.Command{
		Use:   "timeline [me]",
		Short: "View activity timeline",
		Long: `View activity timelines for the account, a project, or a person.

By default, shows one day of the account-wide activity feed: today, or the day
given with --date. Days, today and yesterday included, start and end at midnight
UTC. --all fetches every event of that day, not earlier days; to cover several
days, run it once per day.

Use --in to view a specific project's timeline.
Use "me" or --person to view a person's activity timeline.
Those two aren't limited to a day: they start at the latest event, and --all
fetches their whole history.`,
		Annotations: map[string]string{"agent_notes": "Account-wide by default, and then one day per call even with --all: today, or --date YYYY-MM-DD. For several days, run it once per day. --in <project> and --person <id> aren't limited to a day; there --all is the whole history."},
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTimeline(cmd, args, project, person, date, limit, page, all)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID or name (alias for --project)")
	cmd.Flags().StringVar(&person, "person", "", "Person ID or name")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of events to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all events (no limit); the account-wide feed still covers one day")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for every page)")
	cmd.Flags().StringVar(&date, "date", "", "Day of the account-wide feed to read (YYYY-MM-DD, today, yesterday)")

	return cmd
}

func validateTimelinePagination(limit, page int, all bool) error {
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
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

// timelineDay parses --date. Basecamp reads a day it can't parse as today,
// so anything that isn't a date is refused here, as is a future day, which
// has no activity; dateparse reads a weekday name as the next one. The feed's
// days are UTC, so today and yesterday are too, and match the feed read
// without --date. UTC's tomorrow is allowed, since it's already today on
// machines ahead of UTC.
func timelineDay(date string, now time.Time) (basecamp.Date, error) {
	now = now.UTC()
	day, err := basecamp.ParseDate(dateparse.ParseFrom(date, now))
	if err != nil || day.IsZero() {
		return basecamp.Date{}, output.ErrUsageHint(fmt.Sprintf("invalid --date %q", date), "Use YYYY-MM-DD, today or yesterday.")
	}
	if day.After(basecamp.DateOf(now).AddDays(1)) {
		return basecamp.Date{}, output.ErrUsageHint(fmt.Sprintf("--date %s is in the future", day), "The activity feed has nothing after today.")
	}
	return day, nil
}

func runTimeline(cmd *cobra.Command, args []string, project, person, date string, limit, page int, all bool) error {
	if err := validateTimelinePagination(limit, page, all); err != nil {
		return err
	}
	var day basecamp.Date
	// An empty --date is refused, not read as today: it's usually a script's
	// unset variable.
	if cmd.Flags().Changed("date") {
		if project != "" || person != "" || len(args) > 0 {
			return output.ErrUsage("--date reads the account-wide feed; Basecamp doesn't filter project or person timelines by day")
		}
		var err error
		if day, err = timelineDay(date, time.Now()); err != nil {
			return err
		}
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

	// Check for "me" positional argument
	if len(args) > 0 && args[0] == "me" {
		return runPersonTimeline(cmd, "me", opts)
	}

	// Check for --person flag
	if person != "" {
		return runPersonTimeline(cmd, person, opts)
	}

	// Check for --project flag
	if project != "" {
		return runProjectTimeline(cmd, project, opts)
	}

	// Default: account-wide activity feed
	result, err := app.Account().Timeline().Progress(cmd.Context(), &basecamp.ProgressOptions{Limit: opts.Limit, Page: opts.Page, Date: day})
	if err != nil {
		return convertSDKError(err)
	}

	// Undated, the day is today in UTC as Basecamp's clock has it, so leave
	// the day unnamed, and the day before it, rather than guess from this one.
	scopeArgs := scope.args(app.Config.AccountID)
	summary := fmt.Sprintf("%d events today", len(result.Events))
	earlier := output.Breadcrumb{Action: "earlier", Cmd: "basecamp timeline --date <YYYY-MM-DD>" + scopeArgs, Description: "View an earlier day"}
	if !day.IsZero() {
		summary = fmt.Sprintf("%d events on %s", len(result.Events), day)
		earlier = output.Breadcrumb{
			Action:      "previous",
			Cmd:         fmt.Sprintf("basecamp timeline --date %s", day.AddDays(-1)) + scopeArgs,
			Description: "View the day before",
		}
	}

	respOpts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			earlier,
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
		),
	}

	if notice := output.TruncationNoticeWithTotal(len(result.Events), result.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(result.Events, respOpts...)
}

func runProjectTimeline(cmd *cobra.Command, project string, opts *basecamp.TimelineListOptions) error {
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
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "account",
				Cmd:         "basecamp timeline",
				Description: "View today's account-wide timeline",
			},
			output.Breadcrumb{
				Action:      "project",
				Cmd:         fmt.Sprintf("basecamp project show %s", resolvedProjectID),
				Description: "View project details",
			},
		),
	}

	if notice := output.TruncationNoticeWithTotal(len(timelineResult.Events), timelineResult.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(timelineResult.Events, respOpts...)
}

func runPersonTimeline(cmd *cobra.Command, personArg string, opts *basecamp.TimelineListOptions) error {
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
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "account",
				Cmd:         "basecamp timeline",
				Description: "View today's account-wide timeline",
			},
			output.Breadcrumb{
				Action:      "person",
				Cmd:         fmt.Sprintf("basecamp people show %s", resolvedPersonID),
				Description: "View person details",
			},
		),
	}

	if notice := output.TruncationNoticeWithTotal(len(result.Events), result.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(result.Events, respOpts...)
}
