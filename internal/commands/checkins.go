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
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

var checkinsNow = time.Now

// NewCheckinsCmd creates the checkins command group.
func NewCheckinsCmd() *cobra.Command {
	var project string
	var questionnaireID string

	cmd := &cobra.Command{
		Use:     "checkins",
		Aliases: []string{"checkin"},
		Short:   "Manage automatic check-ins",
		Long: `Manage automatic check-ins (questionnaires, questions, and answers).

Check-ins are recurring questions that collect answers from team members
on a schedule (e.g., "What did you work on today?").`,
		Annotations: map[string]string{"agent_notes": "Each project has one questionnaire (check-in container)\nQuestions are asked on a recurring schedule\nAnswers are posted by team members in response"},
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.PersistentFlags().StringVar(&questionnaireID, "questionnaire", "", "Questionnaire ID (auto-detected)")

	cmd.AddCommand(
		newCheckinsQuestionsCmd(&project, &questionnaireID),
		newCheckinsQuestionCmd(&project),
		newCheckinsAnswersCmd(&project, &questionnaireID),
		newCheckinsAnswerCmd(&project),
		newCheckinsRemindersCmd(),
	)

	return cmd
}

func newCheckinsRemindersCmd() *cobra.Command {
	var limit int

	cmd := &cobra.Command{
		Use:   "reminders",
		Short: "List your pending check-in reminders",
		Long: `List the check-in questions you are due to answer.

This is your own reminder feed across every project, so it takes no
--project.

  basecamp checkins reminders
  basecamp checkins reminders --limit 10`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// --project/--in/--questionnaire are persistent flags on the parent,
			// so cobra accepts them here even though this feed is account-wide.
			// Accepting and ignoring them is worse than rejecting them: the
			// caller believes they scoped the request and gets every project's
			// reminders back, with nothing in the output saying otherwise.
			for _, scoped := range []string{"project", "in", "questionnaire"} {
				if cmd.Flags().Changed(scoped) {
					return output.ErrUsageHint(
						fmt.Sprintf("checkins reminders does not take --%s", scoped),
						"This is your own reminder feed across every project. Drop the flag.",
					)
				}
			}

			if limit < 0 {
				return output.ErrUsage("--limit must be zero or positive")
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// --limit is a real SDK-side bound rather than a local trim. There
			// is deliberately no --page: QuestionReminderListOptions does not
			// honor a page number, so the flag could not do what it says.
			result, err := app.Account().Checkins().ListQuestionReminders(cmd.Context(), &basecamp.QuestionReminderListOptions{Limit: limit})
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(result.Reminders,
				output.WithDisplayData(flattenQuestionReminders(result.Reminders)),
				output.WithSummary(fmt.Sprintf("%d pending check-in reminders", len(result.Reminders))),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "answer",
					Cmd:         "basecamp checkins answer <question-id> \"<content>\"",
					Description: "Answer a check-in question",
				}),
			)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum reminders to return")

	return cmd
}

// flattenQuestionReminders builds the display rows for the reminder feed.
//
// A QuestionReminder nests the question it is about, and the renderer skips
// nested objects — so a generic render would show a timestamp and nothing that
// says which question is due, or where.
//
// The question's id is the row's `id`, not just `question_id`: `id` is the
// enumerable field, so a row without one makes `checkins reminders --ids-only`
// print nothing at all. Answering a reminder takes the question id
// (`basecamp checkins answer <question-id>`), so that is the actionable value.
// The reminder's own id is kept as `reminder_id` for anything that needs it.
func flattenQuestionReminders(reminders []basecamp.QuestionReminder) []map[string]any {
	rows := make([]map[string]any, 0, len(reminders))
	for _, r := range reminders {
		row := map[string]any{
			"id":          r.Question.ID,
			"question_id": r.Question.ID,
			"question":    r.Question.Title,
			"remind_at":   r.RemindAt,
		}
		if r.ReminderID != nil {
			row["reminder_id"] = *r.ReminderID
		}
		if r.Question.Bucket != nil {
			row["project"] = r.Question.Bucket.Name
		}
		rows = append(rows, row)
	}
	return rows
}

func newCheckinsQuestionsCmd(project, questionnaireID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:   "questions",
		Short: "List check-in questions",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// Validate flag combinations
			if all && limit > 0 {
				return output.ErrUsage("--all and --limit are mutually exclusive")
			}
			if page > 0 && (all || limit > 0) {
				return output.ErrUsage("--page cannot be combined with --all or --limit")
			}
			if page > 1 {
				return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Get questionnaire ID
			resolvedQuestionnaireID := *questionnaireID
			if resolvedQuestionnaireID == "" {
				resolvedQuestionnaireID, err = getQuestionnaireID(cmd, app, &resolvedProjectID)
				if err != nil {
					return err
				}
			}

			qID, err := strconv.ParseInt(resolvedQuestionnaireID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid questionnaire ID")
			}

			// Build pagination options
			opts := &basecamp.QuestionListOptions{}
			if all {
				opts.Limit = -1 // SDK treats -1 as "fetch all"
			} else if limit > 0 {
				opts.Limit = limit
			}
			if page > 0 {
				opts.Page = page
			}

			questionsResult, err := app.Account().Checkins().ListQuestions(cmd.Context(), qID, opts)
			if err != nil {
				return convertSDKError(err)
			}
			questions := questionsResult.Questions

			return app.OK(questions,
				output.WithSummary(fmt.Sprintf("%d check-in questions", len(questions))),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "question",
						Cmd:         fmt.Sprintf("basecamp checkins question <id> --in %s", resolvedProjectID),
						Description: "View question details",
					},
					output.Breadcrumb{
						Action:      "answers",
						Cmd:         fmt.Sprintf("basecamp checkins answers <question_id> --in %s", resolvedProjectID),
						Description: "View answers",
					},
				),
			)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of questions to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all questions (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	return cmd
}

func newCheckinsQuestionCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "question <id|url>",
		Short: "Show or manage a question",
		Args:  cobra.MaximumNArgs(1),
	}

	cf := addCommentFlags(cmd, false)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Show help when invoked with no arguments
		if len(args) == 0 {
			return missingArg(cmd, "<id|url>")
		}
		return runCheckinsQuestionShow(cmd, args[0], cf)
	}

	cmd.AddCommand(
		newCheckinsQuestionShowCmd(),
		newCheckinsQuestionCreateCmd(project),
		newCheckinsQuestionUpdateCmd(project),
		newCheckinsQuestionPauseCmd(),
		newCheckinsQuestionResumeCmd(),
		newCheckinsQuestionNotifyCmd(),
		newCheckinsQuestionAnswerersCmd(),
		newFilingCmd(questionFamily(), basecamp.FilingMove, checkinsQuestionMoveHelp, false),
		newFilingCmd(questionFamily(), basecamp.FilingCopy, checkinsQuestionCopyHelp, false),
	)

	return cmd
}

func newCheckinsQuestionPauseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pause <id|url>",
		Short: "Stop a question from being asked",
		Long: `Stop a question from being asked on its schedule.

The question and its existing answers stay put; only the recurring prompt
stops. Resume it with 'basecamp checkins question resume <id>'.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCheckinsQuestionSchedule(cmd, args[0], true)
		},
	}
}

func newCheckinsQuestionResumeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "resume <id|url>",
		Short: "Start asking a paused question again",
		Long:  "Start asking a paused question on its schedule again.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCheckinsQuestionSchedule(cmd, args[0], false)
		},
	}
}

// runCheckinsQuestionSchedule performs pause/resume, which differ only in the
// call and the wording.
func runCheckinsQuestionSchedule(cmd *cobra.Command, arg string, pause bool) error {
	app := appctx.FromContext(cmd.Context())

	questionID, err := checkinsQuestionID(arg)
	if err != nil {
		return err
	}
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	summary := fmt.Sprintf("Resumed question %d", questionID)
	if pause {
		err = app.Account().Checkins().PauseQuestion(cmd.Context(), questionID)
		summary = fmt.Sprintf("Paused question %d", questionID)
	} else {
		err = app.Account().Checkins().ResumeQuestion(cmd.Context(), questionID)
	}
	if err != nil {
		return convertSDKError(err)
	}

	return app.OK(map[string]any{"id": questionID, "paused": pause},
		output.WithSummary(summary),
		output.WithBreadcrumbs(output.Breadcrumb{
			Action:      "show",
			Cmd:         fmt.Sprintf("basecamp checkins question show %d", questionID),
			Description: "View the question",
		}),
	)
}

func newCheckinsQuestionNotifyCmd() *cobra.Command {
	var (
		onAnswer     bool
		noOnAnswer   bool
		responding   bool
		noResponding bool
	)

	cmd := &cobra.Command{
		Use:   "notify <id|url>",
		Short: "Change your notification settings for a question",
		Long: `Change your own notification settings for a check-in question.

--on-answer notifies you when someone answers; --responding has the question
ask you. Each setting is left alone unless you name it, so you can change one
without restating the other. The exception is Basecamp's own: --responding also
turns on --on-answer, unless you pass --no-on-answer with it.

  basecamp checkins question notify 789 --on-answer
  basecamp checkins question notify 789 --no-on-answer
  basecamp checkins question notify 789 --responding

The result is the settings Basecamp answered with, and the command fails if
they differ from what you asked for.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			questionID, err := checkinsQuestionID(args[0])
			if err != nil {
				return err
			}

			// Tri-state: an unpassed flag stays nil so the server leaves that
			// setting alone, and an explicit --no-... sends false rather than
			// being indistinguishable from "not mentioned".
			req := &basecamp.UpdateQuestionNotificationSettingsRequest{}
			if req.Subscribed, err = checkinsTriState(cmd, "on-answer", "no-on-answer", onAnswer, noOnAnswer); err != nil {
				return err
			}
			if req.Responding, err = checkinsTriState(cmd, "responding", "no-responding", responding, noResponding); err != nil {
				return err
			}
			if req.Subscribed == nil && req.Responding == nil {
				return output.ErrUsageHint(
					"no notification setting was named",
					"Pass --on-answer/--no-on-answer or --responding/--no-responding")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			settings, err := app.Account().Checkins().UpdateQuestionNotificationSettings(cmd.Context(), questionID, req)
			if err != nil {
				return convertSDKError(err)
			}

			state := checkinsNotificationState(settings)
			if (req.Responding != nil && *req.Responding != settings.Responding) ||
				(req.Subscribed != nil && *req.Subscribed != settings.Subscribed) {
				hint := "Basecamp accepted the request but answered with different settings from the ones asked for. Check the question in Basecamp."
				if req.Responding != nil && *req.Responding && !settings.Responding {
					hint = "Basecamp accepted the request but did not add you. It does not ask agent accounts check-in questions."
				}
				return &output.Error{
					Code:    output.CodeAPI,
					Message: fmt.Sprintf("Basecamp did not apply the change to question %d: %s", questionID, state),
					Hint:    hint,
				}
			}

			return app.OK(settings,
				output.WithSummary(fmt.Sprintf("Question %d: %s", questionID, state)),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp checkins question show %d", questionID),
					Description: "View the question",
				}),
			)
		},
	}

	cmd.Flags().BoolVar(&onAnswer, "on-answer", false, "Notify you when someone answers")
	cmd.Flags().BoolVar(&noOnAnswer, "no-on-answer", false, "Stop notifying you when someone answers")
	cmd.Flags().BoolVar(&responding, "responding", false, "Have the question ask you")
	cmd.Flags().BoolVar(&noResponding, "no-responding", false, "Stop the question asking you")

	return cmd
}

func checkinsNotificationState(settings *basecamp.QuestionNotificationSettings) string {
	asked, notified := "the question asks you", "you are notified when someone answers"
	if !settings.Responding {
		asked = "the question does not ask you"
	}
	if !settings.Subscribed {
		notified = "you are not notified when someone answers"
	}
	return asked + ", and " + notified
}

// checkinsTriState resolves an on/off flag pair into the SDK's *bool.
//
// nil means "not mentioned, leave it alone", which is why these are two flags
// rather than one bool: a single --on-answer=false would be indistinguishable
// from omitting it, and would silently overwrite a setting the caller never
// asked about.
func checkinsTriState(cmd *cobra.Command, onName, offName string, on, off bool) (*bool, error) {
	setOn := cmd.Flags().Changed(onName) && on
	setOff := cmd.Flags().Changed(offName) && off

	switch {
	case setOn && setOff:
		return nil, output.ErrUsage(fmt.Sprintf("--%s and --%s are mutually exclusive", onName, offName))
	case setOn:
		value := true
		return &value, nil
	case setOff:
		value := false
		return &value, nil
	default:
		return nil, nil
	}
}

func newCheckinsQuestionAnswerersCmd() *cobra.Command {
	var limit int

	cmd := &cobra.Command{
		Use:   "answerers <id|url>",
		Short: "List the people who answer a question",
		Long: `List the people who answer a check-in question.

  basecamp checkins question answerers 789`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			questionID, err := checkinsQuestionID(args[0])
			if err != nil {
				return err
			}
			if limit < 0 {
				return output.ErrUsage("--limit must be zero or positive")
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// No --page here: PeopleListOptions.Page does not honor the page
			// number, so a flag for it could not do what it says.
			result, err := app.Account().Checkins().ListAnswerers(cmd.Context(), questionID, &basecamp.PeopleListOptions{Limit: limit})
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(result.People,
				output.WithSummary(fmt.Sprintf("%d people answer question %d", len(result.People), questionID)),
				output.WithBreadcrumbs(output.Breadcrumb{
					Action:      "answers",
					Cmd:         fmt.Sprintf("basecamp checkins answers %d", questionID),
					Description: "Read the answers",
				}),
			)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum people to return")

	return cmd
}

// checkinsQuestionID resolves the <id|url> positional the question verbs take.
func checkinsQuestionID(arg string) (int64, error) {
	idStr, err := extractID(arg)
	if err != nil {
		return 0, err
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return 0, output.ErrUsageHint(
			fmt.Sprintf("%q is not a question id or Basecamp URL", arg),
			"Pass a numeric question id, or paste the question's Basecamp URL",
		)
	}
	return id, nil
}

func newCheckinsQuestionShowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <id|url>",
		Short: "Show question details",
		Long: `Display details of a check-in question.

You can pass either a question ID or a Basecamp URL:
  basecamp checkins question show 789
  basecamp checkins question show https://3.basecamp.com/0000123/buckets/456/questions/789`,
		Args: cobra.ExactArgs(1),
	}

	cf := addCommentFlags(cmd, false)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runCheckinsQuestionShow(cmd, args[0], cf)
	}

	return cmd
}

func runCheckinsQuestionShow(cmd *cobra.Command, questionIDStr string, cf *commentFlags) error {
	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// The question is read by its account-wide ID, so no project is needed.
	questionIDStr, _, err := extractWithProject(questionIDStr)
	if err != nil {
		return err
	}

	questionID, err := strconv.ParseInt(questionIDStr, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid question ID")
	}

	question, err := app.Account().Checkins().GetQuestion(cmd.Context(), questionID)
	if err != nil {
		return convertSDKError(err)
	}
	// A moved question's old id redirects to the question at its new id, and
	// only the new id reaches its answers and comments.
	questionIDStr = strconv.FormatInt(question.ID, 10)

	enrichment := fetchCommentsForRecording(cmd.Context(), app, questionIDStr, cf)
	data, commentOpts := enrichment.apply(question, "")
	summary := fmt.Sprintf("%s (%d answers)", question.Title, question.AnswersCount)

	opts := make([]output.ResponseOption, 0, 2+len(commentOpts))
	opts = append(opts,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "answers",
				Cmd:         fmt.Sprintf("basecamp checkins answers %s --in %s", questionIDStr, recordProject(question.Bucket)),
				Description: "View answers",
			},
			output.Breadcrumb{
				Action:      "questions",
				Cmd:         fmt.Sprintf("basecamp checkins questions --in %s", recordProject(question.Bucket)),
				Description: "View all questions",
			},
		),
	)
	opts = append(opts, commentOpts...)

	return app.OK(data, opts...)
}

func newCheckinsQuestionCreateCmd(project *string) *cobra.Command {
	var questionnaireID string
	var frequency string
	var timeOfDay string
	var days string
	var weekOfMonth string
	var startDate string
	var visibleToClients bool

	cmd := &cobra.Command{
		Use:   "create <title>",
		Short: "Create a new check-in question",
		Long: `Create a new check-in question.

Frequency options: every_day, every_week, every_other_week, every_month, on_certain_days
Days format: comma-separated (0=Sun, 1=Mon, 2=Tue, 3=Wed, 4=Thu, 5=Fri, 6=Sat)

A monthly question is asked on one day, in the week --week-of-month names:
first (the default), second, third, fourth or last. --start-date holds the
first ask until that date, and picks which weeks an every_other_week question
falls in.

  basecamp checkins question create "How did the month go?" --frequency every_month --week-of-month last --days 5 --in my-project
  basecamp checkins question create "What's next?" --frequency every_other_week --days 1 --start-date 2027-01-04 --in my-project`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no arguments
			if len(args) == 0 {
				return missingArg(cmd, "<title>")
			}

			title := args[0]

			weekInstance, startOn, err := questionScheduleFlags(cmd, weekOfMonth, startDate)
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Get questionnaire ID
			resolvedQuestionnaireID := questionnaireID
			if resolvedQuestionnaireID == "" {
				resolvedQuestionnaireID, err = getQuestionnaireID(cmd, app, &resolvedProjectID)
				if err != nil {
					return err
				}
			}

			qID, err := strconv.ParseInt(resolvedQuestionnaireID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid questionnaire ID")
			}

			// Default values
			if frequency == "" {
				frequency = "every_day"
			}
			if days == "" {
				days = "1,2,3,4,5"
			}

			// Parse days into array of ints
			dayParts := strings.Split(days, ",")
			daysArray := make([]int, 0, len(dayParts))
			for _, d := range dayParts {
				d = strings.TrimSpace(d)
				if d != "" {
					dayInt, err := strconv.Atoi(d)
					if err != nil {
						return output.ErrUsage("Invalid day value: " + d)
					}
					daysArray = append(daysArray, dayInt)
				}
			}

			// Time of day (default 5:00pm)
			askAt := "17:00"
			if timeOfDay != "" {
				if askAt, err = questionTimeOfDay(timeOfDay); err != nil {
					return output.ErrUsage("Invalid time format: " + timeOfDay)
				}
			}

			req := &basecamp.CreateQuestionRequest{
				Title: title,
				Schedule: &basecamp.QuestionScheduleInput{
					Frequency:    frequency,
					Days:         daysArray,
					TimeOfDay:    askAt,
					WeekInstance: weekInstance,
					StartDate:    startOn,
				},
			}
			if weekInstance != nil {
				if err := checkWeekOfMonth(req.Schedule); err != nil {
					return err
				}
			}

			// Set client visibility only when the flag was provided. Omitting it
			// uses the server's default: team-only when posting as a team member,
			// but a client-authenticated caller always creates client-visible
			// records (an explicit false is overridden server-side).
			if cmd.Flags().Changed("visible-to-clients") {
				req.VisibleToClients = &visibleToClients
			}

			question, err := app.Account().Checkins().CreateQuestion(cmd.Context(), qID, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(question,
				output.WithSummary(fmt.Sprintf("Created question #%d: %s", question.ID, question.Title)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "question",
						Cmd:         fmt.Sprintf("basecamp checkins question %d --in %s", question.ID, resolvedProjectID),
						Description: "View question",
					},
					output.Breadcrumb{
						Action:      "questions",
						Cmd:         fmt.Sprintf("basecamp checkins questions --in %s", resolvedProjectID),
						Description: "View all questions",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&questionnaireID, "questionnaire", "", "Questionnaire ID (auto-detected)")
	cmd.Flags().StringVarP(&frequency, "frequency", "f", "", "Schedule frequency (default: every_day)")
	cmd.Flags().StringVar(&timeOfDay, "time", "", "Time to ask (default: 5:00pm)")
	cmd.Flags().StringVarP(&days, "days", "d", "", "Days to ask, comma-separated (default: 1,2,3,4,5)")
	cmd.Flags().StringVar(&weekOfMonth, "week-of-month", "", "Week an every_month question is asked in (first, second, third, fourth or last)")
	cmd.Flags().StringVar(&startDate, "start-date", "", "Date the schedule starts (natural language or YYYY-MM-DD; default: right away)")
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Make the question visible to clients on the project (omit for the server default; client-authenticated callers always post client-visible)")

	return cmd
}

func newCheckinsQuestionUpdateCmd(project *string) *cobra.Command {
	var frequency string
	var timeOfDay string
	var days string
	var weekOfMonth string
	var startDate string

	cmd := &cobra.Command{
		Use:   "update <id|url> [title]",
		Short: "Update a check-in question",
		Long: `Update a check-in question's title or schedule.

You can pass either a question ID or a Basecamp URL:
  basecamp checkins question update 789 "new question" --in my-project
  basecamp checkins question update 789 --frequency every_week --in my-project

Schedule flags change only what they name; the rest of the schedule is kept:
  basecamp checkins question update 789 --week-of-month last --in my-project
  basecamp checkins question update 789 --start-date 2027-01-04 --in my-project

--week-of-month needs an every_month question asked on one day.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no arguments
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>")
			}

			// Extract ID and project from URL if provided
			questionIDStr, urlProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

			weekInstance, startOn, err := questionScheduleFlags(cmd, weekOfMonth, startDate)
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			title := ""
			if len(args) > 1 {
				title = args[1]
			}

			// Resolve project - use URL > flag > config, with interactive fallback
			projectID := *project
			if projectID == "" && urlProjectID != "" {
				projectID = urlProjectID
			}
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			questionID, err := strconv.ParseInt(questionIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid question ID")
			}

			// Build request
			req := &basecamp.UpdateQuestionRequest{}
			if title != "" {
				req.Title = title
			}

			if frequency != "" || timeOfDay != "" || days != "" || weekInstance != nil || startOn != "" {
				schedule := &basecamp.QuestionScheduleInput{WeekInstance: weekInstance, StartDate: startOn}
				if frequency != "" {
					schedule.Frequency = frequency
				}
				if timeOfDay != "" {
					askAt, err := questionTimeOfDay(timeOfDay)
					if err != nil {
						return output.ErrUsage("Invalid time format: " + timeOfDay)
					}
					schedule.TimeOfDay = askAt
				}
				if days != "" {
					dayParts := strings.Split(days, ",")
					daysArray := make([]int, 0, len(dayParts))
					for _, d := range dayParts {
						d = strings.TrimSpace(d)
						if d != "" {
							dayInt, err := strconv.Atoi(d)
							if err != nil {
								return output.ErrUsage("Invalid day value: " + d)
							}
							daysArray = append(daysArray, dayInt)
						}
					}
					schedule.Days = daysArray
				}

				current, err := app.Account().Checkins().GetQuestion(cmd.Context(), questionID)
				if err != nil {
					return convertSDKError(err)
				}
				completeQuestionSchedule(schedule, current.Schedule)
				if schedule.Frequency == "" || schedule.TimeOfDay == "" {
					return output.ErrUsageHint("This question has no schedule to carry over",
						"Pass the whole schedule: --frequency, --time and --days")
				}
				if weekInstance != nil {
					if err := checkWeekOfMonth(schedule); err != nil {
						return err
					}
				}
				req.Schedule = schedule
			}

			if req.Title == "" && req.Schedule == nil {
				return noChanges(cmd)
			}

			question, err := app.Account().Checkins().UpdateQuestion(cmd.Context(), questionID, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(question,
				output.WithSummary(fmt.Sprintf("Updated question #%s: %s", questionIDStr, question.Title)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "question",
						Cmd:         fmt.Sprintf("basecamp checkins question %s --in %s", questionIDStr, resolvedProjectID),
						Description: "View question",
					},
				),
			)
		},
	}

	cmd.Flags().StringVarP(&frequency, "frequency", "f", "", "New schedule frequency")
	cmd.Flags().StringVar(&timeOfDay, "time", "", "New time to ask")
	cmd.Flags().StringVarP(&days, "days", "d", "", "New days to ask")
	cmd.Flags().StringVar(&weekOfMonth, "week-of-month", "", "New week an every_month question is asked in (first, second, third, fourth or last)")
	cmd.Flags().StringVar(&startDate, "start-date", "", "New date the schedule starts (natural language or YYYY-MM-DD)")

	return cmd
}

func newCheckinsAnswersCmd(project, questionnaireID *string) *cobra.Command {
	var limit int
	var page int
	var all bool
	var allProjects bool
	var by string

	cmd := &cobra.Command{
		Use:   "answers [question_id|url]",
		Short: "List answers for a question, or across every project",
		Long: `List answers for a check-in question.

You can pass either a question ID or a Basecamp URL:
  basecamp checkins answers 789 --in my-project
  basecamp checkins answers https://3.basecamp.com/0000123/buckets/456/questions/789

Use --by to filter answers by a specific person (name, email, ID, or "me"):
  basecamp checkins answers 789 --by me --in my-project
  basecamp checkins answers 789 --by "Alice Smith" --in my-project

Omit the question ID to list check-in answers across every project you can
reach, newest first. A configured project is ignored there, because a project
on its own cannot name a question; --all-projects states that intent outright:
  basecamp checkins answers
  basecamp checkins answers --all-projects`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Pick the scope before validating anything against it: the
			// account-wide feed serves any positive page, while the
			// per-question listing only serves page 1.
			//
			// Answers belong to one question, so a project can never select
			// this listing on its own. That makes an explicit project without
			// a question ID a request we cannot answer, and a merely
			// configured project something to ignore rather than honor.
			explicitProject := *project != "" || app.Flags.Project != ""

			switch {
			case len(args) > 0 && allProjects:
				return output.ErrUsageHint("--all-projects cannot be combined with a question ID",
					"Drop the ID to list answers across every project, or drop --all-projects to list that question's answers")
			case len(args) > 0:
				// A question ID already names its questionnaire, so
				// --questionnaire cannot narrow anything here. It was
				// accepted and dropped on this branch; say so instead.
				if *questionnaireID != "" {
					return output.ErrUsageHint(
						"--questionnaire cannot narrow a question's answers",
						"The question ID already selects its questionnaire. Drop --questionnaire.")
				}
				return runCheckinsAnswers(cmd, app, *project, args[0], by, limit, page, all)
			case explicitProject && allProjects:
				return output.ErrUsageHint("--all-projects cannot be combined with --project",
					"Drop --project to list answers across every project")
			case explicitProject:
				return output.ErrUsageHint("A project alone cannot select check-in answers",
					"Pass a question ID: basecamp checkins answers <question_id>")
			}

			return runCheckinsAnswersAccountWide(cmd, app, *questionnaireID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of answers to fetch (0 = all for one question, 100 account-wide; use --all for every page)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all answers (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")
	cmd.Flags().BoolVar(&allProjects, "all-projects", false, "List check-in answers across every project (no question ID)")
	cmd.Flags().StringVar(&by, "by", "", "Filter answers by person (name, email, ID, or \"me\")")

	return cmd
}

// runCheckinsAnswers lists the answers to a single question.
func runCheckinsAnswers(cmd *cobra.Command, app *appctx.App, project, questionArg, by string, limit, page int, all bool) error {
	// Validate flag combinations
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}

	// Extract ID and project from URL if provided
	questionIDStr, urlProjectID, err := extractWithProject(questionArg)
	if err != nil {
		return err
	}

	// Resolve project - use URL > flag > config, with interactive fallback
	projectID := project
	if projectID == "" && urlProjectID != "" {
		projectID = urlProjectID
	}
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	questionID, err := strconv.ParseInt(questionIDStr, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid question ID")
	}

	// Build pagination options
	opts := &basecamp.AnswerListOptions{}
	if all {
		opts.Limit = -1 // SDK treats -1 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}

	trimmedBy := strings.TrimSpace(by)
	if cmd.Flags().Changed("by") && trimmedBy == "" {
		return output.ErrUsage("--by value cannot be blank")
	}

	var answers []basecamp.QuestionAnswer
	if trimmedBy != "" {
		personIDStr, _, err := app.Names.ResolvePerson(cmd.Context(), trimmedBy)
		if err != nil {
			return err
		}
		personID, err := strconv.ParseInt(personIDStr, 10, 64)
		if err != nil {
			return output.ErrUsage("Invalid person ID")
		}
		answersResult, err := app.Account().Checkins().ListAnswersByPerson(cmd.Context(), questionID, personID, opts)
		if err != nil {
			return convertSDKError(err)
		}
		answers = answersResult.Answers
	} else {
		answersResult, err := app.Account().Checkins().ListAnswers(cmd.Context(), questionID, opts)
		if err != nil {
			return convertSDKError(err)
		}
		answers = answersResult.Answers
	}

	return app.OK(answers,
		output.WithSummary(fmt.Sprintf("%d answers", len(answers))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "answer",
				Cmd:         fmt.Sprintf("basecamp checkins answer <id> --in %s", resolvedProjectID),
				Description: "View answer details",
			},
			output.Breadcrumb{
				Action:      "question",
				Cmd:         fmt.Sprintf("basecamp checkins question %s --in %s", questionIDStr, resolvedProjectID),
				Description: "View question",
			},
		),
	)
}

// runCheckinsAnswersAccountWide lists check-in answers across every project the
// account can reach. The listing is a flat []Recording, the same payload
// `recordings list` already hands the styled renderer, so it needs no
// format-dependent flattening.
func runCheckinsAnswersAccountWide(cmd *cobra.Command, app *appctx.App, questionnaireID string, limit, page int, all bool) error {
	if err := rejectAccountWideTodolist(app, "check-in answer"); err != nil {
		return err
	}
	// A questionnaire is a container inside one project and a person filter
	// has no aggregate endpoint, so neither can narrow this feed. Accepting
	// either would answer a different question than the one asked.
	if questionnaireID != "" {
		return output.ErrUsageHint("--questionnaire names a check-in container inside one project",
			"Pass a question ID to list that question's answers, or drop --questionnaire")
	}
	if cmd.Flags().Changed("by") {
		return output.ErrUsageHint("--by has no account-wide equivalent",
			"Filter by person within one question: basecamp checkins answers <question_id> --by <person>")
	}

	if limit < 0 {
		return output.ErrUsage("--limit cannot be negative")
	}
	if page < 0 {
		return output.ErrUsage("--page cannot be negative")
	}
	if cmd.Flags().Changed("page") && page == 0 {
		return output.ErrUsage("--page 0 is not a page; use --all to fetch every page")
	}
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}

	fetch := func(p int32) ([]basecamp.Recording, basecamp.ListMeta, error) {
		answersPage, err := app.Account().Everything().Checkins(cmd.Context(), p)
		if err != nil {
			return nil, basecamp.ListMeta{}, convertSDKError(err)
		}
		return answersPage.Recordings, answersPage.Meta, nil
	}

	// Account-wide "all" is every answer in the account, which on a large one
	// is a crawl nobody asked for. Bound the default and let --all say it.
	var (
		answers []basecamp.Recording
		meta    basecamp.ListMeta
		capped  bool
	)
	if all || page > 0 {
		sdkPage, err := accountWidePage(page, all)
		if err != nil {
			return err
		}
		if answers, meta, err = fetch(sdkPage); err != nil {
			return err
		}
	} else {
		effectiveLimit := limit
		if effectiveLimit == 0 {
			effectiveLimit = accountWideDefaultLimit
		}
		var err error
		if answers, capped, meta, err = accountWideCollect(fetch, accountWideFlatCount[basecamp.Recording], effectiveLimit); err != nil {
			return err
		}
		// The walk stops at a page boundary, so trim to the exact cap.
		if len(answers) > effectiveLimit {
			answers = answers[:effectiveLimit]
		}
	}

	respOpts := accountWideRespOpts(len(answers), "check-in answer", "check-in answers", meta, limit > 0)
	if notice := accountWideCapNotice(capped, meta, len(answers), "check-in answers"); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}
	respOpts = append(respOpts, output.WithDisplayData(flattenAccountWideRecordings(answers)))
	respOpts = append(respOpts, output.WithBreadcrumbs(
		output.Breadcrumb{
			Action:      "answer",
			Cmd:         "basecamp checkins answer <id>",
			Description: "View answer details",
		},
		output.Breadcrumb{
			Action:      "answers",
			Cmd:         "basecamp checkins answers <question_id>",
			Description: "View one question's answers",
		},
	))

	return app.OK(answers, respOpts...)
}

func newCheckinsAnswerCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "answer <id|url>",
		Short: "Show or manage an answer",
		Args:  cobra.MaximumNArgs(1),
	}

	cf := addCommentFlags(cmd, false)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Show help when invoked with no arguments
		if len(args) == 0 {
			return missingArg(cmd, "<id|url>")
		}
		return runCheckinsAnswerShow(cmd, *project, args[0], cf)
	}

	cmd.AddCommand(
		newCheckinsAnswerShowCmd(project),
		newCheckinsAnswerCreateCmd(project),
		newCheckinsAnswerUpdateCmd(project),
		newFilingCmd(answerFamily(), basecamp.FilingMove, checkinsAnswerMoveHelp, false),
		newFilingCmd(answerFamily(), basecamp.FilingCopy, checkinsAnswerCopyHelp, false),
	)

	return cmd
}

func newCheckinsAnswerShowCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <id|url>",
		Short: "Show answer details",
		Long: `Display details of a check-in answer.

You can pass either an answer ID or a Basecamp URL:
  basecamp checkins answer show 789 --in my-project
  basecamp checkins answer show https://3.basecamp.com/0000123/buckets/456/question_answers/789`,
		Args: cobra.ExactArgs(1),
	}

	cf := addCommentFlags(cmd, false)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runCheckinsAnswerShow(cmd, *project, args[0], cf)
	}

	return cmd
}

func runCheckinsAnswerShow(cmd *cobra.Command, project, answerIDStr string, cf *commentFlags) error {
	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Extract ID and project from URL if provided
	answerIDStr, urlProjectID, err := extractWithProject(answerIDStr)
	if err != nil {
		return err
	}

	// Resolve project - use URL > flag > config, with interactive fallback
	projectID := project
	if projectID == "" && urlProjectID != "" {
		projectID = urlProjectID
	}
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	answerID, err := strconv.ParseInt(answerIDStr, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid answer ID")
	}

	answer, err := app.Account().Checkins().GetAnswer(cmd.Context(), answerID)
	if err != nil {
		return convertSDKError(err)
	}

	author := "Unknown"
	if answer.Creator != nil && answer.Creator.Name != "" {
		author = answer.Creator.Name
	}
	date := answer.GroupOn
	if len(date) > 10 {
		date = date[:10]
	}

	enrichment := fetchCommentsForRecording(cmd.Context(), app, answerIDStr, cf)
	data, commentOpts := enrichment.apply(answer, "")
	summary := fmt.Sprintf("Answer by %s on %s", author, date)

	questionID := ""
	if answer.Parent != nil {
		questionID = strconv.FormatInt(answer.Parent.ID, 10)
	}

	opts := make([]output.ResponseOption, 0, 2+len(commentOpts))
	opts = append(opts,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "question",
				Cmd:         fmt.Sprintf("basecamp checkins question %s --in %s", questionID, resolvedProjectID),
				Description: "View question",
			},
			output.Breadcrumb{
				Action:      "answers",
				Cmd:         fmt.Sprintf("basecamp checkins answers %s --in %s", questionID, resolvedProjectID),
				Description: "View all answers",
			},
		),
	)
	opts = append(opts, commentOpts...)

	return app.OK(data, opts...)
}

func newCheckinsAnswerCreateCmd(project *string) *cobra.Command {
	var groupOn string
	var attachFiles []string

	cmd := &cobra.Command{
		Use:   "create <question-id> <content>",
		Short: "Create an answer to a question",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<question-id>")
			}
			if len(args) < 2 {
				return missingArg(cmd, "<content>")
			}

			questionID := args[0]

			// Decidable from the arguments alone, so it precedes the read; the
			// project-resolution path parses it again once the project is known.
			if _, err := strconv.ParseInt(questionID, 10, 64); err != nil {
				return output.ErrUsage("Invalid question ID")
			}

			// Attachment paths are readable or not regardless of the body, so
			// check them before the pipe is drained.
			if err := validateAttachPaths(attachFiles); err != nil {
				return err
			}

			content, err := resolveContentArg(cmd, args[1:], 1)
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			qID, err := strconv.ParseInt(questionID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid question ID")
			}
			effectiveGroupOn := groupOn
			if effectiveGroupOn == "" {
				effectiveGroupOn = checkinsNow().Format("2006-01-02")
			}

			html, err := richTextToHTML(cmd, content)
			if err != nil {
				return err
			}

			// Resolve inline images
			html, imgErr := resolveLocalImages(cmd, app, html)
			if imgErr != nil {
				return imgErr
			}

			// Upload explicit --attach files and embed
			if len(attachFiles) > 0 {
				refs, attachErr := uploadAttachments(cmd, app, attachFiles)
				if attachErr != nil {
					return attachErr
				}
				html = richtext.EmbedAttachments(html, refs)
			}

			req := &basecamp.CreateAnswerRequest{
				Content: html,
				GroupOn: effectiveGroupOn,
			}

			answer, err := app.Account().Checkins().CreateAnswer(cmd.Context(), qID, req)
			if err != nil {
				return convertSDKError(err)
			}

			author := "You"
			if answer.Creator != nil && answer.Creator.Name != "" {
				author = answer.Creator.Name
			}

			return app.OK(answer,
				output.WithSummary(fmt.Sprintf("Answer created by %s", author)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "answer",
						Cmd:         fmt.Sprintf("basecamp checkins answer %d --in %s", answer.ID, resolvedProjectID),
						Description: "View answer",
					},
					output.Breadcrumb{
						Action:      "answers",
						Cmd:         fmt.Sprintf("basecamp checkins answers %s --in %s", questionID, resolvedProjectID),
						Description: "View all answers",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&groupOn, "date", "", "Date to group answer (ISO 8601, e.g., 2024-01-22; defaults to today)")
	cmd.Flags().StringArrayVar(&attachFiles, "attach", nil, "Attach file (repeatable)")

	allowDash(cmd, "arg:1+")

	addRichTextFormatFlag(cmd)
	return cmd
}

func newCheckinsAnswerUpdateCmd(project *string) *cobra.Command {
	var groupOn string

	cmd := &cobra.Command{
		Use:   "update <id|url> [content]",
		Short: "Update an answer",
		Long: `Update an existing check-in answer.

You can pass either an answer ID or a Basecamp URL:
  basecamp checkins answer update 789 "updated answer" --in my-project

--date moves the answer to another day. On its own it leaves the answer's text
as it is:
  basecamp checkins answer update 789 --date yesterday --in my-project`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<id|url>")
			}
			dateOnly := len(args) == 1 && cmd.Flags().Changed("date")
			if len(args) < 2 && !dateOnly {
				return missingArg(cmd, "<content>")
			}

			// Extract ID and project from URL if provided
			answerIDStr, urlProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

			// Decidable from the arguments alone, so it precedes the read; the
			// project-resolution path parses it again once the project is known.
			if _, err := strconv.ParseInt(answerIDStr, 10, 64); err != nil {
				return output.ErrUsage("Invalid answer ID")
			}

			newGroupOn := ""
			if cmd.Flags().Changed("date") {
				if newGroupOn, err = checkinsDate("--date", groupOn); err != nil {
					return err
				}
			}

			content, err := resolveContentArg(cmd, args[1:], 1)
			if err != nil {
				return err
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project - use URL > flag > config, with interactive fallback
			projectID := *project
			if projectID == "" && urlProjectID != "" {
				projectID = urlProjectID
			}
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			answerID, err := strconv.ParseInt(answerIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid answer ID")
			}

			var answerHTML string
			if dateOnly {
				// The SDK refuses an answer update without content, so a new
				// date on its own goes with the text the answer already has,
				// its mentions and files collapsed so they aren't stored twice.
				current, err := app.Account().Checkins().GetAnswer(cmd.Context(), answerID)
				if err != nil {
					return convertSDKError(err)
				}
				answerHTML = richtext.CollapseAttachments(current.Content)
			} else {
				answerHTML, err = richTextToHTML(cmd, content)
				if err != nil {
					return err
				}
				answerHTML, err = resolveLocalImages(cmd, app, answerHTML)
				if err != nil {
					return err
				}
			}

			req := &basecamp.UpdateAnswerRequest{
				Content: answerHTML,
				GroupOn: newGroupOn,
			}

			err = app.Account().Checkins().UpdateAnswer(cmd.Context(), answerID, req)
			if err != nil {
				return convertSDKError(err)
			}

			// Fetch the updated answer for display
			answer, err := app.Account().Checkins().GetAnswer(cmd.Context(), answerID)
			if err != nil {
				return convertSDKError(err)
			}

			questionID := ""
			if answer.Parent != nil {
				questionID = strconv.FormatInt(answer.Parent.ID, 10)
			}

			return app.OK(answer,
				output.WithSummary("Answer updated"),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "answer",
						Cmd:         fmt.Sprintf("basecamp checkins answer %s --in %s", answerIDStr, resolvedProjectID),
						Description: "View answer",
					},
					output.Breadcrumb{
						Action:      "answers",
						Cmd:         fmt.Sprintf("basecamp checkins answers %s --in %s", questionID, resolvedProjectID),
						Description: "View all answers",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&groupOn, "date", "", "Move the answer to this date (natural language or YYYY-MM-DD; default: keep its date)")

	allowDash(cmd, "arg:1+")

	addRichTextFormatFlag(cmd)
	return cmd
}

// getQuestionnaireID retrieves the questionnaire ID from a project's dock, handling multi-dock projects.
func getQuestionnaireID(cmd *cobra.Command, app *appctx.App, projectID *string) (string, error) {
	return getProjectToolID(cmd, app, projectID, "questionnaire", "", "questionnaire", "questionnaire")
}

// completeQuestionSchedule fills the parts of an update's schedule that no flag
// set from the question's current schedule. BC3 replaces the whole schedule on
// update and refuses one without its frequency or time of day.
func completeQuestionSchedule(schedule *basecamp.QuestionScheduleInput, current *basecamp.QuestionSchedule) {
	if current == nil {
		return
	}
	if schedule.Frequency == "" {
		schedule.Frequency = current.Frequency
	}
	if schedule.Days == nil {
		schedule.Days = current.Days
	}
	if schedule.TimeOfDay == "" && current.Hour != nil && current.Minute != nil {
		schedule.TimeOfDay = fmt.Sprintf("%02d:%02d", *current.Hour, *current.Minute)
	}
	if schedule.WeekInstance == nil {
		schedule.WeekInstance = current.WeekInstance
	}
	if schedule.StartDate == "" {
		schedule.StartDate = current.StartDate
	}
}

// questionScheduleFlags reads --week-of-month and --start-date, leaving nil and
// "" for one that wasn't passed.
func questionScheduleFlags(cmd *cobra.Command, weekOfMonth, startDate string) (*int, string, error) {
	var week *int
	if cmd.Flags().Changed("week-of-month") {
		w, err := questionWeekInstance(weekOfMonth)
		if err != nil {
			return nil, "", err
		}
		week = &w
	}
	if !cmd.Flags().Changed("start-date") {
		return week, "", nil
	}
	startOn, err := checkinsDate("--start-date", startDate)
	return week, startOn, err
}

// questionWeekInstance maps a --week-of-month value to BC3's week_instance,
// where -1 is the month's last week.
func questionWeekInstance(week string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(week)) {
	case "first", "1":
		return 1, nil
	case "second", "2":
		return 2, nil
	case "third", "3":
		return 3, nil
	case "fourth", "4":
		return 4, nil
	case "last", "-1":
		return -1, nil
	default:
		return 0, output.ErrUsageHint(fmt.Sprintf("Invalid --week-of-month %q", week),
			"Use first, second, third, fourth or last")
	}
}

// checkWeekOfMonth refuses a week of the month that BC3 would accept and not
// honor: it drops the week on any frequency but every_month, and asks a monthly
// question on the first of its days only.
func checkWeekOfMonth(schedule *basecamp.QuestionScheduleInput) error {
	if schedule.Frequency != "every_month" {
		return output.ErrUsageHint(
			fmt.Sprintf("--week-of-month needs an every_month question, not %s", schedule.Frequency),
			"Add --frequency every_month, or drop --week-of-month")
	}
	if len(schedule.Days) != 1 {
		return output.ErrUsageHint("--week-of-month needs one day to ask on",
			"Pass a single day, such as --days 5 for Friday")
	}
	return nil
}

// checkinsDate turns a date flag into the YYYY-MM-DD date BC3 takes. dateparse
// returns what it doesn't recognize unchanged, so that is refused here.
func checkinsDate(flag, input string) (string, error) {
	parsed := dateparse.ParseFrom(input, checkinsNow())
	if _, err := time.Parse("2006-01-02", parsed); err != nil {
		return "", output.ErrUsageHint(fmt.Sprintf("Invalid %s %q", flag, input),
			"Use YYYY-MM-DD or a relative date (today, yesterday, next monday)")
	}
	return parsed, nil
}

// questionTimeOfDay validates a --time value such as "5:00pm", "5pm" or "17:00"
// and returns it as the 24-hour "HH:MM" BC3 reads from schedule.time_of_day.
func questionTimeOfDay(t string) (string, error) {
	hour, minute, err := parseTimeOfDay(t)
	if err != nil {
		return "", err
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return "", fmt.Errorf("time out of range")
	}
	return fmt.Sprintf("%02d:%02d", hour, minute), nil
}

// parseTimeOfDay parses a time string like "5:00pm" or "17:00" and returns hour and minute.
func parseTimeOfDay(t string) (int, int, error) {
	t = strings.ToLower(strings.TrimSpace(t))

	// Handle 24-hour format
	if strings.Contains(t, ":") && !strings.Contains(t, "am") && !strings.Contains(t, "pm") {
		parts := strings.Split(t, ":")
		if len(parts) != 2 {
			return 0, 0, fmt.Errorf("invalid time format")
		}
		hour, err := strconv.Atoi(parts[0])
		if err != nil {
			return 0, 0, err
		}
		minute, err := strconv.Atoi(parts[1])
		if err != nil {
			return 0, 0, err
		}
		return hour, minute, nil
	}

	// Handle 12-hour format with am/pm
	isPM := strings.Contains(t, "pm")
	hasMeridiem := isPM || strings.Contains(t, "am")
	t = strings.TrimSuffix(t, "am")
	t = strings.TrimSuffix(t, "pm")
	t = strings.TrimSpace(t)

	parts := strings.Split(t, ":")
	if len(parts) > 2 {
		return 0, 0, fmt.Errorf("invalid time format")
	}
	hour, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, err
	}
	if hasMeridiem && (hour < 1 || hour > 12) {
		return 0, 0, fmt.Errorf("invalid time format")
	}

	minute := 0
	if len(parts) > 1 {
		minute, err = strconv.Atoi(parts[1])
		if err != nil {
			return 0, 0, err
		}
	}

	if isPM && hour != 12 {
		hour += 12
	} else if !isPM && hour == 12 {
		hour = 0
	}

	return hour, minute, nil
}

var checkinsQuestionMoveHelp = filingHelp{
	use:   "move <id|url>",
	short: "Move a check-in question to another project's Automatic Check-ins",
	long: `Move a check-in question, with its answers, to the Automatic Check-ins of
another project, as the web's Move… does.

  basecamp checkins question move 789 --to-project "Marketing"
  basecamp checkins question move https://3.basecamp.com/0000123/buckets/456/questions/789 --to-questionnaire 1069479999

--to-project alone needs a project with one Automatic Check-ins. The command
waits for Basecamp to finish the move and shows the question where it landed,
under a new ID.`,
	notes: "--to-project <project> (ID or name) moves the question and its answers to that project's Automatic Check-ins; --to-questionnaire <id|url> names one directly. " +
		"Output is the moved question: data.id is its NEW id and data.source_id the old one. Write to the new id; the old id stops taking changes, and reading it follows the move. " +
		"--questionnaire names the question's own Automatic Check-ins and is refused; moving onto the one it is in is refused. To move one answer to another question, use basecamp checkins answer move. " +
		"An in_progress error names its filing: do not move it again; basecamp filings show <filing id> gives its new id once it lands.",
}

var checkinsQuestionCopyHelp = filingHelp{
	use:   "copy <id|url>",
	short: "Copy a check-in question to Automatic Check-ins in this or another project",
	long: `Copy a check-in question into a project's Automatic Check-ins, as the web's
Copy… does. The original stays where it is.

With no destination, the copy goes into the question's own Automatic Check-ins:
  basecamp checkins question copy 789
  basecamp checkins question copy 789 --to-project "Marketing"
  basecamp checkins question copy 789 --to-questionnaire 1069479999 --include-comments

Basecamp makes the copy in the background; the command waits for it and shows
the new question.`,
	notes: "Without --to-project/--to-questionnaire the copy goes into the question's own Automatic Check-ins. " +
		"Output is the new question; its id is data.id and the original's is data.source_id. " +
		"Never re-run a copy that reported in_progress or a may-have-started error: each run makes another copy; check an in_progress one with basecamp filings show <filing id>.",
}

// questionFamily is how check-in questions move and copy between projects'
// Automatic Check-ins.
func questionFamily() filingFamily {
	return filingFamily{
		noun:     "question",
		group:    "basecamp checkins question",
		types:    []string{"Question"},
		urlKinds: []string{"questions"},
		urlShape: "…/questions/<id>",
		into: filingContainer{
			dockName: "questionnaire",
			noun:     "Automatic Check-ins",
			plural:   "Automatic Check-ins tools",
			flag:     "--to-questionnaire",
			urlKind:  "questionnaires",
			urlShape: "…/questionnaires/<id>",
			get: func(ctx context.Context, app *appctx.App, id int64) (filingTarget, error) {
				q, err := app.Account().Checkins().GetQuestionnaire(ctx, id)
				if err != nil {
					return filingTarget{}, err
				}
				return bucketTarget(q.ID, q.Title, q.AppURL, q.Bucket), nil
			},
		},
		get: func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
			q, err := app.Account().Checkins().GetQuestion(ctx, id)
			if err != nil {
				return nil, filingSource{}, err
			}
			return q, filingSource{id: q.ID, typ: q.Type, status: string(q.Status), title: q.Title, bucket: q.Bucket, parent: q.Parent}, nil
		},
		crumbs: func(id, projectID int64) []output.Breadcrumb {
			return []output.Breadcrumb{{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp checkins question show %d --in %d", id, projectID),
				Description: "View the question",
			}}
		},
	}
}

var checkinsAnswerMoveHelp = filingHelp{
	use:   "move <id|url>",
	short: "Move a check-in answer to another question",
	long: `Move a check-in answer to another question, in the same project or another, as
the web's Move… does. It keeps its author, its date and its comments.

  basecamp checkins answer move 789 --to-question 1069479999
  basecamp checkins answer move 789 --to-project "Marketing" --to-question "What did you work on today?"

--to-project alone needs a project with one check-in question. The command
waits for Basecamp to finish the move and shows the answer where it landed,
under a new ID.

An answer hidden from clients goes to a question they can see only with
--visible-to-clients.`,
	notes: "--to-question <id|url> names the question; with --to-project it can be the question's text. --to-project alone works when that project has one question. " +
		"Output is the moved answer: data.id is its NEW id and data.source_id the old one. Write to the new id. " +
		"Moving onto the question it already answers is refused. To change an answer's date instead, use checkins answer update --date. " +
		"An in_progress error names its filing: do not move it again; basecamp filings show <filing id> gives its new id once it lands.",
}

var checkinsAnswerCopyHelp = filingHelp{
	use:   "copy <id|url>",
	short: "Copy a check-in answer to a question in this or another project",
	long: `Copy a check-in answer to a question, as the web's Copy… does. The original
stays where it is, and the copy keeps its author and date.

With no destination, the copy goes under the answer's own question:
  basecamp checkins answer copy 789
  basecamp checkins answer copy 789 --to-question 1069479999 --include-comments

Basecamp makes the copy in the background; the command waits for it and shows
the new answer.

An answer hidden from clients is copied to a question they can see only with
--visible-to-clients.`,
	notes: "Without --to-project/--to-question the copy goes under the answer's own question. " +
		"Output is the new answer; its id is data.id and the original's is data.source_id. " +
		"Never re-run a copy that reported in_progress or a may-have-started error: each run makes another copy; check an in_progress one with basecamp filings show <filing id>.",
}

// answerFamily is how check-in answers move and copy between questions.
func answerFamily() filingFamily {
	question := filingContainer{
		noun:     "question",
		plural:   "questions",
		flag:     "--to-question",
		urlKind:  "questions",
		urlShape: "…/questions/<id>",
		get: func(ctx context.Context, app *appctx.App, id int64) (filingTarget, error) {
			q, err := app.Account().Checkins().GetQuestion(ctx, id)
			if err != nil {
				return filingTarget{}, err
			}
			return bucketTarget(q.ID, q.Title, q.AppURL, q.Bucket), nil
		},
	}
	return filingFamily{
		noun:     "check-in answer",
		group:    "basecamp checkins answer",
		types:    []string{"Question::Answer"},
		urlKinds: []string{"question_answers"},
		urlShape: "…/question_answers/<id>",
		into:     question,
		follows:  "question",
		get: func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
			a, err := app.Account().Checkins().GetAnswer(ctx, id)
			if err != nil {
				return nil, filingSource{}, err
			}
			// Every answer is titled after the question it is under.
			known := "the answer created at " + a.CreatedAt.UTC().Format(time.RFC3339)
			if a.Creator != nil {
				known += fmt.Sprintf(" by %q", a.Creator.Name)
			}
			return a, filingSource{id: a.ID, typ: a.Type, status: string(a.Status), title: a.Title, known: known, bucket: a.Bucket, parent: a.Parent}, nil
		},
		resolve: func(cmd *cobra.Command, app *appctx.App, toProject, toQuestion string) (filingTarget, error) {
			if toProject == "" {
				return resolveFilingTarget(cmd, app, question, "", toQuestion)
			}
			return resolveFilingQuestion(cmd, app, question, toProject, toQuestion)
		},
		crumbs: func(id, projectID int64) []output.Breadcrumb {
			return []output.Breadcrumb{{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp checkins answer show %d --in %d", id, projectID),
				Description: "View the answer",
			}}
		},
	}
}

// resolveFilingQuestion finds the question --to-question names in a project:
// by ID, URL or text, or the project's only question when it is empty. Only
// questions in the Automatic Check-ins on the project's dock count.
func resolveFilingQuestion(cmd *cobra.Command, app *appctx.App, c filingContainer, toProject, toQuestion string) (filingTarget, error) {
	projectID, projectName, err := app.Names.ResolveProject(cmd.Context(), toProject)
	if err != nil {
		return filingTarget{}, err
	}
	if isNumericID(toQuestion) || urlarg.IsURL(toQuestion) {
		target, err := resolveFilingTarget(cmd, app, c, "", toQuestion)
		if err != nil {
			return filingTarget{}, err
		}
		if !sameNumericID(projectID, strconv.FormatInt(target.projectID, 10)) {
			return filingTarget{}, output.ErrUsageHint(
				fmt.Sprintf("Question %d is in project %d, not in --to-project %s", target.id, target.projectID, projectID),
				"Drop --to-project, since a question ID names its own project")
		}
		return target, nil
	}

	questionnaires, all, err := getDockTools(cmd.Context(), app, projectID, "questionnaire")
	if err != nil {
		return filingTarget{}, err
	}
	projectName = projectLabel(cmd, app, projectID, projectName)
	if len(questionnaires) == 0 {
		return filingTarget{}, noFilingContainerError(questionFamily().into, all, projectID, projectName)
	}
	var questions []DockTool
	for _, questionnaire := range questionnaires {
		listed, err := app.Account().Checkins().ListQuestions(cmd.Context(), questionnaire.ID, nil)
		if err != nil {
			return filingTarget{}, convertSDKError(err)
		}
		for _, q := range listed.Questions {
			if toQuestion == "" || strings.EqualFold(q.Title, toQuestion) {
				questions = append(questions, DockTool{ID: q.ID, Title: q.Title, AppURL: q.AppURL})
			}
		}
	}
	switch len(questions) {
	case 0:
		message := fmt.Sprintf("Project %s has no check-in question", projectName)
		if toQuestion != "" {
			message += fmt.Sprintf(" %q", toQuestion)
		}
		return filingTarget{}, &output.Error{Code: output.CodeNotFound, Message: message,
			Hint: "See its questions with: basecamp checkins questions --in " + projectID}
	case 1:
		id, _ := strconv.ParseInt(projectID, 10, 64)
		return filingTarget{id: questions[0].ID, title: questions[0].Title, appURL: questions[0].AppURL, projectID: id, projectName: projectName}, nil
	}
	return filingTarget{}, ambiguousFilingContainerError(c, projectName, questions)
}
