package commands

import (
	"fmt"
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
all current and scheduled Bubble Ups. 'settings', 'on', 'off' and 'snooze'
read and change whether notifications reach you.`,
		Args: cobra.NoArgs,
		Annotations: map[string]string{
			"agent_notes": "Account-wide notifications — no --in <project> needed.\n" +
				"Returns unreads and reads sections, plus bubble_ups/scheduled_bubble_ups (BC5) or memories (BC4).\n" +
				"Use 'read' with notification IDs to mark as read.\n" +
				"The server returns at most 100 unreads: unreads_capped: true means the list reached that cap, so there may be more; treat 100 as a lower bound.\n" +
				"'basecamp notifications list --page N' pages through read notifications only; every page repeats the same unreads.\n" +
				"Use 'bubbleups' (BC5) for the full bubble-ups list; 'list --limit-bubble-ups' caps inline bubble-ups at 2.\n" +
				"'settings' shows whether notifications are on (state, refresh_at); 'on', 'off' and 'snooze <duration>' change it, and each answers the settings.",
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
		newNotificationsSettingsCmd(),
		newNotificationsOnCmd(),
		newNotificationsOffCmd(),
		newNotificationsSnoozeCmd(),
	)

	return cmd
}

func newNotificationsListCmd() *cobra.Command {
	var page int32
	var limitBubbleUps bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List notifications",
		Long: `List notifications (same as bare 'notifications').

The server returns at most 100 unread notifications, so a full list shows as
"100+ unread". --page pages through read notifications only; every page
repeats the same unreads.

With --limit-bubble-ups, caps the inline bubble_ups list at 2 and omits
scheduled_bubble_ups (the totals are still reported). Use
'basecamp notifications bubbleups' to page through the full list.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runNotificationsList(cmd, page, limitBubbleUps)
		},
	}

	cmd.Flags().Int32Var(&page, "page", 0, "Page of read notifications only; unreads are the same on every page (default: first page)")
	cmd.Flags().BoolVar(&limitBubbleUps, "limit-bubble-ups", false, "Cap inline bubble-ups at 2 and omit scheduled bubble-ups (BC5)")

	return cmd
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

	opts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(breadcrumbs...),
	}
	if unreadsCapped {
		opts = append(opts, output.WithNotice(fmt.Sprintf(
			"Showing %d unread notifications, the most the server returns; there may be more, and --page does not reach them",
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

			err = app.Account().MyNotifications().MarkAsRead(cmd.Context(), sgids)
			if err != nil {
				return convertSDKError(err)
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

// resolveNotificationSGIDs maps notification IDs, as listed on a page of
// notifications, to the readable sgids the read and unread writes take.
func resolveNotificationSGIDs(cmd *cobra.Command, app *appctx.App, args []string, page int32) ([]string, error) {
	// Parse the requested notification IDs
	for _, arg := range args {
		if _, err := strconv.ParseInt(arg, 10, 64); err != nil {
			return nil, output.ErrUsage(fmt.Sprintf("Invalid notification ID: %s", arg))
		}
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
match the page you listed (defaults to first page).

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
