package commands

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newPingsRecipientsCmd() *cobra.Command {
	var peopleOnly, includePings, includeUnnamed bool

	cmd := &cobra.Command{
		Use:   "recipients",
		Short: "List who you can ping",
		Long: `List the people and groups you can start a Ping with, as Basecamp's Ping
composer offers them.

--include-pings adds your existing Pings, --include-unnamed adds the ones
that were never named, and --people-only leaves existing Pings out.`,
		Annotations: map[string]string{
			"agent_notes": "Each entry's type says what it is: a person, a group or an existing Ping. Person fields (agent, client, employee, company_*, out_of_office) are absent on the others. To start a Ping, pass people to pings start",
		},
		Example: "  $ basecamp pings recipients --people-only",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			choices, err := app.Account().Pings().Autocompletables(cmd.Context(), &basecamp.PingAutocompletablesOptions{
				PeopleOnly: peopleOnly,
				// Unnamed Pings are a kind of existing Ping, so asking for
				// them asks for those too.
				IncludeCircleEntries:  includePings || includeUnnamed,
				IncludeUnnamedCircles: includeUnnamed,
			})
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(choices,
				output.WithSummary(fmt.Sprintf("%d you can ping", len(choices))),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "start",
					Cmd:         "basecamp pings start <person>" + scope.args(app.Config.AccountID),
					Description: "Start a Ping",
				}),
			)
		},
	}

	cmd.Flags().BoolVar(&peopleOnly, "people-only", false, "Leave out existing Pings")
	cmd.Flags().BoolVar(&includePings, "include-pings", false, "Include your existing Pings")
	cmd.Flags().BoolVar(&includeUnnamed, "include-unnamed", false, "Include Pings that were never named (implies --include-pings)")
	cmd.MarkFlagsMutuallyExclusive("people-only", "include-pings")
	cmd.MarkFlagsMutuallyExclusive("people-only", "include-unnamed")

	return cmd
}
