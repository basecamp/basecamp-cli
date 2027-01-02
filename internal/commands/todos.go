package commands

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/completion"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/exposure"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// todosListFlags holds the flags for the todos list command.
type todosListFlags struct {
	project     string
	allProjects bool
	todolist    string
	todoset     string
	assignees   []string
	due         string
	status      string
	completed   bool
	overdue     bool
	unassigned  bool
	noDueDate   bool
	limit       int
	page        int
	all         bool
	sortField   string
	reverse     bool
}

// NewTodosCmd creates the todos command group.
func NewTodosCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "todos",
		Short:       "Manage todos",
		Long:        "List, show, create, and manage Basecamp todos.",
		Annotations: map[string]string{"agent_notes": "basecamp todos complete accepts multiple IDs: basecamp todos complete 1 2 3\nbasecamp todos list without a project lists every project's todos; --all-projects forces that over a configured default\n--assignee works in both scopes but differently: account-wide (--all-projects, or no project in scope) it is a server-side filter; inside a project it is applied client-side. --due is account-wide only\n@mentions work in --description on create and update: prefer [@Name](mention:SGID) for zero API calls, or [@Name](person:ID) for one lookup; @Name/@First Last/@First.Last for fuzzy matching\nRepeating todos: --repeat \"every friday\" and --repeat-until on create and update, --no-repeat on update; show reports it as repetition_schedule. Other updates keep the repeat"},
	}

	cmd.AddCommand(
		newTodosListCmd(),
		newTodosShowCmd(),
		newTodosCreateCmd(),
		newTodosUpdateCmd(),
		newTodosCompleteCmd(),
		newTodosUncompleteCmd(),
		newTodosSweepCmd(),
		newTodosPositionCmd(),
		newTodosCopyCmd(),
		newRecordableTrashCmd("todo"),
		newRecordableArchiveCmd("todo"),
		newRecordableRestoreCmd("todo"),
	)

	return cmd
}

func newTodosListCmd() *cobra.Command {
	var flags todosListFlags

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List todos",
		Long: `List todos in a project or todolist.

With no project in scope, todos are listed across every project you can see.
--all-projects forces that listing over a configured default project, and
--unassigned/--no-due-date select account-wide filters that have no
project-scoped equivalent.

--assignee is repeatable and matches a todo assigned to any of the named
people. Account-wide it is a server-side filter; within a project the API has
no assignee parameter, so it is applied client-side over an unlimited fetch —
same results, very different cost. Assignees on nested steps are not
considered.

--due (with, without, overdue) filters the account-wide listing only, and
cannot be combined with --overdue or --no-due-date, which each select their own
listing on that same axis. --assignee cannot be combined with --unassigned:
nothing can match both.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTodosList(cmd, flags)
		},
	}

	// Note: can't use -a for assignee since it conflicts with global -a for account
	cmd.Flags().StringVar(&flags.project, "in", "", "Project ID or name")
	cmd.Flags().BoolVar(&flags.allProjects, "all-projects", false, "List todos across every project (overrides a configured project)")
	cmd.Flags().StringVarP(&flags.todolist, "list", "l", "", "Todolist ID")
	cmd.Flags().StringVarP(&flags.todoset, "todoset", "t", "", "Todoset ID (for projects with multiple todosets)")
	// Repeatable, and account-wide it is a real server-side filter. Widening
	// from StringVar changes the .surface type line, which reads as a removal —
	// acknowledged in .surface-breaking.
	cmd.Flags().StringArrayVar(&flags.assignees, "assignee", nil, "Filter by assignee (repeatable; account-wide it is server-side)")
	cmd.Flags().StringVar(&flags.due, "due", "", "Filter by due date: with, without, overdue (account-wide only)")
	cmd.Flags().StringVarP(&flags.status, "status", "s", "", "Filter by status (completed, incomplete, archived, trashed)")
	cmd.Flags().BoolVar(&flags.completed, "completed", false, "Show completed todos (shorthand for --status completed)")
	cmd.Flags().BoolVar(&flags.overdue, "overdue", false, "Filter overdue todos")
	cmd.Flags().BoolVar(&flags.unassigned, "unassigned", false, "Unassigned todos (across all projects only)")
	cmd.Flags().BoolVar(&flags.noDueDate, "no-due-date", false, "Todos with no due date (across all projects only)")
	cmd.Flags().IntVarP(&flags.limit, "limit", "n", 0, "Maximum number of todos to fetch (0 = default 100)")
	cmd.Flags().BoolVar(&flags.all, "all", false, "Fetch all todos (no limit)")
	cmd.Flags().IntVar(&flags.page, "page", 0, "Fetch a single page (use --all for everything)")
	cmd.Flags().StringVar(&flags.sortField, "sort", "", "Sort by field (title, created, updated, position, due)")
	cmd.Flags().BoolVar(&flags.reverse, "reverse", false, "Reverse sort order")

	// Register tab completion for flags
	completer := completion.NewCompleter(nil)
	_ = cmd.RegisterFlagCompletionFunc("in", completer.ProjectNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("assignee", completer.PeopleNameCompletion())

	return cmd
}

func runTodosList(cmd *cobra.Command, flags todosListFlags) error {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return fmt.Errorf("app not initialized")
	}

	// Validate the flag combinations that hold under either scope.
	if flags.completed && flags.status != "" {
		return output.ErrUsage("--completed and --status are mutually exclusive")
	}
	if flags.completed {
		flags.status = "completed"
	}
	if flags.all && flags.limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if flags.page > 0 && (flags.all || flags.limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if flags.sortField != "" {
		if err := validateSortField(flags.sortField, []string{"title", "created", "updated", "position", "due"}); err != nil {
			return err
		}
	}

	// Scope- and account-independent filter validation: an explicitly empty
	// --due/--assignee, and an unknown --due token. Before ensureAccount, so a
	// usage error that needs no account does not demand one.
	if err := validateTaskFilterValues(cmd, flags.due, flags.assignees); err != nil {
		return err
	}

	// Pick the scope before validating against it: the account-wide endpoints
	// take any positive page, while the project path only permits page 1.
	if flags.allProjects && (flags.project != "" || app.Flags.Project != "") {
		return output.ErrUsageHint(
			"--all-projects cannot be combined with a project (--in/--project)",
			"Drop one: --all-projects lists every project, --in lists one.")
	}
	accountWide := flags.allProjects || !projectKnown(app, flags.project)

	// Resolve account (enables interactive prompt if needed)
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	if accountWide {
		return listTodosAcrossProjects(cmd, app, flags)
	}

	// Project scope from here down.
	if flags.unassigned {
		return output.ErrUsageHint(
			"--unassigned lists across all projects and has no project-scoped equivalent",
			"Drop the project to list unassigned todos across every project")
	}
	if flags.noDueDate {
		return output.ErrUsageHint(
			"--no-due-date lists across all projects and has no project-scoped equivalent",
			"Drop the project to list todos with no due date across every project")
	}
	if flags.page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}

	sdkStatus, sdkCompleted, err := resolveStatusFilter(flags.status)
	if err != nil {
		return err
	}

	// --due is a parameter on the account-wide aggregates only; the
	// project-scoped listing has no equivalent, so it is refused rather than
	// dropped.
	if flags.due != "" {
		return output.ErrUsageHint(
			"--due filters the account-wide listing only",
			"Drop --project/--in to filter across all projects, or use --overdue within this one")
	}

	// Use project from flag, global flag, or config. One of the three is set —
	// otherwise the account-wide branch above answered the listing, so there is
	// nothing left to prompt for.
	project := flags.project
	if project == "" {
		project = app.Flags.Project
	}
	if project == "" {
		project = app.Config.ProjectID
	}

	// Resolve project name to ID
	resolvedProject, _, err := app.Names.ResolveProject(cmd.Context(), project)
	if err != nil {
		return err
	}
	project = resolvedProject

	// Use todolist from flag or config
	todolist := flags.todolist
	if todolist == "" {
		todolist = app.Flags.Todolist
	}
	if todolist == "" {
		if todolist, err = savedTodolist(cmd, app, &project); err != nil {
			return err
		}
	}

	// If todolist is specified, list todos in that list
	if todolist != "" {
		return listTodosInList(cmd, app, project, todolist, flags.assignees, sdkStatus, sdkCompleted, flags.limit, flags.all, flags.sortField, flags.reverse)
	}

	// --page is not meaningful when aggregating across todolists
	// Each todolist has its own pages; there's no single "page 2" for all todos
	if flags.page > 0 {
		return output.ErrUsage("--page is only meaningful when listing a single todolist (--list); use --limit to cap results instead")
	}

	// Otherwise, get all todos from project's todoset
	return listAllTodos(cmd, app, project, flags.todoset, flags.assignees, sdkStatus, sdkCompleted, flags.overdue, flags.limit, flags.all, flags.sortField, flags.reverse)
}

// todosAccountWideFilter names the account-wide todo aggregate a listing maps
// onto. Each is a distinct endpoint, so exactly one can be selected per run.
type todosAccountWideFilter int

const (
	todosFilterOpen todosAccountWideFilter = iota
	todosFilterCompleted
	todosFilterUnassigned
	todosFilterNoDueDate
	todosFilterOverdue
)

// listTodosAcrossProjects answers `todos list` from the account-wide aggregates
// when no project is in scope, or when --all-projects overrides a configured
// one. Flags that only mean something inside one project are rejected here
// rather than quietly dropped.
func listTodosAcrossProjects(cmd *cobra.Command, app *appctx.App, flags todosListFlags) error {
	if err := rejectProjectScopedTodosFlags(app, flags); err != nil {
		return err
	}

	filter, err := selectAccountWideTodosFilter(flags)
	if err != nil {
		return err
	}

	if err := validateAccountWideTaskFilters(flags.assignees, flags.due, flags.unassigned,
		flags.overdue, flags.noDueDate, "todos"); err != nil {
		return err
	}

	if flags.limit < 0 {
		return output.ErrUsage("--limit cannot be negative")
	}
	if flags.reverse && flags.sortField == "" {
		return output.ErrUsage("--reverse requires --sort")
	}

	if filter == todosFilterOverdue {
		return listOverdueTodosAcrossProjects(cmd, app, flags)
	}

	// An explicit --page 0 means "unset" to Cobra but "every page" to the API;
	// --all is the spelling for that.
	if cmd.Flags().Changed("page") && flags.page < 1 {
		return output.ErrUsage("--page must be 1 or greater; use --all to fetch every page")
	}
	// The endpoints take an int32 page. Clamping a larger value would serve a
	// page the user did not ask for, so say it is out of range instead.
	if flags.page > math.MaxInt32 {
		return output.ErrUsage("--page is out of range")
	}
	if flags.sortField != "" {
		return output.ErrUsageHint(
			"--sort is not supported when listing across all projects (results are grouped by project)",
			fmt.Sprintf("Sort within one project: basecamp todos list --in <project> --sort %s", flags.sortField))
	}

	return listGroupedTodosAcrossProjects(cmd, app, flags, filter)
}

// rejectProjectScopedTodosFlags returns a usage error for each flag that names
// something inside a single project. A configured todolist is treated the same
// way a configured project is: --all-projects overrides it, but without that
// the user never said to ignore it, and silently dropping it would hand back a
// listing they did not ask for.
func rejectProjectScopedTodosFlags(app *appctx.App, flags todosListFlags) error {
	switch {
	case flags.todolist != "":
		return output.ErrUsageHint(
			"--list names a todolist inside one project, which has no meaning across all projects",
			fmt.Sprintf("List that todolist: basecamp todos list --in <project> --list %s", flags.todolist))
	case app.Flags.Todolist != "":
		return output.ErrUsageHint(
			"--todolist names a todolist inside one project, which has no meaning across all projects",
			"Drop --todolist to list todos across every project")
	case app.Config.TodolistID != "" && !flags.allProjects:
		return output.ErrUsageHint(
			"a default todolist is configured, which has no meaning across all projects",
			"Pass --all-projects to ignore it, or clear it with: basecamp config unset todolist_id")
	case flags.todoset != "":
		return output.ErrUsageHint(
			"--todoset names a todoset inside one project, which has no meaning across all projects",
			fmt.Sprintf("List that todoset: basecamp todos list --in <project> --todoset %s", flags.todoset))
	}
	return nil
}

// selectAccountWideTodosFilter maps the endpoint selectors onto the aggregate
// they pick. The selectors are mutually exclusive — no endpoint combines two.
func selectAccountWideTodosFilter(flags todosListFlags) (todosAccountWideFilter, error) {
	completedSpelling := "--status completed"
	if flags.completed {
		completedSpelling = "--completed"
	}

	switch flags.status {
	case "", "incomplete", "completed":
	case "archived", "trashed":
		return todosFilterOpen, output.ErrUsageHint(
			fmt.Sprintf("--status %s has no account-wide equivalent", flags.status),
			fmt.Sprintf("List them in one project: basecamp todos list --in <project> --status %s", flags.status))
	default:
		return todosFilterOpen, output.ErrUsage(
			fmt.Sprintf("unknown --status value %q (expected completed, incomplete, archived, or trashed)", flags.status))
	}

	selectors := []struct {
		name     string
		selected bool
		filter   todosAccountWideFilter
	}{
		{completedSpelling, flags.status == "completed", todosFilterCompleted},
		{"--unassigned", flags.unassigned, todosFilterUnassigned},
		{"--no-due-date", flags.noDueDate, todosFilterNoDueDate},
		{"--overdue", flags.overdue, todosFilterOverdue},
	}

	filter := todosFilterOpen
	chosen := ""
	for _, s := range selectors {
		if !s.selected {
			continue
		}
		if chosen != "" {
			return todosFilterOpen, output.ErrUsage(
				fmt.Sprintf("%s and %s are mutually exclusive (each selects a different listing)", chosen, s.name))
		}
		chosen, filter = s.name, s.filter
	}

	return filter, nil
}

// listGroupedTodosAcrossProjects fetches one of the paginated aggregates, whose
// payload is nested by project.
func listGroupedTodosAcrossProjects(cmd *cobra.Command, app *appctx.App, flags todosListFlags, filter todosAccountWideFilter) error {
	// Server-side here, unlike the project-scoped path: these become
	// assignee_ids[] and due= on the request, so the server narrows the listing
	// before it is paginated. That does not fix the request count — the bounded
	// walk's cap counts items, so a narrower result can take an extra page to
	// fill it. See the note on accountWideTaskFilters.
	taskFilters, err := accountWideTaskFilters(cmd.Context(), app, flags.assignees, flags.due)
	if err != nil {
		return err
	}

	limit := flags.limit
	if limit == 0 {
		limit = accountWideDefaultLimit
	}

	var groups []basecamp.BucketTodosGroup
	capped := false
	truncated := false

	if flags.all || flags.page > 0 {
		sdkPage, err := accountWidePage(flags.page, flags.all)
		if err != nil {
			return err
		}
		page, err := fetchAccountWideTodoGroups(cmd.Context(), app, filter, sdkPage, taskFilters)
		if err != nil {
			return convertSDKError(err)
		}
		groups = page.Groups
		truncated = page.Meta.Truncated
	} else {
		collected, more, err := collectAccountWideTodoGroups(cmd.Context(), app, filter, limit, taskFilters)
		if err != nil {
			return convertSDKError(err)
		}
		groups, capped = truncateAccountWideTodoGroups(collected, limit), more
	}

	// Meta.TotalCount counts project groups rather than todos, so the item
	// total and its notice are computed here instead of from the SDK's meta.
	count := countAccountWideTodos(groups)

	// --json and --agent keep the grouping the SDK returned; every other
	// consumer gets flat rows. Nested groups have no id and no title of their
	// own, so a renderer handed them produces unreadable cells, and --ids and
	// --count read right past the todos to count projects.
	respOpts := []output.ResponseOption{
		output.WithDisplayData(flattenAccountWideTodos(groups)),
		output.WithSummary(fmt.Sprintf("%d todos across %d projects", count, len(groups))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp todos show <id>",
				Description: "Show todo details",
			},
			output.Breadcrumb{
				Action:      "list",
				Cmd:         "basecamp todos list --in <project>",
				Description: "List one project's todos",
			},
		),
	}
	switch {
	case capped:
		respOpts = append(respOpts, output.WithNotice(fmt.Sprintf(
			"Showing the first %d todos; more may exist (use --all for every page, or --limit to raise the cap)", count)))
	case truncated:
		// The SDK stopped following pages before the listing ran out. Saying
		// nothing would present a partial result as a complete one.
		respOpts = append(respOpts, output.WithNotice("More pages are available; results were truncated"))
	}

	return app.OK(groups, respOpts...)
}

// listOverdueTodosAcrossProjects fetches the overdue aggregate, which is a flat
// oldest-due-first array rather than a paginated, project-grouped listing.
func listOverdueTodosAcrossProjects(cmd *cobra.Command, app *appctx.App, flags todosListFlags) error {
	if cmd.Flags().Changed("page") {
		return output.ErrUsageHint(
			"--page is not supported with --overdue (the overdue listing is not paginated)",
			"Cap the results instead: basecamp todos list --overdue --limit <n>")
	}
	if flags.sortField == "position" {
		return output.ErrUsage("--sort position requires --list (position is per-todolist)")
	}

	taskFilters, err := accountWideTaskFilters(cmd.Context(), app, flags.assignees, flags.due)
	if err != nil {
		return err
	}

	todos, err := app.Account().Everything().OverdueTodos(cmd.Context(), taskFilters)
	if err != nil {
		return convertSDKError(err)
	}
	total := len(todos)

	// Sort before truncating — truncating first would sort only the survivors.
	if flags.sortField != "" {
		sortTodos(todos, flags.sortField, flags.reverse)
	}

	// The endpoint is unpaginated, so the complete array is already in hand and
	// --all costs nothing beyond skipping the cap. --limit trims locally.
	limit := flags.limit
	if limit == 0 {
		limit = accountWideDefaultLimit
	}
	if !flags.all && len(todos) > limit {
		todos = todos[:limit]
	}

	// No WithEntity here: the todo schema renders a task list, which has no
	// column for a project, and the cards arrive from every project. Flat rows
	// carrying the bucket name are what makes an account-wide overdue listing
	// attributable — the generic renderers skip a nested bucket by name.
	respOpts := []output.ResponseOption{
		output.WithDisplayData(flattenOverdueTodos(todos)),
		output.WithSummary(fmt.Sprintf("%d overdue todos across all projects", len(todos))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp todos show <id>",
				Description: "Show todo details",
			},
			output.Breadcrumb{
				Action:      "complete",
				Cmd:         "basecamp todos complete <id>",
				Description: "Complete a todo",
			},
		),
	}
	if total > len(todos) {
		respOpts = append(respOpts, output.WithNotice(fmt.Sprintf(
			"Showing %d of %d overdue todos (use --all for the complete list, or --limit to raise the cap)",
			len(todos), total)))
	}

	return app.OK(todos, respOpts...)
}

// collectAccountWideTodoGroups walks positive pages until it has collected the
// requested number of todos, which is cheaper than fetching every page only to
// truncate. The second return reports that collection stopped at the cap rather
// than at the end of the listing.
func collectAccountWideTodoGroups(ctx context.Context, app *appctx.App, filter todosAccountWideFilter, limit int, taskFilters *basecamp.EverythingTaskFilters) ([]basecamp.BucketTodosGroup, bool, error) {
	groups, capped, _, err := accountWideCollect(
		func(page int32) ([]basecamp.BucketTodosGroup, basecamp.ListMeta, error) {
			result, err := fetchAccountWideTodoGroups(ctx, app, filter, page, taskFilters)
			if err != nil {
				return nil, basecamp.ListMeta{}, err
			}
			return result.Groups, result.Meta, nil
		},
		countAccountWideTodos,
		limit,
	)
	return groups, capped, err
}

// fetchAccountWideTodoGroups calls the aggregate the filter selects. Page 0
// follows the Link header across every page.
func fetchAccountWideTodoGroups(ctx context.Context, app *appctx.App, filter todosAccountWideFilter, page int32, taskFilters *basecamp.EverythingTaskFilters) (*basecamp.BucketTodosGroupsPage, error) {
	everything := app.Account().Everything()
	switch filter {
	case todosFilterCompleted:
		return everything.CompletedTodos(ctx, page, taskFilters)
	case todosFilterUnassigned:
		return everything.UnassignedTodos(ctx, page, taskFilters)
	case todosFilterNoDueDate:
		return everything.NoDueDateTodos(ctx, page, taskFilters)
	default:
		return everything.OpenTodos(ctx, page, taskFilters)
	}
}

// truncateAccountWideTodoGroups caps a grouped listing at limit todos. The cap
// counts todos rather than groups — truncating groups would drop whole projects
// from the listing.
func truncateAccountWideTodoGroups(groups []basecamp.BucketTodosGroup, limit int) []basecamp.BucketTodosGroup {
	kept := make([]basecamp.BucketTodosGroup, 0, len(groups))
	remaining := limit

	for _, group := range groups {
		if remaining <= 0 {
			break
		}
		if len(group.Todos) > remaining {
			group.Todos = group.Todos[:remaining]
		}
		remaining -= len(group.Todos)
		kept = append(kept, group)
	}

	return kept
}

// countAccountWideTodos totals the todos inside a grouped listing.
func countAccountWideTodos(groups []basecamp.BucketTodosGroup) int {
	count := 0
	for _, group := range groups {
		count += len(group.Todos)
	}
	return count
}

// flattenAccountWideTodos turns the project-grouped payload into flat rows for
// styled output, which renders nested groups as unreadable cells. Machine
// formats keep the grouping.
// flattenOverdueTodos builds display rows for the flat overdue aggregate, which
// returns todos from every project rather than groups.
func flattenOverdueTodos(todos []basecamp.Todo) []map[string]any {
	rows := make([]map[string]any, 0, len(todos))
	for _, todo := range todos {
		status := "incomplete"
		if todo.Completed {
			status = "completed"
		}
		row := map[string]any{
			"id":     todo.ID,
			"title":  todo.Title,
			"status": status,
			"due":    todo.DueOn,
		}
		if todo.Bucket != nil {
			row["project"] = todo.Bucket.Name
		}
		rows = append(rows, row)
	}
	return rows
}

func flattenAccountWideTodos(groups []basecamp.BucketTodosGroup) []map[string]any {
	rows := make([]map[string]any, 0, countAccountWideTodos(groups))
	for _, group := range groups {
		for _, todo := range group.Todos {
			status := "incomplete"
			if todo.Completed {
				status = "completed"
			}
			rows = append(rows, map[string]any{
				"project": group.Bucket.Name,
				"id":      todo.ID,
				"title":   todo.Title,
				"status":  status,
				"due":     todo.DueOn,
			})
		}
	}
	return rows
}

// resolveStatusFilter maps the user-facing --status value to the SDK's
// (Status, Completed) pair. Status is lifecycle-only ("archived", "trashed",
// or empty); Completed handles the completion filter. The empty/"incomplete"
// case lets the SDK apply its API default (incomplete todos only).
func resolveStatusFilter(status string) (sdkStatus string, completed bool, err error) {
	switch status {
	case "", "incomplete":
		// API default: incomplete only.
	case "completed":
		completed = true
	case "archived", "trashed":
		sdkStatus = status
	default:
		return "", false, output.ErrUsage(
			fmt.Sprintf("unknown --status value %q (expected completed, incomplete, archived, or trashed)", status))
	}
	return sdkStatus, completed, nil
}

// fetchTodosIncludingGroups fetches all todos from a todolist, including
// those nested inside todolist groups. Groups and direct todos share the
// same position space; this function merges them by position so the output
// order matches the Basecamp UI.
//
// totalCount is the total number of matching todos before any limit cap:
// for the no-groups path it is the server-reported Meta.TotalCount; for the
// groups path it is the full flattened count (since we fetch everything for
// correct position merge).
//
// limit controls pagination: -1 fetches all, 0 uses SDK default, positive
// values cap results. In the no-groups path the limit is passed directly to
// the SDK. In the groups path all todos are fetched for position-correct
// merge, then capped to limit before returning (0 defaults to 100).
//
// When failOnGroupError is true, any error fetching groups or their todos is
// fatal. When false, group errors are silently skipped (suitable for cross-list
// aggregation where partial results are acceptable).
func fetchTodosIncludingGroups(ctx context.Context, app *appctx.App, todolistID int64, status string, completed bool, limit int, failOnGroupError bool) (todos []basecamp.Todo, totalCount int, err error) {
	groupsResult, groupsErr := app.Account().TodolistGroups().List(ctx, todolistID, nil)
	if groupsErr != nil {
		if failOnGroupError {
			return nil, 0, groupsErr
		}
		// Fall through — treat as zero groups.
		groupsResult = nil
	}

	hasGroups := groupsResult != nil && len(groupsResult.Groups) > 0

	if !hasGroups {
		// No groups — straightforward fetch with caller's limit.
		opts := &basecamp.TodoListOptions{}
		if status != "" {
			opts.Status = status
		}
		if completed {
			opts.Completed = true
		}
		if limit != 0 {
			opts.Limit = limit
		}
		directResult, err := app.Account().Todos().List(ctx, todolistID, opts)
		if err != nil {
			return nil, 0, err
		}
		return directResult.Todos, directResult.Meta.TotalCount, nil
	}

	// Groups present — fetch everything (Limit: -1) for correct
	// position-ordered merge, then cap to limit before returning.
	directOpts := &basecamp.TodoListOptions{Limit: -1}
	if status != "" {
		directOpts.Status = status
	}
	if completed {
		directOpts.Completed = true
	}
	directResult, err := app.Account().Todos().List(ctx, todolistID, directOpts)
	if err != nil {
		return nil, 0, err
	}

	type positioned struct {
		position int
		todos    []basecamp.Todo
	}

	var items []positioned
	for i := range directResult.Todos {
		t := directResult.Todos[i]
		items = append(items, positioned{position: t.Position, todos: []basecamp.Todo{t}})
	}

	groupOpts := &basecamp.TodoListOptions{Limit: -1}
	if status != "" {
		groupOpts.Status = status
	}
	if completed {
		groupOpts.Completed = true
	}
	for _, g := range groupsResult.Groups {
		groupTodos, err := app.Account().Todos().List(ctx, g.ID, groupOpts)
		if err != nil {
			if failOnGroupError {
				return nil, 0, err
			}
			continue
		}
		items = append(items, positioned{position: g.Position, todos: groupTodos.Todos})
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].position < items[j].position
	})

	var result []basecamp.Todo
	for _, item := range items {
		result = append(result, item.todos...)
	}

	totalCount = len(result)
	if limit == 0 {
		// No explicit limit and not --all: apply the same default cap (100)
		// that the SDK uses for the no-groups path.
		limit = 100
	}
	if limit > 0 && len(result) > limit {
		result = result[:limit]
	}

	return result, totalCount, nil
}

func listTodosInList(cmd *cobra.Command, app *appctx.App, project, todolist string, assignees []string, sdkStatus string, sdkCompleted bool, limit int, all bool, sortField string, reverse bool) error {
	resolvedTodolist, err := resolveTodolistInTodoset(cmd, app, todolist, &project, "")
	if err != nil {
		return err
	}

	todolistID, err := strconv.ParseInt(resolvedTodolist, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid todolist ID")
	}

	// --page 1 is the only valid value (runTodosList rejects 2+) and is the
	// SDK default, so it's always a no-op — no special handling needed.

	// Determine the SDK limit to pass through. fetchTodosIncludingGroups
	// uses this for the no-groups fast path and for cross-list aggregation.
	// When assignee filtering is active, fetch all so client-side filtering
	// doesn't miss matches beyond the default cap.
	sdkLimit := 0 // SDK default
	if all || len(assignees) > 0 {
		sdkLimit = -1
	} else if limit > 0 {
		sdkLimit = limit
	}

	todos, totalCount, err := fetchTodosIncludingGroups(cmd.Context(), app, todolistID, sdkStatus, sdkCompleted, sdkLimit, true)
	if err != nil {
		return convertSDKError(err)
	}

	// Project-scoped --assignee is a client-side filter: this endpoint has no
	// server-side assignee parameter, which is why the fetch above is unlimited
	// whenever one is set. Account-wide the same flag is a real assignee_ids[]
	// query parameter — same spelling, very different cost.
	if len(assignees) > 0 {
		assigneeIDs, err := resolveAssigneeFilterIDs(cmd.Context(), app, assignees)
		if err != nil {
			return err
		}
		if len(assigneeIDs) > 0 {
			filtered := todos[:0]
			for _, todo := range todos {
				if todoMatchesAnyAssignee(todo, assigneeIDs) {
					filtered = append(filtered, todo)
				}
			}
			todos = filtered
			totalCount = len(todos)
		}
	}

	// Apply --limit after client-side filtering so the cap reflects
	// the filtered set, not the pre-filter fetch.
	if len(assignees) > 0 && !all && limit > 0 && len(todos) > limit {
		todos = todos[:limit]
	}

	// Apply client-side sort when requested (field already validated in runTodosList)
	if sortField != "" {
		sortTodos(todos, sortField, reverse)
	}

	respOpts := []output.ResponseOption{
		output.WithEntity("todo"),
		output.WithSummary(fmt.Sprintf("%d todos", len(todos))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp todos create <content> --list %s", resolvedTodolist),
				Description: "Create a todo",
			},
			output.Breadcrumb{
				Action:      "complete",
				Cmd:         "basecamp todos complete <id>",
				Description: "Complete a todo",
			},
		),
	}

	if notice := output.TruncationNoticeWithTotal(len(todos), totalCount); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}

	return app.OK(todos, respOpts...)
}

// resolveAssigneeFilterIDs resolves the repeatable --assignee into person ids.
// Each value may itself be comma-separated, so both spellings work.
func resolveAssigneeFilterIDs(ctx context.Context, app *appctx.App, assignees []string) ([]int64, error) {
	ids := make([]int64, 0, len(assignees))
	for _, assignee := range assignees {
		resolved, err := resolvePersonRoleIDs(ctx, app, assignee, "Assignee")
		if err != nil {
			return nil, err
		}
		ids = append(ids, resolved...)
	}
	return ids, nil
}

// todoMatchesAnyAssignee reports whether the todo is assigned to any of the
// given people. Any rather than all: --assignee ann --assignee bob asks for
// what either of them is on, matching the server-side assignee_ids[] semantics
// the account-wide path gets for free.
func todoMatchesAnyAssignee(todo basecamp.Todo, assigneeIDs []int64) bool {
	for _, a := range todo.Assignees {
		for _, id := range assigneeIDs {
			if a.ID == id {
				return true
			}
		}
	}
	return false
}

func listAllTodos(cmd *cobra.Command, app *appctx.App, project, todosetFlag string, assignees []string, sdkStatus string, sdkCompleted bool, overdue bool, limit int, all bool, sortField string, reverse bool) error {
	// Position is only meaningful within a single todolist — reject before
	// the --all check so users get the right error message.
	if sortField == "position" {
		return output.ErrUsage("--sort position requires --list (position is per-todolist)")
	}
	// Sorting the aggregate path is only meaningful when the full set is
	// fetched. That happens with --all, or when a client-side filter
	// (assignee/overdue) forces an unlimited per-list fetch below. Otherwise
	// results are sampled per-todolist using default SDK paging and a sort
	// would be misleading.
	if sortField != "" && !all && len(assignees) == 0 && !overdue {
		return output.ErrUsage("--sort requires --all (or --assignee/--overdue) when listing across todolists (results are otherwise sampled per list)")
	}
	// Resolve assignee names to IDs if provided. Client-side again: a todo
	// matches when any one of the named people is on it.
	var assigneeIDs []int64
	if len(assignees) > 0 {
		var err error
		if assigneeIDs, err = resolveAssigneeFilterIDs(cmd.Context(), app, assignees); err != nil {
			return err
		}
	}

	// Get todoset ID from project dock (with interactive fallback for multi-todoset projects)
	todosetIDStr, err := ensureTodoset(cmd, app, &project, todosetFlag)
	if err != nil {
		return err
	}
	todosetID, err := strconv.ParseInt(todosetIDStr, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid todoset ID")
	}

	// Get todolists via SDK
	todolistsResult, err := app.Account().Todolists().List(cmd.Context(), todosetID, nil)
	if err != nil {
		return convertSDKError(err)
	}

	// Determine per-list limit to pass through to each fetch (todolists and the
	// listless-todo recordings scan alike). When a client-side filter
	// (assignee/overdue) is active, fetch everything so the post-fetch filter
	// doesn't miss matches beyond the default cap — mirroring the single-list
	// path. Any explicit --limit is then applied after filtering, below.
	sdkLimit := 0 // SDK default
	if all || len(assignees) > 0 || overdue {
		sdkLimit = -1
	} else if limit > 0 {
		sdkLimit = limit
	}

	// Aggregate todos from all todolists, including group-nested todos.
	// The server applies the status/completed filter directly — no client-side
	// status filter is needed (the API is the single source of truth).
	var allTodos []basecamp.Todo
	for _, tl := range todolistsResult.Todolists {
		todos, _, err := fetchTodosIncludingGroups(cmd.Context(), app, tl.ID, sdkStatus, sdkCompleted, sdkLimit, false)
		if err != nil {
			continue // Skip failed todolists
		}
		allTodos = append(allTodos, todos...)
	}

	// Basecamp 5 lets todos live directly under the Todoset without a
	// Todolist. Those "listless" todos are invisible to the per-todolist
	// enumeration above, so fetch them from the to-do set and merge them
	// in. Assignee/overdue filters below apply to them too. project is already
	// resolved to a numeric ID by this point, so a parse failure signals a bug
	// rather than user input — error out instead of silently dropping them.
	projectID, err := strconv.ParseInt(project, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid project ID")
	}
	allTodos = append(allTodos,
		fetchTodosetLevelTodos(cmd.Context(), app, projectID, todosetID, sdkStatus, sdkCompleted, sdkLimit)...)

	// Apply filters
	var result []basecamp.Todo
	for _, todo := range allTodos {
		// Filter by assignee (any of the resolved IDs)
		if len(assigneeIDs) > 0 && !todoMatchesAnyAssignee(todo, assigneeIDs) {
			continue
		}

		// Filter overdue - check if due date is in the past and not completed
		if overdue {
			if todo.DueOn == "" || todo.Completed {
				continue
			}
			// Compare date strings directly (timezone-safe)
			today := time.Now().Format("2006-01-02")
			if todo.DueOn >= today {
				continue // Not overdue
			}
		}

		result = append(result, todo)
	}

	// When a client-side filter forced an unlimited fetch above, apply the
	// explicit --limit after filtering so the cap reflects the filtered set
	// rather than the pre-filter fetch (mirrors the single-list path).
	if (len(assignees) > 0 || overdue) && !all && limit > 0 && len(result) > limit {
		result = result[:limit]
	}

	// Apply client-side sort when requested (field validated early in runTodosList,
	// position rejected above)
	if sortField != "" {
		sortTodos(result, sortField, reverse)
	}

	// Build response options
	respOpts := []output.ResponseOption{
		output.WithEntity("todo"),
		output.WithSummary(fmt.Sprintf("%d todos", len(result))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "create",
				Cmd:         "basecamp todos create <content> --list <list>",
				Description: "Create a todo",
			},
			output.Breadcrumb{
				Action:      "complete",
				Cmd:         "basecamp todos complete <id>",
				Description: "Complete a todo",
			},
			output.Breadcrumb{
				Action:      "show",
				Cmd:         "basecamp todos show <id>",
				Description: "Show todo details",
			},
		),
	}

	// Note: truncation notice is not shown when aggregating across todolists
	// because limit is applied per-list, not globally. Use --list for accurate notices.

	return app.OK(result, respOpts...)
}

// fetchTodosetLevelTodos returns the todos that live directly under the
// project's Todoset rather than inside a Todolist (Basecamp 5's loose
// todos), which the per-todolist enumeration cannot see. The to-do set's own
// index serves them with the same status, completed and limit semantics as
// a todolist's, so the two paths filter alike.
//
// Errors are non-fatal: the caller still gets the todolist todos.
func fetchTodosetLevelTodos(ctx context.Context, app *appctx.App, projectID, todosetID int64, sdkStatus string, completed bool, limit int) []basecamp.Todo {
	result, err := app.Account().Todos().ListInTodoset(ctx, projectID, todosetID, &basecamp.TodoListOptions{
		Status:    sdkStatus,
		Completed: completed,
		Limit:     limit,
	})
	if err != nil {
		return nil
	}
	return result.Todos
}

func newTodosShowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <id|url>",
		Short: "Show todo details",
		Long: `Display detailed information about a todo.

You can pass either a todo ID or a Basecamp URL:
  basecamp todos show 789
  basecamp todos show https://3.basecamp.com/0000123/buckets/456/todos/789`,
		Args: cobra.ExactArgs(1),
	}

	dlDir := addDownloadAttachmentsFlag(cmd)
	cf := addCommentFlags(cmd, false)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {

		app := appctx.FromContext(cmd.Context())
		if app == nil {
			return fmt.Errorf("app not initialized")
		}

		if err := ensureAccount(cmd, app); err != nil {
			return err
		}

		// Extract ID from URL if provided
		todoIDStr, err := extractID(args[0])
		if err != nil {
			return err
		}

		todoID, err := strconv.ParseInt(todoIDStr, 10, 64)
		if err != nil {
			return output.ErrUsage("Invalid todo ID")
		}

		todo, err := app.Account().Todos().Get(cmd.Context(), todoID)
		if err != nil {
			return convertSDKError(err)
		}
		// A moved to-do's old id redirects to the to-do at its new id, and the
		// old id 404s for everything after this read.
		if todo.ID != 0 && todo.ID != todoID {
			todoID = todo.ID
			todoIDStr = strconv.FormatInt(todoID, 10)
		}
		if todo.Steps, err = everySubtask(cmd.Context(), app, todoID, todo.Steps, todo.SubtasksCount); err != nil {
			return err
		}

		enrichment := fetchCommentsForRecording(cmd.Context(), app, todoIDStr, cf)

		opts := []output.ResponseOption{
			output.WithEntity("todo"),
			output.WithBreadcrumbs(
				output.Breadcrumb{
					Action:      "update",
					Cmd:         fmt.Sprintf("basecamp todos update %d --title <title>", todoID),
					Description: "Update this todo",
				},
				output.Breadcrumb{
					Action:      "complete",
					Cmd:         fmt.Sprintf("basecamp todos complete %d", todoID),
					Description: "Complete this todo",
				},
				output.Breadcrumb{
					Action:      "comment",
					Cmd:         fmt.Sprintf("basecamp comments create %d <text>", todoID),
					Description: "Add comment",
				},
			),
		}

		if len(todo.Steps) > 0 {
			opts = append(opts, output.WithBreadcrumbs(
				output.Breadcrumb{
					Action:      "steps",
					Cmd:         "basecamp cards step complete <step-id>",
					Description: "Complete a step (step IDs in --json output)",
				},
			))
		}

		data := any(todo)
		attachmentNotice := ""
		attachments := downloadableAttachments(richtext.ParseAttachments(todo.Description))
		if len(attachments) > 0 {
			dl := runDownloadAttachments(cmd, app, attachments, dlDir)
			var dlResults []attachmentResult
			if dl != nil {
				dlResults = dl.Results
			}
			data = withAttachmentMeta(todo, "description", attachments, dlResults)
			attachmentNotice = fmt.Sprintf("%d attachment(s) — download: basecamp attachments download %s",
				len(attachments), todoIDStr)
			if dl != nil && dl.Notice != "" {
				attachmentNotice += "; " + dl.Notice
			}
			opts = append(opts,
				output.WithBreadcrumbs(attachmentBreadcrumb(todoIDStr, len(attachments))),
			)
		}

		data, extraOpts := enrichment.apply(data, attachmentNotice)
		opts = append(opts, extraOpts...)

		return app.OK(data, opts...)
	}

	return cmd
}

func newTodosCreateCmd() *cobra.Command {
	var project string
	var todolist string
	var todoset string
	var assignee string
	var due string
	var description string
	var attachFiles []string
	var notifyOnCompletion string
	var notify bool
	var loose bool
	var repeat, repeatUntil string

	cmd := &cobra.Command{
		Use:   "create <content>",
		Short: "Create a new todo",
		Long: `Create a new todo in a project.

By default a todo goes into a to-do list. --loose creates it directly on the
project's to-do set instead, outside any list:

  basecamp todos create "Call the vendor back" --loose --in <project>

--loose needs no list, so it neither prompts for one nor accepts --list.

--notify tells the person given with --assignee about the new todo; Basecamp
does not notify them otherwise:

  basecamp todos create "Call the vendor back" --assignee "Annie Bryan" --notify --in <project>

--repeat makes the todo repeat from its --due date: when it is completed, or its
date passes, Basecamp adds the next one:

  basecamp todos create "Send invoices" --due friday --repeat "every friday" --in <project>
  basecamp todos create "Pay rent" --due 2027-02-01 --repeat "every month" --repeat-until 2027-12-31 --in <project>

A monthly repeat skips the months without its day, so one from the 31st skips
February.

@mentions work in --description (@Name, @First Last, @First.Last,
[@Name](mention:SGID) or [@Name](person:ID)), not in the title.

Use - as the content argument to read the todo title from stdin:
  printf 'Call the vendor back' | basecamp todos create - --in <project>`,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			// Show help when invoked with no content
			if len(args) == 0 {
				return missingArg(cmd, "<content>")
			}

			// --loose and a named list are mutually exclusive, and that is
			// knowable from the flags alone. Decide it before the pipe is
			// drained: a doomed invocation should not make the caller wait on a
			// producer, and a blank pipe must not answer "stdin is empty"
			// instead of naming the conflict. The destination resolution below
			// still repeats the check, since a configured todolist is only one
			// of its inputs.
			if loose && (cmd.Flags().Changed("list") || todolist != "" || app.Flags.Todolist != "") {
				return output.ErrUsageHint(
					"--loose creates a todo outside any list, so it cannot be combined with --list",
					"Drop --list to create on the to-do set, or drop --loose to create in that list")
			}

			// Attachment paths are readable or not regardless of the body, so
			// check them before the pipe is drained.
			if err := validateAttachPaths(attachFiles); err != nil {
				return err
			}
			if err := requireNumericID(todoset, "todoset ID"); err != nil {
				return err
			}

			var repetition *basecamp.TodoRepetitionScheduleAttributes
			if strings.TrimSpace(repeat) != "" {
				if strings.TrimSpace(due) == "" {
					return output.ErrUsageHint("--repeat needs --due, the date the repeating starts from",
						"Add --due <date>")
				}
				parsedDue, err := parseDueDate(due)
				if err != nil {
					return err
				}
				if repetition, err = todoRepetition(repeat, repeatUntil, parsedDue, nil); err != nil {
					return err
				}
			} else if strings.TrimSpace(repeatUntil) != "" {
				return output.ErrUsageHint("--repeat-until needs --repeat", `Add --repeat "<how often>", such as --repeat "every week"`)
			}

			content, err := resolveContentArg(cmd, args, 0)
			if err != nil {
				return err
			}
			if strings.TrimSpace(content) == "" {
				return cmd.Help()
			}

			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Use project from flag or config, with interactive fallback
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

			// Resolve project name to ID
			resolvedProject, _, err := app.Names.ResolveProject(cmd.Context(), project)
			if err != nil {
				return err
			}
			project = resolvedProject

			// --loose creates directly on the to-do set, outside any list, so it
			// resolves a todoset and skips todolist resolution entirely — there
			// is no list to name, prompt for, or fall back to.
			var resolvedTodolist, resolvedTodoset string
			if loose {
				if cmd.Flags().Changed("list") || app.Flags.Todolist != "" {
					return output.ErrUsageHint(
						"--loose creates a todo outside any list, so it cannot be combined with --list",
						"Drop --list to create on the to-do set, or drop --loose to create in that list")
				}

				resolvedTodoset, err = ensureTodoset(cmd, app, &project, todoset)
				if err != nil {
					return err
				}
			} else {
				// Use todolist from flag, config, or interactive prompt
				if todolist == "" {
					todolist = app.Flags.Todolist
				}
				if todolist == "" && todoset == "" {
					if todolist, err = savedTodolist(cmd, app, &project); err != nil {
						return err
					}
				} else if todolist == "" {
					todolist = app.Config.TodolistID
				}
				// If still no todolist, try interactive selection (todoset-scoped)
				if todolist == "" {
					selectedTodolist, err := ensureTodolist(cmd, app, &project, todoset)
					if err != nil {
						return err
					}
					todolist = selectedTodolist
				}

				if todolist == "" {
					return output.ErrUsage("--list is required (no default todolist found)")
				}

				// Resolve todolist name to ID, scoped to --todoset when provided
				resolvedTodolist, err = resolveTodolistInTodoset(cmd, app, todolist, &project, todoset)
				if err != nil {
					return err
				}
			}

			// Build SDK request
			// Content is plain text (todo title) - do not wrap in HTML
			req := &basecamp.CreateTodoRequest{
				Content:                      content,
				Notify:                       notify,
				RepetitionScheduleAttributes: repetition,
			}

			// Process description with Markdown + mentions + attachments
			var mentionNotice string
			if description != "" || len(attachFiles) > 0 {
				descHTML, err := richTextToHTML(cmd, description)
				if err != nil {
					return err
				}

				// Resolve inline images
				descHTML, descErr := resolveLocalImages(cmd, app, descHTML)
				if descErr != nil {
					return descErr
				}

				mentionResult, mentionErr := resolveMentions(cmd.Context(), app.Names, mentionScope(app, project), descHTML)
				if mentionErr != nil {
					return mentionErr
				}
				descHTML = mentionResult.HTML
				mentionNotice = unresolvedMentionWarning(mentionResult.Unresolved)

				// Upload explicit --attach files and embed
				if len(attachFiles) > 0 {
					refs, attachErr := uploadAttachments(cmd, app, attachFiles)
					if attachErr != nil {
						return attachErr
					}
					descHTML = richtext.EmbedAttachments(descHTML, refs)
				}

				req.Description = descHTML
			}

			if due != "" {
				// Parse natural language date
				parsedDue := dateparse.Parse(due)
				if parsedDue != "" {
					req.DueOn = parsedDue
				}
			}
			if assignee != "" {
				// Resolve assignee name to ID
				assigneeID, _, err := app.Names.ResolvePerson(cmd.Context(), assignee)
				if err != nil {
					return fmt.Errorf("failed to resolve assignee '%s': %w", assignee, err)
				}
				assigneeIDInt, _ := strconv.ParseInt(assigneeID, 10, 64)
				req.AssigneeIDs = []int64{assigneeIDInt}
			}
			if strings.TrimSpace(notifyOnCompletion) != "" {
				subscriberIDs, err := resolveCompletionSubscriberIDs(cmd.Context(), app, notifyOnCompletion)
				if err != nil {
					return err
				}
				req.CompletionSubscriberIDs = subscriberIDs
			}

			var todo *basecamp.Todo
			if loose {
				projectID, parseErr := strconv.ParseInt(project, 10, 64)
				if parseErr != nil {
					return output.ErrUsage("Invalid project ID")
				}
				todosetID, parseErr := strconv.ParseInt(resolvedTodoset, 10, 64)
				if parseErr != nil {
					return output.ErrUsage("Invalid todoset ID")
				}

				// Creates are not idempotent and the SDK does not retry them, so
				// a transient failure here surfaces as a plain error rather than
				// risking a duplicate todo.
				todo, err = app.Account().Todos().CreateInTodoset(cmd.Context(), projectID, todosetID, req)
			} else {
				todolistID, parseErr := strconv.ParseInt(resolvedTodolist, 10, 64)
				if parseErr != nil {
					return output.ErrUsage("Invalid todolist ID")
				}

				todo, err = app.Account().Todos().Create(cmd.Context(), todolistID, req)
			}
			if err != nil {
				return convertSDKError(err)
			}
			if err := checkAssigneesSaved(assigneeTodo, todo.ID, req.AssigneeIDs, todo.Assignees); err != nil {
				return err
			}
			if repetition != nil && todo.RepetitionSchedule == nil {
				return errRepeatNotSaved(todo.ID)
			}

			respOpts := []output.ResponseOption{
				output.WithEntity("todo"),
				output.WithSummary(fmt.Sprintf("Created todo #%d", todo.ID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "view",
						Cmd:         fmt.Sprintf("basecamp todos show %d", todo.ID),
						Description: "View todo",
					},
					output.Breadcrumb{
						Action:      "complete",
						Cmd:         fmt.Sprintf("basecamp todos complete %d", todo.ID),
						Description: "Complete todo",
					},
					output.Breadcrumb{
						Action:      "list",
						Cmd:         fmt.Sprintf("basecamp todos list --in %s", project),
						Description: "List todos",
					},
				),
			}
			if mentionNotice != "" {
				respOpts = append(respOpts, output.WithDiagnostic(mentionNotice))
			}
			return app.OK(todo, respOpts...)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.Flags().StringVarP(&todolist, "list", "l", "", "Todolist ID")
	cmd.Flags().StringVarP(&todoset, "todoset", "t", "", "Todoset ID (for projects with multiple todosets)")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Assignee ID")
	cmd.Flags().StringVar(&assignee, "to", "", "Assignee ID (alias for --assignee)")
	cmd.Flags().StringVarP(&due, "due", "d", "", "Due date (YYYY-MM-DD)")
	cmd.Flags().StringVar(&repeat, "repeat", "", repeatFlagUsage)
	cmd.Flags().StringVar(&repeatUntil, "repeat-until", "", "Last date it can repeat on (natural language or YYYY-MM-DD)")
	cmd.Flags().StringVar(&description, "description", "", "Extended description (Markdown); use - to read from stdin")
	cmd.Flags().StringArrayVar(&attachFiles, "attach", nil, "Attach file (repeatable)")
	cmd.Flags().StringVar(&notifyOnCompletion, "notify-on-completion", "", "People to notify when done (names or IDs, comma-separated)")
	cmd.Flags().BoolVar(&notify, "notify", false, "Notify the person assigned with --assignee")
	// Not --todoset: that flag already means "which to-do set", and this one
	// means "no list at all".
	cmd.Flags().BoolVar(&loose, "loose", false, "Create on the to-do set, outside any list")

	allowDash(cmd, "arg:0+", "flag:description")

	// Register tab completion for flags
	completer := completion.NewCompleter(nil)
	_ = cmd.RegisterFlagCompletionFunc("project", completer.ProjectNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("in", completer.ProjectNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("assignee", completer.PeopleNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("to", completer.PeopleNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("notify-on-completion", completer.PeopleNameCompletion())

	addRichTextFormatFlag(cmd)
	return cmd
}

func newTodosUpdateCmd() *cobra.Command {
	var title string
	var description string
	var assignee string
	var due string
	var startsOn string
	var notify bool
	var noDue bool
	var noStartsOn bool
	var noDescription bool
	var notifyOnCompletion string
	var noNotifyOnCompletion bool
	var repeat, repeatUntil string
	var noRepeat bool

	cmd := &cobra.Command{
		Use:   "update <id|url> [title]",
		Short: "Update a todo",
		Long: `Update an existing todo.

You can pass either a todo ID or a Basecamp URL:
  basecamp todos update 789 "New title"
  basecamp todos update 789 --title "New title"
  basecamp todos update 789 --due "next friday"
  basecamp todos update https://3.basecamp.com/0000123/buckets/456/todos/789 --description "Details"

Clear a field by passing its --no- flag or an empty value:
  basecamp todos update 789 --no-due
  basecamp todos update 789 --due ""
  basecamp todos update 789 --no-description

Set or clear the people notified when the todo is completed:
  basecamp todos update 789 --notify-on-completion "Jane Smith,Bob"
  basecamp todos update 789 --no-notify-on-completion

Make the todo repeat from its start date, or its due date without one. A todo
that repeats keeps doing so unless you change it here or clear its dates:
  basecamp todos update 789 --repeat "every week"
  basecamp todos update 789 --repeat-until 2027-06-30
  basecamp todos update 789 --repeat-until ""   # repeat with no end
  basecamp todos update 789 --no-repeat

@mentions work in --description (@Name, @First Last, @First.Last,
[@Name](mention:SGID) or [@Name](person:ID)), not in the title.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>")
			}

			// Conflict detection: --no-X and --X with a value are contradictory
			if noDue && strings.TrimSpace(due) != "" {
				return output.ErrUsage("--no-due and --due cannot be used together")
			}
			if noStartsOn && strings.TrimSpace(startsOn) != "" {
				return output.ErrUsage("--no-starts-on and --starts-on cannot be used together")
			}
			if noDescription && strings.TrimSpace(description) != "" {
				return output.ErrUsage("--no-description and --description cannot be used together")
			}
			if noNotifyOnCompletion && strings.TrimSpace(notifyOnCompletion) != "" {
				return output.ErrUsage("--no-notify-on-completion and --notify-on-completion cannot be used together")
			}
			if noRepeat && strings.TrimSpace(repeat) != "" {
				return output.ErrUsage("--no-repeat and --repeat cannot be used together")
			}
			// Detect clear intent: explicit --no-X flag or empty value via --X ""
			clearDue := noDue || (cmd.Flags().Changed("due") && strings.TrimSpace(due) == "")
			clearStarts := noStartsOn || (cmd.Flags().Changed("starts-on") && strings.TrimSpace(startsOn) == "")
			clearDescription := noDescription || (cmd.Flags().Changed("description") && strings.TrimSpace(description) == "")
			clearSubscribers := noNotifyOnCompletion || (cmd.Flags().Changed("notify-on-completion") && strings.TrimSpace(notifyOnCompletion) == "")

			stopRepeat := noRepeat || (cmd.Flags().Changed("repeat") && strings.TrimSpace(repeat) == "")
			repeatChanged := !stopRepeat && (strings.TrimSpace(repeat) != "" || cmd.Flags().Changed("repeat-until"))
			if stopRepeat && strings.TrimSpace(repeatUntil) != "" {
				return output.ErrUsage("--repeat-until cannot be used while stopping the repeat (--no-repeat or an empty --repeat)")
			}
			if clearDue && repeatChanged {
				return output.ErrUsage("cannot clear the due date and set how the todo repeats together (it repeats from its dates)")
			}

			// Clearing due while setting starts is contradictory (Basecamp enforces starts <= due)
			if clearDue && strings.TrimSpace(startsOn) != "" {
				return output.ErrUsage("cannot clear due date and set start date together (Basecamp requires a due date when a start date is set)")
			}

			// Positional title: args[1:] joined
			positionalTitle := strings.Join(args[1:], " ")

			// Effective title: positional takes precedence over --title flag
			effectiveTitle := title
			if strings.TrimSpace(positionalTitle) != "" {
				effectiveTitle = positionalTitle
			}

			// No-op guard: at least one effective field required
			assigneeChanged := (cmd.Flags().Changed("assignee") || cmd.Flags().Changed("to")) && strings.TrimSpace(assignee) != ""
			subscribersChanged := cmd.Flags().Changed("notify-on-completion") && strings.TrimSpace(notifyOnCompletion) != ""
			if strings.TrimSpace(effectiveTitle) == "" &&
				strings.TrimSpace(description) == "" &&
				strings.TrimSpace(due) == "" && strings.TrimSpace(startsOn) == "" &&
				!assigneeChanged && !subscribersChanged &&
				(!cmd.Flags().Changed("notify") || !notify) &&
				!clearDue && !clearStarts && !clearDescription && !clearSubscribers &&
				!stopRepeat && !repeatChanged {
				return noChanges(cmd)
			}

			// Extract ID from URL if provided
			todoIDStr, urlProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}
			todoID, err := strconv.ParseInt(todoIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid todo ID")
			}

			// Date formats are decidable from the flags alone, so they join the
			// ID check ahead of the read. The parsed values are carried forward
			// rather than re-derived below.
			var parsedDue string
			if !clearDue && strings.TrimSpace(due) != "" {
				if parsedDue, err = parseDueDate(due); err != nil {
					return err
				}
			}
			var parsedStarts string
			if !clearStarts && !clearDue && strings.TrimSpace(startsOn) != "" {
				parsedStarts = dateparse.Parse(startsOn)
				if _, err := time.Parse("2006-01-02", parsedStarts); err != nil {
					return output.ErrUsage(fmt.Sprintf("Invalid start date: %q", startsOn))
				}
			}

			if repeatChanged && strings.TrimSpace(repeat) != "" {
				if _, err := parseRepeat(repeat); err != nil {
					return err
				}
			}
			if repeatChanged && strings.TrimSpace(repeatUntil) != "" {
				if _, err := parseRepeatUntil(repeatUntil); err != nil {
					return err
				}
			}

			// Syntactic checks first, then "-", then account and network: a
			// malformed ID or date is answered without waiting on the producer,
			// and a blank pipe cannot mask it. Only an exact "-" reads stdin;
			// --description "" stays the clear idiom.
			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Pre-Edit validation and resolution — no todo HTTP happens here.
			// Image uploads are deferred into the Edit closure so a missing
			// todo can't orphan uploaded attachments.
			var descHTML, mentionNotice string
			if !clearDescription && description != "" {
				descHTML, err = richTextToHTML(cmd, description)
				if err != nil {
					return err
				}
				mentionResult, mentionErr := resolveMentions(cmd.Context(), app.Names,
					mentionScope(app, urlProjectID, projectFlagValue(cmd), app.Flags.Project), descHTML)
				if mentionErr != nil {
					return mentionErr
				}
				descHTML = mentionResult.HTML
				mentionNotice = unresolvedMentionWarning(mentionResult.Unresolved)
			}

			var assigneeIDs []int64
			if assigneeChanged {
				if assigneeIDs, err = resolveAssigneeIDs(cmd.Context(), app, assignee); err != nil {
					return err
				}
			}
			var subscriberIDs []int64
			if subscribersChanged {
				if subscriberIDs, err = resolveCompletionSubscriberIDs(cmd.Context(), app, notifyOnCompletion); err != nil {
					return err
				}
			}

			// How it repeats depends on the dates and schedule it has, which
			// Edit's own read doesn't offer.
			var repetition *basecamp.TodoRepetitionScheduleAttributes
			wasRepeating := false
			datesChanged := clearDue || clearStarts || parsedDue != "" || parsedStarts != ""
			if repeatChanged || (datesChanged && !stopRepeat) {
				current, err := app.Account().Todos().Get(cmd.Context(), todoID)
				if err != nil {
					return convertSDKError(err)
				}
				wasRepeating = current.RepetitionSchedule != nil

				if repeatChanged {
					// Basecamp drops a start date that a new due date
					// alone leaves behind it.
					start := cmp.Or(parsedStarts, current.StartsOn)
					if clearStarts || (parsedStarts == "" && parsedDue != "" && parsedDue < start) {
						start = ""
					}
					start = cmp.Or(start, parsedDue, current.DueOn)
					if start == "" {
						return output.ErrUsageHint("This todo has no date to repeat from", "Add --due <date>")
					}
					keep := current.RepetitionSchedule
					if keep != nil && cmd.Flags().Changed("repeat-until") {
						keep.EndDate = ""
					}
					if repetition, err = todoRepetition(repeat, repeatUntil, start, keep); err != nil {
						return err
					}
				}
			}
			if stopRepeat {
				repetition = &basecamp.TodoRepetitionScheduleAttributes{}
			}

			todo, err := app.Account().Todos().Edit(cmd.Context(), todoID, func(f *basecamp.TodoFields) error {
				// Edit sends only what this callback sets, so the subscribers
				// it doesn't set are never written back: the read is here to
				// confirm the todo exists before any upload.
				if effectiveTitle != "" {
					f.SetContent(effectiveTitle)
				}
				if clearDescription {
					f.SetDescription("")
				} else if descHTML != "" {
					// Uploads happen here, after Edit's GET confirmed the
					// todo exists.
					resolved, err := resolveLocalImages(cmd, app, descHTML)
					if err != nil {
						return err
					}
					f.SetDescription(resolved)
				}
				// Clearing due also clears starts (Basecamp enforces
				// starts <= due).
				if clearDue {
					f.SetDueOn("")
					f.SetStartsOn("")
				} else if parsedDue != "" {
					f.SetDueOn(parsedDue)
				}
				if clearStarts {
					f.SetStartsOn("")
				} else if !clearDue && parsedStarts != "" {
					f.SetStartsOn(parsedStarts)
				}
				if assigneeChanged {
					f.SetAssigneeIDs(assigneeIDs)
				}
				if subscribersChanged {
					f.SetCompletionSubscriberIDs(subscriberIDs)
				} else if clearSubscribers {
					f.SetCompletionSubscriberIDs([]int64{})
				}
				if cmd.Flags().Changed("notify") && notify {
					f.Notify = true
				}
				f.RepetitionScheduleAttributes = repetition
				return nil
			})
			if err != nil {
				return convertSDKError(err)
			}
			if err := checkAssigneesSaved(assigneeTodo, todo.ID, assigneeIDs, todo.Assignees); err != nil {
				return err
			}
			repeatNotice := ""
			if todo.RepetitionSchedule == nil {
				if repeatChanged {
					return errRepeatNotSaved(todo.ID)
				}
				if wasRepeating {
					repeatNotice = "This todo no longer repeats: its new dates leave nothing to repeat"
				}
			}

			respOpts := []output.ResponseOption{
				output.WithEntity("todo"),
				output.WithSummary(fmt.Sprintf("Updated todo #%s", todoIDStr)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp todos show %s", todoIDStr),
						Description: "View todo",
					},
					output.Breadcrumb{
						Action:      "complete",
						Cmd:         fmt.Sprintf("basecamp todos complete %s", todoIDStr),
						Description: "Complete todo",
					},
				),
			}
			if notice := joinShowNotices(mentionNotice, repeatNotice); notice != "" {
				respOpts = append(respOpts, output.WithDiagnostic(notice))
			}
			return app.OK(todo, respOpts...)
		},
	}

	cmd.Flags().StringVarP(&title, "title", "t", "", "Todo title (plain text)")
	cmd.Flags().StringVar(&description, "description", "", "Extended description (Markdown); use - to read from stdin")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Assignees (names or IDs, comma-separated)")
	cmd.Flags().StringVar(&assignee, "to", "", "Assignees (alias for --assignee)")
	cmd.Flags().StringVarP(&due, "due", "d", "", "Due date (natural language or YYYY-MM-DD)")
	cmd.Flags().StringVar(&startsOn, "starts-on", "", "Start date (natural language or YYYY-MM-DD)")
	cmd.Flags().StringVar(&repeat, "repeat", "", repeatFlagUsage)
	cmd.Flags().StringVar(&repeatUntil, "repeat-until", "", "Last date it can repeat on (natural language or YYYY-MM-DD)")
	cmd.Flags().BoolVar(&noRepeat, "no-repeat", false, "Stop repeating")
	cmd.Flags().BoolVar(&notify, "notify", false, "Notify the people newly assigned with --assignee")
	cmd.Flags().BoolVar(&noDue, "no-due", false, "Clear the due date")
	cmd.Flags().BoolVar(&noStartsOn, "no-starts-on", false, "Clear the start date")
	cmd.Flags().BoolVar(&noDescription, "no-description", false, "Clear the description")
	cmd.Flags().StringVar(&notifyOnCompletion, "notify-on-completion", "", "People to notify when done (names or IDs, comma-separated)")
	cmd.Flags().BoolVar(&noNotifyOnCompletion, "no-notify-on-completion", false, "Clear the people notified when done")

	// Register tab completion for people flags
	completer := completion.NewCompleter(nil)
	_ = cmd.RegisterFlagCompletionFunc("assignee", completer.PeopleNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("to", completer.PeopleNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("notify-on-completion", completer.PeopleNameCompletion())

	allowDash(cmd, "flag:description")

	addRichTextFormatFlag(cmd)
	return cmd
}

// todoRepetition is how a todo repeats from start: as repeat says, or as it
// already does when that is empty, until repeatUntil or the end it has.
func todoRepetition(repeat, repeatUntil, start string, current *basecamp.RecurrenceSchedule) (*basecamp.TodoRepetitionScheduleAttributes, error) {
	startDate, err := time.Parse(time.DateOnly, start)
	if err != nil {
		return nil, output.ErrUsage(fmt.Sprintf("Invalid date to repeat from: %q", start))
	}

	var repetition basecamp.TodoRepetitionScheduleAttributes
	switch {
	case strings.TrimSpace(repeat) != "":
		rule, err := parseRepeat(repeat)
		if err != nil {
			return nil, err
		}
		if repetition.Schedule, err = rule.startingOn(startDate); err != nil {
			return nil, err
		}
	case current != nil:
		repetition.Schedule = patternOf(current)
	default:
		return nil, output.ErrUsageHint("This todo doesn't repeat, so it has no end to set", `Add --repeat "<how often>", such as --repeat "every week"`)
	}

	if current != nil {
		repetition.RepeatsUntil = current.EndDate
	}
	if strings.TrimSpace(repeatUntil) != "" {
		if repetition.RepeatsUntil, err = parseRepeatUntil(repeatUntil); err != nil {
			return nil, err
		}
	}
	if repetition.RepeatsUntil != "" {
		until, err := time.Parse(time.DateOnly, repetition.RepeatsUntil)
		if err != nil {
			return nil, output.ErrUsage(fmt.Sprintf("Invalid --repeat-until date: %q", repetition.RepeatsUntil))
		}
		if err := checkRepeatUntil(repetition.Schedule, startDate, until); err != nil {
			return nil, err
		}
	}
	return &repetition, nil
}

// patternOf is a todo's schedule as Basecamp reports it, as it is written back to keep it.
// The days are sent only where Basecamp doesn't take them from the date.
func patternOf(schedule *basecamp.RecurrenceSchedule) basecamp.TodoRepetitionPattern {
	pattern := basecamp.TodoRepetitionPattern{
		Frequency:     schedule.Frequency,
		WeekInstance:  schedule.WeekInstance,
		WeekInterval:  schedule.WeekInterval,
		MonthInterval: schedule.MonthInterval,
	}
	if schedule.Frequency == basecamp.RecurrenceFrequencyEveryDay ||
		(schedule.Frequency == basecamp.RecurrenceFrequencyCustomMonth && schedule.WeekInstance == nil) {
		pattern.Days = schedule.Days
	}
	return pattern
}

func parseRepeatUntil(input string) (string, error) {
	parsed := dateparse.Parse(input)
	if _, err := time.Parse(time.DateOnly, parsed); err != nil {
		return "", output.ErrUsage(fmt.Sprintf("Invalid --repeat-until date: %q", input))
	}
	return parsed, nil
}

// errRepeatNotSaved reports a todo that Basecamp saved without the schedule it
// was sent, which it does for one it can't repeat on. The todo exists by then,
// so the hint fixes it rather than inviting a second create.
func errRepeatNotSaved(id int64) error {
	return output.ErrUsageHint(
		fmt.Sprintf("Todo #%d was saved, but Basecamp did not make it repeat", id),
		fmt.Sprintf("Set it with basecamp todos update %d --repeat <how-often>", id))
}

// resolveCompletionSubscriberIDs resolves --notify-on-completion values
// (comma-separated names or IDs) with completion-subscriber wording in errors.
func resolveCompletionSubscriberIDs(ctx context.Context, app *appctx.App, input string) ([]int64, error) {
	return resolvePersonRoleIDs(ctx, app, input, "Completion subscriber")
}

func newTodosCompleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "complete <id|url>...",
		Short: "Complete todo(s)",
		Long: `Mark one or more todos as completed.

You can pass todo IDs, Basecamp URLs, or comma-separated IDs:
  basecamp todos complete 789
  basecamp todos complete 789 012 345
  basecamp todos complete 789,012,345
  basecamp todos complete https://3.basecamp.com/0000123/buckets/456/todos/789`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>...")
			}
			return completeTodos(cmd, args)
		},
	}

	return cmd
}

func completeTodos(cmd *cobra.Command, todoIDs []string) error {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return fmt.Errorf("app not initialized")
	}

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Extract IDs from URLs (handles both plain IDs and URLs)
	extractedIDs, err := extractIDs(todoIDs)
	if err != nil {
		return err
	}

	var completedTodos []basecamp.Todo
	var failed []string
	var firstAPIErr error

	for _, todoIDStr := range extractedIDs {
		todoID, err := strconv.ParseInt(todoIDStr, 10, 64)
		if err != nil {
			failed = append(failed, todoIDStr)
			continue
		}
		err = app.Account().Todos().Complete(cmd.Context(), todoID)
		if err != nil {
			failed = append(failed, todoIDStr)
			if firstAPIErr == nil {
				firstAPIErr = err
			}
			continue
		}
		// Fetch the completed todo to show it
		todo, err := app.Account().Todos().Get(cmd.Context(), todoID)
		if err != nil {
			// Completed but couldn't fetch — still count it
			completedTodos = append(completedTodos, basecamp.Todo{ID: todoID})
		} else {
			completedTodos = append(completedTodos, *todo)
		}
	}

	// If all operations failed, return an error for automation
	if len(completedTodos) == 0 && len(failed) > 0 {
		if firstAPIErr != nil {
			converted := convertSDKError(firstAPIErr)
			var outErr *output.Error
			if errors.As(converted, &outErr) {
				return &output.Error{
					Code:       outErr.Code,
					Message:    fmt.Sprintf("Failed to complete todos %s: %s", strings.Join(failed, ", "), outErr.Message),
					Hint:       outErr.Hint,
					HTTPStatus: outErr.HTTPStatus,
					Retryable:  outErr.Retryable,
					Cause:      outErr,
				}
			}
			return fmt.Errorf("failed to complete todos %s: %w", strings.Join(failed, ", "), converted)
		}
		return output.ErrUsage(fmt.Sprintf("Invalid todo ID(s): %s", strings.Join(failed, ", ")))
	}

	summary := fmt.Sprintf("Completed %d todo(s)", len(completedTodos))
	if len(failed) > 0 {
		summary = fmt.Sprintf("Completed %d, failed %d", len(completedTodos), len(failed))
	}

	breadcrumbs := []output.Breadcrumb{
		{
			Action:      "reopen",
			Cmd:         fmt.Sprintf("basecamp todos uncomplete %s", extractedIDs[0]),
			Description: "Reopen todo",
		},
	}

	// Return single todo directly (like basecamp todos create does), list for multiple
	if len(completedTodos) == 1 {
		return app.OK(completedTodos[0],
			output.WithEntity("todo"),
			output.WithSummary(summary),
			output.WithBreadcrumbs(breadcrumbs...),
		)
	}

	return app.OK(completedTodos,
		output.WithEntity("todo"),
		output.WithSummary(summary),
		output.WithBreadcrumbs(breadcrumbs...),
	)
}

func newTodosUncompleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "uncomplete <id|url>...",
		Aliases: []string{"reopen"},
		Short:   "Reopen todo(s)",
		Long: `Reopen one or more completed todos.

You can pass todo IDs, Basecamp URLs, or comma-separated IDs:
  basecamp todos uncomplete 789
  basecamp todos uncomplete 789 012 345
  basecamp todos uncomplete 789,012,345
  basecamp todos uncomplete https://3.basecamp.com/0000123/buckets/456/todos/789`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>...")
			}
			return reopenTodos(cmd, args)
		},
	}

	return cmd
}

// SweepResult contains the results of a sweep operation.
type SweepResult struct {
	DryRun         bool    `json:"dry_run,omitempty"`
	WouldSweep     []int64 `json:"would_sweep,omitempty"`
	Swept          []int64 `json:"swept,omitempty"`
	Commented      []int64 `json:"commented,omitempty"`
	Completed      []int64 `json:"completed,omitempty"`
	CommentFailed  []int64 `json:"comment_failed,omitempty"`
	CompleteFailed []int64 `json:"complete_failed,omitempty"`
	Count          int     `json:"count"`
	Comment        string  `json:"comment,omitempty"`
	CompleteAction bool    `json:"complete,omitempty"`
}

func newTodosSweepCmd() *cobra.Command {
	var project string
	var todoset string
	var assignee string
	var comment string
	var overdueOnly bool
	var complete bool
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "sweep",
		Short: "Bulk process matching todos",
		Long: `Sweep finds todos matching filters and applies actions to them.

Filters (at least one required):
  --overdue    Select todos past their due date
  --assignee   Select todos assigned to a specific person

Actions (at least one required):
  --comment    Add a comment to matching todos
  --complete   Mark matching todos as complete

Examples:
  # Preview overdue todos without taking action
  basecamp todos sweep --in <project> --overdue --dry-run

  # Complete all overdue todos with a comment
  basecamp todos sweep --in <project> --overdue --complete --comment "Cleaning up overdue items"

  # Add comment to all todos assigned to me
  basecamp todos sweep --in <project> --assignee me --comment "Following up"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// Require at least one filter. This gate decides the invocation on
			// its own, so it runs before the pipe is drained: otherwise the
			// caller waits on a producer whose output is already discarded, and
			// a blank pipe answers "stdin is empty" instead of naming the
			// missing filter.
			if !overdueOnly && assignee == "" {
				return output.ErrUsageHint("Sweep requires a filter", "Use --overdue or --assignee to select todos")
			}

			comment, err := resolveContentValue(cmd, comment, -1, "--comment")
			if err != nil {
				return err
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Require at least one action
			if comment == "" && !complete {
				return output.ErrUsageHint("Sweep requires an action", "Use --comment and/or --complete")
			}

			// Resolve project from flag, global flag, or config default.
			// Don't fall through to interactive picker for sweep — acting
			// on an arbitrary project chosen mid-flow is too risky.
			if project == "" {
				project = app.Flags.Project
			}
			if project == "" {
				project = app.Config.ProjectID
			}
			if project == "" {
				return output.ErrUsageHint(
					"Sweep requires a project",
					"Use --in <project> or set a default with: basecamp config set project <name>")
			}

			// Resolve project name to ID
			resolvedProject, _, err := app.Names.ResolveProject(cmd.Context(), project)
			if err != nil {
				return err
			}
			project = resolvedProject

			// Get matching todos using existing listAllTodos logic
			matchingTodos, err := getTodosForSweep(cmd, app, project, todoset, assignee, overdueOnly)
			if err != nil {
				return err
			}

			if len(matchingTodos) == 0 {
				return app.OK(SweepResult{Count: 0},
					output.WithSummary("No todos match the filter"),
				)
			}

			// Extract IDs
			todoIDs := make([]int64, len(matchingTodos))
			for i, t := range matchingTodos {
				todoIDs[i] = t.ID
			}

			// Dry run - just show what would happen
			if dryRun {
				return app.OK(SweepResult{
					DryRun:         true,
					WouldSweep:     todoIDs,
					Count:          len(todoIDs),
					Comment:        comment,
					CompleteAction: complete,
				},
					output.WithSummary(fmt.Sprintf("Would sweep %d todo(s)", len(todoIDs))),
				)
			}

			// Convert comment through rich text pipeline
			commentHTML := comment
			var mentionNotice string
			if comment != "" {
				var pipelineErr error
				commentHTML, pipelineErr = richTextToHTML(cmd, comment)
				if pipelineErr != nil {
					return pipelineErr
				}
				commentHTML, pipelineErr = resolveLocalImages(cmd, app, commentHTML)
				if pipelineErr != nil {
					return pipelineErr
				}
				mentionResult, pipelineErr := resolveMentions(cmd.Context(), app.Names, mentionScope(app, project), commentHTML)
				if pipelineErr != nil {
					return pipelineErr
				}
				commentHTML = mentionResult.HTML
				mentionNotice = unresolvedMentionWarning(mentionResult.Unresolved)
			}

			// Execute actions
			result := SweepResult{
				Count:          len(todoIDs),
				Comment:        comment,
				CompleteAction: complete,
			}

			for _, todoID := range todoIDs {
				result.Swept = append(result.Swept, todoID)

				// Add comment if specified
				if comment != "" {
					req := &basecamp.CreateCommentRequest{Content: commentHTML}
					_, commentErr := app.Account().Comments().Create(cmd.Context(), todoID, req)
					if commentErr != nil {
						result.CommentFailed = append(result.CommentFailed, todoID)
					} else {
						result.Commented = append(result.Commented, todoID)
					}
				}

				// Complete if specified
				if complete {
					completeErr := app.Account().Todos().Complete(cmd.Context(), todoID)
					if completeErr != nil {
						result.CompleteFailed = append(result.CompleteFailed, todoID)
					} else {
						result.Completed = append(result.Completed, todoID)
					}
				}
			}

			summary := fmt.Sprintf("Swept %d todo(s)", len(result.Swept))
			if len(result.Commented) > 0 {
				summary += fmt.Sprintf(", commented %d", len(result.Commented))
			}
			if len(result.Completed) > 0 {
				summary += fmt.Sprintf(", completed %d", len(result.Completed))
			}

			respOpts := []output.ResponseOption{
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "list",
						Cmd:         fmt.Sprintf("basecamp todos list --in %s", project),
						Description: "List todos",
					},
				),
			}
			if mentionNotice != "" {
				respOpts = append(respOpts, output.WithDiagnostic(mentionNotice))
			}
			return app.OK(result, respOpts...)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.Flags().StringVarP(&todoset, "todoset", "t", "", "Todoset ID (for projects with multiple todosets)")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Filter by assignee")
	cmd.Flags().BoolVar(&overdueOnly, "overdue", false, "Filter overdue todos")
	cmd.Flags().StringVarP(&comment, "comment", "c", "", "Comment to add to matching todos; use - to read from stdin")
	cmd.Flags().BoolVar(&complete, "complete", false, "Mark matching todos as complete")
	cmd.Flags().BoolVar(&complete, "done", false, "Mark matching todos as complete (alias)")
	cmd.Flags().BoolVarP(&dryRun, "dry-run", "n", false, "Preview without making changes")

	allowDash(cmd, "flag:comment")

	// Register tab completion for flags
	completer := completion.NewCompleter(nil)
	_ = cmd.RegisterFlagCompletionFunc("project", completer.ProjectNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("in", completer.ProjectNameCompletion())
	_ = cmd.RegisterFlagCompletionFunc("assignee", completer.PeopleNameCompletion())

	addRichTextFormatFlag(cmd)
	return cmd
}

// getTodosForSweep gets todos matching the sweep filters.
func getTodosForSweep(cmd *cobra.Command, app *appctx.App, project, todosetFlag, assignee string, overdue bool) ([]basecamp.Todo, error) {
	// Resolve assignee name to ID if provided
	var assigneeID int64
	if assignee != "" {
		resolvedID, _, err := app.Names.ResolvePerson(cmd.Context(), assignee)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve assignee '%s': %w", assignee, err)
		}
		assigneeID, _ = strconv.ParseInt(resolvedID, 10, 64)
	}

	// Get todoset ID from project dock (with interactive fallback for multi-todoset projects)
	// The picker for a missing saved project is skipped here, as sweep skips the
	// one for no project at all: it acts on everything it finds.
	resolvedTodoset, err := app.Resolve().Todoset(cmd.Context(), project, todosetFlag)
	if err != nil {
		return nil, err
	}
	todosetID, err := strconv.ParseInt(resolvedTodoset.ToolID, 10, 64)
	if err != nil {
		return nil, output.ErrUsage("Invalid todoset ID")
	}

	// Get todolists via SDK
	todolistsResult, err := app.Account().Todolists().List(cmd.Context(), todosetID, nil)
	if err != nil {
		return nil, convertSDKError(err)
	}

	// Aggregate todos from all todolists
	var allTodos []basecamp.Todo
	for _, tl := range todolistsResult.Todolists {
		todosResult, err := app.Account().Todos().List(cmd.Context(), tl.ID, nil)
		if err != nil {
			continue // Skip failed todolists
		}
		allTodos = append(allTodos, todosResult.Todos...)
	}

	// Apply filters
	var result []basecamp.Todo
	for _, todo := range allTodos {
		// Skip completed todos
		if todo.Completed {
			continue
		}

		// Filter by assignee
		if assigneeID != 0 {
			found := false
			for _, a := range todo.Assignees {
				if a.ID == assigneeID {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		// Filter overdue
		if overdue {
			if todo.DueOn == "" {
				continue
			}
			// Compare date strings directly (timezone-safe)
			today := time.Now().Format("2006-01-02")
			if todo.DueOn >= today {
				continue // Not overdue
			}
		}

		result = append(result, todo)
	}

	return result, nil
}

func reopenTodos(cmd *cobra.Command, todoIDs []string) error {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return fmt.Errorf("app not initialized")
	}

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Extract IDs from URLs (handles both plain IDs and URLs)
	extractedIDs, err := extractIDs(todoIDs)
	if err != nil {
		return err
	}

	var reopenedTodos []basecamp.Todo
	var failed []string
	var firstAPIErr error

	for _, todoIDStr := range extractedIDs {
		todoID, err := strconv.ParseInt(todoIDStr, 10, 64)
		if err != nil {
			failed = append(failed, todoIDStr)
			continue
		}
		err = app.Account().Todos().Uncomplete(cmd.Context(), todoID)
		if err != nil {
			failed = append(failed, todoIDStr)
			if firstAPIErr == nil {
				firstAPIErr = err
			}
			continue
		}
		// Fetch the reopened todo to show it
		todo, err := app.Account().Todos().Get(cmd.Context(), todoID)
		if err != nil {
			reopenedTodos = append(reopenedTodos, basecamp.Todo{ID: todoID})
		} else {
			reopenedTodos = append(reopenedTodos, *todo)
		}
	}

	// If all operations failed, return an error for automation
	if len(reopenedTodos) == 0 && len(failed) > 0 {
		if firstAPIErr != nil {
			converted := convertSDKError(firstAPIErr)
			var outErr *output.Error
			if errors.As(converted, &outErr) {
				return &output.Error{
					Code:       outErr.Code,
					Message:    fmt.Sprintf("Failed to reopen todos %s: %s", strings.Join(failed, ", "), outErr.Message),
					Hint:       outErr.Hint,
					HTTPStatus: outErr.HTTPStatus,
					Retryable:  outErr.Retryable,
					Cause:      outErr,
				}
			}
			return fmt.Errorf("failed to reopen todos %s: %w", strings.Join(failed, ", "), converted)
		}
		return output.ErrUsage(fmt.Sprintf("Invalid todo ID(s): %s", strings.Join(failed, ", ")))
	}

	summary := fmt.Sprintf("Reopened %d todo(s)", len(reopenedTodos))
	if len(failed) > 0 {
		summary = fmt.Sprintf("Reopened %d, failed %d", len(reopenedTodos), len(failed))
	}

	breadcrumbs := []output.Breadcrumb{
		{
			Action:      "complete",
			Cmd:         fmt.Sprintf("basecamp todos complete %s", extractedIDs[0]),
			Description: "Complete todo",
		},
	}

	if len(reopenedTodos) == 1 {
		return app.OK(reopenedTodos[0],
			output.WithEntity("todo"),
			output.WithSummary(summary),
			output.WithBreadcrumbs(breadcrumbs...),
		)
	}

	return app.OK(reopenedTodos,
		output.WithEntity("todo"),
		output.WithSummary(summary),
		output.WithBreadcrumbs(breadcrumbs...),
	)
}

func newTodosPositionCmd() *cobra.Command {
	var (
		position  int
		list      string
		toProject string
		toList    string
	)

	cmd := &cobra.Command{
		Use:     "position <id|url>...",
		Aliases: []string{"move", "reorder"},
		Short:   "Move to-dos to a list in this or another project, or reorder one",
		Long: `Move to-dos into a to-do list in any project, as the web's Move… does, or
reorder a to-do within its project. Both are "todos move".

Move to another project with --to-project and --to-list. Each to-do gets a
new ID there; the command waits for Basecamp and prints the moved to-dos:
  basecamp todos move 789 --to-project "Marketing" --to-list "Launch"
  basecamp todos move 789 790 791 --to-project "Marketing" --to-list "Launch"
  basecamp todos move 789 --to-list https://3.basecamp.com/0000123/buckets/456/todolists/321

Reorder within its list, or move to another list in the same project and keep
its ID, with --to (1 = top) and --list:
  basecamp todos move 789 --to 1
  basecamp todos move 789 --to 1 --list "Sprint 1" --in myproject
  basecamp todos move <todo-url> --to 1 --list <todolist-url>

A to-do takes on its list's visibility to clients, so one hidden from clients
goes into a list they can see only with --visible-to-clients.`,
		Annotations: map[string]string{
			"agent_notes": "--to-project/--to-list file the to-dos into a to-do list in any project (the web's Move…): --to-list takes a list ID, URL, or a name looked up in --to-project; --to-project alone needs a project with one to-do list. " +
				"Several IDs move one by one; each is reported, and the command fails if any failed, naming which moved. " +
				"A filed to-do gets a NEW id (data.id; the old one is data.source_id); the old id stops accepting changes, and reading it follows the move. " +
				"Basecamp refuses a group as the destination (use its list), an archived list, and the list the to-do is already in. " +
				"--to/--list reorder one to-do or move it to another list in its own project, keeping its id; a --list in another project fails with the --to-project command to run. " +
				"--to-project/--to-list cannot be combined with --to, --position or --list. " +
				todoVisibilityNotes,
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>...")
			}

			if cmd.Flags().Changed("to-project") || cmd.Flags().Changed("to-list") {
				if cmd.Flags().Changed("to") || cmd.Flags().Changed("position") || list != "" {
					return output.ErrUsageHint(
						"--to-project and --to-list cannot be combined with --to, --position or --list",
						"--list and --to reorder within the to-do's own project; for the destination list with --to-project, use --to-list",
					)
				}
				return fileTodos(cmd, basecamp.FilingMove, args, toProject, toList, false)
			}
			if len(args) > 1 {
				return output.ErrUsageHint(
					"--to reorders one to-do at a time",
					"To move several to-dos into a list, use --to-list <list> (with --to-project <project> for a list name)",
				)
			}

			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			if position == 0 {
				return output.ErrUsage("--to is required (1 = top)")
			}
			if cmd.Flags().Changed(visibleToClientsFlag) && list == "" {
				return output.ErrUsage("--visible-to-clients applies only to a to-do moved to another list with --to-list, --to-project or --list")
			}

			// Extract todo ID and project from URL if provided
			todoIDStr, todoProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

			todoID, err := strconv.ParseInt(todoIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid todo ID")
			}

			// Resolve destination todolist when --list is provided
			var parentID *int64
			exposes := false
			if list != "" {
				listIDStr, listProjectID, err := extractWithProject(list)
				if err != nil {
					return err
				}

				// When --list is a URL, validate it's a todolist URL — not a
				// todo, project, or collection URL that would silently extract
				// the wrong ID.
				if parsed := urlarg.Parse(list); parsed != nil {
					if parsed.RecordingID == "" || parsed.Type != "todolists" {
						return output.ErrUsage("Expected a todolist URL (.../todolists/<id>), " +
							"or pass a todolist ID or name.")
					}
				}

				// Build project context: todo URL > --in flag > config
				project := todoProjectID
				if project == "" {
					project = app.Flags.Project
				}
				if project == "" {
					project = app.Config.ProjectID
				}

				// Resolve project name to numeric ID only when needed:
				// cross-project URL validation or todolist name resolution.
				resolvedProject := project
				needsResolve := (todoProjectID != "" && listProjectID != "") || !isNumeric(listIDStr)
				if needsResolve && project != "" && !isNumeric(project) {
					rp, _, resolveErr := app.Names.ResolveProject(cmd.Context(), project)
					if resolveErr != nil {
						return resolveErr
					}
					resolvedProject = rp
				}

				// The reposition only moves a to-do between lists of its own
				// project. Both URLs name their projects, so a mismatch is
				// refused here; readListInTodosProject reads both otherwise.
				if todoProjectID != "" && listProjectID != "" && resolvedProject != listProjectID {
					return foreignListError(todoID, todoProjectID, listIDStr, listProjectID)
				}

				// Resolve todolist name to ID when not already numeric
				if !isNumeric(listIDStr) {
					if resolvedProject == "" {
						return output.ErrUsage("--in is required to resolve todolist names")
					}
					resolved, resolveErr := resolveTodolistInTodoset(cmd, app, listIDStr, &resolvedProject, "")
					if resolveErr != nil {
						return resolveErr
					}
					listIDStr = resolved
				}

				listID, parseErr := strconv.ParseInt(listIDStr, 10, 64)
				if parseErr != nil {
					return output.ErrUsage("Invalid todolist ID")
				}
				todo, destination, err := readListInTodosProject(cmd, app, todoID, listID)
				if err != nil {
					return err
				}
				if destination == nil && cmd.Flags().Changed(visibleToClientsFlag) {
					return output.ErrUsage("--visible-to-clients does not apply: a to-do directly in To-dos, in no list, is always hidden from clients")
				}
				if destination != nil {
					if exposes, err = todoShowsClients(cmd.Context(), app, todo, destination); err != nil {
						return err
					}
					if exposes && flagValue(cmd, visibleToClientsFlag) != "true" {
						return hiddenFromClientsError(todo.ID, todo.Title, destination, "the to-do and its comments")
					}
				}
				parentID = &listID
			}

			err = app.Account().Todos().Reposition(cmd.Context(), todoID, position, parentID)
			if err != nil {
				err = convertSDKError(err)
				if exposes && !refusedBeforeFiling(output.AsError(err)) {
					return sayClientsMaySee(err, "it")
				}
				return err
			}

			summary := fmt.Sprintf("Moved todo #%d to position %d", todoID, position)
			if parentID != nil {
				summary = fmt.Sprintf("Moved todo #%d to list #%d at position %d", todoID, *parentID, position)
			}
			if exposes {
				summary += "; " + clientsSeeItNow
			}

			response := map[string]any{"repositioned": true, "position": position}
			if parentID != nil {
				response["todolist_id"] = *parentID
			}

			return app.OK(response,
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp todos show %d", todoID),
						Description: "View todo",
					},
				),
			)
		},
	}

	cmd.Flags().IntVar(&position, "to", 0, "Target position, 1-based (1 = top)")
	cmd.Flags().IntVar(&position, "position", 0, "Target position (alias for --to)")
	cmd.Flags().StringVarP(&list, "list", "l", "", "With --to: a list in the to-do's own project to move it into, keeping its id (ID, name, or URL); for another project use --to-list")
	addToListFlags(cmd, &toProject, &toList, "Move the to-dos")

	return guardFilingFlags(cmd)
}

const todoVisibilityNotes = "A to-do takes on its list's visibility to clients, so one hidden from clients is refused when the destination list is visible to them. " +
	"Never add --visible-to-clients on your own: it shows the to-do and its comments to clients, so ask the person first. " +
	"A public link on the destination list shows the to-do to anyone who has the link, and nothing here detects one."

func newTodosCopyCmd() *cobra.Command {
	var toProject, toList string
	var includeComments bool

	cmd := &cobra.Command{
		Use:   "copy <id|url>...",
		Short: "Copy to-dos to a list in this or another project",
		Long: `Copy to-dos into a to-do list, as the web's Copy… does. The originals stay
where they are.

With no destination, each copy goes into the list its to-do is in:
  basecamp todos copy 789
  basecamp todos copy 789 --to-project "Marketing" --to-list "Launch"
  basecamp todos copy 789 790 791 --to-list 1069479999 --include-comments
  basecamp todos copy 789 --to-list https://3.basecamp.com/0000123/buckets/456/todolists/321

A to-do takes on its list's visibility to clients, so one hidden from clients
is copied into a list they can see only with --visible-to-clients.

Basecamp makes each copy in the background; the command waits for it and
shows the new to-dos.`,
		Annotations: map[string]string{
			"agent_notes": "Without --to-project/--to-list each copy goes into the list its to-do is in. " +
				"--to-list takes a list ID, URL, or a name looked up in --to-project; --to-project alone needs a project with one to-do list. " +
				"Several IDs copy one by one; each is reported, and the command fails if any failed, naming which were copied. " +
				"Output is the new to-do; its id is data.id and the original's is data.source_id. " +
				"Basecamp refuses a group as the destination (use its list) and an archived list. " +
				"Never re-run a copy that failed with in_progress or a may-have-started hint: each run makes another copy; check an in_progress one with basecamp filings show <filing id>. " +
				todoVisibilityNotes,
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>...")
			}
			return fileTodos(cmd, basecamp.FilingCopy, args, toProject, toList, includeComments)
		},
	}

	addToListFlags(cmd, &toProject, &toList, "Copy the to-dos")
	cmd.Flags().BoolVar(&includeComments, "include-comments", false, "Copy the to-dos' comments too")

	return guardFilingFlags(cmd)
}

// fileTodos moves or copies to-dos into a to-do list, one filing each, as the
// web's Move… and Copy… do. Every to-do is read before any is filed, so a bad
// ID, a to-do named twice or a to-do already in the destination stops the
// command before anything moves. A moved to-do's old id reads as its new one,
// so a to-do is named twice when two arguments read as the same to-do. With no
// destination, a copy goes into its to-do's own list.
func fileTodos(cmd *cobra.Command, kind basecamp.FilingType, args []string, toProject, toList string, includeComments bool) error {
	destinationSet := cmd.Flags().Changed("to-project") || cmd.Flags().Changed("to-list")
	if destinationSet {
		if err := validateToListFlags(toProject, toList); err != nil {
			return err
		}
	} else if cmd.Flags().Changed(visibleToClientsFlag) {
		return output.ErrUsage("--visible-to-clients applies only with --to-list or --to-project. To copy one hidden in the trash within its own list, name that list")
	}

	app := appctx.FromContext(cmd.Context())
	scope := newFollowUpScope(app)
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	var (
		refs   []filesMoveRef
		tokens []string
	)
	for _, arg := range args {
		for token := range strings.SplitSeq(arg, ",") {
			if token = strings.TrimSpace(token); token == "" {
				continue
			}
			ref, err := parseFilingRef(app, token, "to-do", "todos", "…/todos/<id>")
			if err != nil {
				return err
			}
			refs = append(refs, ref)
			tokens = append(tokens, token)
		}
	}
	if len(refs) == 0 {
		return missingArg(cmd, "<id|url>...")
	}

	var destination *basecamp.Todolist
	if destinationSet {
		var err error
		if destination, err = resolveFilingTodolist(cmd, app, toProject, toList); err != nil {
			return err
		}
	}

	filings := make([]recordingFiling, 0, len(refs))
	named := filingNames{}
	for i, ref := range refs {
		todo, err := app.Account().Todos().Get(cmd.Context(), ref.id)
		if err != nil {
			return convertSDKError(err)
		}
		if err := requireFilableTodo(todo, ref.id); err != nil {
			return err
		}
		if err := named.add("to-do", tokens[i], todo.ID); err != nil {
			return err
		}
		if err := rejectProjectConflict(cmd, app, "to-do", "", ref.project, todo.Bucket.ID); err != nil {
			return err
		}
		home, lists, err := todoLists(cmd, app, todo)
		if err != nil {
			return err
		}
		into := destination
		if into == nil {
			into = home
		}
		if into == nil {
			return output.ErrUsageHint(
				fmt.Sprintf("To-do #%d is loose in its project's To-dos, not in a list, so a copy needs a destination list", todo.ID),
				fmt.Sprintf("Name the list (an ID or name) to copy it into: basecamp todos copy %d --to-project %d --to-list <list>", todo.ID, todo.Bucket.ID),
			)
		}
		if kind == basecamp.FilingMove && slices.Contains(lists, into.ID) {
			return output.ErrUsageHint(
				fmt.Sprintf("To-do #%d is already in to-do list %d (%s)", todo.ID, into.ID, into.Name),
				fmt.Sprintf("Reorder it there with: basecamp todos move %d --to <position>", todo.ID),
			)
		}
		// A to-do follows the list it is in, a moment later; a loose one is
		// always hidden.
		todo.VisibleToClients = home != nil && home.VisibleToClients && !exposure.KeptHidden(todo.Status, todo.VisibleToClients)
		filing := todoFiling(app, kind, todo, into, includeComments)
		if filing.exposes = into.VisibleToClients && !todo.VisibleToClients; filing.exposes && flagValue(cmd, visibleToClientsFlag) != "true" {
			what := "the to-do and its comments"
			if kind == basecamp.FilingCopy {
				what = "the copy"
			}
			return hiddenFromClientsError(todo.ID, todo.Title, into, what)
		}
		filings = append(filings, filing)
	}
	return runFilings(cmd, app, scope, filings)
}

// requireFilableTodo refuses what the to-do read returned when it is not a
// to-do, as a moved recording's old id can redirect to another kind.
func requireFilableTodo(todo *basecamp.Todo, requestedID int64) error {
	if todo.Bucket == nil || todo.Parent == nil {
		return output.ErrNotFound("to-do", strconv.FormatInt(requestedID, 10))
	}
	if todo.Type != "" && todo.Type != "Todo" {
		return output.ErrUsage(fmt.Sprintf("%d is a %s, not a to-do", requestedID, todo.Type))
	}
	return nil
}

// todoLists reads the list a to-do is in. home is the top-level list, which a
// copy with no destination goes into, since Basecamp files to-dos into lists,
// never groups. lists holds the to-do's group, if any, and its list: Basecamp
// refuses to move a to-do into either. A loose to-do sits on its To-dos, in
// no list, so it has neither and may be filed into any list.
func todoLists(cmd *cobra.Command, app *appctx.App, todo *basecamp.Todo) (home *basecamp.Todolist, lists []int64, err error) {
	if todo.Parent.Type == "Todoset" {
		return nil, nil, nil
	}
	parent, err := app.Account().Todolists().Get(cmd.Context(), todo.Parent.ID)
	if err != nil {
		return nil, nil, convertSDKError(err)
	}
	if isTodolistGroup(parent) {
		home, err = app.Account().Todolists().Get(cmd.Context(), parent.Parent.ID)
		if err != nil {
			return nil, nil, convertSDKError(err)
		}
		return home, []int64{parent.ID, home.ID}, nil
	}
	return parent, []int64{parent.ID}, nil
}

// todoFiling is a Move… or Copy… of a to-do into a to-do list.
func todoFiling(app *appctx.App, kind basecamp.FilingType, todo *basecamp.Todo, list *basecamp.Todolist, includeComments bool) recordingFiling {
	return recordingFiling{
		kind:            kind,
		sourceID:        todo.ID,
		noun:            "to-do",
		destinationID:   list.ID,
		includeComments: includeComments,
		destination:     fmt.Sprintf("to-do list %d (%s)", list.ID, list.Name),
		showCmd:         "basecamp todos show",
		lookFor:         copyLookFor(filingSource{id: todo.ID, typ: "Todo", status: string(todo.Status), title: todo.Title}, filingTarget{id: list.ID, title: list.Name, appURL: list.AppURL, projectID: todolistProjectID(list)}),
		read: func(ctx context.Context, id int64) (filedRecording, error) {
			filed, err := app.Account().Todos().Get(ctx, id)
			if err != nil {
				return filedRecording{}, err
			}
			result := filedTodo(filed, todo.ID)
			// What landed can read as hidden until Basecamp catches up with
			// its list.
			if (list.VisibleToClients || filed.VisibleToClients) && !todo.VisibleToClients {
				result.note = clientsSeeItNow
			}
			return result, nil
		},
	}
}

// filedTodoResult is a to-do that a move or copy made, with the id of the
// to-do it came from.
type filedTodoResult struct {
	*basecamp.Todo
	SourceID int64 `json:"source_id"`
}

func filedTodo(todo *basecamp.Todo, sourceID int64) filedRecording {
	breadcrumbs := []output.Breadcrumb{{
		Action:      "show",
		Cmd:         fmt.Sprintf("basecamp todos show %d", todo.ID),
		Description: "View the to-do",
	}}
	if todo.Bucket != nil && todo.Parent != nil {
		breadcrumbs = append(breadcrumbs, output.Breadcrumb{
			Action:      "list",
			Cmd:         fmt.Sprintf("basecamp todos list --in %d --list %d", todo.Bucket.ID, todo.Parent.ID),
			Description: "List the to-dos in its list",
		})
	}
	return filedRecording{
		result:      filedTodoResult{Todo: todo, SourceID: sourceID},
		id:          todo.ID,
		bucket:      todo.Bucket,
		parent:      todo.Parent,
		breadcrumbs: breadcrumbs,
	}
}

// todoShowsClients reports whether putting a to-do in dest, a list or group,
// makes it visible to clients when it was hidden. A to-do follows the list it
// is in; a loose one is always hidden.
func todoShowsClients(ctx context.Context, app *appctx.App, todo *basecamp.Todo, dest *basecamp.Todolist) (bool, error) {
	seen, err := clientsSee(ctx, app, dest)
	if err != nil || !seen {
		return false, err
	}
	if todo.Parent == nil || todo.Parent.Type != "Todolist" || exposure.KeptHidden(todo.Status, todo.VisibleToClients) {
		return true, nil
	}
	list, err := app.Account().Todolists().Get(ctx, todo.Parent.ID)
	if err != nil {
		return false, convertSDKError(err)
	}
	seen, err = clientsSee(ctx, app, list)
	return !seen, err
}

// readListInTodosProject reads a to-do and the --list it is to move into, and
// refuses a --list in another project before the
// reposition, which only moves a to-do within its own project. The reposition
// also takes the project's To-dos, which moves the to-do out of its list; the
// list is nil then.
func readListInTodosProject(cmd *cobra.Command, app *appctx.App, todoID, listID int64) (*basecamp.Todo, *basecamp.Todolist, error) {
	todo, err := app.Account().Todos().Get(cmd.Context(), todoID)
	if err != nil {
		return nil, nil, convertSDKError(err)
	}
	list, err := app.Account().Todolists().Get(cmd.Context(), listID)
	if err != nil && basecamp.AsError(err).Code == basecamp.CodeNotFound {
		todoset, todosetErr := app.Account().Todosets().Get(cmd.Context(), listID)
		if todosetErr != nil {
			return nil, nil, convertSDKError(err)
		}
		if todo.Bucket == nil || todoset.Bucket == nil || todo.Bucket.ID == todoset.Bucket.ID {
			return todo, nil, nil
		}
		return nil, nil, output.ErrUsageHint(
			fmt.Sprintf("To-dos %d is in project %d, not in the to-do's project %d", todoset.ID, todoset.Bucket.ID, todo.Bucket.ID),
			fmt.Sprintf("--list only moves a to-do within its project, and Basecamp moves one to another project only into a to-do list: basecamp todos move %d --to-project %d --to-list <list>", todo.ID, todoset.Bucket.ID),
		)
	}
	if err != nil {
		return nil, nil, convertSDKError(err)
	}
	if todo.Bucket == nil || list.Bucket == nil || todo.Bucket.ID == list.Bucket.ID {
		return todo, list, nil
	}
	return nil, nil, foreignListError(todo.ID, strconv.FormatInt(todo.Bucket.ID, 10), strconv.FormatInt(list.ID, 10), strconv.FormatInt(list.Bucket.ID, 10))
}

func foreignListError(todoID int64, todoProjectID, listID, listProjectID string) error {
	return output.ErrUsageHint(
		fmt.Sprintf("To-do list %s is in project %s, not in the to-do's project %s", listID, listProjectID, todoProjectID),
		fmt.Sprintf("--list only moves a to-do within its project. To move it to that list, run: basecamp todos move %d --to-project %s --to-list %s", todoID, listProjectID, listID),
	)
}
