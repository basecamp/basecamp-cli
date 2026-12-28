package commands

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewEventsCmd creates the events command for viewing recording event history.
func NewEventsCmd() *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:   "events [id|url]",
		Short: "View change history",
		Long: `View the event history (audit trail) for any item.

You can pass either an ID or a Basecamp URL:
  basecamp events 789
  basecamp events https://3.basecamp.com/0000123/buckets/456/todos/789

Events track all changes to an item. Common event actions:
- created - Item was created
- completed/uncompleted - Todo or card completion state changed
- adopted - A card moved to another column
- assignment_changed - Assignees were added/removed
- content_changed - Content was edited
- archived/unarchived - Status changed
- commented_on - A comment was added

The account-wide event feed is a different resource, reached through the
subcommands: 'events poll' for the feed's catch-up poll lane and
'events ticket' to mint a live-stream ticket. 'basecamp inbox' is the
addressed-items lane of the same feed.`,
		Annotations: map[string]string{
			"agent_notes": "Events show change history for a specific item.\n" +
				"For the account-wide event feed use 'basecamp events poll'; this command is one recording's history.",
		},
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Bare 'events' is the group's help: the recording history needs
			// an id, and the account feed lives under 'poll'.
			if len(args) == 0 {
				return cmd.Help()
			}

			app := appctx.FromContext(cmd.Context())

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

			// Extract ID from URL if provided
			recordingIDStr, err := extractID(args[0])
			if err != nil {
				return err
			}

			recordingID, err := strconv.ParseInt(recordingIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid ID")
			}

			// Build pagination options
			opts := &basecamp.EventListOptions{}
			if all {
				opts.Limit = -1 // SDK treats -1 as "fetch all"
			} else if limit > 0 {
				opts.Limit = limit
			}
			if page > 0 {
				opts.Page = page
			}

			eventsResult, err := app.Account().Events().List(cmd.Context(), recordingID, opts)
			if err != nil {
				return convertSDKError(err)
			}
			events := eventsResult.Events

			respOpts := []output.ResponseOption{
				output.WithSummary(fmt.Sprintf("%d events for #%s", len(events), recordingIDStr)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp show %s", recordingIDStr),
						Description: "View item",
					},
				),
			}

			// Add truncation notice if results may be limited
			if notice := output.TruncationNoticeWithTotal(len(events), eventsResult.Meta.TotalCount); notice != "" {
				respOpts = append(respOpts, output.WithNotice(notice))
			}

			return app.OK(events, respOpts...)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of events to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all events (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	cmd.AddCommand(
		newEventsPollCmd(),
		newEventsTicketCmd(),
	)

	return cmd
}
