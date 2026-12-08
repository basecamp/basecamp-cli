package commands

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/hostutil"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// NewBoostsCmd creates the boost command for managing boosts.
func NewBoostsCmd() *cobra.Command {
	var project string

	cmd := &cobra.Command{
		Use:     "boost [action]",
		Aliases: []string{"boosts"},
		Short:   "Manage boosts (reactions)",
		Long: `Manage boosts on items.

Boosts are tiny messages to show your support — a short note (16
characters max) or emoji.

Use 'basecamp boost list <id>' to see boosts on an item.
Use 'basecamp boost show <boost-id>' to view a specific boost.
Use 'basecamp boost create <id> "content"' to boost an item.
Use 'basecamp boost update <boost-id> "content"' to change a boost you gave.
Use 'basecamp boost delete <boost-id>' to remove a boost.

Tip: In the TUI, press 'b' on any item to boost interactively.`,
		Annotations: map[string]string{"agent_notes": "Boosts are tiny messages of support (16 chars max), not just emoji\nIn TUI mode, press 'b' on any item to boost interactively"},
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")

	cmd.AddCommand(
		newBoostListCmd(&project),
		newBoostShowCmd(&project),
		newBoostCreateCmd(&project),
		newBoostUpdateCmd(&project),
		newBoostDeleteCmd(),
	)

	return cmd
}

func newBoostListCmd(project *string) *cobra.Command {
	var eventID string

	cmd := &cobra.Command{
		Use:   "list <id|url>",
		Short: "List boosts on an item",
		Long: `List boosts on an item.

You can pass either an ID or a Basecamp URL:
  basecamp boost list 789 --project my-project
  basecamp boost list https://3.basecamp.com/0000123/buckets/456/todos/789

A comment's URL (…#__recording_<id>) lists that comment's boosts.

Use --event to list boosts on a specific event within the item.

Boosts hang off a single item, so an item ID is required: there is no
account-wide boost listing. An item's boosts arrive in one unpaginated
response, so there is nothing to page through either.`,
		Example: `  basecamp boost list 789 --project my-project`,
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if len(args) == 0 {
				// An explicitly named project cannot stand in for the item ID,
				// but it is a statement of intent the hint can honor: carry it
				// forward into the corrected invocation. Otherwise the generic
				// missing-argument path answers (help when interactive).
				explicitProject := *project
				if explicitProject == "" {
					explicitProject = app.Flags.Project
				}
				if explicitProject != "" {
					hint := fmt.Sprintf("Pass the item's ID or URL: basecamp boost list <id> --project %s", explicitProject)
					if eventID != "" {
						hint = fmt.Sprintf("%s --event %s", hint, eventID)
					}
					return output.ErrUsageHint("Boosts belong to an item, so listing them needs one", hint)
				}
				return missingArg(cmd, "<id|url>")
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			return runBoostList(cmd, app, args[0], *project, eventID)
		},
	}

	cmd.Flags().StringVar(&eventID, "event", "", "Event ID (for event-specific boosts)")

	return cmd
}

func runBoostList(cmd *cobra.Command, app *appctx.App, recording, project, eventID string) error {
	// Boosts hang off a single recording, so only an item ID can scope this
	// listing — a project cannot, and there is no account-wide equivalent to
	// fall back to: BC5 withdrew /boosts.json (basecamp/bc3#12464) because its
	// cost scaled with accessible recordings rather than with boosts.
	//
	// The feed is expected back later on a boost-proportional query
	// (basecamp/bc3#12463), but the endpoint is genuinely gone in the meantime
	// and the SDK dropped Everything().Boosts() with it in v0.11.0
	// (basecamp/basecamp-sdk#504). When it returns, this is where the
	// account-wide branch goes back, along with --all-projects.
	recordingID, urlProjectID, err := extractCommentWithProject(recording)
	if err != nil {
		return err
	}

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

	recordingIDInt, err := strconv.ParseInt(recordingID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid ID")
	}

	if eventID != "" {
		eventIDInt, err := strconv.ParseInt(eventID, 10, 64)
		if err != nil {
			return output.ErrUsage("Invalid event ID")
		}

		result, err := app.Account().Boosts().ListEvent(cmd.Context(), recordingIDInt, eventIDInt, nil)
		if err != nil {
			return convertSDKError(err)
		}

		summary := fmt.Sprintf("%d boosts on event", len(result.Boosts))

		return app.OK(result.Boosts,
			output.WithSummary(summary),
			output.WithBreadcrumbs(
				output.Breadcrumb{
					Action:      "create",
					Cmd:         fmt.Sprintf("basecamp boost create %s \"content\" --event %s --project %s", recordingID, eventID, resolvedProjectID),
					Description: "Boost this event",
				},
			),
		)
	}

	result, err := app.Account().Boosts().ListRecording(cmd.Context(), recordingIDInt, nil)
	if err != nil {
		return convertSDKError(err)
	}

	summary := fmt.Sprintf("%d boosts", len(result.Boosts))

	return app.OK(result.Boosts,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp boost create %s \"content\" --project %s", recordingID, resolvedProjectID),
				Description: "Boost this item",
			},
		),
	)
}

func newBoostShowCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <boost-id|url>",
		Short: "Show a specific boost",
		Long: `Show details of a specific boost.

You can pass either a boost ID or a Basecamp URL:
  basecamp boost show 789 --project my-project
  basecamp boost show https://3.basecamp.com/0000123/buckets/456/boosts/789`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			boostID, urlProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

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

			boostIDInt, err := strconv.ParseInt(boostID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid boost ID")
			}

			boost, err := app.Account().Boosts().Get(cmd.Context(), boostIDInt)
			if err != nil {
				return convertSDKError(err)
			}

			boosterName := ""
			if boost.Booster != nil {
				boosterName = boost.Booster.Name
			}
			summary := fmt.Sprintf("Boost #%s %s", boostID, boost.Content)
			if boosterName != "" {
				summary = fmt.Sprintf("%s by %s", summary, boosterName)
			}

			return app.OK(boost,
				output.WithSummary(summary),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "delete",
						Cmd:         fmt.Sprintf("basecamp boost delete %s --project %s", boostID, resolvedProjectID),
						Description: "Delete boost",
					},
				),
			)
		},
	}
	return cmd
}

func newBoostCreateCmd(project *string) *cobra.Command {
	var eventID string

	cmd := &cobra.Command{
		Use:   "create <id|url> <content>",
		Short: "Boost an item",
		Long: `Boost an item with a short note or emoji.

You can pass either an ID or a Basecamp URL:
  basecamp boost create 789 "🎉" --project my-project
  basecamp boost create https://3.basecamp.com/0000123/buckets/456/todos/789 "👍"

A comment's URL (…#__recording_<id>) boosts that comment.

Use --event to boost a specific event within the item.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// Both identifiers are decidable from the arguments alone, so they
			// are checked before the pipe is drained; runBoostCreate parses
			// them again once the project is known.
			recordingID, _, err := extractCommentWithProject(args[0])
			if err != nil {
				return err
			}
			if _, err := strconv.ParseInt(recordingID, 10, 64); err != nil {
				return output.ErrUsage("Invalid ID")
			}
			if eventID != "" {
				if _, err := strconv.ParseInt(eventID, 10, 64); err != nil {
					return output.ErrUsage("Invalid event ID")
				}
			}

			content, err := resolveContentValue(cmd, args[1], 1, "<content>")
			if err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			return runBoostCreate(cmd, app, args[0], *project, content, eventID)
		},
	}

	cmd.Flags().StringVar(&eventID, "event", "", "Event ID (for event-specific boosts)")

	allowDash(cmd, "arg:1")

	return cmd
}

// boostContentMax is the longest note a boost holds, in characters.
const boostContentMax = 16

// checkBoostLength refuses content the server would not accept as a boost,
// before any request is made.
func checkBoostLength(content string) error {
	if n := utf8.RuneCountInString(content); n > boostContentMax {
		return output.ErrUsage(fmt.Sprintf("Boost content too long (%d characters, max %d)", n, boostContentMax))
	}
	return nil
}

func runBoostCreate(cmd *cobra.Command, app *appctx.App, recording, project, content, eventID string) error {
	if err := checkBoostLength(content); err != nil {
		return err
	}

	recordingID, urlProjectID, err := extractCommentWithProject(recording)
	if err != nil {
		return err
	}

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

	recordingIDInt, err := strconv.ParseInt(recordingID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid ID")
	}

	if eventID != "" {
		eventIDInt, err := strconv.ParseInt(eventID, 10, 64)
		if err != nil {
			return output.ErrUsage("Invalid event ID")
		}

		boost, err := app.Account().Boosts().CreateEvent(cmd.Context(), recordingIDInt, eventIDInt, content)
		if err != nil {
			return convertSDKError(err)
		}

		summary := fmt.Sprintf("Boosted event with %s", boost.Content)

		return app.OK(boost,
			output.WithSummary(summary),
			output.WithBreadcrumbs(
				output.Breadcrumb{
					Action:      "list",
					Cmd:         fmt.Sprintf("basecamp boost list %s --event %s --project %s", recordingID, eventID, resolvedProjectID),
					Description: "View boosts",
				},
			),
		)
	}

	boost, err := app.Account().Boosts().CreateRecording(cmd.Context(), recordingIDInt, content)
	if err != nil {
		return convertSDKError(err)
	}

	summary := fmt.Sprintf("Boosted with %s", boost.Content)

	return app.OK(boost,
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp boost show %d --project %s", boost.ID, resolvedProjectID),
				Description: "View boost",
			},
			output.Breadcrumb{
				Action:      "list",
				Cmd:         fmt.Sprintf("basecamp boost list %s --project %s", recordingID, resolvedProjectID),
				Description: "View all boosts",
			},
		),
	)
}

func newBoostUpdateCmd(project *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update <boost-id|url> <content>",
		Short: "Change the content of a boost",
		Long: `Replace the content of a boost with a new short note or emoji.

Only the boost's creator can update it; anyone else, admins included, is
refused. Content is a short note, 16 characters max, as with create.

You can pass either a boost ID or a Basecamp URL:
  basecamp boost update 789 "✅ done"
  basecamp boost update https://3.basecamp.com/0000123/buckets/456/boosts/789 "👍"

Use "-" as the content to read it from stdin.

A boost is addressed by its own ID, so no project or item is needed.`,
		Example: `  basecamp boost update 789 "✅ done"`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// A URL's host and shape are settled before content is read, so a
			// bad reference doesn't cost the caller a drained pipe.
			boostID, urlProjectID, urlAccountID := args[0], "", ""
			if urlarg.IsURL(args[0]) {
				if !hostutil.IsTrustedBasecampHost(args[0], app.Config.BaseURL) {
					return output.ErrUsage("refusing untrusted host in URL — expected a Basecamp URL")
				}
				// A recording's boost list (/recordings/{r}/boosts) parses as
				// boosts too, with the recording's ID: only one boost will do.
				parsed := urlarg.Parse(args[0])
				if parsed == nil || parsed.Type != "boosts" || parsed.RecordingID == "" {
					return output.ErrUsage("expected a boost ID or a boost URL of the form /buckets/{p}/boosts/{b}")
				}
				boostID, urlProjectID, urlAccountID = parsed.RecordingID, parsed.ProjectID, parsed.AccountID
			}
			boostIDInt, err := strconv.ParseInt(boostID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid boost ID")
			}

			content, err := resolveContentValue(cmd, args[1], 1, "<content>")
			if err != nil {
				return err
			}
			if strings.TrimSpace(content) == "" {
				return output.ErrUsage("Boost content required")
			}
			if err := checkBoostLength(content); err != nil {
				return err
			}
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			if urlAccountID != "" && !accountIDsEqual(urlAccountID, app.Config.AccountID) {
				return output.ErrUsage(fmt.Sprintf("URL account %s does not match the configured account %s", urlAccountID, app.Config.AccountID))
			}

			boost, err := app.Account().Boosts().Update(cmd.Context(), boostIDInt, content)
			if err != nil {
				return convertSDKError(err)
			}

			scope := " --project <project>"
			for _, candidate := range []string{*project, urlProjectID, app.Flags.Project, app.Config.ProjectID} {
				if candidate != "" {
					scope = breadcrumbScope(candidate)
					break
				}
			}

			return app.OK(boost,
				output.WithSummary(fmt.Sprintf("Updated boost #%d to %s", boost.ID, boost.Content)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp boost show %d%s", boost.ID, scope),
						Description: "View boost",
					},
					output.Breadcrumb{
						Action:      "delete",
						Cmd:         fmt.Sprintf("basecamp boost delete %d", boost.ID),
						Description: "Delete boost",
					},
				),
			)
		},
	}

	allowDash(cmd, "arg:1")

	return cmd
}

func newBoostDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <boost-id|url>",
		Short: "Delete a boost",
		Long: `Delete a boost.

You can pass either a boost ID or a Basecamp URL:
  basecamp boost delete 789
  basecamp boost delete https://3.basecamp.com/0000123/buckets/456/boosts/789`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			boostID, err := extractID(args[0])
			if err != nil {
				return err
			}

			boostIDInt, err := strconv.ParseInt(boostID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid boost ID")
			}

			err = app.Account().Boosts().Delete(cmd.Context(), boostIDInt)
			if err != nil {
				return convertSDKError(err)
			}

			result := map[string]any{
				"trashed": true,
				"id":      boostID,
			}

			return app.OK(result,
				output.WithSummary(fmt.Sprintf("Deleted boost #%s", boostID)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "list",
						Cmd:         "basecamp boost list <id> --project <project>",
						Description: "View boosts",
					},
				),
			)
		},
	}
	return cmd
}
