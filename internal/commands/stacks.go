package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/tui"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// NewStacksCmd creates the stacks command for the folders that group projects
// on the caller's Home. Basecamp's screens call them folders, but `folders` is
// already an alias of `files`, so the command takes the API's word.
func NewStacksCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stacks",
		Short: "Manage the folders that group projects on your Home",
		Long: `Manage stacks: the folders that group projects on your Home.

Stacks are yours alone. Filing a project into one changes nothing for anyone
else. For folders in a project's Docs & Files, see basecamp files.`,
		Annotations: map[string]string{
			"agent_notes": "Stacks are what Basecamp's Home calls folders; they are per-person, not project-scoped\n.data.bucket_ids holds the IDs of the projects in a stack; stacks show adds the projects themselves\nProjects are filed only when a stack is created: the API cannot add, remove or reorder them afterwards",
		},
	}

	cmd.AddCommand(
		newStacksListCmd(),
		newStacksShowCmd(),
		newStacksCreateCmd(),
		newStacksUpdateCmd(),
		newStacksDeleteCmd(),
	)

	return cmd
}

func newStacksListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List your stacks",
		Long:    "List your stacks in the order they appear on your Home.",
		Example: "  $ basecamp stacks list",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			stacks, err := app.Account().Folders().List(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}

			flags := scope.args(app.Config.AccountID)
			return app.OK(stacks,
				output.WithEntity("stack"),
				output.WithSummary(fmt.Sprintf("%d %s", len(stacks), pluralize(len(stacks), "stack", "stacks"))),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         "basecamp stacks show <id>" + flags,
						Description: "Show a stack and its projects",
					},
					output.Breadcrumb{
						Action:      "create",
						Cmd:         "basecamp stacks create <name> --projects <ids>" + flags,
						Description: "Group projects into a new stack",
					},
				),
			)
		},
	}
}

func newStacksShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "show <id|url>",
		Short:   "Show a stack and its projects",
		Long:    "Show one of your stacks with the projects grouped inside it.",
		Example: "  $ basecamp stacks show 789",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			stackID, err := stackIDArg(app, args[0])
			if err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			stack, err := app.Account().Folders().Get(cmd.Context(), stackID)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(stack,
				output.WithEntity("stack"),
				output.WithSummary(fmt.Sprintf("%s: %s", stack.Name, projectCount(stack))),
				output.WithBreadcrumbs(stackBreadcrumbs(stack.ID, scope.args(app.Config.AccountID))...),
			)
		},
	}
}

func newStacksCreateCmd() *cobra.Command {
	var projects []string

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Group projects into a new stack",
		Long: `Create a stack at the top of your Home and file projects into it.

A project already in another of your stacks moves to the new one. Filing an
all-access project you haven't joined joins you to it, so name one by its ID or
URL (basecamp projects directory lists them); names find only projects you are
on. If any project can't be filed, no stack is created.`,
		Annotations: map[string]string{
			"agent_notes": "--projects is the only way to file projects: a stack's projects can't be changed through the API once it exists",
		},
		Example: `  $ basecamp stacks create "Client work" --projects 123,456
  $ basecamp stacks create "Client work" --projects "Acme Site" --projects "Acme App"`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
				return missingArg(cmd, "<name>")
			}
			// Ignored, it would leave a stack without the project the caller named.
			if projectFlagChanged(cmd) {
				return output.ErrUsageHint("stacks create takes --projects, not --project or --in",
					"Name every project to file: --projects <id or name>,<id or name>")
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			projects, err := stackProjectArgs(app, projects)
			if err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			projectIDs, err := stackProjectIDs(cmd.Context(), app, projects)
			if err != nil {
				return err
			}

			stack, err := app.Account().Folders().Create(cmd.Context(), basecamp.CreateFolderRequest{
				Name:       args[0],
				ProjectIDs: projectIDs,
			})
			if err != nil {
				return stackCreateError(err, projectIDs)
			}

			return app.OK(stack,
				output.WithEntity("stack"),
				output.WithSummary(fmt.Sprintf("Created stack #%d: %s (%s)", stack.ID, stack.Name, projectCount(stack))),
				output.WithBreadcrumbs(stackBreadcrumbs(stack.ID, scope.args(app.Config.AccountID))...),
			)
		},
	}

	cmd.Flags().StringArrayVar(&projects, "projects", nil, "Projects to file into the stack, by ID, URL or name (comma-separated; repeatable)")

	return cmd
}

func newStacksUpdateCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "update <id|url> <name>",
		Short:   "Rename a stack",
		Long:    "Rename one of your stacks. The name is all that can be changed.",
		Example: `  $ basecamp stacks update 789 "Active clients"`,
		Args:    cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>")
			}
			if len(args) == 1 || strings.TrimSpace(args[1]) == "" {
				return missingArg(cmd, "<name>")
			}
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			stackID, err := stackIDArg(app, args[0])
			if err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			stack, err := app.Account().Folders().Update(cmd.Context(), stackID, args[1])
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(stack,
				output.WithEntity("stack"),
				output.WithSummary(fmt.Sprintf("Renamed stack #%d: %s", stack.ID, stack.Name)),
				output.WithBreadcrumbs(stackBreadcrumbs(stack.ID, scope.args(app.Config.AccountID))...),
			)
		},
	}
}

func newStacksDeleteCmd() *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "delete <id|url>",
		Short: "Delete a stack",
		Long: `Permanently delete one of your stacks. Its projects are not deleted, but
they lose the place it gave them on your Home; star one to pin it there again.

This cannot be undone, so it asks for confirmation; machine-output modes and
non-interactive sessions cannot answer one and need --force instead.`,
		Example: `  $ basecamp stacks delete 789
  $ basecamp stacks delete 789 --json --force`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			stackID, err := stackIDArg(app, args[0])
			if err != nil {
				return err
			}
			if err := ensureDeleteConfirmable(cmd, force); err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			if !force {
				confirmed, err := tui.ConfirmDangerous("Permanently delete this stack? Its projects are kept, but unpinned from your Home.")
				switch {
				case errors.Is(err, tui.ErrCanceled):
					return nil
				case err != nil:
					return fmt.Errorf("confirming the delete: %w", err)
				case !confirmed:
					return nil
				}
			}

			if err := app.Account().Folders().Delete(cmd.Context(), stackID); err != nil {
				return convertSDKError(err)
			}

			return app.OK(map[string]any{"id": stackID, "deleted": true},
				output.WithSummary(fmt.Sprintf("Deleted stack #%d", stackID)),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "list",
					Cmd:         "basecamp stacks list" + scope.args(app.Config.AccountID),
					Description: "List your stacks",
				}),
			)
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Skip confirmation prompt")

	return cmd
}

// stackIDArg reads a stack's ID, or its URL. Another thing's URL is refused
// rather than read for its number.
func stackIDArg(app *appctx.App, arg string) (int64, error) {
	raw := arg
	if urlarg.IsURL(arg) {
		parsed, err := stackURLArg(app, arg)
		if err != nil {
			return 0, err
		}
		if parsed.Type != "stacks" {
			return 0, output.ErrUsageHint(fmt.Sprintf("%q is not a stack's URL", arg),
				"basecamp stacks list shows your stacks and their IDs")
		}
		raw = parsed.RecordingID
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, output.ErrUsageHint(fmt.Sprintf("%q is not a stack ID or URL", arg),
			"basecamp stacks list shows your stacks and their IDs")
	}
	return id, nil
}

// stackURLArg reads a Basecamp URL, held to the account it names.
func stackURLArg(app *appctx.App, arg string) (*urlarg.Parsed, error) {
	parsed, err := urlarg.Resolve(arg)
	if err != nil {
		return nil, occurrenceUsage(err)
	}
	if err := timesheetURLAccount(app, arg, parsed.AccountID); err != nil {
		return nil, err
	}
	return parsed, nil
}

// stackProjectArgs splits --projects values into project IDs and names,
// reading the ID from a project's URL. A blank one is refused: dropped, the
// stack would be created without a project the caller meant to name, and
// nothing can add it later.
func stackProjectArgs(app *appctx.App, values []string) ([]string, error) {
	var projects []string
	for _, value := range values {
		for project := range strings.SplitSeq(value, ",") {
			project = strings.TrimSpace(project)
			if project == "" {
				return nil, output.ErrUsageHint("--projects has an empty value", "Use project IDs, URLs or names, separated by commas")
			}
			if urlarg.IsURL(project) {
				parsed, err := stackURLArg(app, project)
				if err != nil {
					return nil, err
				}
				if parsed.ProjectID == "" {
					return nil, output.ErrUsage(fmt.Sprintf("%q does not name a project", project))
				}
				project = parsed.ProjectID
			}
			projects = append(projects, project)
		}
	}
	return projects, nil
}

// stackProjectIDs resolves projects to IDs. Names match loosely and filing a
// project joins the caller to it, so a name finds only projects they are on.
func stackProjectIDs(ctx context.Context, app *appctx.App, projects []string) ([]int64, error) {
	var ids []int64
	for _, project := range projects {
		resolved, _, err := app.Names.ResolveProject(ctx, project)
		if err != nil {
			var outErr *output.Error
			if errors.As(err, &outErr) && outErr.Code == output.CodeNotFound && outErr.Hint == "" {
				outErr.Hint = "A project you haven't joined needs its ID or URL: basecamp projects directory"
			}
			return nil, err
		}
		id, err := strconv.ParseInt(resolved, 10, 64)
		if err != nil || id <= 0 {
			return nil, output.ErrUsage(fmt.Sprintf("invalid project ID %q", project))
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// stackCreateError explains the 404 Basecamp answers when any one project
// can't be filed, which names neither the project nor the reason.
func stackCreateError(err error, projectIDs []int64) error {
	converted := convertSDKError(err)
	var outErr *output.Error
	if len(projectIDs) > 0 && errors.As(converted, &outErr) && outErr.Code == output.CodeNotFound {
		outErr.Message = "No stack was created: at least one project can't be filed"
		outErr.Hint = "Each must be an active project you are on or can join: basecamp projects directory"
	}
	return converted
}

func projectCount(stack *basecamp.FolderWithProjects) string {
	return fmt.Sprintf("%d %s", len(stack.Projects), pluralize(len(stack.Projects), "project", "projects"))
}

func stackBreadcrumbs(id int64, flags string) []output.Breadcrumb {
	return []output.Breadcrumb{
		{
			Action:      "show",
			Cmd:         fmt.Sprintf("basecamp stacks show %d", id) + flags,
			Description: "Show the stack and its projects",
		},
		{
			Action:      "update",
			Cmd:         fmt.Sprintf("basecamp stacks update %d <name>", id) + flags,
			Description: "Rename the stack",
		},
		{
			Action:      "list",
			Cmd:         "basecamp stacks list" + flags,
			Description: "List your stacks",
		},
	}
}
