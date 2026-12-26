package commands

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newCardsReassignCmd() *cobra.Command {
	var to string

	cmd := &cobra.Command{
		Use:   "reassign <id|url> --to <person>",
		Short: "Give a card to one person, in place of its assignees",
		Long: `Give a card to one person, in place of everyone assigned to it now.

The person is notified unless you assign yourself; there is no way to turn
that off here. Reassigning a card to its only assignee changes nothing.

To add someone and keep the others, or to assign without notifying, use
'basecamp assign --card'. A person who isn't on the card's project and
couldn't join it is not found.

  basecamp cards reassign 789 --to "Jane Smith"
  basecamp cards reassign 789 --to me
  basecamp cards reassign https://3.basecamp.com/1234567/buckets/89/card_tables/cards/789 --to jane@example.com`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if strings.TrimSpace(to) == "" {
				return missingArg(cmd, "--to")
			}

			scope := newFollowUpScope(app)
			cardIDStr, err := extractID(args[0])
			if err != nil {
				return err
			}
			cardID, err := strconv.ParseInt(cardIDStr, 10, 64)
			if err != nil || cardID <= 0 {
				return output.ErrUsage("Invalid card ID")
			}
			// A card URL's account governs the write: adopted when none is
			// configured, refused when it differs, before anyone is resolved.
			if err := adoptURLAccount(app, args[0]); err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Basecamp takes "me" itself; anyone else goes by their ID.
			assignee := "me"
			if !strings.EqualFold(strings.TrimSpace(to), "me") {
				personID, err := resolveAssigneeID(cmd.Context(), app, to)
				if err != nil {
					return err
				}
				assignee = strconv.FormatInt(personID, 10)
			}

			card, err := app.Account().Cards().Assign(cmd.Context(), cardID, assignee)
			if err != nil {
				return convertSDKError(err)
			}

			assigneeNames := make([]string, 0, len(card.Assignees))
			for _, person := range card.Assignees {
				assigneeNames = append(assigneeNames, person.Name)
			}
			summary := fmt.Sprintf("Assigned card #%d to %s", cardID, strings.Join(assigneeNames, ", "))

			return app.OK(card,
				output.WithSummary(summary),
				output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp cards show %d", cardID),
					Description: "View the card",
				})...),
			)
		},
	}

	cmd.Flags().StringVar(&to, "to", "", "Person to give the card to (ID, name, email, or 'me')")

	return cmd
}
