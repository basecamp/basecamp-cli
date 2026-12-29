package commands

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// ParsedURL represents components extracted from a Basecamp URL.
type ParsedURL struct {
	URL          string  `json:"url"`
	AccountID    *string `json:"account_id"`
	ProjectID    *string `json:"project_id"`
	Type         *string `json:"type"`
	TypeSingular *string `json:"type_singular"`
	RecordingID  *string `json:"recording_id"`
	CommentID    *string `json:"comment_id"`
	// OccurrenceDate is set only for an occurrence URL, whose recording_id
	// names the whole series.
	OccurrenceDate *string `json:"occurrence_date,omitempty"`
}

// NewURLCmd creates the url command for parsing Basecamp URLs.
func NewURLCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "url <url>",
		Short: "Parse Basecamp URLs",
		Long: `Parse and work with Basecamp URLs.

Extracts components like account ID, project ID, type, and recording ID
from Basecamp URLs.`,
		Annotations: map[string]string{"agent_notes": "Always parse URLs before acting on them: basecamp url parse \"<url>\" --json\nReturns: account_id, bucket_id, type, recording_id, comment_id (from fragment)\nReplying to a comment: comments reply <comment_id>. comments create takes the recording_id instead, and answers no one in particular"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return missingArg(cmd, "<url>")
			}

			app := appctx.FromContext(cmd.Context())

			// Handle "basecamp url parse <url>" or "basecamp url <url>"
			var url string
			if args[0] == "parse" {
				if len(args) < 2 {
					return missingArg(cmd, "<url>")
				}
				url = args[1]
			} else {
				url = args[0]
			}

			return runURLParse(app, url)
		},
	}

	cmd.AddCommand(newURLParseCmd())

	return cmd
}

func newURLParseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "parse <url>",
		Short: "Parse a Basecamp URL",
		Long: `Parse a Basecamp URL into its components.

Supported URL patterns (any single item the Basecamp API reads):
  https://3.basecamp.com/{account}/buckets/{bucket}/{type}/{id}
  https://3.basecamp.com/{account}/buckets/{bucket}/{type}/{id}#__recording_{comment}
  https://3.basecamp.com/{account}/buckets/{bucket}/card_tables/cards/{id}
  https://3.basecamp.com/{account}/projects/{project}

A list, a page, or an account's home names no single item and is refused.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			return runURLParse(app, args[0])
		},
	}
}

func runURLParse(app *appctx.App, url string) error {
	// Validate it's a Basecamp URL
	if !urlarg.IsURL(url) {
		return output.ErrUsageHint(
			fmt.Sprintf("Not a Basecamp URL: %s", url),
			"Expected URL like: https://3.basecamp.com/...",
		)
	}

	parsed, err := urlarg.Resolve(url)
	if err != nil {
		var refusal *urlarg.RefusalError
		if errors.As(err, &refusal) && refusal.Outcome == basecamp.ResolvedForeign {
			return output.ErrUsageHint(
				fmt.Sprintf("Not a Basecamp URL: %s", url),
				"Expected URL like: https://3.basecamp.com/...",
			)
		}
		if errors.As(err, &refusal) {
			return output.ErrUsageHint(fmt.Sprintf("Could not parse URL: %s: %s", url, refusal.Error()), refusal.Hint())
		}
		return err
	}

	accountID := parsed.AccountID
	bucketID := parsed.ProjectID
	recordingType := parsed.Type
	recordingID := parsed.RecordingID
	commentID := parsed.CommentID
	// The comment is in the URL's account, which need not be the configured one.
	urlScope := followUpScope{
		profile:          app.Config.ActiveProfile,
		accountInherited: accountIDsEqual(accountID, app.Config.AccountID),
	}

	// Normalize recording type (singular form)
	typeSingular := recordingType
	typeMap := map[string]string{
		"messages":         "message",
		"todos":            "todo",
		"todolists":        "todolist",
		"documents":        "document",
		"comments":         "comment",
		"uploads":          "upload",
		"cards":            "card",
		"columns":          "column",
		"lists":            "column",
		"steps":            "step",
		"chats":            "chat",
		"campfires":        "chat",
		"schedules":        "schedule",
		"schedule_entries": "schedule_entry",
		"vaults":           "vault",
	}
	if singular, ok := typeMap[recordingType]; ok {
		typeSingular = singular
	}

	// Build result
	result := ParsedURL{URL: url}
	if accountID != "" {
		result.AccountID = &accountID
	}
	if bucketID != "" {
		result.ProjectID = &bucketID
	}
	if recordingType != "" {
		result.Type = &recordingType
		result.TypeSingular = &typeSingular
	}
	if recordingID != "" {
		result.RecordingID = &recordingID
	}
	if commentID != "" {
		result.CommentID = &commentID
	}
	occurrenceDate := parsed.OccurrenceDate
	if occurrenceDate != "" {
		result.OccurrenceDate = &occurrenceDate
	}

	// Build summary
	var summary string
	var typeCapitalized string
	if typeSingular != "" {
		typeCapitalized = strings.ToUpper(typeSingular[:1]) + typeSingular[1:]
	}

	if recordingID != "" {
		summary = fmt.Sprintf("%s #%s", typeCapitalized, recordingID)
		if bucketID != "" {
			summary += fmt.Sprintf(" in project #%s", bucketID)
		}
		if commentID != "" {
			summary += fmt.Sprintf(", comment #%s", commentID)
		}
		if occurrenceDate != "" {
			summary += fmt.Sprintf(", occurrence %s", occurrenceDate)
		}
	} else {
		summary = fmt.Sprintf("Project #%s", bucketID)
	}

	// Build breadcrumbs
	var breadcrumbs []output.Breadcrumb
	if occurrenceDate != "" {
		return app.OK(result,
			output.WithSummary(summary),
			output.WithNotice("recording_id is the whole series. To comment on or subscribe to just this occurrence, "+
				"use its own ID, which "+showOccurrence(url)+" prints"),
			output.WithBreadcrumbs(output.Breadcrumb{
				Action:      "show",
				Cmd:         showOccurrence(url),
				Description: "View the occurrence and its own ID",
			}),
		)
	}
	if recordingID != "" && bucketID != "" {
		// Special handling for card table types (column, step)
		switch typeSingular {
		case "column":
			breadcrumbs = append(breadcrumbs,
				output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp cards column show %s --in %s", recordingID, bucketID),
					Description: "View the column",
				},
				output.Breadcrumb{
					Action:      "columns",
					Cmd:         fmt.Sprintf("basecamp cards columns --in %s", bucketID),
					Description: "List all columns",
				},
			)
		case "step":
			breadcrumbs = append(breadcrumbs,
				output.Breadcrumb{
					Action:      "complete",
					Cmd:         fmt.Sprintf("basecamp cards step complete %s --in %s", recordingID, bucketID),
					Description: "Complete the step",
				},
				output.Breadcrumb{
					Action:      "uncomplete",
					Cmd:         fmt.Sprintf("basecamp cards step uncomplete %s --in %s", recordingID, bucketID),
					Description: "Uncomplete the step",
				},
			)
		default:
			// Standard recording types
			breadcrumbs = append(breadcrumbs,
				output.Breadcrumb{
					Action:      "show",
					Cmd:         fmt.Sprintf("basecamp show %s %s --in %s", typeSingular, recordingID, bucketID),
					Description: fmt.Sprintf("View the %s", typeSingular),
				},
				output.Breadcrumb{
					Action:      "comment",
					Cmd:         fmt.Sprintf("basecamp comments create %s <text>", recordingID),
					Description: "Add a comment",
				},
				output.Breadcrumb{
					Action:      "comments",
					Cmd:         fmt.Sprintf("basecamp comments list %s --in %s", recordingID, bucketID),
					Description: "List comments",
				},
			)

			if commentID != "" {
				breadcrumbs = append(breadcrumbs,
					output.Breadcrumb{
						Action:      "show-comment",
						Cmd:         fmt.Sprintf("basecamp comments show %s --in %s", commentID, bucketID),
						Description: "View the comment",
					},
					output.Breadcrumb{
						Action:      "reply",
						Cmd:         fmt.Sprintf("basecamp comments reply %s <text>", commentID) + urlScope.args(accountID),
						Description: "Reply to the comment",
					},
				)
			}
		}
	}

	return app.OK(result,
		output.WithSummary(summary),
		output.WithBreadcrumbs(breadcrumbs...),
	)
}
