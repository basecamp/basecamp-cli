package commands

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newProjectsJoinCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "join <id>",
		Short: "Join a project open to you",
		Long: `Join a project you can see in the directory but aren't on yet, as opening
it in Basecamp and joining does. The project's admission policy decides who may
join: a project that doesn't admit you, or doesn't exist, is not found.

Joining a project you are already on changes nothing and succeeds, with
"already_joined": true.`,
		Annotations: map[string]string{"agent_notes": "Find joinable projects with basecamp projects directory\n" +
			"Joining a project you're already on succeeds with already_joined: true\n" +
			"A project whose admission policy doesn't admit you answers not found"},
		Example: "  $ basecamp projects join 12345",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			projectID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || projectID <= 0 {
				return output.ErrUsage("Invalid project ID")
			}

			alreadyJoined := false
			if err := app.Account().Projects().Join(cmd.Context(), projectID); err != nil {
				// Basecamp answers someone already on the project with a 302
				// to it, and the SDK never follows a write's redirect.
				var apiErr *basecamp.Error
				if !errors.As(err, &apiErr) || apiErr.HTTPStatus != http.StatusFound {
					return convertSDKError(err)
				}
				alreadyJoined = true
			}

			summary := "Joined the project"
			if alreadyJoined {
				summary = "Already on the project"
			}

			return app.OK(map[string]any{
				"id":             projectID,
				"joined":         true,
				"already_joined": alreadyJoined,
			},
				output.WithSummary(summary),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp projects show %d", projectID) + scope.args(app.Config.AccountID),
					Description: "View the project",
				}),
			)
		},
	}
}
