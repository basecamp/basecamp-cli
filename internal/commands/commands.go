package commands

import (
	"fmt"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// CommandInfo describes a CLI command.
type CommandInfo struct {
	Name         string   `json:"name"`
	Category     string   `json:"category"`
	Description  string   `json:"description"`
	Actions      []string `json:"actions,omitempty"`
	Experimental bool     `json:"experimental,omitempty"`
	DevOnly      bool     `json:"dev_only,omitempty"`
}

// CommandCategory groups commands by category.
type CommandCategory struct {
	Name     string        `json:"name"`
	Commands []CommandInfo `json:"commands"`
}

// CommandCategories returns all command categories for the catalog.
func CommandCategories() []CommandCategory {
	return []CommandCategory{
		{
			Name: "Core Commands",
			Commands: []CommandInfo{
				{Name: "projects", Category: "core", Description: "Manage projects", Actions: []string{"list", "recent", "show", "create", "update", "delete", "star", "unstar", "home", "directory", "wallpaper", "logo"}},
				{Name: "todos", Category: "core", Description: "Manage to-dos", Actions: []string{"list", "show", "create", "update", "complete", "uncomplete", "position", "copy", "trash", "archive", "restore"}},
				{Name: "subtasks", Category: "core", Description: "Manage subtasks on to-dos and cards", Actions: []string{"list", "show", "create", "update", "complete", "uncomplete", "move", "delete"}},
				{Name: "todolists", Category: "core", Description: "Manage to-do lists", Actions: []string{"list", "show", "create", "update", "position", "copy", "trash", "archive", "restore"}},
				{Name: "todosets", Category: "core", Description: "Manage to-do set containers", Actions: []string{"list", "show"}},
				{Name: "hillcharts", Category: "core", Description: "Manage hill charts", Actions: []string{"show", "track", "untrack", "updates", "update"}},
				{Name: "gauges", Category: "core", Description: "Manage gauges", Actions: []string{"list", "needles", "needle", "create", "update", "delete", "enable", "disable"}},
				{Name: "todolistgroups", Category: "core", Description: "Manage to-do list groups", Actions: []string{"list", "show", "create", "update", "position", "ungroup", "copy"}},
				{Name: "messages", Category: "core", Description: "Manage messages", Actions: []string{"list", "show", "create", "update", "publish", "pin", "unpin", "move", "copy", "trash", "archive", "restore"}},
				{Name: "chat", Category: "core", Description: "Chat in real-time", Actions: []string{"list", "messages", "post", "reply", "upload", "command", "line", "update", "delete"}},
				{Name: "pings", Category: "core", Description: "Talk to people directly", Actions: []string{"list", "show", "start", "recipients", "messages", "post", "upload"}},
				{Name: "cards", Category: "core", Description: "Manage Kanban cards", Actions: []string{"list", "show", "create", "update", "move", "copy", "done", "columns", "wormholes", "steps", "trash", "archive", "restore"}},
				{Name: "files", Category: "core", Description: "Manage files, documents, and folders", Actions: []string{"list", "show", "versions", "replace", "download", "update", "move", "copy", "trash", "archive", "restore", "cloud-files", "google-docs"}},
				{Name: "checkins", Category: "core", Description: "View automatic check-ins", Actions: []string{"questions", "question", "answers", "answer", "reminders"}},
				{Name: "schedule", Category: "core", Description: "Manage schedule entries", Actions: []string{"show", "entries", "create", "update", "move", "copy"}},
			},
		},
		{
			Name: "Shortcut Commands",
			Commands: []CommandInfo{
				{Name: "assign", Category: "shortcut", Description: "Assign someone to a to-do, card, or step"},
				{Name: "unassign", Category: "shortcut", Description: "Remove assignment from a to-do, card, or step"},
				{Name: "move", Category: "shortcut", Description: "Move any item to another project by ID or URL"},
				{Name: "copy", Category: "shortcut", Description: "Copy any item by ID or URL"},
				{Name: "spotlight", Category: "shortcut", Description: "Spotlight a recording on its project page"},
				{Name: "unspotlight", Category: "shortcut", Description: "Remove a recording's spotlight"},
				{Name: "attach", Category: "shortcut", Description: "Upload and stage an attachment"},
				{Name: "upload", Category: "shortcut", Description: "Upload a file to Docs & Files"},
			},
		},
		{
			Name: "Files & Docs",
			Commands: []CommandInfo{
				{Name: "uploads", Category: "files", Description: "List and manage uploads", Actions: []string{"list", "show", "download", "update", "move", "copy", "trash", "archive", "restore"}},
				{Name: "vaults", Category: "files", Description: "Manage folders (vaults)", Actions: []string{"list", "show", "download", "update", "move", "copy", "trash", "archive", "restore"}},
				{Name: "docs", Category: "files", Description: "Manage documents", Actions: []string{"list", "show", "download", "update", "move", "copy", "trash", "archive", "restore"}},
			},
		},
		{
			Name: "Scheduling & Time",
			Commands: []CommandInfo{
				{Name: "timesheet", Category: "scheduling", Description: "Manage time tracking", Actions: []string{"report", "project", "item", "entry"}},
				{Name: "timeline", Category: "scheduling", Description: "View activity timelines", Actions: []string{}},
				{Name: "reports", Category: "scheduling", Description: "View reports", Actions: []string{"assignable", "assigned", "overdue", "schedule"}},
				{Name: "assignments", Category: "scheduling", Description: "View my assignments", Actions: []string{"list", "completed", "due", "prioritize", "deprioritize", "reorder"}},
				{Name: "calendars", Category: "scheduling", Description: "View and recolor calendars", Actions: []string{"show", "update"}},
			},
		},
		{
			Name: "Personal",
			Commands: []CommandInfo{
				{Name: "bookmarks", Category: "personal", Description: "Manage your personal bookmarks", Actions: []string{"list", "add", "remove", "check"}},
				{Name: "bubble-up", Category: "personal", Description: "Bubble a recording up in your readings", Actions: []string{"add", "remove"}},
				{Name: "drafts", Category: "personal", Description: "List your unpublished drafts", Actions: []string{"list"}},
				{Name: "notes", Category: "personal", Description: "Read and write your personal note", Actions: []string{"show", "set"}},
			},
		},
		{
			Name: "Organization",
			Commands: []CommandInfo{
				{Name: "people", Category: "organization", Description: "Manage people and access", Actions: []string{"list", "show", "update", "out-of-office", "pingable", "add", "remove", "clients"}},
				{Name: "templates", Category: "organization", Description: "Manage project and to-do list templates", Actions: []string{"list", "show", "create", "update", "delete", "construct", "construction", "library", "copy", "copy-status"}},
				{Name: "webhooks", Category: "organization", Description: "Manage webhooks", Actions: []string{"list", "show", "create", "update", "delete"}},
				{Name: "lineup", Category: "organization", Description: "Manage lineup markers", Actions: []string{"list", "create", "update", "delete"}},
				{Name: "stacks", Category: "organization", Description: "Group projects into folders on your Home", Actions: []string{"list", "show", "create", "update", "delete"}},
			},
		},
		{
			Name: "Communication",
			Commands: []CommandInfo{
				{Name: "messageboards", Category: "communication", Description: "View message boards", Actions: []string{"show"}},
				{Name: "messagetypes", Category: "communication", Description: "Manage message categories", Actions: []string{"list", "show", "create", "update", "delete"}},
				{Name: "forwards", Category: "communication", Description: "Manage email forwards (inbox)", Actions: []string{"list", "show", "inbox", "replies", "reply", "move", "copy"}},
				{Name: "subscriptions", Category: "communication", Description: "Manage notification subscriptions", Actions: []string{"show", "subscribe", "unsubscribe", "add", "remove"}},
				{Name: "attachments", Category: "communication", Description: "List and download attachments", Actions: []string{"list", "download"}},
				{Name: "embeds", Category: "communication", Description: "Embed videos, charts and other links in rich text", Actions: []string{"create", "show"}},
				{Name: "comments", Category: "communication", Description: "Manage comments", Actions: []string{"create", "reply", "list", "show", "thread", "update", "trash", "archive", "restore"}},
				{Name: "boost", Category: "communication", Description: "Manage boosts (reactions)", Actions: []string{"list", "show", "create", "update", "delete"}},
				{Name: "notifications", Category: "communication", Description: "View and manage notifications", Actions: []string{"list", "read", "unread", "bubbleups"}},
				{Name: "inbox", Category: "communication", Description: "Poll addressed items from the account event feed (agents only)"},
			},
		},
		{
			Name: "Search & Browse",
			Commands: []CommandInfo{
				{Name: "search", Category: "search", Description: "Search across projects"},
				{Name: "recordings", Category: "search", Description: "Browse content by type across projects", Actions: []string{"list", "trash", "archive", "restore", "visibility"}},
				{Name: "show", Category: "search", Description: "Show any item by ID"},
				{Name: "filings", Category: "search", Description: "Check a move or copy that is still running", Actions: []string{"show"}},
				{Name: "events", Category: "search", Description: "View change history and poll the account event feed", Actions: []string{"poll", "ticket"}},
				{Name: "url", Category: "search", Description: "Parse Basecamp URLs"},
			},
		},
		{
			Name: "Auth & Config",
			Commands: []CommandInfo{
				{Name: "accounts", Category: "auth", Description: "Manage accounts", Actions: []string{"list", "use", "show", "update", "logo"}},
				{Name: "auth", Category: "auth", Description: "Authenticate with Basecamp", Actions: []string{"login", "logout", "revoke", "status", "refresh", "agent"}},
				{Name: "login", Category: "auth", Description: "Authenticate with Basecamp"},
				{Name: "logout", Category: "auth", Description: "Log out and revoke the credential"},
				{Name: "config", Category: "auth", Description: "Manage configuration", Actions: []string{"show", "init", "set", "unset", "project", "trust", "untrust"}},
				{Name: "me", Category: "auth", Description: "Show current user profile"},
				{Name: "setup", Category: "auth", Description: "First-time setup with recommended defaults"},
				{Name: "quick-start", Category: "auth", Description: "Show getting started guide"},
				{Name: "doctor", Category: "auth", Description: "Check CLI health and diagnose issues"},
				{Name: "upgrade", Category: "auth", Description: "Upgrade to the latest version"},
				{Name: "migrate", Category: "auth", Description: "Migrate data from legacy bcq installation"},
				{Name: "profile", Category: "auth", Description: "Manage named profiles", Actions: []string{"list", "show", "create", "delete", "set-default"}},
			},
		},
		{
			Name: "Additional Commands",
			Commands: []CommandInfo{
				{Name: "commands", Category: "additional", Description: "List all commands"},
				{Name: "completion", Category: "additional", Description: "Generate shell completions", Actions: []string{"bash", "zsh", "fish", "powershell", "refresh", "status"}},
				{Name: "tools", Category: "additional", Description: "Manage project dock tools", Actions: []string{"show", "create", "update", "trash", "enable", "disable", "reposition", "move"}},
				{Name: "doors", Category: "additional", Description: "Manage a project's external links", Actions: []string{"list", "show", "create", "update", "delete"}},
				{Name: "skill", Category: "additional", Description: "Manage the embedded agent skill file", Actions: []string{"install"}},
				{Name: "instructions", Category: "additional", Description: "Print the instructions agents follow when writing to Basecamp"},
				{Name: "tui", Category: "additional", Description: "Launch the Basecamp workspace", Experimental: true, DevOnly: true},
				{Name: "bonfire", Category: "additional", Description: "Multi-chat orchestration", Actions: []string{"split", "layout"}, Experimental: true, DevOnly: true},
				{Name: "api", Category: "additional", Description: "Raw API access"},
				{Name: "mcp", Category: "additional", Description: "Serve Basecamp to MCP clients over stdio"},
				{Name: "help", Category: "additional", Description: "Show help"},
				{Name: "version", Category: "additional", Description: "Show version"},
			},
		},
	}
}

// withVisibleFeedback lists feedback under Additional Commands while it is
// shown in help. It is not in the static catalog because it ships dark.
func withVisibleFeedback(cmd *cobra.Command, categories []CommandCategory) []CommandCategory {
	fb, _, err := cmd.Root().Find([]string{"feedback"})
	if err != nil || fb == cmd.Root() || fb.Hidden {
		return categories
	}
	for i := range categories {
		if categories[i].Name == "Additional Commands" {
			categories[i].Commands = append(categories[i].Commands,
				CommandInfo{Name: "feedback", Category: "additional", Description: fb.Short})
		}
	}
	return categories
}

// CatalogCommandNames returns all command names from the catalog.
// Used by tests to verify catalog matches registered commands.
func CatalogCommandNames() []string {
	categories := CommandCategories()
	// Count total commands for preallocation
	total := 0
	for _, cat := range categories {
		total += len(cat.Commands)
	}
	names := make([]string, 0, total)
	for _, cat := range categories {
		for _, cmd := range cat.Commands {
			names = append(names, cmd.Name)
		}
	}
	return names
}

// NewCommandsCmd creates the commands listing command.
func NewCommandsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "commands",
		Aliases: []string{"cmds"},
		Short:   "List all available commands",
		Long:    "List all available basecamp commands organized by category.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			categories := withVisibleFeedback(cmd, CommandCategories())

			// For styled terminal output, render grouped columns directly
			if app.Output.EffectiveFormat() == output.FormatStyled {
				renderCommandsStyled(cmd.OutOrStdout(), categories)
				return nil
			}

			return app.OK(categories,
				output.WithSummary("All available basecamp commands"),
			)
		},
	}
}

// renderCommandsStyled writes a grouped command listing with aligned columns.
func renderCommandsStyled(w io.Writer, categories []CommandCategory) {
	bold := lipgloss.NewStyle().Bold(true)
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("#888"))

	devPrefix := "[dev] "
	experimentalPrefix := "[experimental] "

	// Find max widths across all categories for alignment,
	// accounting for badge prefixes in the description column.
	maxName := 0
	maxDesc := 0
	for _, cat := range categories {
		for _, cmd := range cat.Commands {
			if len(cmd.Name) > maxName {
				maxName = len(cmd.Name)
			}
			descWidth := len(cmd.Description)
			if cmd.DevOnly {
				descWidth += len(devPrefix)
			} else if cmd.Experimental {
				descWidth += len(experimentalPrefix)
			}
			if descWidth > maxDesc {
				maxDesc = descWidth
			}
		}
	}

	for i, cat := range categories {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, bold.Render(cat.Name))
		for _, cmd := range cat.Commands {
			actions := ""
			if len(cmd.Actions) > 0 {
				actions = strings.Join(cmd.Actions, ", ")
			}
			desc := cmd.Description
			if cmd.DevOnly {
				desc = devPrefix + desc
			} else if cmd.Experimental {
				desc = experimentalPrefix + desc
			}
			line := fmt.Sprintf("  %-*s  %-*s", maxName, cmd.Name, maxDesc, desc)
			if actions != "" {
				line += "  " + muted.Render(actions)
			}
			fmt.Fprintln(w, line)
		}
	}
}
