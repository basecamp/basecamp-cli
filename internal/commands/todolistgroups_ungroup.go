package commands

import (
	"cmp"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newTodolistgroupsUngroupCmd(project, todolist *string) *cobra.Command {
	var into string
	var visibleToClients bool

	cmd := &cobra.Command{
		Use:   "ungroup <id>",
		Short: "Turn a group back into to-dos",
		Long: `Dissolve a group: its to-dos move into the to-do list that holds it, or
the list or group --into names (in the same project), and the emptied group
is trashed. A group with comments is left in place, empty.

To-dos take on their list's visibility to clients. A group hidden from clients
is therefore refused when --into is visible to them, unless you pass
--visible-to-clients.

  basecamp todolistgroups ungroup 456
  basecamp todolistgroups ungroup 456 --into 789`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			"agent_notes": "The group's to-dos keep their ids; only their list changes. " +
				"--into must be a to-do list or group in the same project; Basecamp answers 404 otherwise. " +
				"The holding list is read from the group unless --list names it. " +
				"Never add --visible-to-clients on your own: it shows the group's to-dos and their comments to clients, so ask the person first.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}
			if cmd.Flags().Changed(visibleToClientsFlag) && into == "" {
				return output.ErrUsage("--visible-to-clients applies only with --into: the group's own list keeps its to-dos as visible as they are")
			}

			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			groupID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid group ID")
			}

			var intoID int64
			if into != "" {
				if intoID, err = strconv.ParseInt(into, 10, 64); err != nil || intoID <= 0 {
					return output.ErrUsage("Invalid --into ID")
				}
				// Basecamp would trash the group with its to-dos still in it.
				if intoID == groupID {
					return output.ErrUsageHint(
						"--into names the group being ungrouped",
						"Name another to-do list or group, or leave --into out to use the list that holds the group")
				}
			}

			groups := app.Account().TodolistGroups()
			// The project, for the follow-up's --in only: the group's own once
			// it is read, else the one the caller named (resolved after the
			// write, below).
			projectID := ""

			var holderID int64
			if *todolist != "" {
				if holderID, err = strconv.ParseInt(*todolist, 10, 64); err != nil {
					return output.ErrUsage("Invalid todolist ID")
				}
			} else {
				group, err := groups.Get(cmd.Context(), groupID)
				if err != nil {
					return convertSDKError(err)
				}
				if group.Parent == nil || group.Parent.Type != "Todolist" {
					return output.ErrUsageHint(
						fmt.Sprintf("%d is a to-do list, not a group inside one", groupID),
						"Only a group can be ungrouped")
				}
				holderID = group.Parent.ID
				if group.Bucket != nil {
					projectID = strconv.FormatInt(group.Bucket.ID, 10)
				}
			}

			var opts *basecamp.UngroupOptions
			if intoID != 0 {
				opts = &basecamp.UngroupOptions{ParentID: intoID}
			}
			exposes := false
			if intoID != 0 {
				if exposes, err = ungroupShowsClients(cmd, app, groupID, intoID, visibleToClients); err != nil {
					return err
				}
			}
			if err := groups.Ungroup(cmd.Context(), holderID, groupID, opts); err != nil {
				err = convertSDKError(err)
				if exposes && !refusedBeforeFiling(output.AsError(err)) {
					return sayClientsMaySee(err, "the group's to-dos")
				}
				return err
			}

			// Best-effort: the write needs only the group and its list, so a
			// stale or unreachable default project must not fail the command;
			// it only drops --in from the follow-up.
			if projectID == "" {
				if ref := cmp.Or(*project, app.Flags.Project, app.Config.ProjectID); ref != "" {
					if rp, _, perr := app.Names.ResolveProject(cmd.Context(), ref); perr == nil {
						projectID = rp
					}
				}
			}

			destination := holderID
			if intoID != 0 {
				destination = intoID
			}
			summary := fmt.Sprintf("Group ungrouped; its to-dos are in %d", destination)
			if exposes {
				summary += "; clients can see them now"
			}
			list := fmt.Sprintf("basecamp todos list --list %d", destination)
			if projectID != "" {
				list += " --in " + projectID
			}
			return app.OK(map[string]any{
				"id":          groupID,
				"ungrouped":   true,
				"todolist_id": destination,
			},
				output.WithSummary(summary),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "list",
					Cmd:         list + scope.args(app.Config.AccountID),
					Description: "List the to-dos where they landed",
				}),
			)
		},
	}

	cmd.Flags().BoolVar(&visibleToClients, visibleToClientsFlag, false, "With --into: allow to-dos hidden from clients to become visible to them")
	cmd.Flags().StringVar(&into, "into", "", "To-do list or group ID to move the to-dos into (default: the list holding the group)")

	return cmd
}

// ungroupShowsClients reports whether ungrouping into another list makes the
// group's to-dos visible to clients when they were hidden, and refuses it
// unless allowed.
func ungroupShowsClients(cmd *cobra.Command, app *appctx.App, groupID, intoID int64, allowed bool) (bool, error) {
	todolists := app.Account().Todolists()
	dest, err := todolists.Get(cmd.Context(), intoID)
	if err != nil {
		return false, convertSDKError(err)
	}
	seen, err := clientsSee(cmd.Context(), app, dest)
	if err != nil || !seen {
		return false, err
	}
	group, err := todolists.Get(cmd.Context(), groupID)
	if err != nil {
		return false, convertSDKError(err)
	}
	if seen, err = clientsSee(cmd.Context(), app, group); err != nil || seen {
		return false, err
	}
	if !allowed {
		return false, hiddenFromClientsError(group.ID, group.Name, dest, "its to-dos and their comments")
	}
	return true, nil
}
