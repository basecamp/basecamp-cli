package commands

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewNotificationsCmd creates the notifications command.
func NewNotificationsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notifications",
		Short: "View and manage notifications",
		Long: `View and manage your notifications.

Shows unread and read notifications, plus resurfaced items: Bubble Ups
(and Scheduled Bubble Ups) on Basecamp 5, Memories on Basecamp 4.
Use 'read' to mark notifications as read, 'bubbleups' to page through
all current and scheduled Bubble Ups.`,
		Args: cobra.NoArgs,
		Annotations: map[string]string{
			"agent_notes": "Account-wide notifications — no --in <project> needed.\n" +
				"Returns unreads and reads sections, plus bubble_ups/scheduled_bubble_ups (BC5) or memories (BC4).\n" +
				"Use 'read' with notification IDs to mark as read.\n" +
				"The server returns at most 100 unreads: unreads_capped: true means the list reached that cap, so there may be more; treat 100 as a lower bound.\n" +
				"'basecamp notifications list --unread' lists every unread, past that cap. Basecamp sends titles and IDs for the newest 100 only; older ones carry section, readable_sgid and, for most, the recording_id 'basecamp show' takes.\n" +
				"'read' and 'unread' take a readable_sgid in place of an ID, which is how to mark an unread that has no ID.\n" +
				"'basecamp notifications list --page N' pages through read notifications only; every page repeats the same unreads.\n" +
				"Use 'bubbleups' (BC5) for the full bubble-ups list; 'list --limit-bubble-ups' caps inline bubble-ups at 2.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runNotificationsList(cmd, 0, false)
		},
	}

	cmd.AddCommand(
		newNotificationsListCmd(),
		newNotificationsReadCmd(),
		newNotificationsUnreadCmd(),
		newNotificationsBubbleupsCmd(),
	)

	return cmd
}

func newNotificationsListCmd() *cobra.Command {
	var page int32
	var limitBubbleUps, unread bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List notifications",
		Long: `List notifications (same as bare 'notifications').

The server returns at most 100 unread notifications, so a full list shows as
"100+ unread". --page pages through read notifications only; every page
repeats the same unreads.

With --unread, lists every unread notification and nothing else, newest first.
Basecamp sends the title and ID of the newest 100 only. Older ones carry their
section, a readable_sgid that 'read' accepts and, for most, the recording_id
that 'basecamp show' accepts.

With --limit-bubble-ups, caps the inline bubble_ups list at 2 and omits
scheduled_bubble_ups (the totals are still reported). Use
'basecamp notifications bubbleups' to page through the full list.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if unread {
				if cmd.Flags().Changed("page") || limitBubbleUps {
					return output.ErrUsage("--unread cannot be combined with --page or --limit-bubble-ups (it lists every unread and nothing else)")
				}
				return runNotificationsListUnread(cmd)
			}
			return runNotificationsList(cmd, page, limitBubbleUps)
		},
	}

	cmd.Flags().Int32Var(&page, "page", 0, "Page of read notifications only; unreads are the same on every page (default: first page)")
	cmd.Flags().BoolVar(&limitBubbleUps, "limit-bubble-ups", false, "Cap inline bubble-ups at 2 and omit scheduled bubble-ups (BC5)")
	cmd.Flags().BoolVar(&unread, "unread", false, "List every unread notification, past the 100 a plain list stops at")

	return cmd
}

// unreadNotification is one row of 'notifications list --unread'. The embedded
// notification is nil for an unread past the server's cap, which leaves its
// fields, the ID and title among them, out of the JSON rather than empty.
type unreadNotification struct {
	*basecamp.Notification
	Section            string `json:"section"`
	ReadableSGID       string `json:"readable_sgid"`
	ReadableIdentifier string `json:"readable_identifier"`
	RecordingID        int64  `json:"recording_id,omitempty"`
}

func runNotificationsListUnread(cmd *cobra.Command) error {
	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	notifications := app.Account().MyNotifications()
	detailed, err := notifications.GetWithOptions(cmd.Context(), 0, basecamp.WithLimitBubbleUps())
	if err != nil {
		return convertSDKError(err)
	}
	unreads, err := notifications.Unreads(cmd.Context())
	if err != nil {
		return convertSDKError(err)
	}

	// An item can be unread in two sections at once, so the sgid alone does
	// not name a row.
	type key struct{ section, sgid string }
	details := make(map[key]*basecamp.Notification, len(detailed.Unreads))
	for i := range detailed.Unreads {
		n := &detailed.Unreads[i]
		details[key{n.Section, n.ReadableSGID}] = n
	}

	rows := make([]unreadNotification, 0, len(unreads))
	withoutDetails := 0
	for _, u := range unreads {
		row := unreadNotification{
			Notification:       details[key{u.Section, u.Readable}],
			Section:            u.Section,
			ReadableSGID:       u.Readable,
			ReadableIdentifier: u.Identifier,
			RecordingID:        recordingIDFromIdentifier(u.Identifier),
		}
		if row.Notification == nil {
			withoutDetails++
		}
		rows = append(rows, row)
	}

	opts := []output.ResponseOption{
		output.WithSummary(fmt.Sprintf("%d unread notification(s)", len(rows))),
		output.WithDisplayData(flattenUnreadNotifications(rows)),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "read",
				Cmd:         "basecamp notifications read <id|readable_sgid>",
				Description: "Mark as read",
			},
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp show <recording_id>",
				Description: "Show what a notification is about",
			},
		),
	}
	if withoutDetails > 0 {
		opts = append(opts, output.WithNotice(fmt.Sprintf(
			"%d of these have no ID or title, which Basecamp sends for the newest %d only; see one with 'basecamp show <recording_id>', or mark it read by the readable_sgid that 'basecamp notifications list --unread --json' gives",
			withoutDetails, maxNotificationUnreads)))
	}
	return app.OK(rows, opts...)
}

// flattenUnreadNotifications reduces the rows to the columns a table has room
// for. Left to choose, it would keep the links and drop the titles.
func flattenUnreadNotifications(rows []unreadNotification) []map[string]any {
	flat := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		m := map[string]any{"section": row.Section}
		if row.RecordingID != 0 {
			m["recording_id"] = row.RecordingID
		}
		if row.Notification != nil {
			m["id"] = row.ID
			m["title"] = row.Title
			m["project"] = row.BucketName
		}
		flat = append(flat, m)
	}
	return flat
}

var recordingGIDPattern = regexp.MustCompile(`^gid://[^/]+/Recording/(\d+)$`)

// recordingIDFromIdentifier reads the recording ID out of a readable
// identifier, an unpadded base64 global ID. It returns 0 for an unread that is
// not about a recording, such as a check-in reminder.
func recordingIDFromIdentifier(identifier string) int64 {
	gid, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(identifier, "="))
	if err != nil {
		return 0
	}
	match := recordingGIDPattern.FindSubmatch(gid)
	if match == nil {
		return 0
	}
	id, err := strconv.ParseInt(string(match[1]), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func runNotificationsList(cmd *cobra.Command, page int32, limitBubbleUps bool) error {
	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	var result *basecamp.NotificationsResult
	var err error
	if limitBubbleUps {
		result, err = app.Account().MyNotifications().GetWithOptions(cmd.Context(), page, basecamp.WithLimitBubbleUps())
	} else {
		result, err = app.Account().MyNotifications().Get(cmd.Context(), page)
	}
	if err != nil {
		return convertSDKError(err)
	}

	// BC5 carries resurfaced items in BubbleUps and may also populate
	// Memories as a compat alias of the same list; BC4 populates Memories
	// only. Count whichever list carries them, never both. When the
	// bubble-up arrays are capped/omitted by --limit-bubble-ups, the count
	// fields carry the true totals — use them so the headline total matches
	// the non-limited mode.
	resurfaced := len(result.BubbleUps)
	scheduled := len(result.ScheduledBubbleUps)
	if limitBubbleUps {
		resurfaced = int(result.BubbleUpsCount)
		scheduled = int(result.ScheduledBubbleUpsCount)
	}
	if resurfaced == 0 {
		resurfaced = len(result.Memories)
	}
	total := len(result.Unreads) + len(result.Reads) + resurfaced + scheduled
	unreadsCapped := len(result.Unreads) >= maxNotificationUnreads
	floor := ""
	if unreadsCapped {
		floor = "+"
	}
	summary := fmt.Sprintf("%d%s notification(s)", total, floor)
	if len(result.Unreads) > 0 {
		summary += fmt.Sprintf(" (%d%s unread)", len(result.Unreads), floor)
	}
	if limitBubbleUps {
		// The bubble_ups array is capped at 2 and scheduled_bubble_ups is
		// omitted; the counts report the uncapped totals.
		if result.BubbleUpsCount > 0 {
			summary += fmt.Sprintf(", %d of %d bubble-up(s)", len(result.BubbleUps), result.BubbleUpsCount)
		}
		if result.ScheduledBubbleUpsCount > 0 {
			summary += fmt.Sprintf(", %d scheduled bubble-up(s) not shown", result.ScheduledBubbleUpsCount)
		}
	} else {
		if len(result.BubbleUps) > 0 {
			summary += fmt.Sprintf(", %d bubble-up(s)", len(result.BubbleUps))
		}
		if len(result.ScheduledBubbleUps) > 0 {
			summary += fmt.Sprintf(", %d scheduled bubble-up(s)", len(result.ScheduledBubbleUps))
		}
	}

	nextPage := page + 1
	if page == 0 {
		nextPage = 2
	}
	readCmd := "basecamp notifications read <id>"
	if page > 0 {
		readCmd = fmt.Sprintf("basecamp notifications read <id> --page %d", page)
	}
	nextCmd := fmt.Sprintf("basecamp notifications list --page %d", nextPage)
	if limitBubbleUps {
		nextCmd += " --limit-bubble-ups"
	}
	breadcrumbs := []output.Breadcrumb{
		{
			Action:      "read",
			Cmd:         readCmd,
			Description: "Mark as read",
		},
		{
			Action:      "next",
			Cmd:         nextCmd,
			Description: "Next page of read notifications",
		},
	}
	if limitBubbleUps {
		breadcrumbs = append(breadcrumbs, output.Breadcrumb{
			Action:      "bubbleups",
			Cmd:         "basecamp notifications bubbleups",
			Description: "All bubble-ups",
		})
	}

	if unreadsCapped {
		breadcrumbs = append(breadcrumbs, output.Breadcrumb{
			Action:      "unread",
			Cmd:         "basecamp notifications list --unread",
			Description: "Every unread notification",
		})
	}

	opts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(breadcrumbs...),
	}
	if unreadsCapped {
		opts = append(opts, output.WithNotice(fmt.Sprintf(
			"Showing %d unread notifications, the most this list returns; 'basecamp notifications list --unread' lists every one",
			maxNotificationUnreads)))
	}
	return app.OK(notificationsListResult{NotificationsResult: result, UnreadsCapped: unreadsCapped}, opts...)
}

// maxNotificationUnreads is the server's cap on the unreads a readings request
// returns (MAX_UNREADS in bc3's My::ReadingsController). A list this long is a
// floor, not a count, and no page parameter reaches past it.
const maxNotificationUnreads = 100

// notificationsListResult is the SDK result with one field added: whether the
// unreads list hit the server cap. Embedding keeps every existing field at the
// top level of the JSON unchanged.
type notificationsListResult struct {
	*basecamp.NotificationsResult
	UnreadsCapped bool `json:"unreads_capped"`
}

func newNotificationsReadCmd() *cobra.Command {
	var page int32

	cmd := &cobra.Command{
		Use:   "read <id>...",
		Short: "Mark notifications as read",
		Long: `Mark one or more notifications as read.

Accepts notification IDs from the page you were viewing. Use --page to
match the page you listed (defaults to first page).

Also accepts the readable_sgid of any notification, which needs no page. An
unread that 'notifications list --unread' shows without an ID has only that.

  basecamp notifications read 12345
  basecamp notifications read 12345 67890 --page 2`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			sgids, err := resolveNotificationSGIDs(cmd, app, args, page)
			if err != nil {
				return err
			}

			marked := 0
			for batch := range slices.Chunk(sgids, maxMarkAsReadBatch) {
				if err := app.Account().MyNotifications().MarkAsRead(cmd.Context(), batch); err != nil {
					failure := output.AsError(convertSDKError(err))
					if marked > 0 {
						partial := *failure
						partial.Message = fmt.Sprintf("marked the first %d read, then failed: %s", marked, failure.Message)
						failure = &partial
					}
					return failure
				}
				marked += len(batch)
			}

			return app.OK(map[string]any{"marked_read": len(sgids)},
				output.WithSummary(fmt.Sprintf("Marked %d notification(s) as read", len(sgids))),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "list",
						Cmd:         "basecamp notifications",
						Description: "View notifications",
					},
				),
			)
		},
	}

	cmd.Flags().Int32Var(&page, "page", 0, "Page to resolve IDs from (match the page you listed)")

	return cmd
}

// maxMarkAsReadBatch is the most readables the server takes in one request
// (MAX_READABLES_PER_REQUEST in bc3's My::Readings::UnreadsController).
const maxMarkAsReadBatch = 500

// readableSGIDPattern is the shape of a signed global ID: base64, two dashes
// and a hex signature. It tells an sgid from a mistyped ID; only the server can
// check the signature.
var readableSGIDPattern = regexp.MustCompile(`^[A-Za-z0-9+/_-]+=*--[0-9a-f]{40,}$`)

// resolveNotificationSGIDs maps notification IDs, as listed on a page of
// notifications, to the readable sgids the read and unread writes take. An
// argument that is already an sgid is passed through, and when all of them are
// nothing is fetched.
func resolveNotificationSGIDs(cmd *cobra.Command, app *appctx.App, args []string, page int32) ([]string, error) {
	// Parse the requested notification IDs
	needsListing := false
	for _, arg := range args {
		if readableSGIDPattern.MatchString(arg) {
			continue
		}
		if _, err := strconv.ParseInt(arg, 10, 64); err != nil {
			return nil, output.ErrUsage(fmt.Sprintf("Invalid notification ID: %s", arg))
		}
		needsListing = true
	}
	if !needsListing {
		return args, nil
	}

	// Fetch the same page the user was looking at
	result, err := app.Account().MyNotifications().Get(cmd.Context(), page)
	if err != nil {
		return nil, convertSDKError(err)
	}

	// Build ID → SGID map from all notification sections
	sgidMap := make(map[int64]string)
	sections := [][]basecamp.Notification{
		result.Unreads, result.Reads, result.Memories,
		result.BubbleUps, result.ScheduledBubbleUps,
	}
	for _, section := range sections {
		for _, n := range section {
			if n.ReadableSGID != "" {
				sgidMap[n.ID] = n.ReadableSGID
			}
		}
	}

	// Resolve each requested ID to its SGID
	var sgids []string
	var unresolved []string
	for _, arg := range args {
		if readableSGIDPattern.MatchString(arg) {
			sgids = append(sgids, arg)
			continue
		}
		id, _ := strconv.ParseInt(arg, 10, 64)
		if sgid, ok := sgidMap[id]; ok {
			sgids = append(sgids, sgid)
		} else {
			unresolved = append(unresolved, arg)
		}
	}

	if len(unresolved) > 0 {
		pageHint := ""
		if page > 0 {
			pageHint = fmt.Sprintf(" (page %d)", page)
		}
		return nil, output.ErrUsageHint(
			fmt.Sprintf("Notification(s) not found%s: %s", pageHint, strings.Join(unresolved, ", ")),
			"Run 'basecamp notifications list' to see available notification IDs, then use --page to match",
		)
	}

	return sgids, nil
}

func newNotificationsUnreadCmd() *cobra.Command {
	var page int32

	cmd := &cobra.Command{
		Use:   "unread <id>...",
		Short: "Mark notifications as unread",
		Long: `Mark one or more notifications as unread again, so they come back to your
unreads.

Accepts notification IDs from the page you were viewing. Use --page to
match the page you listed (defaults to first page). Also accepts the
readable_sgid of any notification, which needs no page.

  basecamp notifications unread 12345
  basecamp notifications unread 12345 67890 --page 2`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			sgids, err := resolveNotificationSGIDs(cmd, app, args, page)
			if err != nil {
				return err
			}

			// One call per notification: a failure part-way names what was
			// already marked.
			for i, sgid := range sgids {
				if err := app.Account().MyNotifications().MarkReadableUnread(cmd.Context(), sgid); err != nil {
					failure := output.AsError(convertSDKError(err))
					if i > 0 {
						// The message is what the caller sees, in JSON too,
						// so it carries what was already marked.
						partial := *failure
						partial.Message = fmt.Sprintf("marked %s unread, then %s failed: %s", strings.Join(args[:i], ", "), args[i], failure.Message)
						failure = &partial
					}
					return failure
				}
			}

			readAgain := "basecamp notifications read " + strings.Join(args, " ")
			if page != 0 {
				readAgain += fmt.Sprintf(" --page %d", page)
			}
			return app.OK(map[string]any{"marked_unread": len(sgids)},
				output.WithSummary(fmt.Sprintf("Marked %d notification(s) as unread", len(sgids))),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "read",
						Cmd:         readAgain + scope.args(app.Config.AccountID),
						Description: "Mark them read again",
					},
				),
			)
		},
	}

	cmd.Flags().Int32Var(&page, "page", 0, "Page to resolve IDs from (match the page you listed)")

	return cmd
}

func newNotificationsBubbleupsCmd() *cobra.Command {
	var page int32

	cmd := &cobra.Command{
		Use:   "bubbleups",
		Short: "List all bubble-ups (Basecamp 5)",
		Long: `List all current and scheduled Bubble Ups (Basecamp 5).

Current bubble-ups come first (most recently bubbled up), then scheduled
bubble-ups (by scheduled time). Follows pagination by default; pass --page
to fetch a single page (50 per page).

  basecamp notifications bubbleups
  basecamp notifications bubbleups --page 2`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			result, err := app.Account().MyNotifications().BubbleUps(cmd.Context(), page)
			if err != nil {
				return convertSDKError(err)
			}
			bubbleUps := result.BubbleUps

			summary := fmt.Sprintf("%d bubble-up(s)", len(bubbleUps))
			if result.Meta.TotalCount > 0 && len(bubbleUps) < result.Meta.TotalCount {
				summary = fmt.Sprintf("%d of %d bubble-up(s)", len(bubbleUps), result.Meta.TotalCount)
			}

			// No "read" breadcrumb: notifications read resolves IDs from
			// the notification feed, not this dedicated endpoint, so it
			// cannot find bubble-ups that only appear here.
			return app.OK(bubbleUps,
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "notifications",
						Cmd:         "basecamp notifications",
						Description: "View notifications",
					},
				),
			)
		},
	}

	cmd.Flags().Int32Var(&page, "page", 0, "Fetch a single page (default: all pages)")

	return cmd
}
