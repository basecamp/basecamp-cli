package commands

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newProjectsHomeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "home",
		Short: "Show your Home: starred and recent projects, and your folders",
		Long: `Show your Home as Basecamp lays it out: starred projects, then the ones
you visited recently, your folders, and the order of the top-level items.
To make or change folders, see basecamp stacks.`,
		Annotations: map[string]string{
			"agent_notes": ".data.projects are starred projects then recently visited ones; .data.stacks are your folders, each with bookmarked true when starred; .data.ordered_root_bucket_ids is the order of the top-level projects and folders",
		},
		Example: "  $ basecamp projects home",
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

			home, err := app.Account().Projects().Home(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(home,
				output.WithSummary(fmt.Sprintf("%d projects, %d folders", len(home.Projects), len(home.Stacks))),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "directory",
					Cmd:         "basecamp projects directory" + scope.args(app.Config.AccountID),
					Description: "Every project you can see or join",
				}),
			)
		},
	}
}

func newProjectsDirectoryCmd() *cobra.Command {
	var name string
	var inactive, includeInactive bool
	var limit, page int

	cmd := &cobra.Command{
		Use:   "directory",
		Short: "List every project you can see, including ones you can join",
		Long: `List the account's project directory: every project you can see,
including ones you are not on but could join.

--name keeps projects whose name contains the text. --inactive lists only
archived and trashed projects; --include-inactive adds them to the rest.`,
		Annotations: map[string]string{
			"agent_notes": "Unlike projects list, the directory includes projects you are not on: can_join is true on those. bookmarked is true on starred projects. --inactive wins over --include-inactive",
		},
		Example: `  $ basecamp projects directory --name launch
  $ basecamp projects directory --inactive`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			opts := &basecamp.ProjectDirectoryOptions{
				NameFilter:             name,
				ShowArchivedAndTrashed: includeInactive,
				Limit:                  limit,
				Page:                   page,
			}
			if inactive {
				opts.View = basecamp.ProjectDirectoryViewInactive
			}

			result, err := app.Account().Projects().Directory(cmd.Context(), opts)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(result.Projects,
				output.WithSummary(directorySummary(len(result.Projects), result.Meta)),
				output.WithNotice(directoryNotice(len(result.Projects), result.Meta)),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "show",
					Cmd:         "basecamp projects show <id>" + scope.args(app.Config.AccountID),
					Description: "Show a project",
				}),
			)
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Only projects whose name contains this text")
	cmd.Flags().BoolVar(&inactive, "inactive", false, "Only archived and trashed projects")
	cmd.Flags().BoolVar(&includeInactive, "include-inactive", false, "Include archived and trashed projects")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of projects to fetch (0 = all)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page")

	return cmd
}

// directorySummary counts the projects shown, against the directory's total
// where Basecamp sent one.
func directorySummary(shown int, meta basecamp.ListMeta) string {
	if meta.TotalCount > shown {
		return fmt.Sprintf("%d of %d projects", shown, meta.TotalCount)
	}
	return fmt.Sprintf("%d projects", shown)
}

// directoryNotice says when --page or --limit cut the directory short. The
// command has no --all: leaving both off reads every page.
func directoryNotice(shown int, meta basecamp.ListMeta) string {
	switch {
	case meta.TotalCount > shown:
		return fmt.Sprintf("Showing %d of %d projects (omit --page and --limit for the whole directory)", shown, meta.TotalCount)
	case meta.Truncated:
		return fmt.Sprintf("Showing %d projects; more remain (omit --page and --limit for the whole directory)", shown)
	default:
		return ""
	}
}
