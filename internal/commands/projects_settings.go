package commands

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/dateparse"
	"github.com/basecamp/basecamp-cli/internal/output"
)

var projectAdmissions = []string{"invite", "employee", "team"}

// projectColors are the colors Basecamp takes; it answers any other with a
// server error. autoProjectColor is the CLI's word for having none set.
var projectColors = []string{"white", "red", "orange", "yellow", "green", "blue", "aqua", "purple", "gray", "pink", "brown"}

const autoProjectColor = "auto"

var onOff = []string{"on", "off"}

const timesheetIgnoredMessage = "Basecamp ignored the timesheet setting. Your account's plan may not include timesheets, or you can't use them"

const projectSettingsHelp = `--admissions sets who can join the project without being invited:
  invite    nobody: only people added to it have access (account owners can
            still join)
  employee  anyone in the company that owns the account, and its agents
  team      anyone on the account, people from other companies and agents
            included
Clients can't join either way. Opening a project lets everyone it admits read
all of it. Restricting it again leaves those who already joined on it.

--color is the project's color on calendars: white, red, orange, yellow,
green, blue, aqua, purple, gray, pink or brown, or auto to let Basecamp pick
one from the name. Basecamp doesn't return it: the color in a project's JSON
is your own color for it on your Home.

--timesheet turns the project's timesheet on or off.`

func projectSettingsAgentNotes() map[string]string {
	return map[string]string{"agent_notes": "--admissions employee or team opens the project to people who weren't invited: pass it only when the person asked for that\n" +
		"--color can't be read back; .data.color is the caller's own Home color, not this one\n" +
		".data.all_access says whether the caller could join without an invitation; it doesn't tell employee from team"}
}

// projectSettings are the settings projects create and update share.
type projectSettings struct {
	admissions, color, timesheet string

	// Set by parse; nil leaves the setting as it is.
	calendarColor    *string
	timesheetEnabled *bool
}

func (s *projectSettings) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&s.admissions, "admissions", "", "Who can join without an invitation: "+orList(projectAdmissions))
	cmd.Flags().StringVar(&s.color, "color", "", "Color on calendars, such as blue, or auto to let Basecamp pick")
	cmd.Flags().StringVar(&s.timesheet, "timesheet", "", "Turn the timesheet on or off")
	for name, values := range map[string][]string{
		"admissions": projectAdmissions,
		"color":      append(slices.Clone(projectColors), autoProjectColor),
		"timesheet":  onOff,
	} {
		_ = cmd.RegisterFlagCompletionFunc(name, cobra.FixedCompletions(values, cobra.ShellCompDirectiveNoFileComp))
	}
}

func (s *projectSettings) changed(cmd *cobra.Command) bool {
	return cmd.Flags().Changed("admissions") || cmd.Flags().Changed("color") || cmd.Flags().Changed("timesheet")
}

// parse checks the flags that were given. An empty value is refused rather
// than read as unset, so a script's blank variable can't look like a change
// that was made.
func (s *projectSettings) parse(cmd *cobra.Command) error {
	if cmd.Flags().Changed("admissions") {
		if err := validateChoice("--admissions", s.admissions, projectAdmissions); err != nil {
			return err
		}
	}
	if cmd.Flags().Changed("color") {
		if err := validateChoice("--color", s.color, append(slices.Clone(projectColors), autoProjectColor)); err != nil {
			return err
		}
		color := s.color
		if color == autoProjectColor {
			color = ""
		}
		s.calendarColor = &color
	}
	if cmd.Flags().Changed("timesheet") {
		if err := validateChoice("--timesheet", s.timesheet, onOff); err != nil {
			return err
		}
		enabled := s.timesheet == "on"
		s.timesheetEnabled = &enabled
	}
	return nil
}

// timesheetIgnored reports whether Basecamp answered success but left the
// timesheet as it was, as it does for a caller who can't use timesheets.
func (s *projectSettings) timesheetIgnored(project *basecamp.Project) bool {
	return s.timesheetEnabled != nil && project.TimesheetEnabled != *s.timesheetEnabled
}

func validateChoice(flag, value string, choices []string) error {
	if slices.Contains(choices, value) {
		return nil
	}
	return output.ErrUsageHint(fmt.Sprintf("Unknown %s value %q", flag, value), "Use "+orList(choices))
}

func orList(values []string) string {
	if len(values) < 3 {
		return strings.Join(values, " or ")
	}
	return strings.Join(values[:len(values)-1], ", ") + " or " + values[len(values)-1]
}

// parseProjectDates returns the dates that were given, with the other left
// empty for completeProjectDates, or nil when neither was.
func parseProjectDates(cmd *cobra.Command, start, end string) (*basecamp.ScheduleAttributes, error) {
	dates := &basecamp.ScheduleAttributes{}
	for _, d := range []struct {
		flag, value string
		date        *string
	}{
		{"start-date", start, &dates.StartDate},
		{"end-date", end, &dates.EndDate},
	} {
		if !cmd.Flags().Changed(d.flag) {
			continue
		}
		parsed := dateparse.Parse(d.value)
		if _, err := time.Parse(time.DateOnly, parsed); err != nil {
			return nil, output.ErrUsage(fmt.Sprintf("Invalid --%s: %q", d.flag, d.value))
		}
		*d.date = parsed
	}
	if dates.StartDate == "" && dates.EndDate == "" {
		return nil, nil
	}
	return dates, checkProjectDateOrder(dates)
}

// completeProjectDates fills in the date that wasn't given from the project.
// Basecamp drops a lone date and still answers success.
func completeProjectDates(dates *basecamp.ScheduleAttributes, project *basecamp.Project) error {
	if dates == nil {
		return nil
	}
	if dates.StartDate == "" {
		dates.StartDate = project.StartDate
	}
	if dates.EndDate == "" {
		dates.EndDate = project.EndDate
	}
	if dates.StartDate == "" || dates.EndDate == "" {
		return output.ErrUsageHint("This project has no dates yet, so it needs both a start and an end date",
			"Pass --start-date and --end-date together")
	}
	return checkProjectDateOrder(dates)
}

func checkProjectDateOrder(dates *basecamp.ScheduleAttributes) error {
	if dates.StartDate != "" && dates.EndDate != "" && dates.EndDate < dates.StartDate {
		return output.ErrUsage(fmt.Sprintf("The end date (%s) is before the start date (%s)", dates.EndDate, dates.StartDate))
	}
	return nil
}

// checkAdmissionsChange works out whether an admissions change was made, since
// Basecamp ignores one from a caller who may not make it and answers success.
// The only sign in a project is all_access, whether this caller could join
// without an invitation, which is also false for a project open to a group the
// caller isn't in. It returns an error when all_access shows the change was
// ignored and a warning when it can't tell.
func checkAdmissionsChange(ctx context.Context, app *appctx.App, want string, before, after *bool) (warning string, err error) {
	const whoCan = "Only an administrator or the person who created the project can change who can join"
	ignored := &output.Error{
		Code:    output.CodeForbidden,
		Message: "Who can join the project wasn't changed: Basecamp ignored --admissions",
		Hint:    whoCan,
	}

	if after != nil {
		if want == "invite" && *after {
			return "", ignored
		}
		changed := before != nil && *before != *after
		if changed && (want != "team" || *after) {
			return "", nil
		}
	}

	me, meErr := app.Account().People().Me(ctx)
	if meErr == nil {
		// Basecamp always makes the change for an administrator.
		if me.Admin {
			return "", nil
		}
		// An agent that isn't an administrator can never make it, whichever
		// company it belongs to.
		shows := want == "team" || (want == "employee" && (me.Employee || me.PersonableType == "Agent"))
		if after != nil && shows && !*after {
			return "", ignored
		}
	}
	return "Couldn't confirm who can join the project now. " + whoCan +
		", and Basecamp ignores it from anyone else without saying so. Check it on the project's page in Basecamp", nil
}
