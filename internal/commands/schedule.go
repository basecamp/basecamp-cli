package commands

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// NewScheduleCmd creates the schedule command for managing schedules.
func NewScheduleCmd() *cobra.Command {
	var project string
	var scheduleID string

	cmd := &cobra.Command{
		Use:   "schedule [action]",
		Short: "Manage schedules and entries",
		Long: `Manage project schedules and schedule entries.

Use 'basecamp schedule info' to view the project schedule.
Use 'basecamp schedule entries' to list schedule entries.
Use 'basecamp schedule create' to create new entries.

For a cross-project view of your upcoming schedule, use 'basecamp reports schedule'.`,
		Annotations: map[string]string{"agent_notes": "A project usually has one schedule but can have several: with one, commands find it; with several, they refuse and list the schedule IDs, so pass --schedule <id> (move and copy take --to-schedule <id>)\nRecurring events: use --date on show to get a specific occurrence; update --date changes one date, and --future with it that date and every later one; create one with --repeat \"every week\", --repeat-until <date>\nschedule settings --include-due makes todo/card due dates appear on the schedule\nNatural dates work for --starts-at: tomorrow, next monday"},
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.PersistentFlags().StringVarP(&scheduleID, "schedule", "s", "", "Schedule ID (auto-detected)")

	cmd.AddCommand(
		newScheduleShowCmd(&project, &scheduleID),
		newScheduleEntriesCmd(&project, &scheduleID),
		newScheduleEntryShowCmd(),
		newScheduleCreateCmd(&project, &scheduleID),
		newScheduleUpdateCmd(&project),
		newScheduleSettingsCmd(&project, &scheduleID),
		newFilingCmd(scheduleEntryFamily(), basecamp.FilingMove, scheduleMoveHelp, false),
		newFilingCmd(scheduleEntryFamily(), basecamp.FilingCopy, scheduleCopyHelp, false),
	)

	return cmd
}

func newScheduleShowCmd(project, scheduleID *string) *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show schedule info",
		Long:  "Display project schedule information.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			// Resolve account (enables interactive prompt if needed)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			return runScheduleShow(cmd, app, *project, *scheduleID)
		},
	}
}

func runScheduleShow(cmd *cobra.Command, app *appctx.App, project, scheduleID string) error {
	// Resolve project from CLI flags and config, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}

	// If no project specified, try interactive resolution
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get schedule ID from dock if not specified
	if scheduleID == "" {
		scheduleID, err = getScheduleID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	scheduleIDInt, _ := strconv.ParseInt(scheduleID, 10, 64)

	schedule, err := app.Account().Schedules().Get(cmd.Context(), scheduleIDInt)
	if err != nil {
		return convertSDKError(err)
	}

	summary := fmt.Sprintf("%d entries (include due assignments: %t)", schedule.EntriesCount, schedule.IncludeDueAssignments)

	return app.OK(schedule,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "entries",
				Cmd:         fmt.Sprintf("basecamp schedule entries --project %s", resolvedProjectID),
				Description: "View schedule entries",
			},
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp schedule create \"Event\" --starts-at <datetime> --ends-at <datetime> --project %s", resolvedProjectID),
				Description: "Create entry",
			},
		),
	)
}

func newScheduleEntriesCmd(project, scheduleID *string) *cobra.Command {
	var status string
	var limit int
	var page int
	var all bool
	var sortField string
	var reverse bool

	cmd := &cobra.Command{
		Use:   "entries",
		Short: "List schedule entries",
		Long:  "List all entries in a project schedule.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			// Resolve account (enables interactive prompt if needed)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			return runScheduleEntries(cmd, app, *project, *scheduleID, status, limit, page, all, sortField, reverse)
		},
	}

	cmd.Flags().StringVar(&status, "status", "active", "Filter by status (active, archived, trashed)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of entries to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all entries (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")
	cmd.Flags().StringVar(&sortField, "sort", "", "Sort by field (title, created, updated)")
	cmd.Flags().BoolVar(&reverse, "reverse", false, "Reverse sort order")

	return cmd
}

func runScheduleEntries(cmd *cobra.Command, app *appctx.App, project, scheduleID, status string, limit, page int, all bool, sortField string, reverse bool) error {
	// Validate flag combinations
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}
	if sortField != "" {
		if err := validateSortField(sortField, []string{"title", "created", "updated"}); err != nil {
			return err
		}
	}

	// Resolve project from CLI flags and config, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}

	// If no project specified, try interactive resolution
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get schedule ID from dock if not specified
	if scheduleID == "" {
		scheduleID, err = getScheduleID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	scheduleIDInt, _ := strconv.ParseInt(scheduleID, 10, 64)

	// Build pagination options
	opts := &basecamp.ScheduleEntryListOptions{}
	if all {
		opts.Limit = -1 // SDK treats -1 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}
	if status != "" {
		opts.Status = status
	}

	entriesResult, err := app.Account().Schedules().ListEntries(cmd.Context(), scheduleIDInt, opts)
	if err != nil {
		return convertSDKError(err)
	}
	entries := entriesResult.Entries

	if sortField != "" {
		sortScheduleEntries(entries, sortField, reverse)
	}

	summary := fmt.Sprintf("%d schedule entries", len(entries))

	return app.OK(entries,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp schedule show <id> --project %s", resolvedProjectID),
				Description: "View entry details",
			},
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp schedule create \"Event\" --starts-at <datetime> --ends-at <datetime> --project %s", resolvedProjectID),
				Description: "Create entry",
			},
		),
	)
}

func newScheduleEntryShowCmd() *cobra.Command {
	var occurrenceDate string

	cmd := &cobra.Command{
		Use:   "show <id|url>",
		Short: "Show schedule entry",
		Long: `Display details of a schedule entry.

You can pass either an entry ID or a Basecamp URL:
  basecamp schedule show 789
  basecamp schedule show https://3.basecamp.com/0000123/buckets/456/schedule_entries/789`,
		Args: cobra.ExactArgs(1),
	}

	cf := addCommentFlags(cmd, false)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		app := appctx.FromContext(cmd.Context())
		if err := ensureAccount(cmd, app); err != nil {
			return err
		}
		return runScheduleEntryShow(cmd, app, args[0], occurrenceDate, cf)
	}

	cmd.Flags().StringVar(&occurrenceDate, "date", "", "Access specific occurrence of recurring entry (YYYYMMDD)")
	cmd.Flags().StringVar(&occurrenceDate, "occurrence", "", "Access specific occurrence (alias for --date)")

	return cmd
}

func runScheduleEntryShow(cmd *cobra.Command, app *appctx.App, entryID, occurrenceDate string, cf *commentFlags) error {
	// Extract ID and occurrence date from URL if provided. The entry is read
	// by its account-wide ID, so no project is needed.
	if urlarg.IsURL(entryID) {
		parsed := urlarg.Parse(entryID)
		if parsed == nil || parsed.RecordingID == "" {
			return output.ErrUsageHint(
				"This URL does not point to a schedule entry",
				"Paste a schedule entry URL or pass an entry ID",
			)
		}
		entryID = parsed.RecordingID
		if occurrenceDate == "" {
			occurrenceDate = parsed.OccurrenceDate
		}
	}

	entryIDInt, err := strconv.ParseInt(entryID, 10, 64)
	if err != nil || entryIDInt <= 0 {
		return output.ErrUsage("Invalid schedule entry ID")
	}

	// Use SDK method for specific occurrences of recurring entries
	if occurrenceDate != "" {
		entry, err := app.Account().Schedules().GetEntryOccurrence(cmd.Context(), entryIDInt, occurrenceDate)
		if err != nil {
			return convertSDKError(err)
		}

		title := entry.Summary
		if title == "" {
			title = entry.Title
		}
		if title == "" {
			title = "Entry"
		}

		// The occurrence is a recording of its own, with its own comments.
		// schedule update takes it by its event's ID and date.
		occurrenceID := strconv.FormatInt(entry.ID, 10)
		enrichment := fetchCommentsForRecording(cmd.Context(), app, occurrenceID, cf)
		data, commentOpts := enrichment.apply(entry, "")
		summary := fmt.Sprintf("%s: %s -> %s", title, entry.StartsAt.Format("2006-01-02 15:04"), entry.EndsAt.Format("2006-01-02 15:04"))

		opts := make([]output.ResponseOption, 0, 2+len(commentOpts))
		opts = append(opts,
			output.WithSummary(summary),
			output.WithBreadcrumbs(
				output.Breadcrumb{
					Action:      "comment",
					Cmd:         fmt.Sprintf("basecamp comments create %s <text>", occurrenceID),
					Description: "Comment on this occurrence",
				},
				output.Breadcrumb{
					Action:      "entries",
					Cmd:         scheduleEntriesCmd(cmd.Context(), app, entry),
					Description: "View all entries",
				},
				output.Breadcrumb{
					Action:      "update",
					Cmd:         fmt.Sprintf("basecamp schedule update %d --date %s --summary \"...\" --project %s", entryIDInt, occurrenceDate, recordProject(entry.Bucket)),
					Description: "Change this date (--future for every later one too)",
				},
			),
		)
		opts = append(opts, commentOpts...)

		return app.OK(data, opts...)
	}

	entry, err := app.Account().Schedules().GetEntry(cmd.Context(), entryIDInt)
	if err != nil {
		return convertSDKError(err)
	}
	// A moved event's old id redirects to the event at its new id, and only
	// the new id takes writes. A recurring event reads as an occurrence whose
	// parent is the event.
	entryID = strconv.FormatInt(entry.ID, 10)
	if entry.Type == occurrenceType && entry.Parent != nil {
		entryID = strconv.FormatInt(entry.Parent.ID, 10)
	}

	title := entry.Summary
	if title == "" {
		title = entry.Title
	}
	if title == "" {
		title = "Entry"
	}

	enrichment := fetchCommentsForRecording(cmd.Context(), app, entryID, cf)
	data, commentOpts := enrichment.apply(entry, "")
	summary := fmt.Sprintf("%s: %s -> %s", title, entry.StartsAt.Format("2006-01-02 15:04"), entry.EndsAt.Format("2006-01-02 15:04"))

	next := output.Breadcrumb{
		Action:      "update",
		Cmd:         fmt.Sprintf("basecamp schedule update %s --summary \"...\" --project %s", entryID, recordProject(entry.Bucket)),
		Description: "Update entry",
	}
	if isRecurring(entry) {
		// A recurring event is read and changed by date.
		next = output.Breadcrumb{
			Action:      "occurrence",
			Cmd:         fmt.Sprintf("basecamp schedule show %s --date <YYYYMMDD>", entryID),
			Description: "View one occurrence",
		}
	}

	opts := make([]output.ResponseOption, 0, 2+len(commentOpts))
	opts = append(opts,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			next,
			output.Breadcrumb{
				Action:      "entries",
				Cmd:         scheduleEntriesCmd(cmd.Context(), app, entry),
				Description: "View all entries",
			},
		),
	)
	if isRecurring(entry) {
		opts = append(opts, output.WithBreadcrumbs(output.Breadcrumb{
			Action:      "update",
			Cmd:         fmt.Sprintf("basecamp schedule update %s --date <YYYYMMDD> --summary \"...\" --project %s", entryID, recordProject(entry.Bucket)),
			Description: "Change one date (--future for every later one too)",
		}))
	}
	opts = append(opts, commentOpts...)

	return app.OK(data, opts...)
}

// scheduleEntriesCmd lists the entries of the schedule an event is on,
// naming the schedule, since a project can have several and a calendar has
// no dock to find one on. A recurring event's parent is its series, not its
// schedule, so for one it looks the schedule up.
func scheduleEntriesCmd(ctx context.Context, app *appctx.App, entry *basecamp.ScheduleEntry) string {
	list := "basecamp schedule entries --project " + recordProject(entry.Bucket)
	if entry.Parent == nil {
		return list
	}
	schedule := entry.Parent
	if schedule.Type != "Schedule" {
		if entry.Bucket == nil {
			return list
		}
		var err error
		if schedule, err = seriesSchedule(ctx, app, entry.Bucket, entry.Parent.ID, string(entry.Status)); err != nil || schedule == nil {
			return list
		}
	}
	return fmt.Sprintf("%s --schedule %d", list, schedule.ID)
}

func newScheduleCreateCmd(project, scheduleID *string) *cobra.Command {
	var summary string
	var startsAt string
	var endsAt string
	var description string
	var allDay bool
	var highlight bool
	var joinURL string
	var notify bool
	var participants string
	var subscribe string
	var noSubscribe bool
	var attachFiles []string
	var visibleToClients bool
	var draft bool
	var repeat scheduleRepeatFlags

	cmd := &cobra.Command{
		Use:   "create <summary>",
		Short: "Create a schedule entry",
		Long: `Create a published entry in the project schedule. Use --draft to save an unpublished draft, then open its link in Basecamp to edit and publish it.

Use --repeat to make the event repeat, and --repeat-until to end it:
  basecamp schedule create "Weekly sync" --starts-at 2027-06-04T09:00:00-05:00 --ends-at 2027-06-04T09:30:00-05:00 --repeat "every week" --in my-project
  basecamp schedule create "Payday" --starts-at 2027-06-15 --ends-at 2027-06-15 --all-day --repeat "every month" --repeat-until 2027-12-31 --in my-project

--starts-at and --ends-at are the first occurrence, and the pattern has to match its day. A timed event keeps its local time across clock changes in your Basecamp time zone, or in --time-zone. Change a repeating event with schedule update --date.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entrySummary := summary
			if len(args) > 0 {
				entrySummary = args[0]
			}

			// Show help when invoked with no arguments
			if entrySummary == "" {
				return missingArg(cmd, "<summary>")
			}

			if startsAt == "" {
				return output.ErrUsage("--starts-at required (ISO 8601 datetime)")
			}
			if endsAt == "" {
				return output.ErrUsage("--ends-at required (ISO 8601 datetime)")
			}
			if err := validateScheduleTimestamp("starts-at", startsAt); err != nil {
				return err
			}
			if err := validateScheduleTimestamp("ends-at", endsAt); err != nil {
				return err
			}

			if err := repeat.validate(cmd, startsAt, endsAt, allDay); err != nil {
				return err
			}

			if err := rejectSubscribeConflict(cmd.Flags().Changed("subscribe"), noSubscribe, subscribe); err != nil {
				return err
			}
			if err := requireNumericID(*scheduleID, "schedule ID"); err != nil {
				return err
			}

			// Attachment paths are readable or not regardless of the body, so
			// check them before the pipe is drained.
			if err := validateAttachPaths(attachFiles); err != nil {
				return err
			}

			// Local validation, then "-", then account: a bad stdin gets the
			// stdin error rather than "--account is required".
			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			return runScheduleCreate(cmd, app, scope, *project, *scheduleID, entrySummary, startsAt, endsAt, description, allDay, notify, visibleToClients, draft, highlight, joinURL, participants, subscribe, noSubscribe, attachFiles, repeat)
		},
	}

	cmd.Flags().StringVar(&summary, "summary", "", "Event title/summary")
	cmd.Flags().StringVar(&summary, "title", "", "Event title (alias for --summary)")
	cmd.Flags().StringVar(&startsAt, "starts-at", "", "Start time (ISO 8601)")
	cmd.Flags().StringVar(&startsAt, "start", "", "Start time (alias)")
	cmd.Flags().StringVar(&endsAt, "ends-at", "", "End time (ISO 8601)")
	cmd.Flags().StringVar(&endsAt, "end", "", "End time (alias)")
	cmd.Flags().StringVar(&description, "description", "", "Detailed description; use - to read from stdin")
	cmd.Flags().StringVar(&description, "desc", "", "Description (alias)")
	cmd.Flags().BoolVar(&allDay, "all-day", false, "Mark as all-day event")
	cmd.Flags().BoolVar(&highlight, "highlight", false, "Highlight the entry on the schedule (false removes the highlight)")
	cmd.Flags().StringVar(&joinURL, "join-url", "", "Join link for the event (empty clears it; returned as join_url)")
	cmd.Flags().BoolVar(&notify, "notify", false, "Notify participants")
	cmd.Flags().StringVar(&participants, "participants", "", "Comma-separated person IDs")
	cmd.Flags().StringVar(&participants, "people", "", "Person IDs (alias)")
	cmd.Flags().StringVar(&subscribe, "subscribe", "", "Subscribe specific people (comma-separated names, emails, IDs, or \"me\")")

	allowDash(cmd, "flag:description", "flag:desc")
	cmd.Flags().BoolVar(&noSubscribe, "no-subscribe", false, "Don't subscribe anyone else (silent, no notifications)")
	cmd.Flags().StringArrayVar(&attachFiles, "attach", nil, "Attach file (repeatable)")
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Make the schedule entry visible to clients on the project (omit for the server default; client-authenticated callers always post client-visible)")
	cmd.Flags().BoolVar(&draft, "draft", false, "Save an unpublished draft (open its link in Basecamp to edit and publish)")

	repeat.register(cmd)

	addRichTextFormatFlag(cmd)
	return cmd
}

func runScheduleCreate(cmd *cobra.Command, app *appctx.App, scope followUpScope, project, scheduleID, summary, startsAt, endsAt, description string, allDay, notify, visibleToClients, draft, highlight bool, joinURL, participants, subscribe string, noSubscribe bool, attachFiles []string, repeat scheduleRepeatFlags) error {
	req := &basecamp.CreateScheduleEntryRequest{
		StartsAt: startsAt,
		EndsAt:   endsAt,
		AllDay:   &allDay,
	}
	if err := repeat.apply(cmd, app, req); err != nil {
		return err
	}

	// Resolve subscription flags early (fail fast on bad input)
	subs, err := applySubscribeFlags(cmd.Context(), app.Names, subscribe, cmd.Flags().Changed("subscribe"), noSubscribe)
	if err != nil {
		return err
	}

	// Resolve project, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get schedule ID from dock if not specified
	if scheduleID == "" {
		scheduleID, err = getScheduleID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	scheduleIDInt, _ := strconv.ParseInt(scheduleID, 10, 64)

	// Convert description through rich text pipeline
	var mentionNotice string
	if description != "" {
		description, err = richTextToHTML(cmd, description)
		if err != nil {
			return err
		}
		description, err = resolveLocalImages(cmd, app, description)
		if err != nil {
			return err
		}
		mentionResult, mentionErr := resolveMentions(cmd.Context(), app.Names, mentionScope(app, resolvedProjectID), description)
		if mentionErr != nil {
			return mentionErr
		}
		description = mentionResult.HTML
		mentionNotice = unresolvedMentionWarning(mentionResult.Unresolved)
	}

	// Upload explicit --attach files and embed
	if len(attachFiles) > 0 {
		refs, attachErr := uploadAttachments(cmd, app, attachFiles)
		if attachErr != nil {
			return attachErr
		}
		description = richtext.EmbedAttachments(description, refs)
	}

	// Build request
	status := "active"
	if draft {
		status = "drafted"
	}
	req.Status = &status
	req.Summary = summary
	req.Description = description
	req.Notify = notify
	req.Subscriptions = subs

	if cmd.Flags().Changed("highlight") {
		req.Highlighted = &highlight
	}
	if cmd.Flags().Changed("join-url") {
		req.URL = &joinURL
	}

	// Set client visibility only when the flag was provided. Omitting it uses the
	// server's default: team-only when posting as a team member, but a
	// client-authenticated caller always creates client-visible records (an
	// explicit false is overridden server-side).
	if cmd.Flags().Changed("visible-to-clients") {
		req.VisibleToClients = &visibleToClients
	}

	if participants != "" {
		var ids []int64
		for idStr := range strings.SplitSeq(participants, ",") {
			idStr = strings.TrimSpace(idStr)
			if id, err := strconv.ParseInt(idStr, 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			req.ParticipantIDs = ids
		}
	}

	entry, err := app.Account().Schedules().CreateEntry(cmd.Context(), scheduleIDInt, req)
	if err != nil {
		return convertSDKError(err)
	}

	kind := "schedule entry"
	if entry.RecurrenceSchedule != nil {
		kind = "repeating schedule entry"
	}
	resultSummary := fmt.Sprintf("Created %s #%d: %s", kind, entry.ID, summary)
	scopeArgs := scope.args(app.Config.AccountID)
	crumbs := []output.Breadcrumb{{
		Action:      "show",
		Cmd:         fmt.Sprintf("basecamp schedule show %d --project %s%s", entry.ID, resolvedProjectID, scopeArgs),
		Description: "View entry",
	}}
	if draft {
		resultSummary = fmt.Sprintf("Created draft %s #%d: %s", kind, entry.ID, summary)
	} else {
		crumbs = append(crumbs, output.Breadcrumb{
			Action:      "entries",
			Cmd:         fmt.Sprintf("basecamp schedule entries --project %s --schedule %d%s", resolvedProjectID, scheduleIDInt, scopeArgs),
			Description: "View all entries",
		})
	}

	respOpts := []output.ResponseOption{
		output.WithSummary(resultSummary),
		output.WithBreadcrumbs(crumbs...),
	}
	diagnostic := mentionNotice
	// Basecamp answers a pattern with fewer than two dates before its end by
	// creating the event without it. checkRepeatUntil catches that first, but
	// Basecamp has the last word, so say so rather than report success alone.
	if req.RecurrenceSchedule != nil && entry.RecurrenceSchedule == nil {
		diagnostic = strings.TrimSpace("Created, but it doesn't repeat: Basecamp dropped the repeat. Don't create it again; edit the event in Basecamp to make it repeat. " + diagnostic)
	}
	notice := diagnostic
	if draft {
		notice = strings.TrimSpace(fmt.Sprintf("Unpublished. Open %s in Basecamp to edit and publish this draft. %s", entry.AppURL, diagnostic))
	}
	if diagnostic != "" {
		if app.Output.EffectiveFormat() == output.FormatQuiet {
			notice = diagnostic
		}
		respOpts = append(respOpts, output.WithDiagnostic(notice))
	} else if notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}
	return app.OK(entry, respOpts...)
}

func newScheduleUpdateCmd(project *string) *cobra.Command {
	var summary string
	var startsAt string
	var endsAt string
	var description string
	var allDay bool
	var highlight bool
	var joinURL string
	var notify bool
	var participants string
	var attachFiles []string
	var occurrence occurrenceFlags

	cmd := &cobra.Command{
		Use:   "update <id|url>",
		Short: "Update a schedule entry",
		Long: `Update an existing schedule entry.

You can pass either an entry ID or a Basecamp URL:
  basecamp schedule update 789 --summary "new title" --in my-project
  basecamp schedule update https://3.basecamp.com/0000123/buckets/456/schedule_entries/789 --summary "new title"

For a repeating event, name the date to change with --date, or pass that
date's URL. Add --future to change every later date too:
  basecamp schedule update 789 --date 2027-06-11 --starts-at 2027-06-11T10:00:00-05:00 --ends-at 2027-06-11T10:30:00-05:00
  basecamp schedule update 789 --date 2027-06-11 --future --summary "Team sync"
  basecamp schedule update 789 --date 2027-06-11 --future --repeat "every other week"

Such a change splits the event: the dates before it stay as they were, and the
changed dates get a new ID. What you don't name stays as it is, with one
exception: with --future, later dates someone has already opened keep only the
participants as subscribers.`,
		Annotations: map[string]string{"agent_notes": "A repeating event needs --date (or an occurrence URL); without --future only that date changes. " +
			"Output is the event the changed date now belongs to: use its data.id from then on, since the change usually gives it a NEW id. After a one-date change the later dates also go on under a new ID, which schedule entries lists. " +
			"Never re-run a repeating event's update whose answer was lost: a second run can duplicate the event. Read the schedule first. " +
			"With --future, later dates someone has already opened lose their subscribers who aren't participants; subscribe them again with subscriptions add."},
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// Extract ID and project from URL if provided. Purely syntactic,
			// so it precedes the stdin read like every other target-ID check.
			entryID, urlProjectID, err := occurrence.target(args[0])
			if err != nil {
				return err
			}
			if err := occurrence.validate(cmd); err != nil {
				return err
			}

			// This command used to send a malformed ID to the server as 0 —
			// the ParseInt further down discarded its error. Reject it here
			// instead, like every sibling update command, and before the pipe
			// is drained.
			entryIDInt, err := strconv.ParseInt(entryID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid schedule entry ID")
			}

			// The timestamp formats and the attachment paths are decidable from
			// the flags alone, as they already are on the create path — so they
			// precede the read rather than following account and project
			// resolution.
			if startsAt != "" {
				if err := validateScheduleTimestamp("starts-at", startsAt); err != nil {
					return err
				}
			}
			if endsAt != "" {
				if err := validateScheduleTimestamp("ends-at", endsAt); err != nil {
					return err
				}
			}
			if err := validateAttachPaths(attachFiles); err != nil {
				return err
			}

			// Syntactic checks first, then "-", then account and network.
			description, err = resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			if err := occurrence.checkAccount(app); err != nil {
				return err
			}
			scopeArgs := scope.args(app.Config.AccountID)

			// Resolve project - use URL > flag > config, with interactive fallback
			projectID := *project
			if projectID == "" && urlProjectID != "" {
				projectID = urlProjectID
			}
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Build request with provided fields only
			req := &basecamp.UpdateScheduleEntryRequest{}
			hasChanges := false

			if cmd.Flags().Changed("highlight") {
				req.Highlighted = &highlight
				hasChanges = true
			}
			if cmd.Flags().Changed("join-url") {
				req.URL = &joinURL
				hasChanges = true
			}

			if summary != "" {
				req.Summary = basecamp.Ptr(summary)
				hasChanges = true
			}
			if startsAt != "" {
				req.StartsAt = basecamp.Ptr(startsAt)
				hasChanges = true
			}
			if endsAt != "" {
				req.EndsAt = basecamp.Ptr(endsAt)
				hasChanges = true
			}
			if cmd.Flags().Changed("all-day") {
				req.AllDay = &allDay
				hasChanges = true
			}
			var mentionNotice string
			html := ""
			if description != "" {
				html, err = richTextToHTML(cmd, description)
				if err != nil {
					return err
				}
			}
			// Attachments and a description's local images upload before the
			// update is sent, so an entry that can't be updated is refused first.
			var occurrenceRead *basecamp.ScheduleEntry
			if occurrence.given() {
				if occurrenceRead, err = occurrence.read(cmd, app, entryIDInt, scopeArgs); err != nil {
					return err
				}
				// Refuse what the times and the repeating rule out before any upload.
				if _, err := occurrence.request(occurrenceRead, req); err != nil {
					return err
				}
			} else if len(attachFiles) > 0 || hasImgTag(html) {
				read, readErr := app.Account().Schedules().GetEntry(cmd.Context(), entryIDInt)
				if readErr != nil {
					return convertSDKError(readErr)
				}
				if refusal := scheduleUpdateRefusal(entryIDInt, read, scopeArgs); refusal != nil {
					return refusal
				}
			}
			if description != "" {
				html, err = resolveLocalImages(cmd, app, html)
				if err != nil {
					return err
				}
				mentionResult, mentionErr := resolveMentions(cmd.Context(), app.Names, mentionScope(app, urlProjectID, resolvedProjectID), html)
				if mentionErr != nil {
					return mentionErr
				}
				html = mentionResult.HTML
				mentionNotice = unresolvedMentionWarning(mentionResult.Unresolved)

				// Upload explicit --attach files and embed
				if len(attachFiles) > 0 {
					refs, attachErr := uploadAttachments(cmd, app, attachFiles)
					if attachErr != nil {
						return attachErr
					}
					html = richtext.EmbedAttachments(html, refs)
				}

				req.Description = basecamp.Ptr(html)
				hasChanges = true
			}
			// Notify is a directive, not a field, and the SDK sends it only
			// when true: --notify=false alone would be an empty update, which
			// Basecamp refuses with a 400.
			if cmd.Flags().Changed("notify") && notify {
				req.Notify = basecamp.Ptr(true)
				hasChanges = true
			}
			if participants != "" {
				var ids []int64
				for idStr := range strings.SplitSeq(participants, ",") {
					idStr = strings.TrimSpace(idStr)
					if id, err := strconv.ParseInt(idStr, 10, 64); err == nil {
						ids = append(ids, id)
					}
				}
				if len(ids) > 0 {
					req.ParticipantIDs = basecamp.Ptr(ids)
					hasChanges = true
				}
			}

			// Handle attachments when no description text provided —
			// fetch the current description so we append rather than replace,
			// once the uploads are done so an edit made meanwhile is kept
			if description == "" && len(attachFiles) > 0 {
				refs, attachErr := uploadAttachments(cmd, app, attachFiles)
				if attachErr != nil {
					return attachErr
				}
				if occurrence.given() {
					if occurrenceRead, err = occurrence.read(cmd, app, entryIDInt, scopeArgs); err != nil {
						return err
					}
					req.Description = basecamp.Ptr(richtext.EmbedAttachments(richtext.CollapseAttachments(occurrenceRead.Description), refs))
				} else {
					existing, fetchErr := app.Account().Schedules().GetEntry(cmd.Context(), entryIDInt)
					if fetchErr != nil {
						return convertSDKError(fetchErr)
					}
					req.Description = basecamp.Ptr(richtext.EmbedAttachments(existing.Description, refs))
				}
				hasChanges = true
			}

			if !hasChanges && !occurrence.changesRepeat() {
				return noChanges(cmd)
			}

			if occurrence.given() {
				change, err := occurrence.request(occurrenceRead, req)
				if err != nil {
					return err
				}
				return occurrence.apply(cmd, app, entryIDInt, occurrenceRead, change, scopeArgs, mentionNotice)
			}

			entry, err := app.Account().Schedules().UpdateEntry(cmd.Context(), entryIDInt, req)
			if err != nil {
				return scheduleUpdateError(cmd.Context(), app, entryIDInt, scopeArgs, err)
			}

			resultSummary := fmt.Sprintf("Updated schedule entry #%s", entryID)

			respOpts := []output.ResponseOption{
				output.WithSummary(resultSummary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp schedule show %s --project %s", entryID, resolvedProjectID),
						Description: "View entry",
					},
				),
			}
			if mentionNotice != "" {
				respOpts = append(respOpts, output.WithDiagnostic(mentionNotice))
			}
			return app.OK(entry, respOpts...)
		},
	}

	cmd.Flags().StringVar(&summary, "summary", "", "Event title/summary")
	cmd.Flags().StringVar(&summary, "title", "", "Event title (alias)")
	cmd.Flags().StringVar(&startsAt, "starts-at", "", "Start time (ISO 8601)")
	cmd.Flags().StringVar(&startsAt, "start", "", "Start time (alias)")
	cmd.Flags().StringVar(&endsAt, "ends-at", "", "End time (ISO 8601)")
	cmd.Flags().StringVar(&endsAt, "end", "", "End time (alias)")
	cmd.Flags().StringVar(&description, "description", "", "Detailed description; use - to read from stdin")
	cmd.Flags().StringVar(&description, "desc", "", "Description (alias)")
	cmd.Flags().BoolVar(&allDay, "all-day", false, "Mark as all-day event")
	cmd.Flags().BoolVar(&highlight, "highlight", false, "Highlight the entry on the schedule (false removes the highlight)")
	cmd.Flags().StringVar(&joinURL, "join-url", "", "Join link for the event (empty clears it; returned as join_url)")
	cmd.Flags().BoolVar(&notify, "notify", false, "Notify participants")
	cmd.Flags().StringVar(&participants, "participants", "", "Comma-separated person IDs")
	cmd.Flags().StringVar(&participants, "people", "", "Person IDs (alias)")
	cmd.Flags().StringArrayVar(&attachFiles, "attach", nil, "Attach file (repeatable)")
	occurrence.register(cmd)

	allowDash(cmd, "flag:description", "flag:desc")

	addRichTextFormatFlag(cmd)
	return cmd
}

func newScheduleSettingsCmd(project, scheduleID *string) *cobra.Command {
	var includeDue bool

	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Update schedule settings",
		Long:  "Update schedule settings like including due assignments.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			if !cmd.Flags().Changed("include-due") {
				return output.ErrUsage("--include-due required (true or false)")
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Get schedule ID from dock if not specified
			effectiveScheduleID := *scheduleID
			if effectiveScheduleID == "" {
				effectiveScheduleID, err = getScheduleID(cmd, app, &resolvedProjectID)
				if err != nil {
					return err
				}
			}

			scheduleIDInt, _ := strconv.ParseInt(effectiveScheduleID, 10, 64)

			req := &basecamp.UpdateScheduleSettingsRequest{
				IncludeDueAssignments: includeDue,
			}

			schedule, err := app.Account().Schedules().UpdateSettings(cmd.Context(), scheduleIDInt, req)
			if err != nil {
				return convertSDKError(err)
			}

			resultSummary := "Updated schedule settings"

			return app.OK(schedule,
				output.WithSummary(resultSummary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp schedule info --project %s", resolvedProjectID),
						Description: "View schedule",
					},
				),
			)
		},
	}

	cmd.Flags().BoolVar(&includeDue, "include-due", false, "Include due dates from todos/cards")
	cmd.Flags().BoolVar(&includeDue, "include-due-assignments", false, "Include due assignments (alias)")

	return cmd
}

// getScheduleID retrieves the schedule ID from a project's dock, handling multi-dock projects.
func getScheduleID(cmd *cobra.Command, app *appctx.App, projectID *string) (string, error) {
	return getProjectToolID(cmd, app, projectID, "schedule", "", "schedule", "schedule")
}

// validateScheduleTimestamp accepts what bc3 accepts: an RFC 3339 timestamp,
// or a bare date (2026-06-01), which renders the entry all-day. The SDK
// stopped validating these client-side at v0.13.0 so bare dates could
// round-trip; the CLI still fails garbage locally as a usage error rather
// than spending a request to surface it as a 422.
func validateScheduleTimestamp(flag, value string) error {
	if _, err := time.Parse(time.RFC3339, value); err == nil {
		return nil
	}
	if _, err := time.Parse("2006-01-02", value); err == nil {
		return nil
	}
	return output.ErrUsage(fmt.Sprintf("Invalid --%s: %q is neither an RFC 3339 timestamp (2026-06-01T09:00:00Z) nor a date (2026-06-01)", flag, value))
}

var scheduleMoveHelp = filingHelp{
	use:   "move <id|url>",
	short: "Move a schedule entry (event) to another project's schedule",
	long: `Move a schedule entry, an event, to a schedule in another project, as the
web's Move… does. A recurring event moves as a whole, every occurrence with it.

  basecamp schedule move 789 --to-project "Marketing"
  basecamp schedule move https://3.basecamp.com/0000123/buckets/456/schedule_entries/789 --to-project "Marketing"
  basecamp schedule move 789 --to-schedule 1069479999

--to-project alone needs a project with one schedule; add --to-schedule when it
has several, or pass a schedule's ID or URL alone. The command waits for
Basecamp to finish the move and shows the event where it landed, under a new ID.`,
	notes: "--to-project <project> (ID or name) moves the event to that project's schedule; --to-schedule <id|url> names a schedule directly, which is how to name an employee calendar's schedule (a calendar is not a project). " +
		"A recurring event moves as a whole; an occurrence URL moves the whole series. " +
		"Output is the moved event: data.id is its NEW id and data.source_id the old one. Write to the new id; the old id stops taking changes, and reading it follows the move. " +
		"--schedule names the event's own schedule and is refused; moving onto the schedule it is already on is refused. " +
		"An in_progress error names its filing: do not move it again; basecamp filings show <filing id> gives its new id once it lands.",
}

var scheduleCopyHelp = filingHelp{
	use:   "copy <id|url>",
	short: "Copy a schedule entry (event) to a schedule in this or another project",
	long: `Copy a schedule entry, an event, onto a schedule, as the web's Copy… does. The
original stays where it is; a recurring event is copied as a whole series.

With no destination, the copy goes onto the event's own schedule:
  basecamp schedule copy 789
  basecamp schedule copy 789 --to-project "Marketing"
  basecamp schedule copy 789 --to-schedule 1069479999 --include-comments

Basecamp makes the copy in the background; the command waits for it and shows
the new event.`,
	notes: "Without --to-project/--to-schedule the copy goes onto the event's own schedule; --to-schedule <id|url> also names an employee calendar's schedule. " +
		"Output is the new event; its id is data.id and the original's is data.source_id. --include-comments copies the comments too. " +
		"Never re-run a copy that reported in_progress or a may-have-started error: each run makes another copy; check an in_progress one with basecamp filings show <filing id>.",
}

// scheduleEntryFamily is how schedule entries move and copy between
// schedules.
func scheduleEntryFamily() filingFamily {
	return filingFamily{
		noun:     "schedule entry",
		group:    "basecamp schedule",
		types:    []string{"Schedule::Entry"},
		urlKinds: []string{"schedule_entries"},
		urlShape: "…/schedule_entries/<id>",
		into: filingContainer{
			dockName: "schedule",
			noun:     "schedule",
			plural:   "schedules",
			flag:     "--to-schedule",
			urlKind:  "schedules",
			urlShape: "…/schedules/<id>",
			get: func(ctx context.Context, app *appctx.App, id int64) (filingTarget, error) {
				schedule, err := app.Account().Schedules().Get(ctx, id)
				if err != nil {
					return filingTarget{}, err
				}
				return bucketTarget(schedule.ID, schedule.Title, schedule.AppURL, schedule.Bucket), nil
			},
		},
		get: getScheduleEntryForFiling,
		crumbs: func(id, projectID int64) []output.Breadcrumb {
			return []output.Breadcrumb{{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp schedule show %d --in %d", id, projectID),
				Description: "View the event",
			}}
		},
	}
}

// isRecurring reports whether an event's read is of a recurring event, which
// Basecamp answers with one of its occurrences.
func isRecurring(entry *basecamp.ScheduleEntry) bool {
	return entry.RecurrenceSchedule != nil || entry.Type == occurrenceType
}

// scheduleUpdateRefusal says why the event asked for can't be updated, from
// what its read answered: an occurrence when it recurs, or the event at its
// new ID when it moved. It is nil when the read is the event's own. scopeArgs
// is the followUpScope flags for the command a hint names.
func scheduleUpdateRefusal(entryID int64, read *basecamp.ScheduleEntry, scopeArgs string) error {
	switch {
	case isRecurring(read):
		appURL := read.AppURL
		if read.Type == occurrenceType && read.Parent != nil && read.Parent.AppURL != "" {
			appURL = read.Parent.AppURL // the event's own page rather than one occurrence's
		}
		hint := fmt.Sprintf("Add --date <YYYY-MM-DD> to change one date, and --future to change every later one too: basecamp schedule update %d --date <YYYY-MM-DD> --project %s%s", entryID, recordProject(read.Bucket), scopeArgs)
		if appURL != "" {
			hint += ". Or edit it in Basecamp: " + appURL
		}
		return output.ErrUsageHint(
			fmt.Sprintf("Schedule entry #%d is a repeating event, which is changed by date", entryID), hint)
	case read.ID != entryID:
		return output.ErrUsageHint(
			fmt.Sprintf("Schedule entry #%d has moved and is now #%d", entryID, read.ID),
			fmt.Sprintf("Update it by its new ID: basecamp schedule update %d --project %s%s", read.ID, recordProject(read.Bucket), scopeArgs))
	}
	return nil
}

// scheduleUpdateError explains an UpdateEntry failure. The SDK refuses, with a
// usage error and before it writes anything, an event whose read is not its
// own; a second read says which of the two it is.
func scheduleUpdateError(ctx context.Context, app *appctx.App, entryID int64, scopeArgs string, err error) error {
	if sdkErr, ok := errors.AsType[*basecamp.Error](err); ok && sdkErr.Code == basecamp.CodeUsage {
		if read, readErr := app.Account().Schedules().GetEntry(ctx, entryID); readErr == nil {
			if refusal := scheduleUpdateRefusal(entryID, read, scopeArgs); refusal != nil {
				return refusal
			}
		}
	}
	return convertSDKError(err)
}

// occurrenceType is what Basecamp answers a recurring event's read with: it
// redirects to an occurrence, whose parent is the event.
const occurrenceType = "Schedule::Entry::Occurrence"

// getScheduleEntryForFiling reads an event to move or copy. A recurring
// event's read answers with one occurrence, so the event is its parent and
// files as a whole series; the output names the event, with the occurrence
// read as occurrence_id, and seriesSchedule finds the schedule it is on.
func getScheduleEntryForFiling(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
	e, err := app.Account().Schedules().GetEntry(ctx, id)
	if err != nil {
		return nil, filingSource{}, err
	}
	src := filingSource{id: e.ID, typ: e.Type, status: string(e.Status), title: e.Summary, bucket: e.Bucket, parent: e.Parent}
	if e.Type != occurrenceType || e.Parent == nil {
		return e, src, nil
	}

	src.id, src.typ, src.parent = e.Parent.ID, "Schedule::Entry", nil
	if e.Bucket != nil {
		if src.parent, err = seriesSchedule(ctx, app, e.Bucket, src.id, string(e.Status)); err != nil {
			return nil, filingSource{}, err
		}
	}
	record, ok := withSourceID(e, 0).(map[string]any)
	if !ok {
		return e, src, nil
	}
	delete(record, "source_id")
	record["occurrence_id"] = record["id"]
	record["id"] = src.id
	record["type"] = src.typ
	record["parent"] = src.parent
	return record, src, nil
}

// seriesSchedule finds the schedule a recurring event is on, which its
// occurrence's read does not name. A calendar, such as an employee's, has one
// schedule, which the calendar's read links to; a project's schedules are on
// its dock, and of several, the one whose entries list the event, in its
// status (an entries listing shows one status), is it. It returns nil when
// none does.
func seriesSchedule(ctx context.Context, app *appctx.App, bucket *basecamp.Bucket, eventID int64, status string) (*basecamp.Parent, error) {
	scheduleOf := func(id int64) (*basecamp.Parent, error) {
		schedule, err := app.Account().Schedules().Get(ctx, id)
		if err != nil {
			return nil, err
		}
		return &basecamp.Parent{ID: schedule.ID, Title: schedule.Title, Type: "Schedule"}, nil
	}

	if bucket.Type == "Calendar" {
		calendar, err := app.Account().Calendars().Get(ctx, bucket.ID)
		if err != nil {
			return nil, err
		}
		id, err := strconv.ParseInt(strings.TrimSuffix(path.Base(calendar.ScheduleURL), ".json"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("calendar %d links to no schedule (%q)", bucket.ID, calendar.ScheduleURL)
		}
		return scheduleOf(id)
	}

	_, schedules, err := getDockTools(ctx, app, strconv.FormatInt(bucket.ID, 10), "schedule")
	if err != nil {
		return nil, err
	}
	if len(schedules) == 1 {
		return &basecamp.Parent{ID: schedules[0].ID, Title: schedules[0].Title, Type: "Schedule"}, nil
	}
	var opts *basecamp.ScheduleEntryListOptions
	if status == "archived" || status == "trashed" {
		opts = &basecamp.ScheduleEntryListOptions{Status: status}
	}
	for _, schedule := range schedules {
		entries, err := app.Account().Schedules().ListEntries(ctx, schedule.ID, opts)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(entries.Entries, func(e basecamp.ScheduleEntry) bool { return e.ID == eventID }) {
			return &basecamp.Parent{ID: schedule.ID, Title: schedule.Title, Type: "Schedule"}, nil
		}
	}
	return nil, nil
}
