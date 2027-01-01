package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/completion"
	"github.com/basecamp/basecamp-cli/internal/hostutil"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// NewProjectsCmd creates the projects command group.
func NewProjectsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "projects",
		Aliases:     []string{"project"},
		Short:       "Manage projects",
		Long:        "Manage Basecamp projects.",
		Annotations: map[string]string{"agent_notes": "Project IDs appear in Basecamp URLs as the buckets segment: /buckets/<project_id>/...\nbasecamp config project sets the default project for the current repo\nCreating a project returns its ID — use it with basecamp config set project_id <id>"},
		Example: `  $ basecamp projects list
  $ basecamp projects list --status archived
  $ basecamp projects show 12345
  $ basecamp projects create "New project"`,
	}

	cmd.AddCommand(
		newProjectsListCmd(),
		newProjectsRecentCmd(),
		newProjectsShowCmd(),
		newProjectsCreateCmd(),
		newProjectsUpdateCmd(),
		newProjectsDeleteCmd(),
		newProjectsStarCmd(),
		newProjectsUnstarCmd(),
		newProjectsHomeCmd(),
		newProjectsDirectoryCmd(),
		newProjectsWallpaperCmd(),
		newProjectsLogoCmd(),
	)

	return cmd
}

func newProjectsListCmd() *cobra.Command {
	var status string
	var limit, page int
	var all bool
	var sortField string
	var reverse bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List projects",
		Long:  "List all accessible projects in the account.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runProjectsList(cmd, status, limit, page, all, sortField, reverse)
		},
	}

	cmd.Flags().StringVar(&status, "status", "", "Filter by status (active, archived, trashed)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of projects to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all projects (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")
	cmd.Flags().StringVar(&sortField, "sort", "", "Sort by field (title, created, updated)")
	cmd.Flags().BoolVar(&reverse, "reverse", false, "Reverse sort order")

	return cmd
}

func newProjectsRecentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "recent",
		Short: "List recently visited projects",
		Long:  "List the current user's recently visited projects, most recent visit first.\n\nBasecamp keeps the 50 most recent visits and returns only active projects\nyou can still access. The result is a single page, not all projects.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			projects, err := app.Account().Projects().ListRecent(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}
			return app.OK(projects,
				output.WithEntity("project"),
				output.WithSummary(fmt.Sprintf("%d recent projects", len(projects))),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "show",
					Cmd:         "basecamp projects show <id>" + scope.args(app.Config.AccountID),
					Description: "Show project details",
				}),
			)
		},
	}
}

func runProjectsList(cmd *cobra.Command, status string, limit, page int, all bool, sortField string, reverse bool) error {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return fmt.Errorf("app not initialized")
	}

	// Validate flag combinations
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}
	if sortField != "" {
		if err := validateSortField(sortField, []string{"title", "created", "updated"}); err != nil {
			return err
		}
	}

	// Resolve account if not configured (enables interactive prompt)
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	opts := &basecamp.ProjectListOptions{}
	if status != "" {
		opts.Status = basecamp.ProjectStatus(status)
	}

	// Apply pagination options
	if all {
		opts.Limit = 0 // SDK treats 0 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}

	result, err := app.Account().Projects().List(cmd.Context(), opts)
	if err != nil {
		return convertSDKError(err)
	}

	projects := result.Projects

	if sortField != "" {
		sortProjects(projects, sortField, reverse)
	} else if page == 0 && limit == 0 {
		// Default: sort alphabetically by name (API returns reverse_chronologically).
		// Only sort when we have the full result set — alphabetizing a partial
		// page would create a misleading view.
		sort.Slice(projects, func(i, j int) bool {
			return strings.ToLower(projects[i].Name) < strings.ToLower(projects[j].Name)
		})
		if reverse {
			slices.Reverse(projects)
		}
	}

	// Opportunistic cache refresh: update completion cache as a side-effect.
	// Only cache when listing all active projects (no filter/pagination), as filtered
	// results wouldn't be suitable for general-purpose completion.
	// Done synchronously to ensure write completes before process exits.
	if status == "" && page == 0 && (limit == 0 || all) {
		updateProjectsCache(projects, app.Config.CacheDir)
	}

	// Build summary with total count if available
	summary := fmt.Sprintf("%d projects", len(projects))
	if result.Meta.TotalCount > 0 && result.Meta.TotalCount != len(projects) {
		summary = fmt.Sprintf("%d of %d projects", len(projects), result.Meta.TotalCount)
	}

	respOpts := []output.ResponseOption{
		output.WithEntity("project"),
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp projects show <id>",
				Description: "Show project details",
			},
			output.Breadcrumb{
				Action:      "create",
				Cmd:         "basecamp projects create <name>",
				Description: "Create a new project",
			},
		),
	}

	// Add truncation notice if results were truncated (using API's total count)
	if notice := output.TruncationNoticeWithTotal(len(projects), result.Meta.TotalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(projects, respOpts...)
}

// updateProjectsCache updates the completion cache with fresh project data.
// Runs synchronously; errors are ignored (best-effort).
func updateProjectsCache(projects []basecamp.Project, cacheDir string) {
	store := completion.NewStore(cacheDir)
	cached := make([]completion.CachedProject, len(projects))
	for i, p := range projects {
		cached[i] = completion.CachedProject{
			ID:         p.ID,
			Name:       p.Name,
			Purpose:    string(p.Purpose),
			Bookmarked: p.Bookmarked,
			UpdatedAt:  p.UpdatedAt,
		}
	}
	_ = store.UpdateProjects(cached) // Ignore errors - this is best-effort
}

func newProjectsShowCmd() *cobra.Command {
	var all bool

	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show project details",
		Long:  "Display detailed information about a project including its dock (the set of enabled tools: message board, to-dos, schedule, etc.).\n\nBy default only enabled tools are shown. Use --all to include disabled tools.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			// Resolve account if not configured (enables interactive prompt)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			projectID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid project ID")
			}

			project, err := app.Account().Projects().Get(cmd.Context(), projectID)
			if err != nil {
				return convertSDKError(err)
			}

			if !all {
				project.Dock = filterEnabledDock(project.Dock)
			}

			return app.OK(project,
				output.WithEntity("project"),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "todos",
						Cmd:         fmt.Sprintf("basecamp todos list --project %d", projectID),
						Description: "List todos in this project",
					},
					output.Breadcrumb{
						Action:      "messages",
						Cmd:         fmt.Sprintf("basecamp messages list --project %d", projectID),
						Description: "List messages in this project",
					},
				),
			)
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "Show all dock tools including disabled")

	return cmd
}

// filterEnabledDock returns only the enabled dock items.
func filterEnabledDock(dock []basecamp.DockItem) []basecamp.DockItem {
	var enabled []basecamp.DockItem
	for _, item := range dock {
		if item.Enabled {
			enabled = append(enabled, item)
		}
	}
	return enabled
}

func newProjectsCreateCmd() *cobra.Command {
	var description string
	var settings projectSettings

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new project",
		Long: `Create a new Basecamp project.

A new project is invite-only unless --admissions opens it.

` + projectSettingsHelp,
		Annotations: projectSettingsAgentNotes(),
		Example: `  $ basecamp projects create "Website relaunch"
  $ basecamp projects create "Website relaunch" --admissions employee --color blue --timesheet on`,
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

			if err := settings.parse(cmd); err != nil {
				return err
			}

			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			// Resolve account if not configured (enables interactive prompt)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			req := &basecamp.CreateProjectRequest{
				Name:             name,
				Description:      description,
				Admissions:       basecamp.AdmissionsPolicy(settings.admissions),
				TimesheetEnabled: settings.timesheetEnabled,
			}
			if settings.calendarColor != nil {
				req.Color = *settings.calendarColor
			}

			project, err := app.Account().Projects().Create(cmd.Context(), req)
			if err != nil {
				return convertSDKError(err)
			}

			respOpts := []output.ResponseOption{
				output.WithEntity("project"),
				output.WithSummary(fmt.Sprintf("Created project: %s", name)),
			}
			if settings.timesheetIgnored(project) {
				respOpts = append(respOpts, output.WithDiagnostic("Project created, but "+timesheetIgnoredMessage))
			}

			return app.OK(project, respOpts...)
		},
	}

	cmd.Flags().StringVarP(&description, "description", "d", "", "Project description; use - to read from stdin")
	settings.addFlags(cmd)

	allowDash(cmd, "flag:description")

	return cmd
}

func newProjectsUpdateCmd() *cobra.Command {
	var name string
	var description string
	var settings projectSettings
	var startDate, endDate string

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a project",
		Long: `Update a project's name, description, dates and settings. Anything you don't
pass stays as it is, including who can join.

A project has both a start and an end date or neither. Pass one alone to move
it on a project that already has dates. The CLI can't remove them.

` + projectSettingsHelp + `

Only administrators and the person who created the project can change who can
join. Basecamp ignores --admissions from anyone else without saying so, so the
command fails when the change wasn't made and warns when it can't tell.`,
		Annotations: projectSettingsAgentNotes(),
		Example: `  $ basecamp projects update 12345 --name "New Name"
  $ basecamp projects update 12345 --description "New description"
  $ basecamp projects update 12345 --admissions invite
  $ basecamp projects update 12345 --color green --timesheet off
  $ basecamp projects update 12345 --start-date 2027-02-01 --end-date 2027-03-31`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			datesChanged := cmd.Flags().Changed("start-date") || cmd.Flags().Changed("end-date")
			if name == "" && description == "" && !settings.changed(cmd) && !datesChanged {
				return noChanges(cmd)
			}

			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			projectID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid project ID")
			}

			if err := settings.parse(cmd); err != nil {
				return err
			}
			dates, err := parseProjectDates(cmd, startDate, endDate)
			if err != nil {
				return err
			}

			// Syntactic checks first, then "-", then account and network.
			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			// Resolve account if not configured (enables interactive prompt)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// The SDK's update requires a name, a lone date needs the other one,
			// and whether an admissions change took shows against what was there.
			updateName := name
			var allAccessBefore *bool
			if name == "" || settings.admissions != "" || (dates != nil && (dates.StartDate == "" || dates.EndDate == "")) {
				current, err := app.Account().Projects().Get(cmd.Context(), projectID)
				if err != nil {
					return convertSDKError(err)
				}
				if name == "" {
					updateName = current.Name
				}
				allAccessBefore = current.AllAccess
				if err := completeProjectDates(dates, current); err != nil {
					return err
				}
			}

			req := &basecamp.UpdateProjectRequest{
				Name:               updateName,
				Description:        description,
				Admissions:         basecamp.AdmissionsPolicy(settings.admissions),
				ScheduleAttributes: dates,
				Color:              settings.calendarColor,
				TimesheetEnabled:   settings.timesheetEnabled,
			}

			project, err := app.Account().Projects().Update(cmd.Context(), projectID, req)
			if err != nil {
				return convertSDKError(err)
			}

			var warnings []string
			freshProject, err := app.Account().Projects().Get(cmd.Context(), projectID)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("Project updated, but fetching the latest project state failed: %v", err))
			} else {
				project = freshProject
			}

			// The update's own answer can predate the change, so only a fresh read
			// shows what Basecamp ignored.
			var allAccessAfter *bool
			if freshProject != nil {
				allAccessAfter = freshProject.AllAccess
				if settings.timesheetIgnored(freshProject) {
					warnings = append(warnings, "Project updated, but "+timesheetIgnoredMessage)
				}
			}
			if settings.admissions != "" {
				warning, err := checkAdmissionsChange(cmd.Context(), app, settings.admissions, allAccessBefore, allAccessAfter)
				if err != nil {
					ignored := output.AsError(err)
					rest := "Other changes in this update were saved"
					if len(warnings) > 0 {
						rest = strings.Join(warnings, ". ")
					}
					ignored.Hint += ". " + rest
					return ignored
				}
				if warning != "" {
					warnings = append(warnings, warning)
				}
			}

			respOpts := []output.ResponseOption{
				output.WithEntity("project"),
				output.WithSummary("Project updated"),
			}
			if len(warnings) > 0 {
				respOpts = append(respOpts, output.WithDiagnostic(strings.Join(warnings, ". ")))
			}

			return app.OK(project, respOpts...)
		},
	}

	cmd.Flags().StringVarP(&name, "name", "n", "", "New name")
	cmd.Flags().StringVarP(&description, "description", "d", "", "New description; use - to read from stdin")
	cmd.Flags().StringVar(&startDate, "start-date", "", "Project start date (YYYY-MM-DD or natural, e.g. \"next monday\")")
	cmd.Flags().StringVar(&endDate, "end-date", "", "Project end date (YYYY-MM-DD or natural, e.g. \"next friday\")")
	settings.addFlags(cmd)

	allowDash(cmd, "flag:description")

	return cmd
}

func newProjectsDeleteCmd() *cobra.Command {
	var permanent bool

	cmd := &cobra.Command{
		Use:     "delete <id>",
		Aliases: []string{"trash"},
		Short:   "Delete (trash) a project",
		Long: `Move a project to the trash. Can be restored later.

Some plans have no trash for projects: there, deleting one removes it for good.
The command refuses on such a plan unless you pass --permanent.

Only an administrator can see the plan. For anyone else the command archives
the project on its way to the trash, since Basecamp refuses to archive on the
plans that have no trash. Nothing is deleted if it does.`,
		Annotations: map[string]string{"agent_notes": "Pass --permanent only when the person has agreed to lose the project for good. " +
			"The plan's answer is limits.can_archive_and_trash_projects in basecamp accounts show."},
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			// Resolve account if not configured (enables interactive prompt)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			projectID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid project ID")
			}

			hasTrash, err := planHasProjectTrash(cmd.Context(), app)
			if err != nil && !permanent {
				if !planIsUnreadable(err, app.Config.BaseURL) {
					return convertSDKError(err)
				}
				return trashProjectByWayOfArchive(cmd.Context(), app, projectID)
			}
			if err == nil && !hasTrash && !permanent {
				return output.ErrUsageHint("This account's plan has no trash for projects, so deleting one removes it for good",
					"To delete it permanently anyway, add --permanent")
			}
			planKnown := err == nil

			if err := app.Account().Projects().Trash(cmd.Context(), projectID); err != nil {
				return convertSDKError(err)
			}

			if !planKnown {
				// A trashed project can still be read; one deleted for good can't.
				project, err := app.Account().Projects().Get(cmd.Context(), projectID)
				hasTrash = err == nil && project.Status == "trashed"
				planKnown = hasTrash || (err != nil && basecamp.AsError(err).Code == basecamp.CodeNotFound)
			}

			status, summary := "trashed", "Project moved to trash"
			if !hasTrash {
				status, summary = "deleted", "Project permanently deleted"
			}
			var opts []output.ResponseOption
			if !planKnown {
				status, summary = "unknown", "Project deleted"
				opts = append(opts, output.WithDiagnostic("Couldn't check whether the project went to the trash or is gone for good, which depends on the account's plan"))
			}
			opts = append(opts, output.WithSummary(summary))
			return app.OK(map[string]any{
				"id":     projectID,
				"status": status,
			}, opts...)
		},
	}

	cmd.Flags().BoolVar(&permanent, "permanent", false, "Delete it even if that is for good, because the plan has no trash for projects")
	return cmd
}

// trashProjectByWayOfArchive trashes a project when the plan can't be read.
// Basecamp refuses to archive a project on just the plans where trashing one
// deletes it for good, and asks the same permission for both, so a project it
// archives is safe to trash. Archiving first notifies nobody and changes
// nothing about what a restore brings back.
func trashProjectByWayOfArchive(ctx context.Context, app *appctx.App, projectID int64) error {
	projects := app.Account().Projects()
	project, err := projects.Get(ctx, projectID)
	if err != nil {
		return convertSDKError(err)
	}

	// Archiving a project in the trash would take it out of there.
	if project.Status != "trashed" {
		if err := projects.Archive(ctx, projectID); err != nil {
			failure := output.AsError(convertSDKError(err))
			if basecamp.AsError(err).Code == basecamp.CodeForbidden {
				failure.Message = "Nothing was deleted: Basecamp refused to archive the project first. Either the account's plan has no trash for projects, so deleting this one would be for good, or you aren't allowed to delete it"
				failure.Hint = "An administrator can see the plan. To delete the project even if that is for good, add --permanent"
			}
			return failure
		}
		if err := projects.Trash(ctx, projectID); err != nil {
			failure := output.AsError(convertSDKError(err))
			failure.Message = "The project was archived, on its way to the trash, but may not have got there: " + failure.Message
			failure.Hint = "Run the same command again to trash it, or open the project in Basecamp to restore it"
			return failure
		}
	}
	return app.OK(map[string]any{"id": projectID, "status": "trashed"}, output.WithSummary("Project moved to trash"))
}

// planHasProjectTrash reports whether deleting a project puts it in the trash,
// or an error when the account can't be read or doesn't say.
func planHasProjectTrash(ctx context.Context, app *appctx.App) (bool, error) {
	account, err := app.Account().Account().GetAccount(ctx)
	if err != nil {
		return false, err
	}
	if account.Limits.CanArchiveAndTrashProjects == nil {
		return false, errPlanUnstated
	}
	return *account.Limits.CanArchiveAndTrashProjects, nil
}

var errPlanUnstated = errors.New("the account doesn't say whether projects have a trash")

// planIsUnreadable reports whether asking for the plan again would fail the
// same way: the person isn't an administrator, the account leaves the limit
// out, or it is a self-hosted Basecamp, which answers 500. Any other failure
// may pass, so the command stops there with the project untouched.
func planIsUnreadable(err error, baseURL string) bool {
	if errors.Is(err, errPlanUnstated) {
		return true
	}
	status := basecamp.AsError(err).HTTPStatus
	return status == http.StatusForbidden ||
		status == http.StatusInternalServerError && !hostutil.IsHostedBasecamp(baseURL)
}

// projectImageFormats match the server's shared image validation, not the narrower web picker.
var projectImageFormats = []struct{ mime, name string }{
	{"image/png", "PNG"},
	{"image/jpeg", "JPEG"},
	{"image/gif", "GIF"},
	{"image/webp", "WebP"},
	{"image/avif", "AVIF"},
	{"image/heif", "HEIF"},
	{"image/heic", "HEIC"},
}

const maxWallpaperMB = 10

var wallpaperModes = []string{"fill", "tile"}

func wallpaperAgentNotes() map[string]string {
	return map[string]string{"agent_notes": "People and agents who can edit the project can change its wallpaper; others get 403\n.data.wallpaper is {url, mode}, absent when there is none; url requires authentication and redirects to the image"}
}

func newProjectsWallpaperCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "wallpaper",
		Short:       "Manage a project's wallpaper",
		Annotations: wallpaperAgentNotes(),
		Long: `Set, lay out, or remove a project's wallpaper.

The project comes from --project (or --in), then the configured default.
People and agents who can edit the project can change its wallpaper.`,
		Example: `  $ basecamp projects wallpaper set skyline.jpg --mode fill --project 12345
  $ basecamp projects wallpaper mode tile --project 12345
  $ basecamp projects wallpaper remove --project 12345`,
	}

	cmd.AddCommand(
		newProjectsWallpaperSetCmd(),
		newProjectsWallpaperModeCmd(),
		newProjectsWallpaperRemoveCmd(),
	)

	return cmd
}

func newProjectsWallpaperSetCmd() *cobra.Command {
	var mode string

	cmd := &cobra.Command{
		Use:         "set <file>",
		Annotations: wallpaperAgentNotes(),
		Short:       "Upload or replace a project's wallpaper",
		Long: fmt.Sprintf(`Upload or replace the project's wallpaper.

Accepts %s files up to %d MB.
--mode lays the image out (%s); without it the project keeps
its current mode.`, projectImageFormatNames(), maxWallpaperMB, strings.Join(wallpaperModes, " or ")),
		Example: "  $ basecamp projects wallpaper set skyline.jpg --mode fill --project 12345",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<file>")
			}
			if mode != "" {
				if err := validateWallpaperMode(mode); err != nil {
					return err
				}
			}
			path, contentType, err := projectImageFile(args[0], "wallpaper", maxWallpaperMB)
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			projectID, err := projectImageProjectID(cmd, app)
			if err != nil {
				return err
			}

			f, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			defer f.Close()

			filename := filepath.Base(path)
			opts := &basecamp.UpdateProjectWallpaperOptions{Mode: mode}
			if err := app.Account().Projects().UpdateWallpaper(cmd.Context(), projectID, f, filename, contentType, opts); err != nil {
				return convertSDKError(err)
			}

			summary := "Wallpaper set: " + filename
			if mode != "" {
				summary += " (" + mode + ")"
			}
			return respondWithProjectImage(cmd, app, projectID, scope, map[string]any{"id": projectID}, summary,
				output.Breadcrumb{
					Action:      "mode",
					Cmd:         fmt.Sprintf("basecamp projects wallpaper mode <fill|tile> --project %d", projectID),
					Description: "Change how the wallpaper is laid out",
				},
				output.Breadcrumb{
					Action:      "remove",
					Cmd:         fmt.Sprintf("basecamp projects wallpaper remove --project %d", projectID),
					Description: "Remove the wallpaper",
				},
			)
		},
	}

	cmd.Flags().StringVar(&mode, "mode", "", "Lay the image out: "+strings.Join(wallpaperModes, " or ")+" (default: keep the current mode)")
	_ = cmd.RegisterFlagCompletionFunc("mode", cobra.FixedCompletions(wallpaperModes, cobra.ShellCompDirectiveNoFileComp))

	return cmd
}

func newProjectsWallpaperModeCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "mode <fill|tile>",
		Annotations: wallpaperAgentNotes(),
		Short:       "Change how a project's wallpaper is laid out",
		Long: `Change how the project's wallpaper is laid out. fill scales one copy to
cover the page; tile repeats the image at its own size.

A project with no wallpaper keeps the mode for the next one uploaded.`,
		Example:   "  $ basecamp projects wallpaper mode tile --project 12345",
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: wallpaperModes,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<fill|tile>")
			}
			mode := args[0]
			if err := validateWallpaperMode(mode); err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			projectID, err := projectImageProjectID(cmd, app)
			if err != nil {
				return err
			}

			// The SDK's update requires a name, so send the current one back.
			current, err := app.Account().Projects().Get(cmd.Context(), projectID)
			if err != nil {
				return convertSDKError(err)
			}
			req := &basecamp.UpdateProjectRequest{Name: current.Name, WallpaperMode: mode}
			project, err := app.Account().Projects().Update(cmd.Context(), projectID, req)
			if err != nil {
				return convertSDKError(err)
			}

			return respondWithProjectImage(cmd, app, projectID, scope, project, "Wallpaper mode set to "+mode,
				output.Breadcrumb{
					Action:      "set",
					Cmd:         fmt.Sprintf("basecamp projects wallpaper set <file> --project %d", projectID),
					Description: "Upload a wallpaper",
				},
			)
		},
	}
}

func newProjectsWallpaperRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "remove",
		Annotations: wallpaperAgentNotes(),
		Short:       "Remove a project's wallpaper",
		Long:        "Remove the project's wallpaper. Removing it from a project that has none succeeds.",
		Example:     "  $ basecamp projects wallpaper remove --project 12345",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			projectID, err := projectImageProjectID(cmd, app)
			if err != nil {
				return err
			}

			if err := app.Account().Projects().RemoveWallpaper(cmd.Context(), projectID); err != nil {
				return convertSDKError(err)
			}

			return respondWithProjectImage(cmd, app, projectID, scope, map[string]any{"id": projectID}, "Wallpaper removed",
				output.Breadcrumb{
					Action:      "set",
					Cmd:         fmt.Sprintf("basecamp projects wallpaper set <file> --project %d", projectID),
					Description: "Upload a new wallpaper",
				},
			)
		},
	}
}

const maxLogoMB = 5

func logoAgentNotes() map[string]string {
	return map[string]string{"agent_notes": "People and agents who can edit the project can change its logo; others get 403, and a project the caller cannot see gets 404\n.data.logo is {url}, absent when there is none; url requires authentication and redirects to the image"}
}

func newProjectsLogoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "logo",
		Short:       "Manage a project's logo",
		Annotations: logoAgentNotes(),
		Long: `Set or remove a project's logo, the image shown beside its name.

The project comes from --project (or --in), then the configured default.
People and agents who can edit the project can change its logo.`,
		Example: `  $ basecamp projects logo set brand.png --project 12345
  $ basecamp projects logo remove --project 12345`,
	}

	cmd.AddCommand(
		newProjectsLogoSetCmd(),
		newProjectsLogoRemoveCmd(),
	)

	return cmd
}

func newProjectsLogoSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "set <file>",
		Annotations: logoAgentNotes(),
		Short:       "Upload or replace a project's logo",
		Long: fmt.Sprintf(`Upload or replace the project's logo.

Accepts %s files up to %d MB.`, projectImageFormatNames(), maxLogoMB),
		Example: "  $ basecamp projects logo set brand.png --project 12345",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<file>")
			}
			path, contentType, err := projectImageFile(args[0], "logo", maxLogoMB)
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			projectID, err := projectImageProjectID(cmd, app)
			if err != nil {
				return err
			}

			f, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			defer f.Close()

			filename := filepath.Base(path)
			if err := app.Account().Projects().UpdateLogo(cmd.Context(), projectID, f, filename, contentType); err != nil {
				return convertSDKError(err)
			}

			return respondWithProjectImage(cmd, app, projectID, scope, map[string]any{"id": projectID}, "Logo set: "+filename,
				output.Breadcrumb{
					Action:      "remove",
					Cmd:         fmt.Sprintf("basecamp projects logo remove --project %d", projectID),
					Description: "Remove the logo",
				},
			)
		},
	}
}

func newProjectsLogoRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "remove",
		Annotations: logoAgentNotes(),
		Short:       "Remove a project's logo",
		Long:        "Remove the project's logo. Removing it from a project that has none succeeds.",
		Example:     "  $ basecamp projects logo remove --project 12345",
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			scope := newFollowUpScope(app)
			projectID, err := projectImageProjectID(cmd, app)
			if err != nil {
				return err
			}

			if err := app.Account().Projects().RemoveLogo(cmd.Context(), projectID); err != nil {
				return convertSDKError(err)
			}

			return respondWithProjectImage(cmd, app, projectID, scope, map[string]any{"id": projectID}, "Logo removed",
				output.Breadcrumb{
					Action:      "set",
					Cmd:         fmt.Sprintf("basecamp projects logo set <file> --project %d", projectID),
					Description: "Upload a new logo",
				},
			)
		},
	}
}

// projectImageFile checks the size and MIME hint before uploading. The server's
// shared image validations remain authoritative.
func projectImageFile(arg, kind string, maxMB int) (path, contentType string, err error) {
	path = richtext.NormalizeDragPath(arg)
	if err := richtext.ValidateFile(path); err != nil {
		return "", "", fmt.Errorf("%s: %w", arg, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", arg, err)
	}
	name := filepath.Base(path)
	if info.Size() > int64(maxMB)<<20 {
		return "", "", output.ErrUsage(fmt.Sprintf("%s exceeds maximum %s size of %d MB", name, kind, maxMB))
	}
	contentType = richtext.DetectMIME(path)
	for _, f := range projectImageFormats {
		if f.mime == contentType {
			return path, contentType, nil
		}
	}
	return "", "", output.ErrUsage(fmt.Sprintf("%s: unsupported image type %s (use %s)", name, contentType, projectImageFormatNames()))
}

// projectImageFormatNames lists the accepted formats for help and validation errors.
func projectImageFormatNames() string {
	names := make([]string, len(projectImageFormats))
	for i, f := range projectImageFormats {
		names[i] = f.name
	}
	return strings.Join(names[:len(names)-1], ", ") + ", or " + names[len(names)-1]
}

func validateWallpaperMode(mode string) error {
	if slices.Contains(wallpaperModes, mode) {
		return nil
	}
	return output.ErrUsageHint(fmt.Sprintf("unknown wallpaper mode %q", mode), "Use "+strings.Join(wallpaperModes, " or "))
}

func projectImageProjectID(cmd *cobra.Command, app *appctx.App) (int64, error) {
	if err := ensureAccount(cmd, app); err != nil {
		return 0, err
	}
	resolved, err := resolveProjectID(cmd, app, "")
	if err != nil {
		return 0, err
	}
	projectID, err := strconv.ParseInt(resolved, 10, 64)
	if err != nil {
		return 0, output.ErrUsage("Invalid project ID")
	}
	return projectID, nil
}

// respondWithProjectImage answers with the project as it now stands, so the
// output carries its wallpaper and logo. The change has already happened, so a
// failed read falls back to what the caller has, with a diagnostic, rather
// than failing the command.
func respondWithProjectImage(cmd *cobra.Command, app *appctx.App, projectID int64, scope followUpScope, fallback any, summary string, crumbs ...output.Breadcrumb) error {
	crumbs = append([]output.Breadcrumb{{
		Action:      "show",
		Cmd:         fmt.Sprintf("basecamp projects show %d", projectID),
		Description: "View the project",
	}}, crumbs...)
	scopeArgs := scope.args(app.Config.AccountID)
	for i := range crumbs {
		crumbs[i].Cmd += scopeArgs
	}
	opts := []output.ResponseOption{
		output.WithEntity("project"),
		output.WithSummary(summary),
		output.WithBreadcrumbs(crumbs...),
	}
	data := fallback
	project, err := app.Account().Projects().Get(cmd.Context(), projectID)
	if err != nil {
		opts = append(opts, output.WithDiagnostic(fmt.Sprintf("%s, but fetching the latest project state failed: %v", summary, err)))
	} else {
		data = project
	}
	return app.OK(data, opts...)
}

// convertSDKError converts SDK errors to output errors for consistent CLI error handling.
func convertSDKError(err error) error {
	if err == nil {
		return nil
	}

	// A gate that queued and gave up says which limit, how long, and what to do
	if gateErr := output.AsGateError(err); gateErr != nil {
		return gateErr
	}

	// Handle resilience sentinel errors (use errors.Is for wrapped errors)
	if errors.Is(err, basecamp.ErrRateLimited) {
		return &output.Error{
			Code:      basecamp.CodeRateLimit,
			Message:   "Rate limit exceeded",
			Hint:      "Too many requests. Please wait before trying again.",
			Retryable: true,
		}
	}
	if errors.Is(err, basecamp.ErrCircuitOpen) {
		return &output.Error{
			Code:      basecamp.CodeAPI,
			Message:   "Service temporarily unavailable",
			Hint:      "The circuit breaker is open due to recent failures. Please wait before trying again.",
			Retryable: true,
		}
	}
	if errors.Is(err, basecamp.ErrBulkheadFull) {
		return &output.Error{
			Code:      basecamp.CodeRateLimit,
			Message:   "Too many concurrent requests",
			Hint:      "Maximum concurrent operations reached. Please wait for other operations to complete.",
			Retryable: true,
		}
	}

	// A stale --content-version: before the generic arm, which would report
	// it as a bare 409 and lose what the caller must do next.
	var conflict *basecamp.ContentVersionConflictError
	if errors.As(err, &conflict) {
		return contentVersionConflictError(conflict, "", "")
	}

	// Handle structured SDK errors
	var sdkErr *basecamp.Error
	if errors.As(err, &sdkErr) {
		return output.WithAuthHint(&output.Error{
			Code:       sdkErr.Code,
			Message:    sdkErr.Message,
			Hint:       sdkErr.Hint,
			HTTPStatus: sdkErr.HTTPStatus,
			Retryable:  sdkErr.Retryable,
			Cause:      sdkErr,
		})
	}
	return err
}

// contentVersionFlag returns the --content-version value to send: "" when the
// flag was not given, so the update goes through unchecked. A flag given empty
// is refused rather than sent as no version, since whoever passed it meant the
// update to be checked.
//
// The value is only ever the caller's. Never fill it from a read the command
// makes itself: a version read just to be sent always matches, and the update
// then overwrites the edit it should have stopped at (basecamp-sdk SPEC §6).
func contentVersionFlag(cmd *cobra.Command, value string) (string, error) {
	if !cmd.Flags().Changed("content-version") {
		return "", nil
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", output.ErrUsageHint("--content-version cannot be empty",
			"Pass the content_version from the read your change is based on, or leave the flag off")
	}
	return value, nil
}

// editGuardFlags checks the two ways a text change says what it may replace:
// --content-version, the read it is built on, or --overwrite, whatever is
// there now. It returns whether either was given; giving both is refused.
func editGuardFlags(cmd *cobra.Command) (bool, error) {
	versioned := cmd.Flags().Changed("content-version")
	overwrite, _ := cmd.Flags().GetBool("overwrite")
	if versioned && overwrite {
		return false, output.ErrUsageHint("--content-version and --overwrite cannot be used together",
			"--content-version refuses the update if someone edited it since your read; --overwrite replaces it regardless. Pick one")
	}
	return versioned || overwrite, nil
}

// editGuardError refuses a text change that gave neither --content-version nor
// --overwrite. Without one, the update would silently replace an edit someone
// saved after the caller read the record, so the caller has to say which they
// mean. readCmd is the command that reads the record and its content_version.
func editGuardError(noun, readCmd string) error {
	return output.ErrUsageHint(
		fmt.Sprintf("Changing a %s's text needs --content-version or --overwrite", noun),
		fmt.Sprintf("Pass --content-version with the content_version of the read your new text is built from (%s). "+
			"If you read it earlier, use that read's version, not a new one: Basecamp then refuses the update "+
			"if someone edited the %s since. Pass --overwrite only to replace it whatever it says now", readCmd, noun),
	)
}

// convertUpdateError is convertSDKError for a message, document or comment update, whose
// content version conflict can name the record and the command that reads it
// again.
func convertUpdateError(err error, noun, readCmd string) error {
	var conflict *basecamp.ContentVersionConflictError
	if errors.As(err, &conflict) {
		return contentVersionConflictError(conflict, noun, readCmd)
	}
	return convertSDKError(err)
}

// contentVersionConflictError reports an update whose --content-version is
// older than what Basecamp holds: nothing was saved. It is not retryable, and
// the remedy is a new read and a reapplied change, never the same request
// again. output.Error has no field for structured detail, so the version
// Basecamp holds now goes in the message.
func contentVersionConflictError(conflict *basecamp.ContentVersionConflictError, noun, readCmd string) *output.Error {
	subject := "It"
	if noun != "" {
		subject = "The " + noun
	}
	hint := "Read it again"
	if readCmd != "" {
		hint += " (" + readCmd + ")"
	}
	hint += ", reapply your change to what it holds now, and pass that read's content_version with --content-version. Do not resend the same change."
	code, status := basecamp.CodeAPI, 409
	if conflict.Err != nil {
		code, status = conflict.Err.Code, conflict.Err.HTTPStatus
	}
	return &output.Error{
		Code:       code,
		Message:    fmt.Sprintf("%s was edited since the read whose content_version was sent, so nothing was saved (Basecamp now holds content_version %s)", subject, conflict.ContentVersion),
		Hint:       hint,
		HTTPStatus: status,
		Retryable:  false,
		Cause:      conflict,
	}
}
