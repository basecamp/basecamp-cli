package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// NewRecordingsCmd creates the recordings command for cross-project browsing.
func NewRecordingsCmd() *cobra.Command {
	var recordingType string
	var project string
	var status string
	var sortBy string
	var direction string
	var limit int
	var page int
	var all bool
	var assignee string

	cmd := &cobra.Command{
		Use:   "recordings [type]",
		Short: "Browse content across projects",
		Long: `Browse content across projects by type.

Provides filtered view of content across all projects.
Type is required: todos, messages, documents, comments, cards, uploads.`,
		Annotations: map[string]string{"agent_notes": "Does NOT include assignee data — cannot filter by person\nFor assigned todos use: basecamp reports assigned --json\nDefault status is active — use --status archived or --status trashed for other states\nTypes: todos, messages, documents, comments, cards, uploads"},
		Args:        cobra.MaximumNArgs(1),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked bare (no type given) — skip account check
			effectiveType := normalizeRecordingType(recordingType)
			if len(args) > 0 {
				effectiveType = normalizeRecordingType(args[0])
			}
			if effectiveType == "" && !cmd.Flags().Changed("assignee") {
				return nil // RunE will show help
			}

			if cmd.Flags().Changed("assignee") {
				return recordingsAssigneeRedirect(assignee, project)
			}
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}
			return ensureAccount(cmd, app)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// Normalize both flag and positional arg values
			effectiveType := normalizeRecordingType(recordingType)
			if len(args) > 0 {
				effectiveType = normalizeRecordingType(args[0])
			}

			if effectiveType == "" {
				return missingArg(cmd, "<type>")
			}

			return runRecordingsList(cmd, app, effectiveType, project, status, sortBy, direction, limit, page, all)
		},
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Filter by project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")

	cmd.Flags().StringVarP(&recordingType, "type", "t", "", "Content type (todo, message, document, comment, card, upload)")
	cmd.Flags().StringVarP(&status, "status", "s", "active", "Status filter (active, trashed, archived)")
	cmd.Flags().StringVar(&sortBy, "sort", "updated_at", "Sort field (updated_at, created_at)")
	cmd.Flags().StringVar(&direction, "direction", "desc", "Sort direction (asc, desc)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of items to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all items (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Not supported — use reports assigned instead")
	_ = cmd.Flags().MarkHidden("assignee")

	cmd.AddCommand(
		newRecordingsListCmd(&project),
		newRecordingsTrashCmd(),
		newRecordingsArchiveCmd(),
		newRecordingsRestoreCmd(),
		newRecordingsVisibilityCmd(),
		newRecordingsBacklinksCmd(),
	)

	return cmd
}

func normalizeRecordingType(input string) string {
	typeMap := map[string]string{
		"todos":     "Todo",
		"todo":      "Todo",
		"messages":  "Message",
		"message":   "Message",
		"documents": "Document",
		"document":  "Document",
		"doc":       "Document",
		"comments":  "Comment",
		"comment":   "Comment",
		"cards":     "Kanban::Card",
		"card":      "Kanban::Card",
		"uploads":   "Upload",
		"upload":    "Upload",
	}

	if normalized, ok := typeMap[input]; ok {
		return normalized
	}
	return input
}

func recordingsAssigneeRedirect(assignee, project string) error {
	if project != "" {
		return output.ErrUsageHint(
			"recordings does not support --assignee (no assignee data available)",
			fmt.Sprintf("Use: basecamp todos list --assignee %q --in %q --json", assignee, project),
		)
	}
	if assignee != "" && !strings.EqualFold(assignee, "me") {
		return output.ErrUsageHint(
			"recordings does not support --assignee (no assignee data available)",
			fmt.Sprintf("Use: basecamp reports assigned %q --json", assignee),
		)
	}
	return output.ErrUsageHint(
		"recordings does not support --assignee (no assignee data available)",
		"Use: basecamp reports assigned --json",
	)
}

func newRecordingsListCmd(project *string) *cobra.Command {
	var recordingType string
	var status string
	var sortBy string
	var direction string
	var limit int
	var page int
	var all bool
	var assignee string

	cmd := &cobra.Command{
		Use:   "list [type]",
		Short: "List content by type",
		Long:  "List all items of a specific type across projects.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("assignee") {
				return recordingsAssigneeRedirect(assignee, *project)
			}

			app := appctx.FromContext(cmd.Context())

			// Validate type before checking account
			// Normalize both flag and positional arg values
			effectiveType := normalizeRecordingType(recordingType)
			if len(args) > 0 {
				effectiveType = normalizeRecordingType(args[0])
			}

			if effectiveType == "" {
				return output.ErrUsageHint(
					"Type required",
					"Use --type or shorthand: basecamp recordings list todos|messages|documents|comments|cards|uploads",
				)
			}

			return runRecordingsList(cmd, app, effectiveType, *project, status, sortBy, direction, limit, page, all)
		},
	}

	cmd.Flags().StringVarP(&recordingType, "type", "t", "", "Content type")
	cmd.Flags().StringVarP(&status, "status", "s", "active", "Status filter (active, trashed, archived)")
	cmd.Flags().StringVar(&sortBy, "sort", "updated_at", "Sort field")
	cmd.Flags().StringVar(&direction, "direction", "desc", "Sort direction (asc, desc)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of items to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all items (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Not supported — use reports assigned instead")
	_ = cmd.Flags().MarkHidden("assignee")

	return cmd
}

func runRecordingsList(cmd *cobra.Command, app *appctx.App, recordingType, project, status, sortBy, direction string, limit, page int, all bool) error {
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

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Build options
	opts := &basecamp.RecordingsListOptions{
		Status:    status,
		Sort:      sortBy,
		Direction: direction,
	}

	// Apply pagination options
	if all {
		opts.Limit = -1 // SDK treats -1 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}

	if project != "" {
		resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), project)
		if err != nil {
			return err
		}
		projectID, err := strconv.ParseInt(resolvedProjectID, 10, 64)
		if err != nil {
			return output.ErrUsage("Invalid project ID")
		}
		opts.Bucket = []int64{projectID}
	}

	recordingsResult, err := app.Account().Recordings().List(cmd.Context(), basecamp.RecordingType(recordingType), opts)
	if err != nil {
		return convertSDKError(err)
	}
	recordings := recordingsResult.Recordings

	displayType := recordingDisplayName(recordingType)
	summary := fmt.Sprintf("%d %s", len(recordings), displayType)

	respOpts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp show <id> --project <project_id>",
				Description: "Show item details",
			},
		),
	}

	// Add truncation notice if results may be limited
	if notice := output.TruncationNoticeWithTotal(len(recordings), recordingsResult.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(recordings, respOpts...)
}

func newRecordingsTrashCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "trash <id|url>",
		Aliases: []string{"trashed"},
		Short:   "Move an item to trash",
		Long: `Move an item to the trash.

You can pass either an ID or a Basecamp URL:
  basecamp recordings trash 789
  basecamp recordings trash https://3.basecamp.com/0000123/buckets/456/recordings/789

A comment's URL (…#__recording_<id>) trashes that comment.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runRecordingsStatus(cmd, app, args[0], "trashed", true)
		},
	}
	return cmd
}

func newRecordingsArchiveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "archive <id|url>",
		Aliases: []string{"archived"},
		Short:   "Archive an item",
		Long: `Archive an item to remove it from active view.

You can pass either an ID or a Basecamp URL:
  basecamp recordings archive 789
  basecamp recordings archive https://3.basecamp.com/0000123/buckets/456/recordings/789

A comment's URL (…#__recording_<id>) archives that comment.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runRecordingsStatus(cmd, app, args[0], "archived", true)
		},
	}
	return cmd
}

func newRecordingsRestoreCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "restore <id|url>",
		Aliases: []string{"active"},
		Short:   "Restore an item",
		Long: `Restore an item from trash or archive to active status.

You can pass either an ID or a Basecamp URL:
  basecamp recordings restore 789
  basecamp recordings restore https://3.basecamp.com/0000123/buckets/456/recordings/789

A comment's URL (…#__recording_<id>) restores that comment.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runRecordingsStatus(cmd, app, args[0], "active", true)
		},
	}
	return cmd
}

// runRecordingsStatus moves a recording to newStatus. followComment says
// whether a comment link (…#__recording_<id>) names the comment: true for
// recordings and comments, false for a typed noun such as cards, which acts
// on the item the link names, as that noun's show does.
func runRecordingsStatus(cmd *cobra.Command, app *appctx.App, recordingIDStr, newStatus string, followComment bool) error {
	scope := newFollowUpScope(app)
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	extract := extractWithProject
	if followComment {
		extract = extractCommentWithProject
	}
	recordingIDStr, _, err := extract(recordingIDStr)
	if err != nil {
		return err
	}

	// Parse recording ID
	recordingID, err := strconv.ParseInt(recordingIDStr, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid ID")
	}

	// Call appropriate SDK method based on status
	switch newStatus {
	case "trashed":
		err = app.Account().Recordings().Trash(cmd.Context(), recordingID)
	case "archived":
		err = app.Account().Recordings().Archive(cmd.Context(), recordingID)
	case "active":
		// Unarchive() sets status to active via PUT /status/active.json
		// This works for both archived AND trashed recordings
		err = app.Account().Recordings().Unarchive(cmd.Context(), recordingID)
	default:
		return output.ErrUsage(fmt.Sprintf("Unknown status: %s", newStatus))
	}

	if err != nil {
		if refusal := pingWriteRefusal(cmd, app, scope, recordingID, err); refusal != nil {
			return refusal
		}
		return convertSDKError(err)
	}

	var statusMsg string
	switch newStatus {
	case "trashed":
		statusMsg = "Trashed"
	case "archived":
		statusMsg = "Archived"
	case "active":
		statusMsg = "Restored"
	default:
		statusMsg = fmt.Sprintf("Changed to %s", newStatus)
	}

	summary := fmt.Sprintf("%s #%s", statusMsg, recordingIDStr)

	return app.OK(map[string]any{"id": recordingID, "status": newStatus},
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp show %s", recordingIDStr),
				Description: "View item",
			},
		),
	)
}

func newRecordingsVisibilityCmd() *cobra.Command {
	var visible bool
	var hidden bool

	cmd := &cobra.Command{
		Use:     "visibility <id|url>",
		Aliases: []string{"client-visibility"},
		Short:   "Set client visibility",
		Long: `Set whether an item is visible to clients.

You can pass either an ID or a Basecamp URL:
  basecamp recordings visibility 789 --visible
  basecamp recordings visibility https://3.basecamp.com/0000123/buckets/456/recordings/789 --visible`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Extract ID from URL if provided
			recordingIDStr, err := extractID(args[0])
			if err != nil {
				return err
			}

			recordingID, err := strconv.ParseInt(recordingIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid ID")
			}

			// Determine visibility
			var isVisible bool
			if visible && hidden {
				return output.ErrUsage("Cannot specify both --visible and --hidden")
			}
			if !visible && !hidden {
				return output.ErrUsage("Must specify --visible or --hidden")
			}
			isVisible = visible

			recording, err := app.Account().Recordings().SetClientVisibility(cmd.Context(), recordingID, isVisible)
			if err != nil {
				if refusal := pingWriteRefusal(cmd, app, scope, recordingID, err); refusal != nil {
					return refusal
				}
				return convertSDKError(err)
			}

			var summary string
			if isVisible {
				summary = fmt.Sprintf("#%s now visible to clients", recordingIDStr)
			} else {
				summary = fmt.Sprintf("#%s now hidden from clients", recordingIDStr)
			}

			return app.OK(recording,
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp show %s", recordingIDStr),
						Description: "View item",
					},
				),
			)
		},
	}

	cmd.Flags().BoolVar(&visible, "visible", false, "Make visible to clients")
	cmd.Flags().BoolVar(&visible, "show", false, "Make visible to clients (alias)")
	cmd.Flags().BoolVar(&hidden, "hidden", false, "Hide from clients")
	cmd.Flags().BoolVar(&hidden, "hide", false, "Hide from clients (alias)")

	return cmd
}

func newRecordingsBacklinksCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "backlinks <id|url>",
		Short: "List what links to an item",
		Long: `List the items that link to an item: the messages, comments, to-dos, cards,
chat lines and others with a link to it in their text, newest first.

You can pass either an ID or a Basecamp URL:
  basecamp recordings backlinks 789
  basecamp recordings backlinks https://3.basecamp.com/0000123/buckets/456/messages/789

Basecamp keeps track of links to messages, documents, files, cloud files,
Google docs, to-dos, to-do lists, cards, card table columns, schedule entries,
check-in answers, forwarded emails, and gauge and Hill Chart updates. A link to
a comment counts for the item the comment sits on, so a comment's URL
(…#__recording_<id>) lists what links to that item.

Basecamp lists the newest 20 at most, and only those in projects and Pings you
can see. Each has the text around the link in its excerpt field.`,
		Annotations: map[string]string{"agent_notes": "Returns at most the newest 20, with no paging: 20 results may mean there are more\nA comment, subtask, chat line or folder ID always gets an empty list, since Basecamp keeps no links to those: pass the ID of the item the comment or subtask is on\nEach item is the one holding the link; excerpt is the text around the link, and is absent when Basecamp can't find it\nping_title is set only when the item is in a Ping"},
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)

			recordingID, err := backlinksTarget(cmd, app, args[0])
			if err != nil {
				return err
			}

			backlinks, err := app.Account().Recordings().ListBacklinks(cmd.Context(), recordingID)
			if err != nil {
				return convertSDKError(err)
			}
			if backlinks == nil {
				backlinks = []basecamp.Recording{}
			}

			noun := "items link"
			if len(backlinks) == 1 {
				noun = "item links"
			}
			respOpts := []output.ResponseOption{
				output.WithSummary(fmt.Sprintf("%d %s to #%d", len(backlinks), noun, recordingID)),
				output.WithDisplayData(flattenBacklinks(backlinks)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         "basecamp show <id>" + scope.args(app.Config.AccountID),
						Description: "Show an item that links here",
					},
				),
			}
			if len(backlinks) >= maxBacklinks {
				respOpts = append(respOpts, output.WithNotice(fmt.Sprintf(
					"Basecamp lists the newest %d links only; there may be older ones", maxBacklinks)))
			}
			return app.OK(backlinks, respOpts...)
		},
	}
}

// maxBacklinks is how many backlinks bc3 answers with. The endpoint has no
// pages and says nothing about what it left out.
const maxBacklinks = 20

// backlinkKinds are the URL types that name a recording bc3 records links to
// (Recording::Backlinkable), or a generic recordings/<id> URL, which is as good
// as its bare ID. Anything else, a subtask or a chat line say, would answer
// with an empty list that reads as "nothing links here", and a project's or a
// person's ID would read as an unrelated recording's.
var backlinkKinds = []string{
	"cards", "cloud_files", "columns", "documents", "google_documents", "inbox_forwards", "messages", "needles",
	"question_answers", "recordings", "schedule_entries", "todolists", "todos", "uploads", "versions",
}

// backlinksTarget reads the recording to list backlinks for: an ID, or the URL
// of a single item. A comment's permalink names the item it sits on, which is
// what bc3 counts a link to the comment for. A URL's account is adopted when
// none is configured and refused when it differs, so a same-numbered recording
// in another account is never read.
func backlinksTarget(cmd *cobra.Command, app *appctx.App, arg string) (int64, error) {
	idStr := arg
	if urlarg.IsURL(arg) {
		parsed, err := urlarg.Resolve(arg)
		if err != nil {
			return 0, occurrenceUsage(err)
		}
		if err := timesheetURLAccount(app, arg, parsed.AccountID); err != nil {
			return 0, err
		}
		switch {
		case parsed.OccurrenceDate != "":
			// The URL's ID is the recurring event's; the occurrence is a
			// recording of its own.
			return 0, output.ErrUsageHint("The URL names one occurrence of a recurring event",
				"Pass the occurrence's own ID, which "+showOccurrence(arg)+" prints, or the event's ID for the whole series")
		case !slices.Contains(backlinkKinds, parsed.Type):
			return 0, output.ErrUsageHint("Basecamp doesn't keep track of links to what this URL names",
				"Pass the ID or URL of an item such as a message, document, to-do or card; basecamp recordings backlinks --help lists the kinds")
		default:
			idStr = parsed.RecordingID
		}
	}
	recordingID, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || recordingID <= 0 {
		return 0, output.ErrUsage("Invalid ID")
	}
	if err := ensureAccount(cmd, app); err != nil {
		return 0, err
	}
	return recordingID, nil
}

// flattenBacklinks adds the text around each link to the columns
// flattenAccountWideRecordings picks, and names a Ping as Basecamp does.
func flattenBacklinks(backlinks []basecamp.Recording) []map[string]any {
	rows := flattenAccountWideRecordings(backlinks)
	for i, b := range backlinks {
		delete(rows[i], "created")
		if b.ReferencedAt != nil {
			rows[i]["referenced"] = *b.ReferencedAt
		}
		if b.Excerpt != nil {
			rows[i]["excerpt"] = *b.Excerpt
		}
		if b.PingTitle != nil {
			rows[i]["project"] = *b.PingTitle
		}
	}
	return rows
}

// pingWriteRefusal explains a 403 that bc3 gave a generic recording route
// because the recording is in a Ping. bc3 takes no write to a Ping's Campfire
// or its lines through those routes, but subscribing or unsubscribing yourself
// and bubbling a line up (bc3#14171): the lines change through their Campfire.
// Its 403 is empty, the same one a person without permission gets, so on that
// status the recording is read back once to tell the two apart, as
// clientsForbiddenError does for a project. The commands it names carry the
// profile and account this one ran under, from scope, read before the account
// was resolved. It returns nil when the error is anything else, or the
// recording isn't in a Ping or can't be read, leaving the caller's own
// conversion to stand.
func pingWriteRefusal(cmd *cobra.Command, app *appctx.App, scope followUpScope, recordingID int64, err error) *output.Error {
	var sdkErr *basecamp.Error
	if !errors.As(err, &sdkErr) || sdkErr.Code != basecamp.CodeForbidden {
		return nil
	}
	recording, inPing := readPingRecording(cmd.Context(), app, recordingID)
	if !inPing {
		return nil
	}

	scopeArgs := scope.args(app.Config.AccountID)
	refusal := &output.Error{
		Code:    output.CodeForbidden,
		Message: "Basecamp doesn't change a Ping's Campfire through this command",
		Hint: fmt.Sprintf("In a Ping you change only your own subscription: basecamp subscriptions subscribe %d%s or basecamp subscriptions unsubscribe %d%s",
			recordingID, scopeArgs, recordingID, scopeArgs),
		HTTPStatus: sdkErr.HTTPStatus,
		Cause:      sdkErr,
	}
	if strings.HasPrefix(string(recording.Type), "Chat::Lines::") && recording.Parent != nil {
		refusal.Message = "Basecamp doesn't change a line in a Ping through this command"
		refusal.Hint = "A Ping's lines change only through its Campfire. To delete this one: " +
			deleteLineCmd(cmd, strconv.FormatInt(recordingID, 10), strconv.FormatInt(recording.Parent.ID, 10), strconv.FormatInt(recording.Bucket.ID, 10)) +
			scopeArgs
	}
	return refusal
}

// readPingRecording reads a recording and reports whether it is in a Ping,
// whose bucket is a Circle. A recording that can't be read is not known to be:
// it comes back nil.
func readPingRecording(ctx context.Context, app *appctx.App, recordingID int64) (recording *basecamp.Recording, inPing bool) {
	recording, err := app.Account().Recordings().Get(ctx, recordingID)
	if err != nil {
		return nil, false
	}
	return recording, recording.Bucket != nil && recording.Bucket.Type == "Circle"
}

// newRecordableTrashCmd creates a trash subcommand for a recordable entity.
func newRecordableTrashCmd(noun string) *cobra.Command {
	return &cobra.Command{
		Use:   "trash <id|url>",
		Short: fmt.Sprintf("Move a %s to trash", noun),
		Long: fmt.Sprintf(`Move a %s to the trash.

You can pass either an ID or a Basecamp URL:
  basecamp %ss trash 789

%s`, noun, noun, recordableCommentLinkNote(noun, "trash")),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runRecordingsStatus(cmd, app, args[0], "trashed", noun == "comment")
		},
	}
}

// newRecordableArchiveCmd creates an archive subcommand for a recordable entity.
func newRecordableArchiveCmd(noun string) *cobra.Command {
	return &cobra.Command{
		Use:   "archive <id|url>",
		Short: fmt.Sprintf("Archive a %s", noun),
		Long: fmt.Sprintf(`Archive a %s to remove it from active view.

You can pass either an ID or a Basecamp URL:
  basecamp %ss archive 789

%s`, noun, noun, recordableCommentLinkNote(noun, "archive")),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runRecordingsStatus(cmd, app, args[0], "archived", noun == "comment")
		},
	}
}

// newRecordableRestoreCmd creates a restore subcommand for a recordable entity.
func newRecordableRestoreCmd(noun string) *cobra.Command {
	return &cobra.Command{
		Use:   "restore <id|url>",
		Short: fmt.Sprintf("Restore a %s", noun),
		Long: fmt.Sprintf(`Restore a %s from trash or archive to active status.

You can pass either an ID or a Basecamp URL:
  basecamp %ss restore 789

%s`, noun, noun, recordableCommentLinkNote(noun, "restore")),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runRecordingsStatus(cmd, app, args[0], "active", noun == "comment")
		},
	}
}

// recordableCommentLinkNote says, for a typed noun's trash, archive or
// restore help, which recording a comment link (…#__recording_<id>) reaches.
func recordableCommentLinkNote(noun, verb string) string {
	if noun == "comment" {
		return "A comment's URL (…#__recording_<id>) acts on that comment."
	}
	return fmt.Sprintf("A comment's URL (…#__recording_<id>) acts on the %s it sits on, not the\ncomment; use basecamp comments %s for the comment.", noun, verb)
}

// recordingDisplayName maps SDK recording type names to human-friendly display names.
func recordingDisplayName(sdkType string) string {
	switch sdkType {
	case "Kanban::Card":
		return "cards"
	case "Todolist::Todo":
		return "todos"
	case "Inbox::Forward":
		return "forwards"
	case "Schedule::Entry":
		return "schedule entries"
	case "Question::Answer":
		return "check-in answers"
	case "Vault::Document":
		return "documents"
	default:
		return sdkType + "s"
	}
}
