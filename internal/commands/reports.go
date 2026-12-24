package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewReportsCmd creates the reports command for viewing various reports.
func NewReportsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reports",
		Short: "View reports",
		Long: `View various reports including assignable people, assigned todos, overdue todos, and upcoming schedule.

Reports provide cross-project views of assignments and schedules.`,
		Annotations: map[string]string{"agent_notes": "Reports are account-wide — no --in <project> needed\nreports assigned is the best way to see what's on my plate across projects\nreports overdue surfaces todos past their due date"},
	}

	cmd.AddCommand(
		newReportsAssignableCmd(),
		newReportsAssignedCmd(),
		newReportsOverdueCmd(),
		newReportsScheduleCmd(),
	)

	return cmd
}

func newReportsAssignableCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "assignable",
		Short: "List people who can be assigned todos",
		Long:  "List all people in the account who can be assigned to todos.",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			people, err := app.Account().Reports().AssignablePeople(cmd.Context())
			if err != nil {
				return convertSDKError(err)
			}

			summary := fmt.Sprintf("%d assignable people", len(people))

			return app.OK(people,
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "assigned",
						Cmd:         "basecamp reports assigned <person>",
						Description: "View todos assigned to a person",
					},
					output.Breadcrumb{
						Action:      "people",
						Cmd:         "basecamp people list",
						Description: "List all people",
					},
				),
			)
		},
	}
}

func newReportsAssignedCmd() *cobra.Command {
	var groupBy string

	cmd := &cobra.Command{
		Use:   "assigned [person]",
		Short: "View todos assigned to a person",
		Long: `View todos assigned to a specific person.

If no person is specified, defaults to "me" (the current user).
Results can be grouped by project or date.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Default to "me" if no person specified
			person := "me"
			if len(args) > 0 {
				person = args[0]
			}

			// Resolve person name/ID
			personIDStr, personName, err := app.Names.ResolvePerson(cmd.Context(), person)
			if err != nil {
				return err
			}

			personID, err := strconv.ParseInt(personIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid person ID")
			}

			// Build options
			var opts *basecamp.AssignedTodosOptions
			if groupBy != "" {
				if groupBy != "bucket" && groupBy != "project" && groupBy != "date" {
					return output.ErrUsage("--group-by must be 'project' or 'date'")
				}
				apiGroupBy := groupBy
				if apiGroupBy == "project" {
					apiGroupBy = "bucket"
				}
				opts = &basecamp.AssignedTodosOptions{GroupBy: apiGroupBy}
			}

			result, err := app.Account().Reports().AssignedTodos(cmd.Context(), personID, opts)
			if err != nil {
				return convertSDKError(err)
			}

			// Build summary
			todoCount := len(result.Todos)
			displayName := personName
			if displayName == "" && result.Person != nil {
				displayName = result.Person.Name
			}
			if displayName == "" {
				displayName = personIDStr
			}

			summary := fmt.Sprintf("%d todos assigned to %s", todoCount, displayName)
			if result.GroupedBy != "" {
				displayGroupBy := result.GroupedBy
				if displayGroupBy == "bucket" {
					displayGroupBy = "project"
				}
				summary += fmt.Sprintf(" (grouped by %s)", displayGroupBy)
			}

			respOpts := []output.ResponseOption{
				output.WithEntity("todo"),
				output.WithDisplayData(result.Todos),
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "overdue",
						Cmd:         "basecamp reports overdue",
						Description: "View overdue todos",
					},
					output.Breadcrumb{
						Action:      "todos",
						Cmd:         "basecamp todos list --in <project> --assignee " + personIDStr,
						Description: "List todos in a specific project",
					},
				),
			}

			// Match display grouping to API grouping
			if groupBy == "date" {
				respOpts = append(respOpts, output.WithGroupBy("due_on"))
			}

			return app.OK(result, respOpts...)
		},
	}

	cmd.Flags().StringVar(&groupBy, "group-by", "", "Group results by 'project' or 'date'")

	return cmd
}

func newReportsOverdueCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "overdue",
		Short: "View overdue todos grouped by lateness",
		Long: `View the first page of overdue todos grouped by how late they are.
In JSON output, data.meta.truncated indicates whether more pages exist
(meta.truncated in data-only --agent/--quiet output).

Todos are grouped into categories:
  - Under a week late
  - Over a week late
  - Over a month late
  - Over three months late`,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			result, err := app.Account().Reports().OverdueTodos(cmd.Context(), 0)
			if err != nil {
				return convertSDKError(err)
			}

			// Count total overdue todos
			total := len(result.UnderAWeekLate) +
				len(result.OverAWeekLate) +
				len(result.OverAMonthLate) +
				len(result.OverThreeMonthsLate)

			var summary strings.Builder
			fmt.Fprintf(&summary, "%d overdue todos", total)
			if total > 0 {
				var parts []string
				if n := len(result.UnderAWeekLate); n > 0 {
					parts = append(parts, fmt.Sprintf("%d <1 week", n))
				}
				if n := len(result.OverAWeekLate); n > 0 {
					parts = append(parts, fmt.Sprintf("%d >1 week", n))
				}
				if n := len(result.OverAMonthLate); n > 0 {
					parts = append(parts, fmt.Sprintf("%d >1 month", n))
				}
				if n := len(result.OverThreeMonthsLate); n > 0 {
					parts = append(parts, fmt.Sprintf("%d >3 months", n))
				}
				if len(parts) > 0 {
					summary.WriteString(" (")
					for i, p := range parts {
						if i > 0 {
							summary.WriteString(", ")
						}
						summary.WriteString(p)
					}
					summary.WriteString(")")
				}
			}

			return app.OK(result,
				output.WithSummary(summary.String()),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "assigned",
						Cmd:         "basecamp reports assigned",
						Description: "View your assigned todos",
					},
					output.Breadcrumb{
						Action:      "schedule",
						Cmd:         "basecamp reports schedule",
						Description: "View upcoming schedule",
					},
				),
			)
		},
	}
}

func resolveReportsScheduleWindow(startDate, endDate string, now time.Time) (string, string) {
	if startDate == "" {
		startDate = "today"
	}

	parsedStart := dateparse.ParseFrom(startDate, now)
	if endDate == "" {
		if start, err := time.Parse("2006-01-02", parsedStart); err == nil {
			return parsedStart, start.AddDate(0, 0, 30).Format("2006-01-02")
		}
		return parsedStart, dateparse.ParseFrom("+30", now)
	}

	return parsedStart, dateparse.ParseFrom(endDate, now)
}

func newReportsScheduleCmd() *cobra.Command {
	var startDate string
	var endDate string
	var mine bool

	cmd := &cobra.Command{
		Use:   "schedule",
		Short: "View upcoming schedule entries",
		Long: `View upcoming schedule entries and assignables within a date window.

Defaults to a 30-day window starting today. Use --start and --end to specify a
different range. Dates can be natural language (e.g., "today", "next week", "+7")
or YYYY-MM-DD format.

--mine narrows it to your own calendar: the entries you take part in and the
dated to-dos, cards and steps assigned to you.`,
		Annotations: map[string]string{
			"agent_notes": "Without --mine the report covers every active project you are on; --mine is what is on your own calendar. Both answer the same three arrays: schedule_entries, recurring_schedule_entry_occurrences, assignables",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// The API requires both window_starts_on and window_ends_on (params.require
			// in DateParams concern; missing either returns HTTP 400). Apply defaults so
			// the bare `basecamp reports schedule` invocation works out of the box.
			// When only --start is provided, anchor the default end 30 days after the
			// resolved start date rather than 30 days after today.
			parsedStart, parsedEnd := resolveReportsScheduleWindow(startDate, endDate, time.Now())

			result, err := upcomingSchedule(cmd.Context(), app, parsedStart, parsedEnd, mine)
			if err != nil {
				return convertSDKError(err)
			}

			// Count items
			entryCount := len(result.ScheduleEntries)
			recurringCount := len(result.RecurringScheduleEntryOccurrences)
			assignableCount := len(result.Assignables)
			total := entryCount + recurringCount + assignableCount

			// Build summary
			var parts []string
			if entryCount > 0 {
				parts = append(parts, fmt.Sprintf("%d entries", entryCount))
			}
			if recurringCount > 0 {
				parts = append(parts, fmt.Sprintf("%d recurring", recurringCount))
			}
			if assignableCount > 0 {
				parts = append(parts, fmt.Sprintf("%d assignables", assignableCount))
			}

			var summary strings.Builder
			fmt.Fprintf(&summary, "%d upcoming items", total)
			if len(parts) > 0 {
				summary.WriteString(" (")
				for i, p := range parts {
					if i > 0 {
						summary.WriteString(", ")
					}
					summary.WriteString(p)
				}
				summary.WriteString(")")
			}

			return app.OK(result,
				output.WithSummary(summary.String()),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "overdue",
						Cmd:         "basecamp reports overdue",
						Description: "View overdue todos",
					},
					output.Breadcrumb{
						Action:      "schedule",
						Cmd:         "basecamp schedule entries --project <project>",
						Description: "View project schedule",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&startDate, "start", "", `Start of window (default: today; e.g., "next week", "2024-01-15")`)
	cmd.Flags().StringVar(&endDate, "end", "", `End of window (default: +30; e.g., "+30", "eom", "2024-02-15")`)
	cmd.Flags().BoolVar(&mine, "mine", false, "Only what is on your own calendar")

	return cmd
}

// upcomingSchedule reads the account's upcoming schedule, or with mine the
// caller's own. The two reports answer the same three arrays.
func upcomingSchedule(ctx context.Context, app *appctx.App, start, end string, mine bool) (*basecamp.UpcomingScheduleResponse, error) {
	reports := app.Account().Reports()
	if !mine {
		return reports.UpcomingSchedule(ctx, start, end)
	}
	result, err := reports.MyUpcomingSchedule(ctx, start, end)
	if err != nil {
		return nil, err
	}
	converted := basecamp.UpcomingScheduleResponse(*result)
	return &converted, nil
}
