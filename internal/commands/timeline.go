package commands

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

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
	var filter timelineFilter

	cmd := &cobra.Command{
		Use:   "timeline [me]",
		Short: "View activity timeline",
		Long: `View activity timelines for the account, a project, or a person.

By default, shows one day of the account-wide activity feed: today, or the day
given with --date. To cover several days, give the first with --since and the
last with --until, up to three months apart; without --until, the range runs
through today. --since also takes how far back to go, such as 10d or 4w. Days,
today and yesterday included, start and end at midnight UTC.
Shows the latest 100 events unless you pass --limit, or --all for every event of
the day or range. To read a busy range in pieces, use --page 1, --page 2 and so on.

Narrow that feed to some projects with --projects, to some people with --people,
or both. Each takes IDs or names, comma-separated or repeated. Projects and
people you can't see are left out.

Use --in to view a specific project's timeline.
Use "me" or --person to view a person's activity timeline.
Those two don't take dates: they start at the latest event, and --all
fetches their whole history.`,
		Annotations: map[string]string{"agent_notes": "Account-wide by default, and then one day: today, or --date YYYY-MM-DD. For several days, use --since YYYY-MM-DD --until YYYY-MM-DD (both included, up to three months apart; --since 4w or 10d counts back from today) with --all, or only the latest 100 events come back. If the notice counts thousands, read --page 1, 2, 3 and so on instead of --all, until a page comes back empty. In a range that includes today, new activity can make an event appear twice: skip repeated ids, or end the range yesterday. --projects and --people narrow the account-wide feed and combine with the dates, so use them, not --in or --person, for one project's or person's activity over some days. --in <project> and --person <id> don't take dates; there --all is the whole history."},
		Args:        cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTimeline(cmd, args, project, person, days, filter, limit, page, all)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID or name (alias for --project)")
	cmd.Flags().StringVar(&person, "person", "", "Person ID or name")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of events to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all events (no limit); the account-wide feed still covers only the day or range asked for")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch only this page, starting at 1 (use --all for every page)")
	cmd.Flags().StringVar(&days.date, "date", "", "Day of the account-wide feed to read (YYYY-MM-DD, today, yesterday)")
	cmd.Flags().StringVar(&days.since, "since", "", "First day of a range of the account-wide feed to read (YYYY-MM-DD, today, yesterday, or how far back: 10d, 4w)")
	timelineFilterVar(cmd, &filter.projects, "projects", "Only these projects in the account-wide feed, by ID or name (comma-separated; repeatable)")
	timelineFilterVar(cmd, &filter.people, "people", "Only what these people did in the account-wide feed, by ID, name, email or me (comma-separated; repeatable)")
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
	if back, ok := timelineLookback(d.since); ok {
		opts.Since = basecamp.DateOf(now.UTC()).AddDays(-back)
	} else if opts.Since, err = timelineDay("--since", d.since, now); err != nil {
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

// timelineLookbackPattern is a number of days or weeks before today. It stops
// at four digits, far past the three months Basecamp allows, so the number
// can't overflow.
var timelineLookbackPattern = regexp.MustCompile(`^([1-9][0-9]{0,3})([dw])$`)

// timelineLookback parses a --since such as 10d or 4w into a number of days.
func timelineLookback(since string) (int, bool) {
	match := timelineLookbackPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(since)))
	if match == nil {
		return 0, false
	}
	days, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	if match[2] == "w" {
		days *= 7
	}
	return days, true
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

// timelineFilter holds the flags that narrow the account-wide feed.
type timelineFilter struct {
	projects, people []string
}

// timelineFilterValue is a comma-separated, repeatable list that keeps an empty
// occurrence. A plain string slice drops it, so --projects 10 --projects "$P"
// with P unset would quietly read project 10 alone. It stays a pflag.SliceValue
// so the dash guard can see a piped "-" in it.
type timelineFilterValue struct {
	pflag.Value
	pflag.SliceValue
}

func (v timelineFilterValue) Set(s string) error {
	if s == "" {
		s = `""`
	}
	return v.Value.Set(s)
}

func timelineFilterVar(cmd *cobra.Command, values *[]string, name, usage string) {
	cmd.Flags().StringSliceVar(values, name, nil, usage)
	flag := cmd.Flags().Lookup(name)
	if slice, ok := flag.Value.(pflag.SliceValue); ok {
		flag.Value = timelineFilterValue{flag.Value, slice}
	}
	flag.DefValue = "" // the wrapped type would otherwise show "(default [])" in help
}

// apply resolves the projects and people to the IDs the feed is limited to.
func (f timelineFilter) apply(ctx context.Context, app *appctx.App, opts *basecamp.ProgressOptions) error {
	var err error
	if opts.ProjectIDs, err = timelineFilterIDs(ctx, f.projects, app.Names.ResolveProject); err != nil {
		return err
	}
	opts.PeopleIDs, err = timelineFilterIDs(ctx, f.people, app.Names.ResolvePerson)
	return err
}

func timelineFilterIDs(ctx context.Context, values []string, resolve func(context.Context, string) (string, string, error)) ([]int64, error) {
	var ids []int64
	for _, value := range values {
		resolved, _, err := resolve(ctx, strings.TrimSpace(value))
		if err != nil {
			return nil, err
		}
		id, err := strconv.ParseInt(resolved, 10, 64)
		if err != nil || id <= 0 {
			return nil, output.ErrUsage(fmt.Sprintf("invalid ID %q", value))
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func runTimeline(cmd *cobra.Command, args []string, project, person string, days timelineDays, filter timelineFilter, limit, page int, all bool) error {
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
	// An empty filter is refused too: sent as no filter, it would read everything.
	filtered := false
	for flag, values := range map[string][]string{"projects": filter.projects, "people": filter.people} {
		if !cmd.Flags().Changed(flag) {
			continue
		}
		filtered = true
		if len(values) == 0 || slices.ContainsFunc(values, func(v string) bool { return strings.TrimSpace(v) == "" }) {
			return output.ErrUsage(fmt.Sprintf("--%s has an empty value", flag))
		}
	}
	if (days.given() || filtered) && (project != "" || person != "" || len(args) > 0) {
		return output.ErrUsageHint(
			"--date, --since, --until, --projects and --people read the account-wide feed, not a project or person timeline",
			"For one project or person, use --projects <project> or --people <person> with the dates.",
		)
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
	if err := filter.apply(cmd.Context(), app, progress); err != nil {
		return err
	}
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

// progressCommand is the command that reads the same day or range, with the
// same filters, again.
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
	return command + progressFilterArgs(progress)
}

// progressFilterArgs is the flags that limit the feed as progress does.
func progressFilterArgs(progress *basecamp.ProgressOptions) string {
	args := ""
	if len(progress.ProjectIDs) > 0 {
		args += " --projects " + joinIDs(progress.ProjectIDs)
	}
	if len(progress.PeopleIDs) > 0 {
		args += " --people " + joinIDs(progress.PeopleIDs)
	}
	return args
}

func joinIDs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

// describeProgress sums up the day or range that was read, and points to the
// day before it.
func describeProgress(progress *basecamp.ProgressOptions, count int) (string, output.Breadcrumb) {
	events := fmt.Sprintf("%d events", count)
	if n := len(progress.ProjectIDs); n > 0 {
		events += fmt.Sprintf(" in %d %s", n, pluralize(n, "project", "projects"))
	}
	if n := len(progress.PeopleIDs); n > 0 {
		events += fmt.Sprintf(" by %d %s", n, pluralize(n, "person", "people"))
	}
	filterArgs := progressFilterArgs(progress)

	var summary string
	first := progress.Date
	switch {
	case !progress.Until.IsZero():
		summary = fmt.Sprintf("%s from %s through %s", events, progress.Since, progress.Until)
		first = progress.Since
	case !progress.Since.IsZero():
		summary = fmt.Sprintf("%s since %s", events, progress.Since)
		first = progress.Since
	case !progress.Date.IsZero():
		summary = fmt.Sprintf("%s on %s", events, progress.Date)
	default:
		// Undated, the day is today in UTC as Basecamp's clock has it, so leave
		// the day unnamed, and the day before it, rather than guess from this one.
		return events + " today",
			output.Breadcrumb{Action: "earlier", Cmd: "basecamp timeline --date <YYYY-MM-DD>" + filterArgs, Description: "View an earlier day"}
	}
	return summary, output.Breadcrumb{
		Action:      "previous",
		Cmd:         fmt.Sprintf("basecamp timeline --date %s", first.AddDays(-1)) + filterArgs,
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
