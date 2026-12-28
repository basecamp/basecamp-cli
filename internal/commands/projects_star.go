package commands

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func starAgentNotes() map[string]string {
	return map[string]string{"agent_notes": "A star pins the project to the top of the caller's own Home; it changes nothing for anyone else\nStarring a starred project, or unstarring one without a star, succeeds\nAn account that cannot pin projects answers 403\nProject JSON carries starred (true/false), so projects show tells whether it is starred"}
}

func newProjectsStarCmd() *cobra.Command {
	return newProjectsStarToggleCmd(true)
}

func newProjectsUnstarCmd() *cobra.Command {
	return newProjectsStarToggleCmd(false)
}

// newProjectsStarToggleCmd builds projects star and projects unstar: the
// same project argument and answer, opposite calls.
func newProjectsStarToggleCmd(star bool) *cobra.Command {
	use, short, long, summary := "star", "Star a project", "Star a project, pinning it to the top of your Home.", "Project starred"
	undo, undoDescription := "unstar", "Remove the star"
	if !star {
		use, short, long, summary = "unstar", "Remove a project's star", "Remove your star from a project, unpinning it from your Home.", "Project unstarred"
		undo, undoDescription = "star", "Star it again"
	}

	return &cobra.Command{
		Use:         use + " <id>",
		Short:       short,
		Long:        long,
		Annotations: starAgentNotes(),
		Example:     fmt.Sprintf("  $ basecamp projects %s 12345", use),
		Args:        cobra.ExactArgs(1),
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
			if err != nil {
				return output.ErrUsage("Invalid project ID")
			}

			projects := app.Account().Projects()
			call := projects.Unstar
			if star {
				call = projects.Star
			}
			if err := call(cmd.Context(), projectID); err != nil {
				return convertSDKError(err)
			}

			return app.OK(map[string]any{
				"id":      projectID,
				"starred": star,
			},
				output.WithSummary(summary),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      undo,
					Cmd:         fmt.Sprintf("basecamp projects %s %d", undo, projectID) + scope.args(app.Config.AccountID),
					Description: undoDescription,
				}),
			)
		},
	}
}
