//go:build dev

package commands

import (
	"fmt"
	"strconv"

	"github.com/basecamp/basecamp-cli/internal/tui/workspace"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// urlPathToRecordingType canonicalizes URL path segments to the recording type
// names that Detail view expects (singular, cased to match API responses).
var urlPathToRecordingType = map[string]string{
	"todos":            "Todo",
	"messages":         "Message",
	"cards":            "Card",
	"uploads":          "Upload",
	"forwards":         "Forward",
	"questions":        "Question",
	"question_answers": "Question::Answer",
	"schedule_entries": "Schedule::Entry",
	"comments":         "Comment",
	"documents":        "Document",
	"columns":          "Kanban::Column",
	"lines":            "Campfire::Line",
}

// parseBasecampURL extracts a ViewTarget and Scope from a Basecamp URL, as
// the SDK's URL resolver reads it (urlarg): one item, or a project
// (/projects/{id} or /buckets/{id}).
func parseBasecampURL(raw string) (workspace.ViewTarget, workspace.Scope, error) {
	if parsed := urlarg.Parse(raw); parsed != nil && parsed.ProjectID != "" {
		projectID, _ := strconv.ParseInt(parsed.ProjectID, 10, 64)
		scope := workspace.Scope{
			AccountID: parsed.AccountID,
			ProjectID: projectID,
		}

		if parsed.RecordingID != "" {
			recordingID, _ := strconv.ParseInt(parsed.RecordingID, 10, 64)
			scope.RecordingID = recordingID

			// Chat URLs → ViewChat (not ViewDetail).
			// Handles both /chats/{id} and /chats/{chatID}/lines/{lineID}
			// (for the latter, urlarg returns Type="lines" with the line as
			// RecordingID and the chat as CampfireID).
			if parsed.Type == "chats" {
				scope.ToolType = "chat"
				scope.ToolID = recordingID
				scope.RecordingID = 0 // chat ID is ToolID, not a recording
				return workspace.ViewChat, scope, nil
			}
			if parsed.Type == "lines" {
				if chatID, _ := strconv.ParseInt(parsed.CampfireID, 10, 64); chatID != 0 {
					scope.ToolType = "chat"
					scope.ToolID = chatID
					scope.RecordingID = 0
					return workspace.ViewChat, scope, nil
				}
			}

			if canonical, ok := urlPathToRecordingType[parsed.Type]; ok {
				scope.RecordingType = canonical
			} else {
				scope.RecordingType = parsed.Type
			}
			return workspace.ViewDetail, scope, nil
		}

		if parsed.Type == "project" {
			return workspace.ViewDock, scope, nil
		}
	}

	return 0, workspace.Scope{}, fmt.Errorf("not a valid Basecamp URL: %s", raw)
}
