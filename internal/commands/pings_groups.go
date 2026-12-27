package commands

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newPingsGroupsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "groups <person> <person>...",
		Short: "Find the group pings you already have with people",
		Long: `Find your active group pings that already hold everyone you name, so you
can pick one up instead of starting another. You are counted in whether or not
you name yourself.

"matches" are those groups, most recently updated first, at most ten.
"forkable" is true when a group of exactly these people already exists: that
is the one 'basecamp pings start' opens, and it is not among the matches.

Nothing matches when you name more than 20 people, or someone you can't ping.
People are names, email addresses or person IDs among the people you can ping
(see 'basecamp people pingable').`,
		Example: `  basecamp pings groups Jason Jane
  basecamp pings groups jane@example.com john@example.com`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			people, err := resolvePingPeople(cmd.Context(), app, args)
			if err != nil {
				return err
			}
			if len(people) < 2 {
				return output.ErrUsageHint("A group ping needs two or more other people",
					"A direct ping is always the one you have with that person: basecamp pings start <person>")
			}

			ids := make([]int64, 0, len(people))
			idArgs := make([]string, 0, len(people))
			for _, person := range people {
				ids = append(ids, person.ID)
				idArgs = append(idArgs, strconv.FormatInt(person.ID, 10))
			}

			result, err := app.Account().Pings().MatchingGroups(cmd.Context(), ids)
			if err != nil {
				return pingsError(err)
			}

			summary := fmt.Sprintf("%d group ping(s) with these people", len(result.Matches))
			if result.Forkable {
				summary += ", besides the one with exactly them"
			}

			var breadcrumbs []output.Breadcrumb
			if result.Forkable {
				breadcrumbs = append(breadcrumbs, output.Breadcrumb{
					Action:      "start",
					Cmd:         "basecamp pings start " + strings.Join(idArgs, " "),
					Description: "Open the group of exactly these people",
				})
			}
			if len(result.Matches) > 0 {
				breadcrumbs = append(breadcrumbs, output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp pings show %d", result.Matches[0].ID),
					Description: "View the most recent match",
				})
			}

			// The matches are the listing: --ids-only and --count read them,
			// not the wrapper, which carries no id and always counts as one.
			return app.OK(result,
				output.WithDisplayData(result.Matches),
				output.WithSummary(summary),
				output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, breadcrumbs...)...),
			)
		},
	}
}
