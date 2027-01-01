package commands

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewTemplatesCmd creates the templates command for managing project and to-do list templates.
func NewTemplatesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "templates",
		Short: "Manage project and to-do list templates",
		Long: `Manage project templates and the account's to-do list template library.

Project templates create projects with predefined structure, tools, and content.
Library templates copy a reusable to-do list into an existing project.`,
		Annotations: map[string]string{"agent_notes": "Project construction and to-do list template copies are asynchronous. Poll construction or copy-status until status=completed. construct --start-date anchors the template's relative dates to the Sunday of that week; without it they anchor to the week of construction. A template whose anchor_kind is deadline counts back from its deadline: it needs --end-date (the deadline) and refuses --start-date. A template whose anchor_kind is start refuses --end-date. Copy grants referenced people project access only with --confirm-adding-people."},
	}

	cmd.AddCommand(
		newTemplatesListCmd(),
		newTemplatesShowCmd(),
		newTemplatesCreateCmd(),
		newTemplatesUpdateCmd(),
		newTemplatesDeleteCmd(),
		newTemplatesConstructCmd(),
		newTemplatesConstructionCmd(),
		newTemplatesLibraryCmd(),
		newTemplatesCopyCmd(),
		newTemplatesCopyStatusCmd(),
	)

	return cmd
}

func newTemplatesListCmd() *cobra.Command {
	var status string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List templates",
		Long:  "List all project templates.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTemplatesList(cmd, status)
		},
	}

	cmd.Flags().StringVar(&status, "status", "active", "Filter: active, archived, trashed")

	return cmd
}

func runTemplatesList(cmd *cobra.Command, status string) error {
	// Validate before the value reaches the request URL — only the lifecycle
	// filters the API understands are allowed.
	switch status {
	case "", "active", "archived", "trashed":
	default:
		return output.ErrUsage(
			fmt.Sprintf("unknown --status value %q (expected active, archived, or trashed)", status))
	}

	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	var templates []basecamp.Template

	// "" and "active" both list active templates (the API's default).
	var listOpts *basecamp.TemplateListOptions
	if status != "" && status != "active" {
		listOpts = &basecamp.TemplateListOptions{Status: status}
	}
	templatesResult, err := app.Account().Templates().List(cmd.Context(), listOpts)
	if err != nil {
		return convertSDKError(err)
	}
	templates = templatesResult.Templates

	// Strip status and updated_at — they're noise in list output
	type templateListItem struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		Description string    `json:"description"`
		CreatedAt   time.Time `json:"created_at"`
	}
	items := make([]templateListItem, len(templates))
	for i, t := range templates {
		items[i] = templateListItem{
			ID:          t.ID,
			Name:        t.Name,
			Description: t.Description,
			CreatedAt:   t.CreatedAt,
		}
	}

	return app.OK(items,
		output.WithSummary(fmt.Sprintf("%d templates", len(templates))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp templates show <id>",
				Description: "View template details",
			},
			output.Breadcrumb{
				Action:      "create",
				Cmd:         "basecamp templates create \"Name\"",
				Description: "Create new template",
			},
			output.Breadcrumb{
				Action:      "construct",
				Cmd:         "basecamp templates construct <id> --name \"Project Name\"",
				Description: "Create project from template",
			},
		),
	)
}

func newTemplatesLibraryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "library",
		Short: "List to-do list templates",
		Long:  "List the account's active to-do list templates.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			contextArgs := scope.args(app.Config.AccountID)

			library, err := app.Account().Templates().GetLibraryTodolists(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}

			display := make([]struct {
				ID    int64  `json:"id"`
				Title string `json:"title"`
			}, len(library.Todolists))
			for i, todolist := range library.Todolists {
				display[i].ID = todolist.ID
				display[i].Title = todolist.Title
			}

			return app.OK(library,
				output.WithDisplayData(display),
				output.WithSummary(fmt.Sprintf("%d active to-do list templates", len(library.Todolists))),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "copy",
						Cmd:         "basecamp templates copy <template-id> --in <project>" + contextArgs,
						Description: "Copy a template into a project",
					},
				),
			)
		},
	}
}

func newTemplatesCopyCmd() *cobra.Command {
	var project string
	var todoset string
	var confirmAddingPeople bool

	cmd := &cobra.Command{
		Use:   "copy <template_id>",
		Short: "Copy a to-do list template into a project",
		Long: `Start copying a to-do list template into a project's To-dos tool.

A project with no To-dos tool turned on gets one first, as adding it in
Basecamp would: its hidden To-dos tool comes back, or a new one is made. That
takes permission to edit the project.

The copy runs asynchronously. Use 'templates copy-status' with the returned
copy ID to check its progress. Referenced people receive project access only
when --confirm-adding-people is explicitly provided.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			templateID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid template ID")
			}
			if err := requireNumericID(todoset, "todoset ID"); err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			contextArgs := scope.args(app.Config.AccountID)

			resolvedProjectID, err := resolveProjectID(cmd, app, project)
			if err != nil {
				return err
			}
			if todoset != "" {
				if err := validateTemplateCopyTodoset(cmd, app, todoset, resolvedProjectID); err != nil {
					return err
				}
			}
			var added *basecamp.Tool
			resolvedTodosetID, err := ensureTodoset(cmd, app, &resolvedProjectID, todoset)
			if isNotFound(err) {
				if added, err = addMissingTodosTool(cmd, app, resolvedProjectID, err); err == nil {
					resolvedTodosetID = strconv.FormatInt(added.ID, 10)
				}
			}
			if err != nil {
				return err
			}
			destinationParentID, err := strconv.ParseInt(resolvedTodosetID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid todoset ID")
			}

			templateCopy, err := app.Account().Templates().CreateLibraryCopy(cmd.Context(), &basecamp.CreateTemplateLibraryCopyRequest{
				TemplateRecordingID:   templateID,
				DestinationParentID:   destinationParentID,
				AddingPeopleConfirmed: confirmAddingPeople,
			})
			if err != nil {
				err = templateCopyError(err, templateID, resolvedProjectID, resolvedTodosetID, contextArgs)
				if added != nil {
					return addedTodosToolError(err, added)
				}
				return err
			}

			respOpts := []output.ResponseOption{
				output.WithSummary(fmt.Sprintf("Started template copy #%d (%s)", templateCopy.ID, templateCopy.Status)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "status",
						Cmd:         fmt.Sprintf("basecamp templates copy-status %d%s", templateCopy.ID, contextArgs),
						Description: "Check copy status",
					},
				),
			}
			if added != nil {
				respOpts = append(respOpts, output.WithNotice(fmt.Sprintf(
					"The project had no To-dos tool turned on, so %q (#%d) was added", added.Title, added.ID)))
			}

			return app.OK(templateCopy, respOpts...)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID or name (alias for --project)")
	cmd.Flags().StringVar(&todoset, "todoset", "", "To-dos tool ID (auto-detected from project)")
	cmd.Flags().BoolVar(&confirmAddingPeople, "confirm-adding-people", false, "Grant referenced people access to the destination project")

	return cmd
}

// addMissingTodosTool turns on a To-dos tool in a project that has none on, and
// returns it. lookupErr is the failed search for one, handed back unless the
// project is there and it is only the tool that is missing. The tool is added
// untitled: Basecamp then brings back a lone hidden one before making another.
//
// Basecamp's copy endpoint can do this itself, given the ID of the project's
// dock, but its API gives that ID to nobody.
func addMissingTodosTool(cmd *cobra.Command, app *appctx.App, projectID string, lookupErr error) (*basecamp.Tool, error) {
	enabled, _, err := getDockTools(cmd.Context(), app, projectID, "todoset")
	if err != nil || len(enabled) != 0 {
		return nil, lookupErr
	}
	bucketID, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil {
		return nil, lookupErr
	}

	tool, err := app.Account().Tools().Create(cmd.Context(), bucketID, "Todoset", nil)
	if err != nil {
		converted := output.AsError(convertSDKError(err))
		return nil, &output.Error{
			Code:       converted.Code,
			Message:    fmt.Sprintf("Project %s has no To-dos tool turned on, and adding one failed: %s", projectID, converted.Message),
			Hint:       converted.Hint,
			HTTPStatus: converted.HTTPStatus,
			Retryable:  converted.Retryable,
			Cause:      err,
		}
	}
	return tool, nil
}

// addedTodosToolError says that a copy that failed still left the project with
// the To-dos tool added for it.
func addedTodosToolError(err error, added *basecamp.Tool) error {
	converted := *output.AsError(err)
	converted.Message = fmt.Sprintf("%s (the project had no To-dos tool turned on, so %q, #%d, was added and is still there)",
		converted.Message, added.Title, added.ID)
	return &converted
}

func validateTemplateCopyTodoset(cmd *cobra.Command, app *appctx.App, todosetID, projectID string) error {
	if err := validateTodosetOwnership(cmd, app, todosetID, projectID); err != nil {
		return err
	}

	enabled, all, err := getDockTools(cmd.Context(), app, projectID, "todoset")
	if err != nil {
		return err
	}
	todosetNum, err := strconv.ParseInt(todosetID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid todoset ID")
	}
	for _, tool := range enabled {
		if tool.ID == todosetNum {
			return nil
		}
	}
	for _, tool := range all {
		if tool.ID == todosetNum {
			return output.ErrUsage(fmt.Sprintf("--todoset %s is disabled for project %s", todosetID, projectID))
		}
	}
	return output.ErrUsage(fmt.Sprintf("--todoset %s is not a To-dos tool in project %s", todosetID, projectID))
}

func templateCopyError(err error, templateID int64, projectID, todosetID, contextArgs string) error {
	var confirmationErr *basecamp.PeopleConfirmationRequiredError
	if !errors.As(err, &confirmationErr) {
		return convertSDKError(err)
	}

	people := make([]string, 0, len(confirmationErr.People))
	for _, person := range confirmationErr.People {
		people = append(people, fmt.Sprintf("%s (#%d)", person.Name, person.ID))
	}

	rerun := fmt.Sprintf("basecamp templates copy %d --in %s --todoset %s%s --confirm-adding-people", templateID, projectID, todosetID, contextArgs)

	converted := output.AsError(err)
	return &output.Error{
		Code:       converted.Code,
		Message:    fmt.Sprintf("Adding referenced people requires confirmation: %s", strings.Join(people, ", ")),
		Hint:       "Review the people above, then rerun with explicit confirmation: " + rerun,
		HTTPStatus: converted.HTTPStatus,
		Retryable:  converted.Retryable,
		Cause:      err,
	}
}

func newTemplatesCopyStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "copy-status <copy_id>",
		Short: "Check a to-do list template copy",
		Long:  "Check whether a to-do list template copy is pending, processing, completed, or failed.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			copyID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid copy ID")
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			contextArgs := scope.args(app.Config.AccountID)

			templateCopy, err := app.Account().Templates().GetLibraryCopy(cmd.Context(), copyID)
			if err != nil {
				return convertSDKError(err)
			}

			summary, breadcrumbs := templateCopyStatusOutput(templateCopy, contextArgs)
			return app.OK(templateCopy,
				output.WithSummary(summary),
				output.WithBreadcrumbs(breadcrumbs...),
			)
		},
	}
}

func templateCopyStatusOutput(templateCopy *basecamp.TemplateLibraryCopy, contextArgs string) (string, []output.Breadcrumb) {
	switch templateCopy.Status {
	case "completed":
		if templateCopy.DestinationTodolist != nil {
			list := templateCopy.DestinationTodolist
			breadcrumbs := []output.Breadcrumb{
				{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp todolists show %d --in %d%s", list.ID, list.Bucket.ID, contextArgs),
					Description: "View copied to-do list",
				},
			}
			return fmt.Sprintf("Template copy complete: %s (to-do list #%d)", list.Name, list.ID), breadcrumbs
		}
		return fmt.Sprintf("Template copy #%d completed", templateCopy.ID), nil
	case "failed":
		return fmt.Sprintf("Template copy #%d failed", templateCopy.ID), []output.Breadcrumb{
			{
				Action:      "library",
				Cmd:         "basecamp templates library" + contextArgs,
				Description: "List available templates",
			},
		}
	case "pending", "processing":
		return fmt.Sprintf("Template copy #%d is %s", templateCopy.ID, templateCopy.Status), []output.Breadcrumb{
			{
				Action:      "poll",
				Cmd:         fmt.Sprintf("basecamp templates copy-status %d%s", templateCopy.ID, contextArgs),
				Description: "Check again",
			},
		}
	default:
		return fmt.Sprintf("Template copy #%d status: %s", templateCopy.ID, templateCopy.Status), nil
	}
}

func newTemplatesShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show template details",
		Long:  "Display detailed information about a template.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			templateID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid template ID")
			}

			template, err := app.Account().Templates().Get(cmd.Context(), templateID)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(template,
				output.WithSummary(template.Name),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "construct",
						Cmd:         fmt.Sprintf("basecamp templates construct %d --name \"Project Name\"", templateID),
						Description: "Create project from template",
					},
					output.Breadcrumb{
						Action:      "update",
						Cmd:         fmt.Sprintf("basecamp templates update %d --name \"New Name\"", templateID),
						Description: "Update template",
					},
					output.Breadcrumb{
						Action:      "list",
						Cmd:         "basecamp templates list",
						Description: "List all templates",
					},
				),
			)
		},
	}
}

func newTemplatesCreateCmd() *cobra.Command {
	var name string
	var description string

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new template",
		Long:  "Create a new project template.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Name from positional arg or flag
			if len(args) > 0 && name == "" {
				name = args[0]
			}

			// Show help when invoked with no arguments
			if name == "" {
				return missingArg(cmd, "<name>")
			}

			app := appctx.FromContext(cmd.Context())

			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			req := &basecamp.CreateTemplateRequest{
				Name:        name,
				Description: description,
			}

			template, err := app.Account().Templates().Create(cmd.Context(), req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(template,
				output.WithSummary(fmt.Sprintf("Created template #%d: %s", template.ID, name)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp templates show %d", template.ID),
						Description: "View template",
					},
					output.Breadcrumb{
						Action:      "construct",
						Cmd:         fmt.Sprintf("basecamp templates construct %d --name \"Project Name\"", template.ID),
						Description: "Create project from template",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Template name")
	cmd.Flags().StringVar(&description, "description", "", "Template description; use - to read from stdin")
	cmd.Flags().StringVar(&description, "desc", "", "Template description (alias)")

	allowDash(cmd, "flag:description", "flag:desc")

	return cmd
}

func newTemplatesUpdateCmd() *cobra.Command {
	var name string
	var description string

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a template",
		Long:  "Update an existing template's name or description.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if name == "" && description == "" {
				return noChanges(cmd)
			}

			templateID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid template ID")
			}

			// Syntactic checks first, then "-", then account and network.
			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// SDK requires name for update, fetch current if not provided
			updateName := name
			if updateName == "" {
				current, err := app.Account().Templates().Get(cmd.Context(), templateID)
				if err != nil {
					return convertSDKError(err)
				}
				updateName = current.Name
			}

			req := &basecamp.UpdateTemplateRequest{
				Name:        updateName,
				Description: description,
			}

			template, err := app.Account().Templates().Update(cmd.Context(), templateID, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(template,
				output.WithSummary(fmt.Sprintf("Updated template #%d", templateID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp templates show %d", templateID),
						Description: "View template",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "New name")
	cmd.Flags().StringVar(&description, "description", "", "New description; use - to read from stdin")
	cmd.Flags().StringVar(&description, "desc", "", "New description (alias)")

	allowDash(cmd, "flag:description", "flag:desc")

	return cmd
}

func newTemplatesDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete (trash) a template",
		Long:  "Move a template to trash.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			templateID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid template ID")
			}

			err = app.Account().Templates().Delete(cmd.Context(), templateID)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(map[string]any{"deleted": true},
				output.WithSummary(fmt.Sprintf("Trashed template #%d", templateID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "list",
						Cmd:         "basecamp templates list",
						Description: "List templates",
					},
					output.Breadcrumb{
						Action:      "trashed",
						Cmd:         "basecamp templates list --status trashed",
						Description: "View trashed templates",
					},
				),
			)
		},
	}
}

func newTemplatesConstructCmd() *cobra.Command {
	var projectName string
	var projectDesc string
	var endDate string
	var startDate string

	cmd := &cobra.Command{
		Use:   "construct <template_id>",
		Short: "Create project from template",
		Long: `Create a new project from a template.

This is an asynchronous operation. The command returns a construction ID
which can be polled via 'templates construction' until the status is "completed".

A template's dates count in weeks from its anchor week, and template weeks
start on a Sunday.

For a template that counts from its first week (anchor_kind "start"),
--start-date anchors the dates to the Sunday on or before the given date;
without it they anchor to the week the project is constructed. --end-date is
refused.

For a template that works toward a deadline (anchor_kind "deadline"),
--end-date is the deadline: it is required and --start-date is refused.
'templates show' tells which kind a template is.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if projectName == "" {
				return output.ErrUsage("--name is required (project name)")
			}

			templateID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid template ID")
			}

			var parsedEnd string
			if cmd.Flags().Changed("end-date") {
				parsedEnd = dateparse.Parse(endDate)
				if _, err := time.Parse("2006-01-02", parsedEnd); err != nil {
					return output.ErrUsage(fmt.Sprintf("Invalid end date: %q", endDate))
				}
			}

			var parsedStart string
			if cmd.Flags().Changed("start-date") {
				parsedStart = dateparse.Parse(startDate)
				if _, err := time.Parse("2006-01-02", parsedStart); err != nil {
					return output.ErrUsage(fmt.Sprintf("Invalid start date: %q", startDate))
				}
			}

			// Syntactic checks first, then "-", then account and network.
			projectDesc, err := resolveContentValue(cmd, projectDesc, -1, "--description")
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			construction, err := app.Account().Templates().CreateProject(cmd.Context(), templateID, projectName, projectDesc,
				&basecamp.CreateProjectOptions{EndDate: parsedEnd, StartDate: parsedStart})
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(construction,
				output.WithSummary(fmt.Sprintf("Started project construction #%d (%s)", construction.ID, construction.Status)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "status",
						Cmd:         fmt.Sprintf("basecamp templates construction %d %d", templateID, construction.ID),
						Description: "Check construction status",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&projectName, "name", "", "Project name (required)")
	cmd.Flags().StringVar(&projectDesc, "description", "", "Project description; use - to read from stdin")
	cmd.Flags().StringVar(&projectDesc, "desc", "", "Project description (alias)")
	cmd.Flags().StringVar(&startDate, "start-date", "", "Project start date (YYYY-MM-DD or natural, e.g. \"next monday\"); template dates anchor to the Sunday of that week. Refused by a deadline template")
	cmd.Flags().StringVar(&endDate, "end-date", "", "Project deadline (YYYY-MM-DD or natural, e.g. \"next friday\"); required by a deadline template, refused by a start template")
	_ = cmd.MarkFlagRequired("name")
	cmd.MarkFlagsMutuallyExclusive("end-date", "start-date")

	allowDash(cmd, "flag:description", "flag:desc")

	return cmd
}

func newTemplatesConstructionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "construction <template_id> <construction_id>",
		Short: "Check construction status",
		Long: `Check the status of a project construction.

Poll this endpoint until the status is "completed". When complete,
the response includes the newly created project.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			templateID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid template ID")
			}

			constructionID, err := strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid construction ID")
			}

			construction, err := app.Account().Templates().GetConstruction(cmd.Context(), templateID, constructionID)
			if err != nil {
				return convertSDKError(err)
			}

			var summary string
			var breadcrumbs []output.Breadcrumb

			if construction.Status == "completed" && construction.Project != nil {
				summary = fmt.Sprintf("Construction complete: %s (project #%d)", construction.Project.Name, construction.Project.ID)
				breadcrumbs = []output.Breadcrumb{
					{
						Action:      "project",
						Cmd:         fmt.Sprintf("basecamp projects show %d", construction.Project.ID),
						Description: "View created project",
					},
				}
			} else {
				summary = fmt.Sprintf("Construction status: %s", construction.Status)
				breadcrumbs = []output.Breadcrumb{
					{
						Action:      "poll",
						Cmd:         fmt.Sprintf("basecamp templates construction %d %d", templateID, constructionID),
						Description: "Check again",
					},
				}
			}

			return app.OK(construction,
				output.WithSummary(summary),
				output.WithBreadcrumbs(breadcrumbs...),
			)
		},
	}
}
