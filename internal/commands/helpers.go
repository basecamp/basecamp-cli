package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/names"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/stdinarg"
	"github.com/basecamp/basecamp-cli/internal/tui/resolve"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// missingArg shows help in interactive TTY mode, returns a structured usage
// error naming the missing argument in non-interactive command mode.
// The hint includes both the usage pattern and a concrete example
// (if cmd.Example is set).
func missingArg(cmd *cobra.Command, arg string) error {
	if isNonInteractiveCommand(cmd) {
		hint := "Usage: " + cmd.UseLine()
		if cmd.Example != "" {
			if first, _, ok := strings.Cut(cmd.Example, "\n"); ok {
				hint += "\nExample: " + strings.TrimSpace(first)
			} else {
				hint += "\nExample: " + strings.TrimSpace(cmd.Example)
			}
		}
		return output.ErrUsageHint(arg+" required", hint)
	}
	return cmd.Help()
}

// noChanges shows help in interactive TTY mode, returns a structured usage
// error in non-interactive command mode when an update command has no fields.
func noChanges(cmd *cobra.Command) error {
	if isNonInteractiveCommand(cmd) {
		hint := "Usage: " + cmd.UseLine()
		if cmd.Example != "" {
			if first, _, ok := strings.Cut(cmd.Example, "\n"); ok {
				hint += "\nExample: " + strings.TrimSpace(first)
			} else {
				hint += "\nExample: " + strings.TrimSpace(cmd.Example)
			}
		}
		return output.ErrUsageHint("No update fields specified", hint)
	}
	return cmd.Help()
}

// machineReadsThisOutput reports whether the envelope being written will be
// parsed by a program rather than read by a person.
func machineReadsThisOutput(cmd *cobra.Command) bool {
	app := appctx.FromContext(cmd.Context())
	if app == nil || app.Output == nil {
		return isMachineOutput(cmd)
	}
	switch app.Output.EffectiveFormat() {
	case output.FormatStyled, output.FormatMarkdown:
		// Both are written to be read: styled for a terminal, Markdown for a
		// file or a pager like glow. Redirecting either does not change that.
		return false
	default:
		// JSON, quiet, ids, count — parsed, not read.
		return true
	}
}

// deleteNeedsForce reports whether a delete in this invocation's context would
// have to carry --force: either no confirmation will be shown (machine output),
// or one would be shown to stdio that cannot answer it.
//
// The three clauses are the three distinct ways a confirmation fails to happen,
// and each needs its own question:
//
//   - BASECAMP_NONINTERACTIVE: the operator said never prompt me.
//   - machineReadsThisOutput: a program is parsing this, so no prompt is shown.
//     Deliberately NOT isNonInteractiveCommand, whose isMachineOutput treats any
//     redirected stdout as machine — that would demand --force for
//     `chat delete … --md >report.md` even though the confirmation draws to a
//     terminal stderr and a person can answer it.
//   - InteractivePrompt: a prompt would be shown but nothing could answer it.
//
// This is about the invocation running now. A breadcrumb suggesting a *future*
// delete asks a narrower question — see deleteLineCmd, which uses the audience
// clause alone, because the current process's stdin and env say nothing about
// the terminal the reader will paste into.
func deleteNeedsForce(cmd *cobra.Command) bool {
	return config.NonInteractiveEnv() || machineReadsThisOutput(cmd) || !stdinarg.InteractivePrompt()
}

// ensureDeleteConfirmable gates a permanent, non-trashable delete on one
// invariant: it happens only when the caller said --force, or when a
// confirmation will actually be shown and can actually be answered.
//
// That leaves exactly three outcomes, and no fourth:
//
//   - --force: proceed. The caller stated the intent explicitly.
//   - a confirmation that will be shown and can be answered: prompt, and let
//     the answer decide.
//   - anything else: refuse, naming --force, before any lookup or request.
//
// The "anything else" is two distinct cases that used to end differently.
// Machine-output mode skips the prompt entirely, so the delete went through
// unconfirmed — `basecamp chat delete <id> --json` destroyed a message with no
// statement of intent anywhere in the invocation. And a terminal with stdin
// redirected did not skip the prompt at all: the old gate looked at flags, the
// env var and stdout, never stdin, so the confirmation was shown to an agent
// with nothing to type, and bubbletea answers a non-terminal stdin by opening
// /dev/tty and waiting on the real terminal.
//
// Both are the same failure — a destructive act with nobody affirming it — so
// both get the same answer. Requiring the flag precisely where no human can
// confirm is the point; it is not an obstacle to a caller who means it, since
// --force is one word and already the documented form.
//
// It asks InteractivePrompt rather than InteractiveStdio because the
// confirmation is a huh form, which draws to stderr.
//
// isNonInteractiveCommand is deliberately bypassed, not widened. The delete path
// no longer consults it at all — machineReadsThisOutput asks the narrower
// question this needs — and it is left untouched because its other callers
// (missingArg, noChanges) use it to choose between help and a structured error,
// where widening would move behavior across many commands.
func ensureDeleteConfirmable(cmd *cobra.Command, force bool) error {
	if force || !deleteNeedsForce(cmd) {
		return nil
	}
	// Name the requirement, not one end of it: this also fires when stdin is a
	// terminal but stderr is redirected, where the confirmation would be drawn
	// somewhere nobody can see it.
	return output.ErrUsageHint(
		"Permanent deletion needs --force here",
		"Nothing can confirm this delete: it is not trashable and cannot be undone. "+
			"Machine-output modes show no prompt at all, and confirming interactively needs a "+
			"terminal on both stdin and stderr. Pass --force to state the intent explicitly.")
}

// isNonInteractiveCommand returns true when command-level flows should avoid
// human prompts or help screens, without implying a machine output format.
func isNonInteractiveCommand(cmd *cobra.Command) bool {
	return config.NonInteractiveEnv() || isMachineOutput(cmd)
}

// isMachineOutput returns true when the command output is intended for machine
// consumption: --agent, --json, --quiet, piped stdout, etc.
func isMachineOutput(cmd *cobra.Command) bool {
	if app := appctx.FromContext(cmd.Context()); app != nil {
		if app.IsMachineOutput() {
			return true
		}
	}
	// Fallback: check output-mode flags directly (app may not be initialized)
	pf := cmd.Root().PersistentFlags()
	for _, flag := range []string{"agent", "json", "quiet", "ids-only", "count"} {
		if v, _ := pf.GetBool(flag); v {
			return true
		}
	}
	// Non-TTY stdout → machine consumer (matches FormatAuto behavior)
	if f, ok := cmd.OutOrStdout().(*os.File); ok {
		fi, err := f.Stat()
		if err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
			return true
		}
	}
	return false
}

// DockTool represents a tool in a project's dock.
type DockTool struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	ID      int64  `json:"id"`
	Enabled bool   `json:"enabled"`
	AppURL  string `json:"app_url"`
}

// getDockTools fetches a project's dock and partitions tools matching dockName
// into enabled and all (including disabled) slices. The account must be resolved
// before calling. An empty enabled slice is not an error.
func getDockTools(ctx context.Context, app *appctx.App, projectID, dockName string) (enabled []DockTool, all []DockTool, err error) {
	// Account must already be resolved by calling command
	if app.Config.AccountID == "" {
		return nil, nil, output.ErrUsage("Account must be resolved before accessing dock tools")
	}

	dock, err := getProjectDock(ctx, app, projectID)
	if err != nil {
		return nil, nil, err
	}

	for _, item := range dock {
		if item.Name == dockName {
			tool := DockTool{Name: item.Name, Title: item.Title, ID: item.ID, Enabled: item.Enabled, AppURL: item.AppURL}
			all = append(all, tool)
			if tool.Enabled {
				enabled = append(enabled, tool)
			}
		}
	}
	return enabled, all, nil
}

// getProjectDock reads a project's dock through the SDK's typed project read.
// projectID is a resolved project ID; one that is not a number names no
// project.
func getProjectDock(ctx context.Context, app *appctx.App, projectID string) ([]basecamp.DockItem, error) {
	id, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil {
		return nil, output.ErrNotFound("project", projectID)
	}
	project, err := app.Account().Projects().Get(ctx, id)
	if err != nil {
		if isSDKNotFound(err) {
			notFound := output.ErrNotFound("Project", projectID)
			notFound.Cause = err
			return nil, notFound
		}
		return nil, convertSDKError(err)
	}
	return project.Dock, nil
}

// dockToolNotFoundError builds a structured not-found error for a dock tool,
// distinguishing "disabled" from "absent".
func dockToolNotFoundError(all []DockTool, dockName, projectID, friendlyName string) error {
	for _, tool := range all {
		if tool.Name == dockName && !tool.Enabled {
			return output.ErrNotFoundHint(friendlyName, projectID,
				fmt.Sprintf("%s is disabled for this project", strings.ToUpper(friendlyName[:1])+friendlyName[1:]))
		}
	}
	return output.ErrNotFoundHint(friendlyName, projectID, fmt.Sprintf("Project has no %s", friendlyName))
}

// requireNumericID rejects an explicitly supplied dock or container ID that is
// not numeric. getDockToolID returns an explicit value verbatim — there is no
// name resolution for these — so the check needs neither an account nor the
// network, and commands that also read a "-" input run it before the read
// rather than discovering it after a request is already being built.
func requireNumericID(value, label string) error {
	if value == "" {
		return nil
	}
	if _, err := strconv.ParseInt(value, 10, 64); err != nil {
		return output.ErrUsage("Invalid " + label)
	}
	return nil
}

// parseDueDate resolves a --due value to the YYYY-MM-DD date Basecamp stores.
// dateparse.Parse returns input it does not recognize unchanged, so without
// this check a bad value would fail only at the server.
func parseDueDate(raw string) (string, error) {
	parsed := dateparse.Parse(raw)
	if _, err := time.Parse("2006-01-02", parsed); err != nil {
		return "", output.ErrUsage(fmt.Sprintf("Invalid due date: %q", raw))
	}
	return parsed, nil
}

// getDockToolID retrieves a dock tool ID from a project, handling the multi-dock case.
//
// When multiple tools of the same type exist in the project:
//   - If explicitID is provided, it is returned as-is
//   - Otherwise, an error is returned listing the available tools;
//     if flagName is non-empty, the hint directs users to that flag
//
// When exactly one tool exists, its ID is returned.
// When no tools of the type exist, a not found error is returned.
func getDockToolID(ctx context.Context, app *appctx.App, projectID, dockName, explicitID, friendlyName, flagName string) (string, error) {
	// If explicit ID provided, use it directly
	if explicitID != "" {
		return explicitID, nil
	}

	enabled, all, err := getDockTools(ctx, app, projectID, dockName)
	if err != nil {
		return "", err
	}

	switch len(enabled) {
	case 0:
		return "", dockToolNotFoundError(all, dockName, projectID, friendlyName)

	case 1:
		return fmt.Sprintf("%d", enabled[0].ID), nil

	default:
		// Multiple tools found - require explicit selection
		lines := make([]string, 0, len(enabled))
		for _, tool := range enabled {
			title := tool.Title
			if title == "" {
				title = friendlyName
			}
			lines = append(lines, fmt.Sprintf("  %d  %s", tool.ID, title))
		}
		var instruction string
		if flagName != "" {
			instruction = fmt.Sprintf("Specify one with --%s <id>:", flagName)
		} else {
			instruction = "Specify one by ID:"
		}
		hint := fmt.Sprintf("%s\n%s", instruction, strings.Join(lines, "\n"))
		return "", &output.Error{
			Code:    output.CodeAmbiguous,
			Message: fmt.Sprintf("Multiple %s found", output.PluralNoun(friendlyName)),
			Hint:    hint,
		}
	}
}

// getProjectToolID is getDockToolID for the project a command works in, which
// may be a saved one that is gone: see withSavedProjectFallback.
func getProjectToolID(cmd *cobra.Command, app *appctx.App, projectID *string, dockName, explicitID, friendlyName, flagName string) (string, error) {
	var toolID string
	err := withSavedProjectFallback(cmd, app, projectID, func(projectID string) (err error) {
		toolID, err = getDockToolID(cmd.Context(), app, projectID, dockName, explicitID, friendlyName, flagName)
		return err
	})
	return toolID, err
}

// isNumeric checks if a string contains only digits (for ID detection).
func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ensureAccount resolves the account ID if not already configured.
// This enables interactive prompts when --account flag and config are both missing.
// After resolution, validates the account ID is numeric and updates the name resolver.
func ensureAccount(cmd *cobra.Command, app *appctx.App) error {
	if app.Config.AccountID != "" {
		// Still need to validate and sync with name resolver
		if err := app.RequireAccount(); err != nil {
			return err
		}
		app.Names.SetAccountID(app.Config.AccountID)
		return nil
	}
	resolved, err := app.Resolve().Account(cmd.Context())
	if err != nil {
		return err
	}
	app.Config.AccountID = resolved.Value

	// Validate the resolved account ID is numeric (required by SDK.ForAccount)
	if err := app.RequireAccount(); err != nil {
		return err
	}

	// Update the name resolver with the new account ID
	app.Names.SetAccountID(resolved.Value)
	return nil
}

// followUpScope is what an advertised follow-up command must name to act on the
// same profile and account when run in a fresh process. The active profile is
// always named: the shell it is pasted into may have another BASECAMP_PROFILE,
// and a profile picked interactively is not picked again. An account given with
// --account, adopted from a URL or picked interactively lasts only for this run,
// so it is named too. Any other account comes back with the profile or config.
type followUpScope struct {
	profile          string
	accountInherited bool
}

// newFollowUpScope reads the scope before the command resolves its account, so
// an account adopted from a URL or picked interactively (empty at entry) reads
// as process-local.
func newFollowUpScope(app *appctx.App) followUpScope {
	inherited := app.Config.AccountID != ""
	switch app.Config.Sources["account_id"] {
	case string(config.SourceFlag), string(config.SourcePrompt):
		inherited = false
	}
	return followUpScope{profile: app.Config.ActiveProfile, accountInherited: inherited}
}

// args returns the flags to append to a follow-up command, such as
// " --profile staging --account 123", or "" when it inherits both.
func (s followUpScope) args(accountID string) string {
	args := ""
	if s.profile != "" {
		args += " --profile " + richtext.ShellQuote(s.profile)
	}
	if !s.accountInherited && accountID != "" {
		args += " --account " + accountID
	}
	return args
}

// ensureProject resolves the project ID if not already configured.
// This enables interactive prompts when --project flag and config are both missing.
// The account must be resolved first (call ensureAccount before this).
func ensureProject(cmd *cobra.Command, app *appctx.App) error {
	// Check if project is already set via flag or config
	if app.Flags.Project != "" {
		app.Config.ProjectID = app.Flags.Project
		return nil
	}
	if app.Config.ProjectID != "" {
		return nil
	}

	// Try interactive resolution
	resolved, err := app.Resolve().Project(cmd.Context())
	if err != nil {
		return err
	}
	app.Config.ProjectID = resolved.Value
	return nil
}

// withSavedProjectFallback runs read, which looks something up in *projectID.
// When that is the project saved in the config or environment and Basecamp says
// it isn't there, it asks for another one, as if none were saved, puts it in
// *projectID and runs read again. So read must only read, and the caller must
// name the project by *projectID from then on.
//
// A project named on the command line is never swapped, and neither is one in a
// run that can't show a picker, so scripts and agents get the not-found error.
func withSavedProjectFallback(cmd *cobra.Command, app *appctx.App, projectID *string, read func(projectID string) error) error {
	err := read(*projectID)
	if !isNotFound(err) || !isSavedProject(cmd, app, *projectID) || !canPickProject(app) || !projectMissing(cmd, app, *projectID) {
		return err
	}

	picked, pickErr := pickProjectReplacing(cmd, app, *projectID)
	if pickErr != nil {
		return pickErr
	}
	hint := savedProjectHint(app)
	*projectID = picked.Value
	app.Config.ProjectID = picked.Value
	delete(app.Config.Sources, "project_id")
	// A saved to-do list belongs to the project that is gone.
	app.Config.TodolistID = ""
	fmt.Fprintf(cmd.ErrOrStderr(), "Using %s for this command. %s\n", richtext.SanitizeSingleLine(picked.Label), hint)
	return read(picked.Value)
}

// savedProjectHint says how to replace the saved project where it is set. A
// profile's or the environment's project wins over the one config project saves.
func savedProjectHint(app *appctx.App) string {
	switch app.Config.Sources["project_id"] {
	case string(config.SourceEnv):
		return "To stop being asked, change or unset BASECAMP_PROJECT_ID."
	case "profile":
		return fmt.Sprintf("To stop being asked, change project_id in the %q profile.", app.Config.ActiveProfile)
	default:
		return "To stop being asked, save another project: basecamp config project"
	}
}

// Swapped in tests, which have no terminal to pick in.
var (
	canPickProject = func(app *appctx.App) bool {
		return !app.IsMachineOutput() && app.Resolve().IsInteractive()
	}
	pickProjectReplacing = func(cmd *cobra.Command, app *appctx.App, missingID string) (*resolve.ResolvedValue, error) {
		return app.Resolve().ProjectReplacing(cmd.Context(), missingID)
	}
)

// isSavedProject reports whether projectID came from the config or environment
// rather than from the command line or a picker.
func isSavedProject(cmd *cobra.Command, app *appctx.App, projectID string) bool {
	source := app.Config.Sources["project_id"]
	if source == "" || source == string(config.SourceFlag) || app.Flags.Project != "" || projectFlagChanged(cmd) {
		return false
	}
	saved, err := strconv.ParseInt(app.Config.ProjectID, 10, 64)
	return err == nil && strconv.FormatInt(saved, 10) == projectID
}

// isNotFound reports whether err says something wasn't found, whether the SDK's
// own error or one a command built.
func isNotFound(err error) bool {
	var e *output.Error
	return isSDKNotFound(err) || errors.As(err, &e) && e.Code == output.CodeNotFound
}

// projectMissing asks Basecamp whether the project is there. A lookup in it can
// also fail as not found over a tool or a list, and that is no reason to leave it.
func projectMissing(cmd *cobra.Command, app *appctx.App, projectID string) bool {
	_, err := getProjectDock(cmd.Context(), app, projectID)
	return isSDKNotFound(err)
}

// ensureTodoset resolves the todoset ID from a project, with interactive fallback.
// If explicitTodosetID is provided (e.g. from --todoset flag), it is used directly.
// Otherwise, auto-selects when one todoset exists, or prompts when multiple exist.
func ensureTodoset(cmd *cobra.Command, app *appctx.App, projectID *string, explicitTodosetID string) (string, error) {
	var resolved *resolve.DockToolResult
	err := withSavedProjectFallback(cmd, app, projectID, func(projectID string) (err error) {
		resolved, err = app.Resolve().Todoset(cmd.Context(), projectID, explicitTodosetID)
		return err
	})
	if err != nil {
		return "", err
	}
	return resolved.ToolID, nil
}

// ensureTodolist resolves the todolist ID if not already configured.
// This enables interactive prompts when --list flag and config are both missing.
// The project must be resolved first (call ensureProject before this).
func ensureTodolist(cmd *cobra.Command, app *appctx.App, projectID *string, explicitTodosetID string) (string, error) {
	// Check if todolist is already set via flag or config
	if app.Flags.Todolist != "" {
		return app.Flags.Todolist, nil
	}
	if app.Config.TodolistID != "" {
		return app.Config.TodolistID, nil
	}

	// Try interactive resolution
	var resolved *resolve.ResolvedValue
	err := withSavedProjectFallback(cmd, app, projectID, func(projectID string) (err error) {
		resolved, err = app.Resolve().Todolist(cmd.Context(), projectID, explicitTodosetID)
		return err
	})
	if err != nil {
		return "", err
	}
	return resolved.Value, nil
}

// savedTodolist returns the to-do list saved in the config, or "" when there is
// none. A saved list is gone along with its saved project, so when the person
// picks another project the list is forgotten and none is returned.
func savedTodolist(cmd *cobra.Command, app *appctx.App, projectID *string) (string, error) {
	err := withSavedProjectFallback(cmd, app, projectID, func(projectID string) error {
		if app.Config.TodolistID == "" {
			return nil
		}
		_, _, err := app.Names.ResolveTodolist(cmd.Context(), app.Config.TodolistID, projectID)
		return err
	})
	return app.Config.TodolistID, err
}

// requireListInPickedProject refuses a to-do list outside the project the person
// just picked. A list ID resolves without its project, so the command would
// otherwise act in a project other than the one it named.
func requireListInPickedProject(cmd *cobra.Command, app *appctx.App, listID, projectID string) error {
	id, err := strconv.ParseInt(listID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid todolist ID")
	}
	list, err := app.Account().Todolists().Get(cmd.Context(), id)
	if err != nil {
		return notFoundOrConvert(err, "to-do list", listID)
	}
	if list.Bucket == nil || strconv.FormatInt(list.Bucket.ID, 10) == projectID {
		return nil
	}
	return output.ErrUsageHint(
		fmt.Sprintf("To-do list %s is in project %d, not in the project you picked (%s)", listID, list.Bucket.ID, projectID),
		fmt.Sprintf("To use that list, name its project: --in %d --list %s", list.Bucket.ID, listID),
	)
}

// resolveTodolistInTodoset resolves a todolist name or ID, scoped to a specific todoset
// when explicitTodosetID is non-empty. This ensures that --todoset actually constrains
// which todolists are visible for name resolution.
//
// When explicitTodosetID is empty, falls back to the project-wide name resolver.
func resolveTodolistInTodoset(cmd *cobra.Command, app *appctx.App, todolist string, projectID *string, explicitTodosetID string) (string, error) {
	// No todoset constraint — use the standard project-wide resolver
	if explicitTodosetID == "" {
		before := *projectID
		var resolved string
		err := withSavedProjectFallback(cmd, app, projectID, func(projectID string) (err error) {
			resolved, _, err = app.Names.ResolveTodolist(cmd.Context(), todolist, projectID)
			return err
		})
		if err == nil && *projectID != before && isNumeric(resolved) {
			err = requireListInPickedProject(cmd, app, resolved, *projectID)
		}
		if err != nil {
			return "", err
		}
		return resolved, nil
	}

	// Numeric ID passthrough — trust it regardless of todoset
	if isNumeric(todolist) {
		return todolist, nil
	}

	// Todoset-scoped name resolution: fetch todolists from only the specified
	// todoset and resolve the name within that set.
	todosetID, err := strconv.ParseInt(explicitTodosetID, 10, 64)
	if err != nil {
		return "", output.ErrUsage("Invalid todoset ID")
	}

	todolistsPath := fmt.Sprintf("/todosets/%d/todolists.json", todosetID)
	pages, err := app.Account().GetAll(cmd.Context(), todolistsPath)
	if err != nil {
		return "", convertSDKError(err)
	}

	// Build a name-resolution list from the scoped todolists
	type entry struct {
		id   int64
		name string
	}
	var entries []entry
	for _, raw := range pages {
		var tl struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &tl); err != nil {
			return "", fmt.Errorf("failed to parse todolist from todoset %s: %w", explicitTodosetID, err)
		}
		entries = append(entries, entry{id: tl.ID, name: tl.Name})
	}

	// Exact match
	inputLower := strings.ToLower(todolist)
	for _, e := range entries {
		if e.name == todolist {
			return strconv.FormatInt(e.id, 10), nil
		}
	}
	// Case-insensitive match
	var caseMatches []entry
	for _, e := range entries {
		if strings.ToLower(e.name) == inputLower {
			caseMatches = append(caseMatches, e)
		}
	}
	if len(caseMatches) == 1 {
		return strconv.FormatInt(caseMatches[0].id, 10), nil
	}
	if len(caseMatches) > 1 {
		matchNames := make([]string, len(caseMatches))
		for i, m := range caseMatches {
			matchNames[i] = m.name
		}
		return "", output.ErrAmbiguous("todolist", matchNames)
	}
	// Partial match
	var partials []entry
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.name), inputLower) {
			partials = append(partials, e)
		}
	}
	if len(partials) == 1 {
		return strconv.FormatInt(partials[0].id, 10), nil
	}
	if len(partials) > 1 {
		matchNames := make([]string, len(partials))
		for i, m := range partials {
			matchNames[i] = m.name
		}
		return "", output.ErrAmbiguous("todolist", matchNames)
	}

	hint := fmt.Sprintf("Not found in todoset %s.", explicitTodosetID)
	if *projectID != "" {
		hint += fmt.Sprintf(" Use 'basecamp todolists list --in %s --todoset %s' to see available lists",
			*projectID, explicitTodosetID)
	}
	return "", output.ErrNotFoundHint("Todolist", todolist, hint)
}

// ensurePersonInProject resolves a person ID interactively from project members.
// This is useful when you want to limit the selection to people who have
// access to a specific project.
func ensurePersonInProject(cmd *cobra.Command, app *appctx.App, projectID string) (string, error) {
	// Try interactive resolution
	resolved, err := app.Resolve().PersonInProject(cmd.Context(), projectID)
	if err != nil {
		return "", err
	}
	return resolved.Value, nil
}

// extractID extracts the primary ID from an argument.
// If the argument is a Basecamp URL (copy/pasted from browser), extracts the recording ID.
// Otherwise, returns the argument as-is (assumed to be an ID).
//
// This allows users to paste URLs directly:
//
//	basecamp todos show https://3.basecamp.com/0000123/buckets/456/todos/789
//
// Instead of having to manually extract the ID:
//
//	basecamp todos show 789 --in 456
func extractID(arg string) (string, error) {
	id, err := urlarg.ExtractID(arg)
	return id, occurrenceUsage(err)
}

// extractLineupMarkerID is extractID for a Lineup marker, whose URL the SDK's
// resolver has no route for.
func extractLineupMarkerID(arg string) (string, error) {
	id, err := urlarg.ExtractLineupMarkerID(arg)
	return id, occurrenceUsage(err)
}

// extractWithProject extracts both recording ID and project ID from an argument.
// If the argument is a Basecamp URL, extracts both; if the URL contains a project,
// it can be used to auto-populate the --in flag.
// Returns (recordingID, projectID). If projectID is empty, it wasn't in the URL.
func extractWithProject(arg string) (recordingID, projectID string, err error) {
	recordingID, projectID, err = urlarg.ExtractWithProject(arg)
	return recordingID, projectID, occurrenceUsage(err)
}

// extractCommentWithProject extracts a comment ID and project ID from an argument.
// For URLs with a fragment (#__recording_N), returns the comment ID instead of the recording ID.
func extractCommentWithProject(arg string) (id, projectID string, err error) {
	id, projectID, err = urlarg.ExtractCommentWithProject(arg)
	return id, projectID, occurrenceUsage(err)
}

// extractIDs extracts IDs from multiple arguments, handling URLs.
func extractIDs(args []string) ([]string, error) {
	ids, err := urlarg.ExtractIDs(args)
	return ids, occurrenceUsage(err)
}

// occurrenceUsage turns the extractors' refusal of an occurrence URL into a
// usage error that names both IDs a caller can act on: the occurrence's own,
// which has its own comments and subscribers, and the entry's, which acts on
// the series. bc3 refuses a boost on an occurrence with a 403.
func occurrenceUsage(err error) error {
	var refusal *urlarg.RefusalError
	if errors.As(err, &refusal) {
		return output.ErrUsageHint(refusal.Error(), refusal.Hint())
	}
	var occ *urlarg.OccurrenceError
	if errors.As(err, &occ) {
		return output.ErrUsageHint("That URL names one occurrence of a recurring event",
			fmt.Sprintf("To comment on, list the comments of, or subscribe to just this occurrence, pass its own ID, "+
				"which %s prints. To trash or boost the event, pass its ID, %s, "+
				"which acts on the whole series. The CLI cannot update a recurring event or one of its occurrences",
				showOccurrence(occ.URL), occ.EntryID))
	}
	return err
}

// showOccurrence is the command that prints an occurrence's own recording ID.
// show reads a comment fragment before the occurrence, so the fragment goes;
// unlike schedule show, show needs no project, so it works for a URL without
// one.
func showOccurrence(url string) string {
	url, _, _ = strings.Cut(url, "#")
	return "basecamp show " + url
}

// requireOneParseableTarget rejects a recording argument whose every
// comma-separated token fails to parse. Callers tolerate individual bad IDs so
// a mixed batch still posts what it can, but an all-invalid argument creates
// nothing — and extractIDs is pure, so that is decidable from the argument
// alone, before a "-" drains the producer.
func requireOneParseableTarget(arg string) error {
	ids, err := extractIDs([]string{arg})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := strconv.ParseInt(id, 10, 64); err == nil {
			return nil
		}
	}
	return output.ErrUsage(fmt.Sprintf("no valid recording ID in %q", arg))
}

// hasPersonToken reports whether input holds at least one token resolvePersonIDs
// would attempt to resolve. It splits the same way, so the pre-read guard and
// the resolver cannot disagree about what counts as empty.
func hasPersonToken(input string) bool {
	for token := range strings.SplitSeq(input, ",") {
		if strings.TrimSpace(token) != "" {
			return true
		}
	}
	return false
}

// resolvePersonIDs splits a comma-separated input string and resolves each
// token (name, email, ID, or "me") to a person ID via the name resolver.
func resolvePersonIDs(ctx context.Context, resolver *names.Resolver, input string) ([]int64, error) {
	var ids []int64
	for token := range strings.SplitSeq(input, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		idStr, _, err := resolver.ResolvePerson(ctx, token)
		if err != nil {
			return nil, fmt.Errorf("resolving %q: %w", token, err)
		}
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid person ID %q for %q: %w", idStr, token, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// applySubscribeFlags interprets --subscribe / --no-subscribe flag values and
// returns the SDK Subscriptions pointer:
//   - Both set → usage error (mutually exclusive)
//   - --no-subscribe → &[]int64{} (empty list, no one else subscribed)
//   - --subscribe "X,Y" → resolve each → &[]int64{id1, id2}
//   - --subscribe "" (explicitly set but empty) → usage error
//   - Neither → nil (omit, server default: everyone)
//
// subscribeChanged should be true when the --subscribe flag was explicitly
// provided on the command line (i.e. cmd.Flags().Changed("subscribe")).
// rejectSubscribeConflict answers the one part of applySubscribeFlags that
// needs neither the network nor an account, so callers that read stdin can
// settle it first: draining a pipe for an invocation this rejects makes the
// caller wait on a producer whose output is discarded, and lets a blank pipe
// answer "stdin is empty" instead of naming the conflict.
func rejectSubscribeConflict(subscribeChanged, noSubscribe bool, subscribe string) error {
	if subscribeChanged && noSubscribe {
		return output.ErrUsage("--subscribe and --no-subscribe are mutually exclusive")
	}
	// resolvePersonIDs skips blank tokens, so a value with no resolvable token
	// can never name anyone — ",,," reaches the same error as "". Deciding it
	// here rather than after the lookup keeps it ahead of any stdin read.
	if subscribeChanged && !hasPersonToken(subscribe) {
		return output.ErrUsage("--subscribe requires at least one person")
	}
	return nil
}

func applySubscribeFlags(ctx context.Context, resolver *names.Resolver, subscribe string, subscribeChanged, noSubscribe bool) (*[]int64, error) {
	if err := rejectSubscribeConflict(subscribeChanged, noSubscribe, subscribe); err != nil {
		return nil, err
	}
	if noSubscribe {
		empty := []int64{}
		return &empty, nil
	}
	if subscribeChanged {
		ids, err := resolvePersonIDs(ctx, resolver, subscribe)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return nil, output.ErrUsage("--subscribe requires at least one person")
		}
		return &ids, nil
	}
	return nil, nil
}

// resolveMentions scans HTML for mention syntax and replaces matches with
// Basecamp mention attachment tags. Supports three syntaxes:
//   - [@Name](mention:SGID) — zero API calls (SGID embedded directly)
//   - [@Name](person:ID) — one API call (ID→SGID via pingable set; an agent's
//     ID costs one more, a person lookup)
//   - @Name / @First Last / @First.Last — name resolution via pingable set,
//     then the agents on the project in scope. Words after a space belong to
//     the mention only when together they are somebody's whole name.
//
// Also supports @sgid:VALUE inline syntax for pipeline composability.
// Silently returns unchanged HTML if no mentions are found.
//
// The pingable set holds the agents a person can reach, but not every agent
// on a project, so an agent may be missing from it. scope names the project
// whose agents a fuzzy @Name may reach; it is consulted only when the
// pingable set has no exact answer, and may be nil when the command has no
// project in scope.
//
// Fuzzy @Name mentions that cannot be resolved (not found or ambiguous) are
// left as plain text; their names are returned in the Unresolved slice.
// Deterministic syntaxes (mention:SGID, person:ID) still hard-fail on error.
func resolveMentions(ctx context.Context, resolver *names.Resolver, scope names.ProjectScope, html string) (richtext.MentionResult, error) {
	return resolveMentionsWith(html,
		func(name string) (*names.Person, error) { return resolver.ResolveMentionByName(ctx, name, scope) },
		func(name string, candidates []string) (*names.Person, int, error) {
			return resolver.ResolveMentionByFullName(ctx, name, candidates, scope)
		},
		func(id int64) (*names.Person, error) { return resolver.ResolveMentionByID(ctx, id) },
	)
}

// resolveMentionsWith is resolveMentions over caller-supplied lookups, for a
// command whose mentions draw on a fixed set of people rather than the
// pingable set.
func resolveMentionsWith(html string, byName func(name string) (*names.Person, error), byFullName func(name string, candidates []string) (*names.Person, int, error), byID func(id int64) (*names.Person, error)) (richtext.MentionResult, error) {
	result, err := richtext.ResolveMentions(html,
		func(name string) (string, string, error) {
			return mentionedPerson(byName(name))
		},
		func(name string, candidates []string) (int, string, string, error) {
			person, index, err := byFullName(name, candidates)
			if person == nil && err == nil {
				return -1, "", "", nil
			}
			sgid, displayName, err := mentionedPerson(person, err)
			return index, sgid, displayName, err
		},
		func(id string) (string, string, error) {
			personID, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				return "", "", output.ErrUsage(fmt.Sprintf("invalid person ID %q — must be numeric", id))
			}
			person, err := byID(personID)
			if err != nil {
				return "", "", err
			}
			if person.AttachableSGID == "" {
				return "", "", fmt.Errorf("person %q has no attachable SGID", person.Name)
			}
			return person.AttachableSGID, person.Name, nil
		},
	)
	return result, unusableSGIDUsage(err)
}

// mentionedPerson turns a name lookup's answer into the mention's SGID and
// display name.
func mentionedPerson(person *names.Person, err error) (sgid, displayName string, _ error) {
	// A project that cannot be resolved is the command's error, not a
	// missed mention: never downgrade it to plain text.
	var scopeErr *names.ScopeError
	if errors.As(err, &scopeErr) {
		return "", "", scopeErr.Err
	}
	if err != nil {
		// Downgrade resolver-level not-found and ambiguous to skip — leave
		// as plain text. Only match errors without an HTTP status; API-level
		// failures (e.g. 404 from the pingable endpoint) carry HTTPStatus
		// and must still hard-fail.
		var cliErr *output.Error
		if errors.As(err, &cliErr) && cliErr.HTTPStatus == 0 &&
			(cliErr.Code == output.CodeNotFound || cliErr.Code == output.CodeAmbiguous) {
			return "", "", fmt.Errorf("%w: %w", richtext.ErrMentionSkip, err)
		}
		return "", "", err
	}
	if person.AttachableSGID == "" {
		return "", "", fmt.Errorf("person %q has no attachable SGID", person.Name)
	}
	return person.AttachableSGID, person.Name, nil
}

// mentionScope returns the project a fuzzy @mention may draw agents from: the
// first non-blank candidate, in the caller's order of precedence — typically
// a project the command already resolved, a URL's bucket, then --in. A
// numeric ID is used as-is; a name is resolved only when the scope is
// consulted. Returns nil when every candidate is blank.
func mentionScope(app *appctx.App, candidates ...string) names.ProjectScope {
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if scope := names.ParseProjectScope(candidate); scope != nil {
			return scope
		}
		return func(ctx context.Context) (int64, error) {
			id, _, err := app.Names.ResolveProject(ctx, candidate)
			if err != nil {
				return 0, err
			}
			return strconv.ParseInt(id, 10, 64)
		}
	}
	return nil
}

// sameProjectID compares two project IDs as numbers, so "00123" and "123"
// name the same project. Non-numeric values compare as text.
func sameProjectID(a, b string) bool {
	x, errA := strconv.ParseInt(a, 10, 64)
	y, errB := strconv.ParseInt(b, 10, 64)
	if errA != nil || errB != nil {
		return a == b
	}
	return x == y
}

// batchMentionScope returns the mention scope for a comments create target
// list. One resolved mention goes to every target, so the scope must be a
// project every target is known to be in; anything less leaves agents out of
// scope and a fuzzy agent mention stays text, with the unresolved notice. It
// never refuses the command: which targets are posted to is decided exactly
// as before, with a URL's bucket winning over --in.
//
//   - Every target a URL in one bucket: that bucket.
//   - Only bare IDs: --in, if given.
//   - URLs in one bucket plus bare IDs: that bucket, if --in names it too
//     (--in is what vouches for the bare IDs).
//   - URLs in different buckets: none.
//
// Tokens that are neither a URL nor a number are skipped by the posting loop,
// so they are skipped here too. A named --in is resolved only if the scope is
// consulted.
func batchMentionScope(cmd *cobra.Command, app *appctx.App, targets string) names.ProjectScope {
	urlProject, bare := "", false
	for part := range strings.SplitSeq(targets, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		recordingID, projectID, err := extractWithProject(part)
		if err != nil {
			continue
		}
		if _, err := strconv.ParseInt(recordingID, 10, 64); err != nil {
			continue
		}
		switch {
		case projectID == "":
			bare = true
		case urlProject != "" && !sameProjectID(urlProject, projectID):
			return nil
		default:
			urlProject = projectID
		}
	}

	explicit := projectFlagValue(cmd)
	if explicit == "" {
		explicit = app.Flags.Project
	}
	switch {
	case urlProject == "":
		return mentionScope(app, explicit)
	case !bare:
		return mentionScope(app, urlProject)
	case explicit == "":
		return nil
	}

	vouched := mentionScope(app, explicit)
	if vouched == nil {
		return nil
	}
	return func(ctx context.Context) (int64, error) {
		id, err := vouched(ctx)
		if err != nil {
			return 0, err
		}
		if !sameProjectID(strconv.FormatInt(id, 10), urlProject) {
			return 0, nil
		}
		return id, nil
	}
}

// unresolvedMentionWarning formats a warning string for unresolved mentions.
// The hint names the one way a fuzzy @Name reaches an agent, since a
// mention meant for an agent is the miss a reader cannot otherwise explain.
func unresolvedMentionWarning(unresolved []string) string {
	if len(unresolved) == 0 {
		return ""
	}
	return "Unresolved mentions left as text: " + strings.Join(unresolved, ", ") +
		" (agents match by name only among the people on the command's project; name it with --in or a URL if the command has none; [@Name](person:ID) needs no project)"
}

// projectFlagValue returns the --project/--in value visible to cmd, including
// one a parent command group defines, or "" when neither flag exists.
func projectFlagValue(cmd *cobra.Command) string {
	for _, name := range []string{"project", "in"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Value.String() != "" {
			return f.Value.String()
		}
	}
	return ""
}

// projectFlagChanged reports whether the user explicitly passed --project or
// its --in alias on the command line.
func projectFlagChanged(cmd *cobra.Command) bool {
	if f := cmd.Flags().Lookup("project"); f != nil && f.Changed {
		return true
	}
	if f := cmd.Flags().Lookup("in"); f != nil && f.Changed {
		return true
	}
	return false
}

// recordProject names a record's project for breadcrumbs. A record read by
// its account-wide ID names its own project, so its read needs none.
func recordProject(bucket *basecamp.Bucket) string {
	if bucket == nil {
		return "<project>"
	}
	return strconv.FormatInt(bucket.ID, 10)
}
