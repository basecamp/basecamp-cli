package commands

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewTodolistgroupsCmd creates the todolistgroups command group.
func NewTodolistgroupsCmd() *cobra.Command {
	var project string
	var todolist string

	cmd := &cobra.Command{
		Use:     "todolistgroups",
		Aliases: []string{"todolistgroup", "tlgroups", "tlgroup"},
		Short:   "Manage todolist groups",
		Long: `Manage todolist groups (folders for organizing todolists).

Todolist groups allow you to organize todolists into collapsible sections.`,
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.PersistentFlags().StringVarP(&todolist, "list", "l", "", "Todolist ID")

	cmd.AddCommand(
		newTodolistgroupsListCmd(&project, &todolist),
		newTodolistgroupsShowCmd(&project),
		newTodolistgroupsCreateCmd(&project, &todolist),
		newTodolistgroupsUpdateCmd(),
		newTodolistgroupsPositionCmd(&project),
		newTodolistgroupsUngroupCmd(&project, &todolist),
		newTodolistgroupsToListCmd(&project),
		newTodolistsCopyCmd(&project),
	)

	return cmd
}

func newTodolistgroupsListCmd(project, todolist *string) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List todolist groups",
		Long:  "List all groups in a todolist.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTodolistgroupsList(cmd, *project, *todolist)
		},
	}
}

func runTodolistgroupsList(cmd *cobra.Command, project, todolist string) error {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return fmt.Errorf("app not initialized")
	}

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Resolve project, with interactive fallback
	if project == "" {
		project = app.Flags.Project
	}
	if project == "" {
		project = app.Config.ProjectID
	}
	if project == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		project = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), project)
	if err != nil {
		return err
	}

	// Resolve todolist - fall back to config
	if todolist == "" {
		todolist = app.Flags.Todolist
	}
	if todolist == "" {
		if todolist, err = savedTodolist(cmd, app, &resolvedProjectID); err != nil {
			return err
		}
	}
	// Show help when invoked with no arguments
	if todolist == "" {
		return output.ErrUsage("--list is required")
	}

	resolvedTodolistID, err := resolveTodolistInTodoset(cmd, app, todolist, &resolvedProjectID, "")
	if err != nil {
		return err
	}

	// Parse IDs as int64
	todolistID, err := strconv.ParseInt(resolvedTodolistID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid todolist ID")
	}

	// Get groups via SDK
	groupsResult, err := app.Account().TodolistGroups().List(cmd.Context(), todolistID, nil)
	if err != nil {
		return convertSDKError(err)
	}
	groups := groupsResult.Groups

	return app.OK(groups,
		output.WithSummary(fmt.Sprintf("%d groups in todolist #%s", len(groups), todolist)),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp todolistgroups create \"name\" --list %s", todolist),
				Description: "Create group",
			},
			output.Breadcrumb{
				Action:      "todolist",
				Cmd:         fmt.Sprintf("basecamp todolists show %s --in %s", todolist, resolvedProjectID),
				Description: "View parent todolist",
			},
		),
	)
}

func newTodolistgroupsShowCmd(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show todolist group details",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			groupIDStr := args[0]

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Parse IDs as int64

			groupID, err := strconv.ParseInt(groupIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid group ID")
			}

			// Get group via SDK
			group, err := app.Account().TodolistGroups().Get(cmd.Context(), groupID)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(group,
				output.WithSummary(group.Name),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "update",
						Cmd:         fmt.Sprintf("basecamp todolistgroups update %s \"New Name\" --in %s", groupIDStr, resolvedProjectID),
						Description: "Rename group",
					},
				),
			)
		},
	}
}

func newTodolistgroupsCreateCmd(project, todolist *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a todolist group",
		Long:  "Create a new group in a todolist.",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no arguments
			if len(args) == 0 {
				return missingArg(cmd, "<name>")
			}

			name := args[0]

			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			// Resolve todolist - fall back to config
			todolistIDStr := *todolist
			if todolistIDStr == "" {
				todolistIDStr = app.Flags.Todolist
			}
			if todolistIDStr == "" && app.Config.TodolistID == "" {
				return output.ErrUsage("--list is required")
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			if todolistIDStr == "" {
				if todolistIDStr, err = savedTodolist(cmd, app, &resolvedProjectID); err != nil {
					return err
				}
				if todolistIDStr == "" { // forgotten along with its missing project
					return output.ErrUsage("--list is required")
				}
			}

			resolvedTodolistID, err := resolveTodolistInTodoset(cmd, app, todolistIDStr, &resolvedProjectID, "")
			if err != nil {
				return err
			}

			// Parse IDs as int64

			todolistID, err := strconv.ParseInt(resolvedTodolistID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid todolist ID")
			}

			// Build SDK request
			req := &basecamp.CreateTodolistGroupRequest{
				Name: name,
			}

			// Create group via SDK
			group, err := app.Account().TodolistGroups().Create(cmd.Context(), todolistID, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(group,
				output.WithSummary(fmt.Sprintf("Created group: %s", group.Name)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "group",
						Cmd:         fmt.Sprintf("basecamp todolistgroups show %d --in %s", group.ID, resolvedProjectID),
						Description: "View group",
					},
				),
			)
		},
	}

	return cmd
}

func newTodolistgroupsUpdateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "update <id> <name>",
		Aliases: []string{"rename"},
		Short:   "Update a todolist group",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no arguments
			if len(args) == 0 {
				return missingArg(cmd, "<id>")
			}

			// Show help when no name provided
			if len(args) < 2 {
				return missingArg(cmd, "<name>")
			}

			groupIDStr := args[0]
			name := args[1]

			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			groupID, err := strconv.ParseInt(groupIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid group ID")
			}

			// A group is a todolist server-side. Todolists().Update sends the
			// name alone and Basecamp keeps the rest; TodolistGroups().Replace
			// would clear the description.
			req := &basecamp.UpdateTodolistRequest{
				Name: name,
			}

			group, err := app.Account().Todolists().Update(cmd.Context(), groupID, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(group,
				output.WithSummary(fmt.Sprintf("Renamed to: %s", group.Name)),
			)
		},
	}

	return cmd
}

func newTodolistgroupsPositionCmd(project *string) *cobra.Command {
	var position int
	var dest todolistDestination

	cmd := &cobra.Command{
		Use:     "position <id>",
		Aliases: []string{"move"},
		Short:   "Move a group to a list in another project, or reorder it",
		Long: `Move a group (a list inside a to-do list), with its to-dos, into a to-do list
in any project as the web's Move… does; it stays a group there. Or reorder it
within its list (1 = top).

  basecamp todolistgroups move 456 --to-project "Marketing" --to-list "Launch"
  basecamp todolistgroups move 456 --to-list https://3.basecamp.com/0000001/buckets/2/todolists/321
  basecamp todolistgroups position 456 --position 1

A group takes on its list's visibility to clients. A group hidden from clients
is therefore refused when the list it goes into is visible to them, unless you
pass --visible-to-clients.

Given a top-level to-do list instead, it moves the list into a project's
To-dos (--to-project, --to-todoset), as todolists move does.`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			"agent_notes": "--to-project/--to-list move the group to another project (the web's Move…); --position reorders it within its list and cannot be combined with them. " +
				todolistFilingNotes + " The old id stops accepting changes, and reading it follows the move. --list, the group's own list, is refused here: name the destination with --to-list.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if destinationFlagChanged(cmd) {
				if err := rejectRepositionWithFiling(cmd, "--position"); err != nil {
					return err
				}
				return fileTodolist(cmd, basecamp.FilingMove, args[0], *project, dest, false)
			}
			if err := rejectVisibilityWithReposition(cmd); err != nil {
				return err
			}
			if position == 0 {
				return output.ErrUsage("--position is required (1-based)")
			}

			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			groupIDStr := args[0]

			groupID, err := strconv.ParseInt(groupIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid group ID")
			}

			// Reposition group via SDK
			err = app.Account().TodolistGroups().Reposition(cmd.Context(), groupID, position)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(map[string]any{"repositioned": true, "position": position},
				output.WithSummary(fmt.Sprintf("Group moved to position %d", position)),
			)
		},
	}

	cmd.Flags().IntVar(&position, "position", 0, "New position, 1-based (required)")
	cmd.Flags().IntVar(&position, "pos", 0, "New position (alias)")
	dest.addFlags(cmd, "Move")

	return guardFilingFlags(cmd)
}
