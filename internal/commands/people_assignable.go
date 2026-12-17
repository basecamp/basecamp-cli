package commands

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/completion"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newPeopleAssignableCmd() *cobra.Command {
	var projectID string
	var mentionable, groups, noAgents, noClients bool

	cmd := &cobra.Command{
		Use:   "assignable --in <project>",
		Short: "List who can be assigned or mentioned on a project",
		Long: `List the people who can be assigned work or @mentioned on a project: the
list behind Basecamp's assignee and mention pickers.

On a project open to everyone, or to all employees, it includes the people who
could join it and haven't yet. Reading it joins you to such a project if you
haven't joined it yourself.

--mentionable lists people to mention (a project template, where mentions
aren't allowed, has none). --groups adds the account's groups that have
someone among them. --no-agents leaves out agents, --no-clients clients.

  basecamp people assignable --in "Launch"
  basecamp people assignable --in 12345 --mentionable --groups`,
		Annotations: map[string]string{
			"agent_notes": "Each entry's type is person or group (groups only with --groups)\n" +
				"Reading this list joins you to a project open to you that you haven't joined\n" +
				"For the account-wide list of who can be assigned to-dos, see basecamp reports assignable",
		},
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}
			project, err := requireProject(cmd, projectID)
			if err != nil {
				return err
			}
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), project)
			if err != nil {
				return err
			}
			bucketID, err := strconv.ParseInt(resolvedProjectID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid project ID")
			}

			opts := &basecamp.ProjectAutocompletablesOptions{
				IncludeGroups: groups,
				ExcludeAgents: noAgents,
				Mentionable:   mentionable,
			}
			if noClients {
				opts.PeopleScope = "team_users"
			}

			choices, err := app.Account().People().ProjectAutocompletables(cmd.Context(), bucketID, opts)
			if err != nil {
				return convertSDKError(err)
			}

			label := "assignable"
			if mentionable {
				label = "mentionable"
			}

			return app.OK(choices,
				output.WithDisplayData(assignableRows(choices)),
				output.WithSummary(fmt.Sprintf("%d %s on the project", len(choices), label)),
				output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, output.Breadcrumb{
					Action:      "assign",
					Cmd:         fmt.Sprintf("basecamp assign <id> --to <person> --project %d", bucketID),
					Description: "Assign a to-do to one of them",
				})...),
			)
		},
	}

	cmd.Flags().StringVarP(&projectID, "project", "p", "", "Project to list people for (required)")
	cmd.Flags().StringVar(&projectID, "in", "", "Project to list people for (alias for --project)")
	cmd.Flags().BoolVar(&mentionable, "mentionable", false, "People to @mention rather than to assign")
	cmd.Flags().BoolVar(&groups, "groups", false, "Include the account's groups that have someone among them")
	cmd.Flags().BoolVar(&noAgents, "no-agents", false, "Leave out agents")
	cmd.Flags().BoolVar(&noClients, "no-clients", false, "Leave out clients")

	completer := completion.NewCompleter(nil)
	_ = cmd.RegisterFlagCompletionFunc("project", completer.ProjectNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("in", completer.ProjectNameCompletion())

	return cmd
}

// assignableRows are the picker's entries as rows. The picker names each
// entry by its value, not an id: a person's value is their person ID, which
// becomes the row's id so --ids-only prints the people to assign. A group's
// value is its members' IDs, comma-separated, so it carries no id; its value
// stays on the row.
func assignableRows(choices []basecamp.PingAutocompletable) []map[string]any {
	rows := make([]map[string]any, 0, len(choices))
	for _, choice := range choices {
		row := map[string]any{"name": choice.Name, "type": choice.Type}
		if choice.Type == "person" {
			var id json.Number
			if err := json.Unmarshal(choice.Value, &id); err == nil {
				row["id"] = id
			}
		} else {
			var value string
			if err := json.Unmarshal(choice.Value, &value); err == nil {
				row["value"] = value
			}
		}
		rows = append(rows, row)
	}
	return rows
}
