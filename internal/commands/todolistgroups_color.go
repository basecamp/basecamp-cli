package commands

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// todolistGroupColors are the colors Basecamp takes for a group; anything else
// is a 422.
var todolistGroupColors = []string{"white", "red", "orange", "yellow", "green", "blue", "aqua", "purple", "gray", "pink", "brown"}

func newTodolistgroupsColorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "color <id> <color>",
		Short: "Set or clear a todolist group's color",
		Long: `Set a todolist group's color, or clear it with "none".

Colors: ` + strings.Join(todolistGroupColors, ", ") + `.

Only the color changes: the group's name and description are left alone.

  basecamp todolistgroups color 789 blue
  basecamp todolistgroups color 789 none`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			groupID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || groupID <= 0 {
				return output.ErrUsage("Invalid group ID")
			}
			color, err := todolistGroupColor(args[1])
			if err != nil {
				return err
			}
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// The color write is addressed by project and list as well as the
			// group, so read the group for them.
			groups := app.Account().TodolistGroups()
			current, err := groups.Get(cmd.Context(), groupID)
			if err != nil {
				return convertSDKError(err)
			}
			if current.Bucket == nil || current.Parent == nil || current.Parent.Type != "Todolist" {
				return output.ErrUsageHint(fmt.Sprintf("%d is not a todolist group", groupID),
					"Find a list's groups with: basecamp todolistgroups list --list <todolist>")
			}

			// Name stays nil: sending one would erase the group's description.
			// A moved group answers the read at its new ID, so write to that one.
			group, err := groups.Update(cmd.Context(), current.Bucket.ID, current.Parent.ID, current.ID,
				&basecamp.UpdateTodolistGroupRequest{Color: &color})
			if err != nil {
				return convertSDKError(err)
			}

			summary := fmt.Sprintf("Colored %s %s", group.Name, color)
			if color == "" {
				summary = "Cleared the color of " + group.Name
			}

			return app.OK(group,
				output.WithSummary(summary),
				output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp todolistgroups show %d --in %d", current.ID, current.Bucket.ID),
					Description: "View the group",
				})...),
			)
		},
	}
}

func todolistGroupColor(arg string) (string, error) {
	color := strings.ToLower(strings.TrimSpace(arg))
	if color == "none" {
		return "", nil
	}
	if !slices.Contains(todolistGroupColors, color) {
		return "", output.ErrUsageHint(fmt.Sprintf("%q is not a group color", arg),
			"Use one of "+strings.Join(todolistGroupColors, ", ")+", or none to clear it")
	}
	return color, nil
}
