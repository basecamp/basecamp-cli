package commands

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// newTodolistsToGroupCmd turns a to-do list into a group of another list in its
// project, in place, as dragging it there on the web does.
func newTodolistsToGroupCmd(project *string) *cobra.Command {
	var into string
	var position int
	var visibleToClients bool

	cmd := &cobra.Command{
		Use:   "to-group <id|url>",
		Short: "Turn a to-do list into a group inside another list",
		Long: `Turn a to-do list into a group inside another to-do list in the same project.
It keeps its ID, its to-dos and its comments.

  basecamp todolists to-group 789 --into 456
  basecamp todolists to-group 789 --into 456 --position 1

Groups are one level deep: a list with groups of its own can't become a group,
and a group can't hold one. Turn it back with: basecamp todolistgroups to-list

A group takes on its list's visibility to clients. A list hidden from clients
is therefore refused when --into is visible to them, unless you pass
--visible-to-clients. Turning it back does not hide it again; recordings
visibility does.

If --into has a public link, anyone with that link sees the group too. Basecamp
doesn't tell the CLI that a list has one, so check first.`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			"agent_notes": "Stays in the project and keeps the id, unlike todolists move --to-project, which makes a new id. " +
				"Never add --visible-to-clients on your own: it shows the list's to-dos and comments to clients, so ask the person first. " +
				"A public link on the destination shows the group to anyone who has the link, and nothing here detects one.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if into == "" {
				return output.ErrUsage("--into is required")
			}
			if cmd.Flags().Changed("position") && position < 1 {
				return output.ErrUsage("--position must be at least 1 (1 = top)")
			}

			n, err := readNesting(cmd, args[0], *project)
			if err != nil {
				return err
			}
			list := n.source
			if isTodolistGroup(list) {
				return output.ErrUsageHint(
					fmt.Sprintf("%d (%s) is already a group, in to-do list %d (%s)", list.ID, list.Name, list.Parent.ID, list.Parent.Title),
					fmt.Sprintf("Make it a list of its own first with: basecamp todolistgroups to-list %d%s", list.ID, n.scope),
				)
			}
			ref, err := parseFilingRef(n.app, into, "to-do list", "todolists", "…/todolists/<id>")
			if err != nil {
				return err
			}
			if ref.id == list.ID {
				return output.ErrUsage("--into names the list itself; name another to-do list")
			}
			dest, err := n.app.Account().Todolists().Get(cmd.Context(), ref.id)
			if err != nil {
				return convertSDKError(err)
			}
			if ref.project != "" && !sameNumericID(ref.project, strconv.FormatInt(todolistProjectID(dest), 10)) {
				return output.ErrUsage(fmt.Sprintf("The --into URL names project %s, but to-do list %d is in project %d", ref.project, dest.ID, todolistProjectID(dest)))
			}
			if err := n.checkGroupDestination(dest); err != nil {
				return err
			}
			if err := refuseShowingClients(list, dest, "the group", visibleToClients); err != nil {
				return err
			}
			if position == 0 {
				position = math.MaxInt32 // the end, where Basecamp adds a new group
			}

			if err := n.reparent(cmd, dest.ID, position); err != nil {
				var apiErr *output.Error
				if errors.As(err, &apiErr) && apiErr.HTTPStatus == 422 {
					refused := *apiErr
					refused.Hint = fmt.Sprintf("Basecamp refuses this when the list has groups of its own, archived and trashed ones included, or when the other list is no longer there. See its active groups with: basecamp todolistgroups list --list %d --in %d%s", list.ID, n.projectID(), n.scope)
					return &refused
				}
				return err
			}
			n.exposes = showsClients(list, dest)
			return n.finish(cmd, dest.ID,
				fmt.Sprintf("Turned to-do list #%d into a group in %s (#%d)", list.ID, dest.Name, dest.ID),
				output.Breadcrumb{Action: "undo", Cmd: fmt.Sprintf("basecamp todolistgroups to-list %d", list.ID), Description: "Turn it back into a list"},
			)
		},
	}

	cmd.Flags().StringVar(&into, "into", "", "To-do list to put it in, in the same project (ID or URL)")
	cmd.Flags().IntVar(&position, "position", 0, "Position among that list's groups, 1-based (default: the end)")
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Allow a list hidden from clients to become visible to them")

	return guardFilingFlags(cmd)
}

// newTodolistgroupsToListCmd takes a group out of its list and makes it a to-do
// list of its own, in place, as the web's "New list from group" does.
func newTodolistgroupsToListCmd(project *string) *cobra.Command {
	var position int

	cmd := &cobra.Command{
		Use:   "to-list <id|url>",
		Short: "Turn a group into a to-do list of its own",
		Long: `Take a group out of its to-do list and make it a to-do list of its own in the
same project. It keeps its ID, its to-dos and its comments, and stays visible to
or hidden from clients as it was.

  basecamp todolistgroups to-list 456
  basecamp todolistgroups to-list 456 --position 3

Turn it back with: basecamp todolists to-group. To dissolve a group into its
list instead, use: basecamp todolistgroups ungroup`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			"agent_notes": "Keeps the group's id. --position counts incomplete lists only, as todolists position does.",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if position < 1 {
				return output.ErrUsage("--position must be at least 1 (1 = top)")
			}

			n, err := readNesting(cmd, args[0], *project)
			if err != nil {
				return err
			}
			group := n.source
			if !isTodolistGroup(group) {
				return output.ErrUsage(fmt.Sprintf("%d (%s) is already a to-do list, not a group inside one", group.ID, group.Name))
			}
			holder, err := n.app.Account().Todolists().Get(cmd.Context(), group.Parent.ID)
			if err != nil {
				return convertSDKError(err)
			}
			if holder.Parent == nil || holder.Parent.Type != "Todoset" {
				return output.ErrUsage(fmt.Sprintf("To-do list %d (%s) isn't in a project's To-dos, so its group can't become a list there", holder.ID, holder.Name))
			}

			if err := n.reparent(cmd, holder.Parent.ID, position); err != nil {
				return err
			}
			return n.finish(cmd, holder.Parent.ID,
				fmt.Sprintf("Turned group #%d into a to-do list", group.ID),
				output.Breadcrumb{Action: "undo", Cmd: fmt.Sprintf("basecamp todolists to-group %d --into %d", group.ID, holder.ID), Description: "Turn it back into a group"},
			)
		},
	}

	cmd.Flags().IntVar(&position, "position", 1, "Position among the project's to-do lists, 1-based (1 = top)")

	return guardFilingFlags(cmd)
}

// showsClients reports whether putting list in dest makes it visible to
// clients when it was hidden: a group takes on its list's visibility.
func showsClients(list, dest *basecamp.Todolist) bool {
	return dest.VisibleToClients && !list.VisibleToClients
}

// refuseShowingClients refuses to put a list or group hidden from clients in a
// list they can see, which Basecamp does without asking, unless allowed. what
// names the group that lands there.
func refuseShowingClients(list, dest *basecamp.Todolist, what string, allowed bool) error {
	if allowed || !showsClients(list, dest) {
		return nil
	}
	return hiddenFromClientsError(list.ID, list.Name, dest, what+" and everything in it")
}

// hiddenFromClientsError refuses to put something hidden from clients in dest,
// which they can see. what names what would be shown to them.
func hiddenFromClientsError(id int64, name string, dest *basecamp.Todolist, what string) error {
	return output.ErrUsageHint(
		fmt.Sprintf("%d (%s) is hidden from clients, and %d (%s) is visible to them, so %s would be too", id, name, dest.ID, dest.Name, what),
		"Pick a list hidden from clients. Pass --visible-to-clients only once the person you work for has agreed that clients may see it",
	)
}

// clientsSee reports whether clients can see what is in a to-do list or group.
// A group follows its list, and Basecamp updates it a moment after the list, so
// a group's list answers for it.
func clientsSee(ctx context.Context, app *appctx.App, list *basecamp.Todolist) (bool, error) {
	if !isTodolistGroup(list) {
		return list.VisibleToClients, nil
	}
	home, err := app.Account().Todolists().Get(ctx, list.Parent.ID)
	if err != nil {
		return false, convertSDKError(err)
	}
	return home.VisibleToClients, nil
}

// todolistNesting moves one to-do list or group to another parent within its
// project, keeping its ID.
type todolistNesting struct {
	app     *appctx.App
	scope   string
	source  *basecamp.Todolist
	exposes bool // the move makes a list hidden from clients visible to them
}

// readNesting reads the list or group a command names and refuses one that
// Basecamp wouldn't move.
func readNesting(cmd *cobra.Command, arg, flagProject string) (todolistNesting, error) {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return todolistNesting{}, fmt.Errorf("app not initialized")
	}
	scope := newFollowUpScope(app)
	if err := ensureAccount(cmd, app); err != nil {
		return todolistNesting{}, err
	}
	ref, err := parseFilingRef(app, arg, "to-do list", "todolists", "…/todolists/<id>")
	if err != nil {
		return todolistNesting{}, err
	}
	source, err := app.Account().Todolists().Get(cmd.Context(), ref.id)
	if err != nil {
		return todolistNesting{}, convertSDKError(err)
	}
	if source.Bucket == nil || source.Parent == nil {
		return todolistNesting{}, output.ErrNotFound("to-do list", strconv.FormatInt(ref.id, 10))
	}
	if err := rejectProjectConflict(cmd, app, "to-do list", flagProject, ref.project, source.Bucket.ID); err != nil {
		return todolistNesting{}, err
	}
	// Basecamp answers success for these and moves nothing.
	if source.Status != "" && source.Status != "active" {
		return todolistNesting{}, output.ErrUsage(fmt.Sprintf("%d (%s) is %s; only an active list or group can be turned into the other", source.ID, source.Name, source.Status))
	}
	return todolistNesting{app: app, scope: scope.args(app.Config.AccountID), source: source}, nil
}

func (n todolistNesting) projectID() int64 { return n.source.Bucket.ID }

// checkGroupDestination refuses a list that can't take the source as a group.
func (n todolistNesting) checkGroupDestination(dest *basecamp.Todolist) error {
	list := n.source
	if isTodolistGroup(dest) {
		return output.ErrUsageHint(
			fmt.Sprintf("%d (%s) is a group, and a group can't hold another", dest.ID, dest.Name),
			fmt.Sprintf("Use its list: --into %d", dest.Parent.ID),
		)
	}
	if destProject := todolistProjectID(dest); destProject != list.Bucket.ID {
		return output.ErrUsageHint(
			fmt.Sprintf("To-do list %d is in project %d, and %d is in project %d; a list becomes a group only within its project", dest.ID, destProject, list.ID, list.Bucket.ID),
			fmt.Sprintf("Move it there first with: basecamp todolists move %d --to-project %d%s (it gets a new ID)", list.ID, destProject, n.scope),
		)
	}
	// Basecamp answers success for an archived list and moves nothing.
	if dest.Status != "" && dest.Status != "active" {
		return output.ErrUsage(fmt.Sprintf("To-do list %d (%s) is %s; only an active list can take a group", dest.ID, dest.Name, dest.Status))
	}
	return nil
}

func (n todolistNesting) reparent(cmd *cobra.Command, parentID int64, position int) error {
	return convertSDKError(n.app.Account().Todolists().RepositionWithOptions(cmd.Context(), n.source.ID, position,
		&basecamp.RepositionTodolistOptions{ParentID: &parentID}))
}

// finish reads the list or group back. Basecamp answers success even when it
// moved nothing, because a list was archived meanwhile, so only the parent it
// has now says that it moved. A lagging replica can still answer with the old one,
// so a mismatch is reported as unconfirmed.
func (n todolistNesting) finish(cmd *cobra.Command, parentID int64, summary string, undo output.Breadcrumb) error {
	show := fmt.Sprintf("basecamp todolists show %d --in %d%s", n.source.ID, n.projectID(), n.scope)
	exposure := ""
	if n.exposes {
		exposure = "Clients may be able to see it now, and turning it back into a list doesn't hide it. "
	}
	now, err := n.app.Account().Todolists().Get(cmd.Context(), n.source.ID)
	if err != nil {
		unread := *output.AsError(convertSDKError(err))
		unread.Message = fmt.Sprintf("Basecamp accepted the change to #%d, but reading it back failed: %s", n.source.ID, unread.Message)
		// The change is made, so advice to run the command again would mislead.
		unread.Retryable = false
		hint := exposure + "Check where it is with: " + show
		if unread.Code == output.CodeAuth {
			// Kept in front: the login advice replaces only its own start.
			hint = strings.TrimSpace(unread.Hint + " " + hint)
		}
		unread.Hint = hint
		return &unread
	}
	if now.Parent == nil || now.Parent.ID != parentID {
		return &output.Error{
			Code:    output.CodeAPI,
			Message: fmt.Sprintf("Basecamp accepted the change to #%d (%s), but doesn't show it there yet", now.ID, now.Name),
			Hint:    exposure + "It or its destination may have been archived or moved meanwhile, or this answer may be out of date. Check again in a moment with: " + show,
		}
	}
	undo.Cmd += n.scope
	breadcrumbs := []output.Breadcrumb{{Action: "show", Cmd: show, Description: "View it"}, undo}
	if now.VisibleToClients != n.source.VisibleToClients {
		if now.VisibleToClients {
			summary += "; clients can see it now"
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action: "hide", Cmd: fmt.Sprintf("basecamp recordings visibility %d --hidden%s", now.ID, n.scope),
				Description: "Hide it from clients again, once it's a list of its own",
			})
		} else {
			summary += "; clients can't see it now"
		}
	}
	return n.app.OK(now, output.WithSummary(summary), output.WithBreadcrumbs(breadcrumbs...))
}
