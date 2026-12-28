package commands

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewToolsCmd creates the tools command for managing project dock tools.
func NewToolsCmd() *cobra.Command {
	var project string

	cmd := &cobra.Command{
		Use:   "tools [action]",
		Short: "Manage project dock tools",
		Long: `Manage project dock tools (Chat, Schedule, Docs & Files, etc.).

Every project has a "dock" with tools like Message Board, To-dos, Docs & Files,
Chat, Schedule, etc. Tool IDs can be found in the project's dock array
(see 'basecamp projects show <id>').

Tools are created by type (e.g., add a second chat with --type chat).
Disabling a tool hides it from the dock but preserves its content.`,
		Annotations: map[string]string{"agent_notes": fmt.Sprintf(
			"Dock tools are the sidebar navigation items in a project\n"+
				"Enable/disable controls visibility without deleting\n"+
				"trash deletes an external link or an empty extra tool of a type, disables any other tool, and never uses the trash\n"+
				"Create by type with --type: %s (create-by-type is BC5-only)",
			strings.Join(toolTypeFriendlyNames(), ", "))},
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name (for breadcrumbs)")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID or name (alias for --project)")

	cmd.AddCommand(
		newToolsShowCmd(&project),
		newToolsCreateCmd(&project),
		newToolsUpdateCmd(&project),
		newToolsTrashCmd(&project),
		newToolsEnableCmd(&project),
		newToolsDisableCmd(&project),
		newToolsRepositionCmd(&project),
		newToolsMoveCmd(&project),
	)

	return cmd
}

// resolveToolsProject optionally resolves a project for breadcrumb display.
// Returns the resolved project ID string, or "" if no project was specified.
// If the user explicitly provided a project via flag (--in/--project) that
// cannot be resolved, the error is returned. Config defaults are best-effort:
// resolution failures are silently ignored since the user didn't ask for
// project context on this invocation.
func resolveToolsProject(cmd *cobra.Command, app *appctx.App, project string) (string, error) {
	explicit := project != ""

	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
		if projectID != "" {
			explicit = true
		}
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		return "", nil
	}

	resolved, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		if explicit {
			return "", err
		}
		return "", nil
	}
	return resolved, nil
}

// toolBreadcrumbFlag returns " --in <id>" if projectID is non-empty, or "".
func toolBreadcrumbFlag(projectID string) string {
	if projectID == "" {
		return ""
	}
	return " --in " + projectID
}

func newToolsShowCmd(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show tool details",
		Long:  "Display detailed information about a dock tool.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			toolID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid tool ID")
			}

			resolvedProjectID, err := resolveToolsProject(cmd, app, *project)
			if err != nil {
				return err
			}
			inFlag := toolBreadcrumbFlag(resolvedProjectID)

			tool, err := app.Account().Tools().Get(cmd.Context(), toolID)
			if err != nil {
				return convertSDKError(err)
			}

			// Name is nil for the Get projection in SDK v0.15.0; only render
			// the parenthetical when there is something to put in it.
			label := tool.Title
			if tool.Name != nil {
				label = fmt.Sprintf("%s (%s)", tool.Title, *tool.Name)
			}
			// tools trash points here to tell its two outcomes apart. A
			// deleted tool has no position either, so check status first:
			// reading it as disabled would report the opposite outcome.
			var summary string
			switch {
			case tool.Status == "deleted":
				summary = fmt.Sprintf("%s: deleted, not in the trash", label)
			case tool.Position != nil:
				summary = fmt.Sprintf("%s at position %d", label, *tool.Position)
			default:
				summary = fmt.Sprintf("%s at position disabled", label)
			}

			crumbs := []output.Breadcrumb{
				{
					Action:      "rename",
					Cmd:         fmt.Sprintf("basecamp tools update %d \"New Name\"%s", toolID, inFlag),
					Description: "Rename tool",
				},
				{
					Action:      "reposition",
					Cmd:         fmt.Sprintf("basecamp tools reposition %d --position 1%s", toolID, inFlag),
					Description: "Move tool",
				},
			}
			if resolvedProjectID != "" {
				crumbs = append(crumbs, output.Breadcrumb{
					Action:      "project",
					Cmd:         fmt.Sprintf("basecamp projects show %s", resolvedProjectID),
					Description: "View project",
				})
			}

			return app.OK(tool,
				output.WithSummary(summary),
				output.WithBreadcrumbs(crumbs...),
			)
		},
	}
}

// toolTypes is the single source of truth for the closed set of dock tool
// types create-by-type accepts. Its order is deterministic and drives three
// things that must never drift: normalization, --type completion, and the
// unknown-type error listing. friendly is the primary dock noun surfaced in
// completion and errors; canonical is the Rails class-name sent to the API.
var toolTypes = []struct {
	canonical string   // Rails class → the tool_type posted to the API
	friendly  string   // primary dock noun (completion + error list)
	aliases   []string // extra accepted forms (matched after collapse)
}{
	{"Chat::Transcript", "chat", []string{"campfire"}},
	{"Inbox", "inbox", []string{"forwards", "email"}},
	{"Kanban::Board", "kanban_board", []string{"kanban", "cardtable", "cards", "card"}},
	{"Message::Board", "message_board", []string{"messageboard", "messages", "message"}},
	{"Questionnaire", "questionnaire", []string{"questions", "checkin", "checkins", "automaticcheckins"}},
	{"Schedule", "schedule", []string{"calendar"}},
	{"Todoset", "todoset", []string{"todosets", "todos", "todo", "todolist"}},
	{"Vault", "vault", []string{"docs", "doc", "documents", "files"}},
}

// collapseToolType reduces an input to a comparison key: lowercased with all
// separators (::, -, _, spaces) removed. This lets "Message::Board",
// "message_board", and "message-board" all match the same entry.
func collapseToolType(input string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(input) {
		switch r {
		case ':', '-', '_', ' ':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normalizeToolType maps a friendly noun, canonical class-name, or accepted
// degenerate spelling to the canonical tool_type. Strict: unknown input returns
// ok=false. The closed 8-set plus the API's opaque 400 on a bad value justify
// rejecting rather than passing input through (unlike normalizeRecordingType).
func normalizeToolType(input string) (canonical string, ok bool) {
	key := collapseToolType(input)
	if key == "" {
		return "", false
	}
	for _, t := range toolTypes {
		if key == collapseToolType(t.canonical) || key == collapseToolType(t.friendly) {
			return t.canonical, true
		}
		for _, alias := range t.aliases {
			if key == collapseToolType(alias) {
				return t.canonical, true
			}
		}
	}
	return "", false
}

// toolTypeFriendlyNames returns the friendly nouns in stable slice order, used
// for both --type completion and the unknown-type error listing.
func toolTypeFriendlyNames() []string {
	names := make([]string, len(toolTypes))
	for i, t := range toolTypes {
		names[i] = t.friendly
	}
	return names
}

// resolveToolBucketID resolves the numeric destination bucket for create.
// Unlike the breadcrumb-only resolveToolsProject, this bucket is sent to the
// API, so a project is required. Precedence: --in/--project > --project global
// flag > config default > interactive. Returns the bucket ID and the resolved
// project ID string (for breadcrumbs).
func resolveToolBucketID(cmd *cobra.Command, app *appctx.App, project string) (int64, string, error) {
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return 0, "", err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return 0, "", err
	}

	bucketID, err := strconv.ParseInt(resolvedProjectID, 10, 64)
	if err != nil {
		return 0, "", output.ErrUsage("Project ID must be numeric")
	}
	return bucketID, resolvedProjectID, nil
}

func newToolsCreateCmd(project *string) *cobra.Command {
	var toolType string
	var visibleToClients bool

	cmd := &cobra.Command{
		Use:   "create [title]",
		Short: "Create a new dock tool by type",
		Long: fmt.Sprintf(`Create a new dock tool by type in a project's dock.

For example, add a second chat with --type chat, or a Message Board with
--type message_board. An optional title may be given; without one, Basecamp
assigns the default title for the type.

Use --visible-to-clients to set client visibility at create time. Only chat
and kanban_board tools manage their own visibility; other types ignore the
flag and inherit the project default.

Accepted types: %s. Create-by-type is BC5-only.`,
			strings.Join(toolTypeFriendlyNames(), ", ")),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if toolType == "" {
				return output.ErrUsage("--type is required")
			}

			canonicalType, ok := normalizeToolType(toolType)
			if !ok {
				if collapseToolType(toolType) == "board" {
					return output.ErrUsage(fmt.Sprintf(
						"Ambiguous --type %q — use message_board or kanban_board (accepted: %s)",
						toolType, strings.Join(toolTypeFriendlyNames(), ", ")))
				}
				return output.ErrUsage(fmt.Sprintf("Unknown --type %q (accepted: %s)",
					toolType, strings.Join(toolTypeFriendlyNames(), ", ")))
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			title := ""
			if len(args) > 0 {
				title = args[0]
			}

			if title != "" {
				if n := utf8.RuneCountInString(title); n > 64 {
					return output.ErrUsage(fmt.Sprintf("Tool name too long (%d characters, max 64)", n))
				}
			}

			bucketID, resolvedProjectID, err := resolveToolBucketID(cmd, app, *project)
			if err != nil {
				return err
			}
			inFlag := toolBreadcrumbFlag(resolvedProjectID)

			var opts *basecamp.CreateToolOptions
			if title != "" || cmd.Flags().Changed("visible-to-clients") {
				opts = &basecamp.CreateToolOptions{Title: title}
				if cmd.Flags().Changed("visible-to-clients") {
					opts.VisibleToClients = &visibleToClients
				}
			}

			created, err := app.Account().Tools().Create(cmd.Context(), bucketID, canonicalType, opts)
			if err != nil {
				return convertSDKError(err)
			}

			crumbs := []output.Breadcrumb{
				{
					Action:      "tool",
					Cmd:         fmt.Sprintf("basecamp tools show %d%s", created.ID, inFlag),
					Description: "View tool",
				},
				{
					Action:      "project",
					Cmd:         fmt.Sprintf("basecamp projects show %s", resolvedProjectID),
					Description: "View project",
				},
			}

			return app.OK(created,
				output.WithSummary(fmt.Sprintf("Created: %s", created.Title)),
				output.WithBreadcrumbs(crumbs...),
			)
		},
	}

	cmd.Flags().StringVarP(&toolType, "type", "t", "", "Tool type to create (required)")
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Make the tool visible to clients (chat and kanban_board only)")
	_ = cmd.RegisterFlagCompletionFunc("type", func(_ *cobra.Command, _ []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
		return toolTypeFriendlyNames(), cobra.ShellCompDirectiveNoFileComp
	})

	return cmd
}

func newToolsUpdateCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "update <id> <title>",
		Aliases: []string{"rename"},
		Short:   "Rename a dock tool",
		Long:    "Update a dock tool's title.",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with insufficient arguments
			if len(args) == 0 {
				return missingArg(cmd, "<id>")
			}
			if len(args) < 2 {
				return missingArg(cmd, "<title>")
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			toolID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid tool ID")
			}

			title := args[1]

			if n := utf8.RuneCountInString(title); n > 64 {
				return output.ErrUsage(fmt.Sprintf("Tool name too long (%d characters, max 64)", n))
			}

			resolvedProjectID, err := resolveToolsProject(cmd, app, *project)
			if err != nil {
				return err
			}
			inFlag := toolBreadcrumbFlag(resolvedProjectID)

			tool, err := app.Account().Tools().Update(cmd.Context(), toolID, title)
			if err != nil {
				return convertSDKError(err)
			}

			crumbs := []output.Breadcrumb{
				{
					Action:      "tool",
					Cmd:         fmt.Sprintf("basecamp tools show %d%s", toolID, inFlag),
					Description: "View tool",
				},
			}
			if resolvedProjectID != "" {
				crumbs = append(crumbs, output.Breadcrumb{
					Action:      "project",
					Cmd:         fmt.Sprintf("basecamp projects show %s", resolvedProjectID),
					Description: "View project",
				})
			}

			return app.OK(tool,
				output.WithSummary(fmt.Sprintf("Renamed to: %s", tool.Title)),
				output.WithBreadcrumbs(crumbs...),
			)
		},
	}

	return cmd
}

func newToolsTrashCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "trash <id>",
		Aliases: []string{"delete"},
		Short:   "Remove a dock tool (deletes or disables it, never trashes it)",
		Long: `Remove a tool from the project dock. Despite the command's name, the tool
never goes to the trash. Basecamp either deletes it or disables it:

  Deleted   An external link, or a tool that is empty while the project has
            another tool of the same type. Empty means nothing inside it is
            still in place: items already in the trash don't count, archived
            and draft items do, and for a Card Table only cards count, not
            columns. Basecamp permanently destroys a deleted tool, with
            everything inside it, about five days later. Until then, a
            deleted external link can be restored in the Basecamp web app.

  Disabled  Every other tool, such as the only tool of its type or a tool
            with content. This is the same as 'basecamp tools disable': the
            content is kept, and 'basecamp tools enable' restores it.

Basecamp answers both cases the same way. To see which happened, run
'basecamp tools show <id>': a deleted tool has status "deleted".`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			toolID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid tool ID")
			}

			resolvedProjectID, err := resolveToolsProject(cmd, app, *project)
			if err != nil {
				return err
			}

			err = app.Account().Tools().Delete(cmd.Context(), toolID)
			if err != nil {
				return convertSDKError(err)
			}

			crumbs := []output.Breadcrumb{{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp tools show %d%s", toolID, toolBreadcrumbFlag(resolvedProjectID)),
				Description: "See whether the tool was deleted or disabled",
			}}
			if resolvedProjectID != "" {
				crumbs = append(crumbs, output.Breadcrumb{
					Action:      "project",
					Cmd:         fmt.Sprintf("basecamp projects show %s", resolvedProjectID),
					Description: "View project",
				})
			}

			// "trashed" stays as the data key for existing scripts. Basecamp
			// deletes or disables the tool; it never trashes it.
			return app.OK(map[string]any{"trashed": true},
				output.WithSummary(fmt.Sprintf("Tool %d removed from the dock (deleted or disabled)", toolID)),
				output.WithBreadcrumbs(crumbs...),
			)
		},
	}

	return cmd
}

func newToolsEnableCmd(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "enable <id>",
		Short: "Enable a tool in the dock",
		Long:  "Enable a tool to make it visible in the project dock.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			toolID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid tool ID")
			}

			resolvedProjectID, err := resolveToolsProject(cmd, app, *project)
			if err != nil {
				return err
			}
			inFlag := toolBreadcrumbFlag(resolvedProjectID)

			err = app.Account().Tools().Enable(cmd.Context(), toolID)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(map[string]any{"enabled": true},
				output.WithSummary(fmt.Sprintf("Tool %d enabled in dock", toolID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "tool",
						Cmd:         fmt.Sprintf("basecamp tools show %d%s", toolID, inFlag),
						Description: "View tool",
					},
				),
			)
		},
	}
}

func newToolsDisableCmd(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "disable <id>",
		Short: "Disable a tool (hide from dock)",
		Long: `Disable a tool to hide it from the project dock.

The tool is not deleted - just hidden. Use 'basecamp tools enable' to restore.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			toolID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid tool ID")
			}

			resolvedProjectID, err := resolveToolsProject(cmd, app, *project)
			if err != nil {
				return err
			}
			inFlag := toolBreadcrumbFlag(resolvedProjectID)

			err = app.Account().Tools().Disable(cmd.Context(), toolID)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(map[string]any{"disabled": true},
				output.WithSummary(fmt.Sprintf("Tool %d disabled (hidden from dock)", toolID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "enable",
						Cmd:         fmt.Sprintf("basecamp tools enable %d%s", toolID, inFlag),
						Description: "Re-enable tool",
					},
				),
			)
		},
	}
}

func newToolsRepositionCmd(project *string) *cobra.Command {
	var position int

	cmd := &cobra.Command{
		Use:   "reposition <id>",
		Short: "Change a tool's position in the dock",
		Long:  "Move a tool to a different position in the project dock.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runToolsReposition(cmd, *project, args[0], position)
		},
	}

	cmd.Flags().IntVar(&position, "position", 0, "New position, 1-based (required)")
	cmd.Flags().IntVar(&position, "pos", 0, "New position (alias)")

	return guardFilingFlags(cmd)
}

func runToolsReposition(cmd *cobra.Command, project, arg string, position int) error {
	if position == 0 {
		return output.ErrUsage("--position is required (1-based)")
	}

	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	toolID, err := strconv.ParseInt(arg, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid tool ID")
	}

	resolvedProjectID, err := resolveToolsProject(cmd, app, project)
	if err != nil {
		return err
	}
	inFlag := toolBreadcrumbFlag(resolvedProjectID)

	err = app.Account().Tools().Reposition(cmd.Context(), toolID, position)
	if err != nil {
		return convertSDKError(err)
	}

	return app.OK(map[string]any{"repositioned": true, "position": position},
		output.WithSummary(fmt.Sprintf("Tool %d moved to position %d", toolID, position)),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "tool",
				Cmd:         fmt.Sprintf("basecamp tools show %d%s", toolID, inFlag),
				Description: "View tool",
			},
		),
	)
}

// newToolsMoveCmd repositions a tool in its dock, as tools reposition does,
// or with --to-project moves it with everything in it to another project.
func newToolsMoveCmd(project *string) *cobra.Command {
	var position int
	var toProject string

	cmd := &cobra.Command{
		Use:   "move <id|url>",
		Short: "Move a tool to another position in the dock, or to another project",
		Long: `Move a dock tool to another position in its project's dock, or move the whole
tool, with everything in it, to another project.

--position reorders the dock, as tools reposition does:
  basecamp tools move 1069479999 --position 1 --in my-project

--to-project moves the tool to another project, as the web's Move… does for a
Message Board, Card Table, To-dos, Docs & Files, Schedule, Automatic Check-ins,
Chat or Email Forwards:
  basecamp tools move 1069479999 --to-project "Marketing"
  basecamp tools move https://3.basecamp.com/0000123/buckets/456/message_boards/1069479999 --to-project "Marketing"

Find a tool's ID in its project's dock with basecamp projects show <id>, which
takes the project's ID (basecamp projects list gives it). A tool cannot be
copied, and Basecamp does not move a door (an external link) to another project.`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{"agent_notes": "--position reorders the tool in its own dock (same as tools reposition). " +
			"--to-project <project> (ID or name) moves the whole tool and everything in it to that project's dock under a NEW id: output data.id is the new tool id and data.source_id the old one; the old id stops taking changes. " +
			"--position cannot be combined with --to-project. The tool ID comes from the project's dock (basecamp projects show <id>, which takes the project's numeric ID from basecamp projects list), or pass the tool's URL. " +
			"Tools cannot be copied; doors (external links) cannot move to another project. To move one message, file or card instead, use that family's move command. " +
			"The old id does not follow the move (tools show <old id> reads it as deleted). An in_progress error names its filing: do not move it again; basecamp filings show <filing id> gives its new id once it lands."},
		RunE: func(cmd *cobra.Command, args []string) error {
			positionSet := cmd.Flags().Changed("position") || cmd.Flags().Changed("pos")
			if !cmd.Flags().Changed("to-project") {
				return runToolsReposition(cmd, *project, args[0], position)
			}
			if positionSet {
				return output.ErrUsageHint("--position reorders the tool in its own dock, and cannot be combined with --to-project",
					"Move it to the other project first, then reorder it there with --position")
			}
			if toProject == "" {
				return output.ErrUsage("--to-project needs a project ID or name")
			}
			return moveToolToProject(cmd, *project, args[0], toProject)
		},
	}

	cmd.Flags().IntVar(&position, "position", 0, "New position in the dock, 1-based")
	cmd.Flags().IntVar(&position, "pos", 0, "New position (alias)")
	cmd.Flags().StringVar(&toProject, "to-project", "", "Move the tool, with everything in it, to this project (ID or name)")

	return guardFilingFlags(cmd)
}

// movableToolTypes are the dock tools the web moves to another project.
var movableToolTypes = []string{"Message::Board", "Kanban::Board", "Todoset", "Vault", "Schedule", "Questionnaire", "Chat::Transcript", "Inbox"}

// toolURLKinds are the URL kinds that name a dock tool.
var toolURLKinds = []string{"tools", "message_boards", "card_tables", "todosets", "vaults", "schedules", "questionnaires", "chats", "inboxes"}

func moveToolToProject(cmd *cobra.Command, flagProject, arg, toProject string) error {
	app := appctx.FromContext(cmd.Context())
	scope := newFollowUpScope(app)
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}
	ref, err := parseFilingRefOf(app, arg, "tool", "…/message_boards/<id>, …/card_tables/<id>, …/vaults/<id> and so on, or …/dock/tools/<id>", toolURLKinds)
	if err != nil {
		return err
	}
	tool, err := app.Account().Tools().Get(cmd.Context(), ref.id)
	if err != nil {
		return convertSDKError(err)
	}
	if tool.Bucket == nil {
		return output.ErrNotFound("tool", strconv.FormatInt(ref.id, 10))
	}
	if tool.Status == "deleted" {
		return output.ErrUsageHint(
			fmt.Sprintf("Tool %d (%s) is deleted, or was moved to another project under a new ID", tool.ID, tool.Title),
			"If it moved, find its new ID on the destination project's dock: basecamp projects show <id>, with the project's ID from basecamp projects list",
		)
	}
	if tool.Type == "Door" {
		return output.ErrUsage(fmt.Sprintf("Tool %d (%s) is a door, an external link, which Basecamp does not move to another project", tool.ID, tool.Title))
	}
	if !slices.Contains(movableToolTypes, tool.Type) || tool.Parent != nil {
		return output.ErrUsageHint(
			fmt.Sprintf("%d is a %s, not a tool on a project's dock", ref.id, tool.Type),
			fmt.Sprintf("Pass the ID of a dock tool from: basecamp projects show %d", tool.Bucket.ID),
		)
	}
	if err := rejectProjectConflict(cmd, app, "tool", flagProject, ref.project, tool.Bucket.ID); err != nil {
		return err
	}

	projectID, projectName, err := app.Names.ResolveProject(cmd.Context(), toProject)
	if err != nil {
		return err
	}
	destID, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil {
		return output.ErrUsage("Project ID must be numeric")
	}
	projectName = projectLabel(cmd, app, projectID, projectName)
	if destID == tool.Bucket.ID {
		return output.ErrUsageHint(
			fmt.Sprintf("Tool %d (%s) is already in %s", tool.ID, tool.Title, projectName),
			fmt.Sprintf("Reorder it in that dock with: basecamp tools move %d --position <n> --in %d", tool.ID, destID),
		)
	}

	return runFiling(cmd, app, scope, recordingFiling{
		kind:        basecamp.FilingMove,
		sourceID:    tool.ID,
		noun:        "tool",
		toProjectID: destID,
		destination: "project " + projectName,
		showCmd:     "basecamp tools show",
		read: func(ctx context.Context, id int64) (filedRecording, error) {
			moved, err := app.Account().Tools().Get(ctx, id)
			if err != nil {
				return filedRecording{}, err
			}
			var crumbs []output.Breadcrumb
			if moved.Bucket != nil {
				crumbs = []output.Breadcrumb{
					{Action: "show", Cmd: fmt.Sprintf("basecamp tools show %d --in %d", moved.ID, moved.Bucket.ID), Description: "View the tool"},
					{Action: "project", Cmd: fmt.Sprintf("basecamp projects show %d", moved.Bucket.ID), Description: "View the project's dock"},
				}
			}
			return filedRecording{
				result:      withSourceID(moved, tool.ID),
				id:          moved.ID,
				bucket:      moved.Bucket,
				breadcrumbs: crumbs,
			}, nil
		},
	})
}
