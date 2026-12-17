package commands

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

func newAssignmentsByProjectCmd() *cobra.Command {
	var limit int

	cmd := &cobra.Command{
		Use:   "by-project",
		Short: "View my assignments grouped by project",
		Long: `View your active assignments that aren't in Up Next, grouped as the My
Tasks page groups them: by project, then by list (a to-do list or group, or a
card table column).

--limit caps the number of projects.

  basecamp assignments by-project
  basecamp assignments by-project --limit 3`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := validateAssignmentsLimit(limit); err != nil {
				return err
			}
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// The whole list is read: a page can end inside a project, so the
			// cap applies to projects once they are merged.
			result, err := app.Account().MyAssignments().AssignmentsByProject(cmd.Context(), nil)
			if err != nil {
				return convertSDKError(err)
			}

			return assignmentProjectsOK(app, scope, result, limit, "assignment(s)",
				output.Breadcrumb{
					Action:      "up-next",
					Cmd:         "basecamp assignments",
					Description: "View Up Next with the rest",
				},
			)
		},
	}

	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of projects (default: all)")

	return cmd
}

func newAssignmentsGivenCmd() *cobra.Command {
	var overdue, completed bool
	var limit int
	var page int32

	cmd := &cobra.Command{
		Use:   "given",
		Short: "View what I assigned to other people",
		Long: `View the to-dos, cards and steps you assigned to other people.

By default, the active ones that aren't completed or overdue, grouped by
project, then by list. --overdue lists the overdue ones, oldest due date first;
--completed lists the completed ones, most recently completed first.

--limit caps the projects (by default) or the assignments (--overdue,
--completed). --page reads one page of --completed.

  basecamp assignments given
  basecamp assignments given --overdue
  basecamp assignments given --completed --limit 20`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if overdue && completed {
				return output.ErrUsage("--overdue and --completed can't be used together")
			}
			if page != 0 && !completed {
				return output.ErrUsageHint("--page reads one page of --completed", "Add --completed, or drop --page")
			}
			if page < 0 {
				return output.ErrUsage("--page must be a positive page number")
			}
			if err := validateAssignmentsLimit(limit); err != nil {
				return err
			}
			scope := newFollowUpScope(app)
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			current := output.Breadcrumb{
				Action:      "given",
				Cmd:         "basecamp assignments given",
				Description: "View the active ones",
			}
			assignments := app.Account().MyAssignments()
			switch {
			case overdue:
				result, err := assignments.OverdueAssignings(cmd.Context(), &basecamp.MyAssignmentListOptions{Limit: limit})
				if err != nil {
					return convertSDKError(err)
				}
				return assignmentListOK(app, scope, result, "overdue assignment(s) given to others", current)
			case completed:
				result, err := assignments.CompletedAssignings(cmd.Context(), &basecamp.MyCompletedAssigningsOptions{Limit: limit, Page: page})
				if err != nil {
					return convertSDKError(err)
				}
				return assignmentListOK(app, scope, result, "completed assignment(s) given to others", current)
			default:
				result, err := assignments.AssigningsByProject(cmd.Context(), nil)
				if err != nil {
					return convertSDKError(err)
				}
				return assignmentProjectsOK(app, scope, result, limit, "assignment(s) given to others",
					output.Breadcrumb{
						Action:      "overdue",
						Cmd:         "basecamp assignments given --overdue",
						Description: "View the overdue ones",
					},
				)
			}
		},
	}

	cmd.Flags().BoolVar(&overdue, "overdue", false, "Only the overdue ones, oldest due date first")
	cmd.Flags().BoolVar(&completed, "completed", false, "Only the completed ones, most recently completed first")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of projects, or of assignments with --overdue or --completed (default: all)")
	cmd.Flags().Int32Var(&page, "page", 0, "Read only this page of --completed")

	return cmd
}

func validateAssignmentsLimit(limit int) error {
	if limit < 0 {
		return output.ErrUsage("--limit must be zero (all) or more")
	}
	return nil
}

// assignmentProjectsOK answers a by-project read. Basecamp cuts its pages by
// assignments, so a project, or a list within one, can come again at the start
// of the next page: the entries are merged by ID before they are shown, and
// limit (zero for all) caps the merged projects, so a project the cap keeps
// keeps all of its assignments.
//
// A to-do or card can be listed only because one of its steps is assigned, and
// the steps come as its children, so each child is a row of its own after its
// parent, naming it: --ids-only and the styled output then carry the steps
// themselves. The JSON keeps Basecamp's nesting.
func assignmentProjectsOK(app *appctx.App, scope followUpScope, result *basecamp.MyAssignmentProjectsResult, limit int, label string, breadcrumbs ...output.Breadcrumb) error {
	projects := mergeAssignmentProjects(result.Projects)
	truncated := result.Meta.Truncated
	if limit > 0 && len(projects) > limit {
		projects = projects[:limit]
		truncated = true
	}

	rows := make([]map[string]any, 0)
	for _, project := range projects {
		for _, list := range project.Lists {
			rows = appendAssignmentProjectRows(rows, project.Name, list.Title, "", list.Assignments)
		}
	}

	summary := fmt.Sprintf("%d %s in %d project(s)", len(rows), label, len(projects))
	if truncated {
		summary += " (truncated)"
	}

	return app.OK(projects,
		output.WithDisplayData(rows),
		output.WithSummary(summary),
		output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, breadcrumbs...)...),
	)
}

func appendAssignmentProjectRows(rows []map[string]any, project, list, parent string, items []basecamp.MyAssignment) []map[string]any {
	for _, item := range items {
		rows = append(rows, map[string]any{
			"id":             item.ID,
			"content":        item.Content,
			"type":           item.Type,
			"project":        project,
			"list":           list,
			"parent_content": parent,
			"due_on":         item.DueOn,
		})
		rows = appendAssignmentProjectRows(rows, project, list, item.Content, item.Children)
	}
	return rows
}

func assignmentListOK(app *appctx.App, scope followUpScope, result *basecamp.MyAssignmentListResult, label string, breadcrumbs ...output.Breadcrumb) error {
	summary := fmt.Sprintf("%d %s", len(result.Assignments), label)
	if result.Meta.Truncated {
		summary += " (truncated)"
	}

	return app.OK(result.Assignments,
		output.WithSummary(summary),
		output.WithBreadcrumbs(scope.breadcrumbs(app.Config.AccountID, breadcrumbs...)...),
	)
}

// mergeAssignmentProjects joins the entries of one project, and of one list
// within it, that a page boundary split, keeping Basecamp's order.
func mergeAssignmentProjects(entries []basecamp.MyAssignmentProject) []basecamp.MyAssignmentProject {
	merged := make([]basecamp.MyAssignmentProject, 0, len(entries))
	projectAt := map[int64]int{}
	for _, entry := range entries {
		if i, seen := projectAt[entry.ID]; seen {
			merged[i].Lists = mergeAssignmentLists(merged[i].Lists, entry.Lists)
		} else {
			projectAt[entry.ID] = len(merged)
			entry.Lists = mergeAssignmentLists(nil, entry.Lists)
			merged = append(merged, entry)
		}
	}
	return merged
}

func mergeAssignmentLists(into, lists []basecamp.MyAssignmentProjectList) []basecamp.MyAssignmentProjectList {
	for _, list := range lists {
		found := false
		for i := range into {
			if into[i].ID == list.ID {
				into[i].Assignments = append(into[i].Assignments, list.Assignments...)
				found = true
				break
			}
		}
		if !found {
			list.Assignments = append([]basecamp.MyAssignment(nil), list.Assignments...)
			into = append(into, list)
		}
	}
	return into
}
