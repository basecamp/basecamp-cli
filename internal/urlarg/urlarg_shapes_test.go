package urlarg

import (
	"errors"
	"testing"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

// TestEveryShapeTheParserTookBefore runs every URL the hand-written parser's
// tests named through the resolver-backed Resolve, re-fixtured to bc3's
// seven-digit account slugs. A row the old parser accepted and Resolve now
// refuses says so (acceptedBefore): those are the stricter cases the pull
// request lists. Every other row resolves to the fields the old parser gave.
func TestEveryShapeTheParserTookBefore(t *testing.T) {
	tests := []struct {
		input          string
		want           *Parsed
		refused        basecamp.ResolveOutcome
		acceptedBefore bool
	}{
		{input: "https://app.basecamp.com/0099999/buckets/123/card_tables/cards/789/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "cards", RecordingID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/card_tables/cards/789/steps/5", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/card_tables/lists/222.json/?x=1#__recording_789", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/chats/789/lines/111/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "lines", RecordingID: "111", CampfireID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/comments/789/compositions/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "comments", RecordingID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "project"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/messages/789/boosts/5", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/questionnaires/111/questions/456", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "questions", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/questions/111/answers/2", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/questions/111/answers/by/789", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/schedule_entries/456/occurrences/20261022/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "schedule_entries", RecordingID: "456", OccurrenceDate: "20261022"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/schedule_entries/456/occurrences/20261022/status/trashed", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/todolists/111/todos/456", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "todos", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/todos//789", refused: basecamp.ResolvedInvalid, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/todos/789//edit?x=1#__recording_5", refused: basecamp.ResolvedInvalid, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/todos/789/dates/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "todos", RecordingID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/todos/789/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "todos", RecordingID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/todos/789/edit/?x=1#__recording_5", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "todos", RecordingID: "789", CommentID: "5"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/todos/789/unknown", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/download/12345.pdf", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/download/12345", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/download/12345/?x=1#y", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/download/Q3%20report.pdf", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/download/report2024.pdf", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7.json", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7.json/?x=1#__recording_5", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7/download/12345", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7/download/222.json/?disposition=attachment", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7/download/a.pdf", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7/download/Q3%20report.pdf?disposition=attachment", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/7/representations/eyJfcmFpbHMiOnt9fQ==--a1b2", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/uploads/456/versions/new", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111//documents/222?x=1#__recording_789", refused: basecamp.ResolvedInvalid, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/children/222", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/cloud_files/456", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "cloud_files", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/%32%32%32", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/+222", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/222.html?x=1#y", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/222.json", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "documents", RecordingID: "222"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/222.JSON", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/222.json/?x=1#__recording_789", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "documents", RecordingID: "222", CommentID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/222.json#__recording_789", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "documents", RecordingID: "222", CommentID: "789"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/456", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "documents", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/456/edit", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "documents", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/documents/new", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/google_documents/456", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "google_documents", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/uploads/456", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "uploads", RecordingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/vaults/222", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "vaults", RecordingID: "222"}},
		{input: "http://3.basecamp.localhost:3001/0000123/circles/456@789", refused: basecamp.ResolvedForeign, acceptedBefore: true},
		{input: "http://localhost:3000/0000123/buckets/456/todos/789", refused: basecamp.ResolvedForeign, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/buckets/456/card_tables/789/columns", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/buckets/456/card_tables/cards/789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "cards", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/card_tables/columns/789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "columns", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/chats/789@111", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "111", CampfireID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/chats/789/lines", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/buckets/456/chats/789/lines/111?foo=bar", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "111", CampfireID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/chats/789/lines/111", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "111", CampfireID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/chats/789/lines/111junk", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/buckets/456/inbox_forwards/789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "inbox_forwards", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/messages/111#999", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "messages", RecordingID: "111"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/messages/222", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "messages", RecordingID: "222"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/messages/789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "messages", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/questionnaires/999/questions", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/buckets/456/schedule_entries/789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "schedule_entries", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/schedule_entries/789/occurrences/20251229", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "schedule_entries", RecordingID: "789", OccurrenceDate: "20251229"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/todolists", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/buckets/456/todos/111#__recording_789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "todos", RecordingID: "111", CommentID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/todos/789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "todos", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/todos/789#__recording_999", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "todos", RecordingID: "789", CommentID: "999"}},
		{input: "https://3.basecamp.com/0000123/buckets/456/todosets/777/todolists", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/circles", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/circles/456", want: &Parsed{AccountID: "0000123", Type: "circles", RecordingID: "456", PingID: "456"}},
		{input: "https://3.basecamp.com/0000123/circles/456@789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "789", PingID: "456"}},
		{input: "https://3.basecamp.com/0000123/circles/people", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://3.basecamp.com/0000123/my/sidebar/circles/456", want: &Parsed{AccountID: "0000123", Type: "circles", RecordingID: "456", PingID: "456"}},
		{input: "https://3.basecamp.com/0000123/my/sidebar/circles/456@789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "789", PingID: "456"}},
		{input: "https://3.basecamp.com/0000123/projects/456", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "project"}},
		{input: "https://3.basecamp.com/0099999/buckets/123/schedule_entries/789", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "schedule_entries", RecordingID: "789"}},
		{input: "https://3.basecamp.com/0099999/buckets/123/schedule_entries/789/occurrences/20261022", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "schedule_entries", RecordingID: "789", OccurrenceDate: "20261022"}},
		{input: "https://3.basecampapi.com/0000123/circles/456.json", want: &Parsed{AccountID: "0000123", Type: "circles", RecordingID: "456", PingID: "456"}},
		{input: "https://app.basecamp.com/0000123/circles/456", want: &Parsed{AccountID: "0000123", Type: "circles", RecordingID: "456", PingID: "456"}},
		{input: "https://app.basecamp.com/0000123/circles/456@789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "789", PingID: "456"}},
		{input: "https://app.basecamp.com/0000123/my/sidebar/circles/456", want: &Parsed{AccountID: "0000123", Type: "circles", RecordingID: "456", PingID: "456"}},
		{input: "https://app.basecamp.com/0000123/my/sidebar/circles/456@789", want: &Parsed{AccountID: "0000123", ProjectID: "456", Type: "lines", RecordingID: "789", PingID: "456"}},
		{input: "https://app.basecamp.com/0099999/buckets/123", want: &Parsed{AccountID: "0099999", ProjectID: "123", Type: "project"}},
		{input: "https://app.basecamp.com/0099999/buckets/123/vaults/111/children/222", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/embeds/BAh7abc", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/people/5/edit", want: &Parsed{AccountID: "0099999", Type: "people", RecordingID: "5"}},
		{input: "https://app.basecamp.com/0099999/people/5/out_of_office", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/projects/123/unknown", refused: basecamp.ResolvedUnrecognized, acceptedBefore: true},
		{input: "https://app.basecamp.com/0099999/reports/todos/assigned/5", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/reports/users/progress/5", refused: basecamp.ResolvedUnrecognized},
		{input: "https://app.basecamp.com/0099999/whatever/5/deep", refused: basecamp.ResolvedUnrecognized},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := Resolve(tt.input)
			if tt.want == nil {
				refusal, ok := err.(*RefusalError)
				if !ok || refusal.Outcome != tt.refused {
					t.Fatalf("Resolve(%q) = %+v, %v; want refused %s", tt.input, got, err, tt.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q) refused: %v", tt.input, err)
			}
			if *got != *tt.want {
				t.Errorf("Resolve(%q)\n got %+v\nwant %+v", tt.input, *got, *tt.want)
			}
		})
	}
}

// Every kind the SDK's route table resolves to has a Type the commands can
// branch on. The table is the SDK's (resource_routes_gen.go at the pinned
// revision); a kind added there and missing from kindTypes is refused by
// Resolve.
func TestEveryRouteKindHasAType(t *testing.T) {
	routes := []struct {
		kind basecamp.ResourceKind
		url  string
	}{
		{basecamp.ResourceKindBoost, "https://3.basecamp.com/1234567/boosts/100"},
		{basecamp.ResourceKindCalendar, "https://3.basecamp.com/1234567/calendars/100"},
		{basecamp.ResourceKindCampfire, "https://3.basecamp.com/1234567/chats/100"},
		{basecamp.ResourceKindCampfireLine, "https://3.basecamp.com/1234567/chats/100/lines/101"},
		{basecamp.ResourceKindCard, "https://3.basecamp.com/1234567/card_tables/cards/100"},
		{basecamp.ResourceKindCardColumn, "https://3.basecamp.com/1234567/card_tables/columns/100"},
		{basecamp.ResourceKindCardStep, "https://3.basecamp.com/1234567/card_tables/steps/100"},
		{basecamp.ResourceKindCardTable, "https://3.basecamp.com/1234567/card_tables/100"},
		{basecamp.ResourceKindChatbot, "https://3.basecamp.com/1234567/buckets/100/chats/101/integrations/102"},
		{basecamp.ResourceKindClientApproval, "https://3.basecamp.com/1234567/client/approvals/100"},
		{basecamp.ResourceKindClientCorrespondence, "https://3.basecamp.com/1234567/client/correspondences/100"},
		{basecamp.ResourceKindClientReply, "https://3.basecamp.com/1234567/buckets/100/client/recordings/101/replies/102"},
		{basecamp.ResourceKindCloudFile, "https://3.basecamp.com/1234567/cloud_files/100"},
		{basecamp.ResourceKindComment, "https://3.basecamp.com/1234567/comments/100"},
		{basecamp.ResourceKindDocument, "https://3.basecamp.com/1234567/documents/100"},
		{basecamp.ResourceKindDoor, "https://3.basecamp.com/1234567/dock/doors/100"},
		{basecamp.ResourceKindFiling, "https://3.basecamp.com/1234567/filings/100"},
		{basecamp.ResourceKindFolder, "https://3.basecamp.com/1234567/stacks/100"},
		{basecamp.ResourceKindGaugeNeedle, "https://3.basecamp.com/1234567/gauge_needles/100"},
		{basecamp.ResourceKindGoogleDocument, "https://3.basecamp.com/1234567/google_documents/100"},
		{basecamp.ResourceKindHillChartVersion, "https://3.basecamp.com/1234567/todosets/100/hills/versions/101"},
		{basecamp.ResourceKindInbox, "https://3.basecamp.com/1234567/inboxes/100"},
		{basecamp.ResourceKindInboxForward, "https://3.basecamp.com/1234567/inbox_forwards/100"},
		{basecamp.ResourceKindInboxForwardReply, "https://3.basecamp.com/1234567/inbox_forwards/100/replies/101"},
		{basecamp.ResourceKindMessage, "https://3.basecamp.com/1234567/messages/100"},
		{basecamp.ResourceKindMessageBoard, "https://3.basecamp.com/1234567/message_boards/100"},
		{basecamp.ResourceKindMessageType, "https://3.basecamp.com/1234567/buckets/100/categories/101"},
		{basecamp.ResourceKindPerson, "https://3.basecamp.com/1234567/people/100"},
		{basecamp.ResourceKindPing, "https://3.basecamp.com/1234567/circles/100"},
		{basecamp.ResourceKindProject, "https://3.basecamp.com/1234567/projects/100"},
		{basecamp.ResourceKindProjectConstruction, "https://3.basecamp.com/1234567/templates/100/project_constructions/101"},
		{basecamp.ResourceKindQuestion, "https://3.basecamp.com/1234567/questions/100"},
		{basecamp.ResourceKindQuestionAnswer, "https://3.basecamp.com/1234567/question_answers/100"},
		{basecamp.ResourceKindQuestionnaire, "https://3.basecamp.com/1234567/questionnaires/100"},
		{basecamp.ResourceKindRecording, "https://3.basecamp.com/1234567/recordings/100"},
		{basecamp.ResourceKindSchedule, "https://3.basecamp.com/1234567/schedules/100"},
		{basecamp.ResourceKindScheduleEntry, "https://3.basecamp.com/1234567/schedule_entries/100"},
		{basecamp.ResourceKindScheduleEntryOccurrence, "https://3.basecamp.com/1234567/schedule_entries/100/occurrences/20261022"},
		{basecamp.ResourceKindSubtask, "https://3.basecamp.com/1234567/subtasks/100"},
		{basecamp.ResourceKindTemplate, "https://3.basecamp.com/1234567/templates/100"},
		{basecamp.ResourceKindTemplateLibraryCopy, "https://3.basecamp.com/1234567/template_library/copies/100"},
		{basecamp.ResourceKindTemplatification, "https://3.basecamp.com/1234567/buckets/100/recordings/101/templatifications/102"},
		{basecamp.ResourceKindTimesheetEntry, "https://3.basecamp.com/1234567/timesheet_entries/100"},
		{basecamp.ResourceKindTodo, "https://3.basecamp.com/1234567/todos/100"},
		{basecamp.ResourceKindTodolistOrGroup, "https://3.basecamp.com/1234567/todolists/100"},
		{basecamp.ResourceKindTodoset, "https://3.basecamp.com/1234567/todosets/100"},
		{basecamp.ResourceKindTool, "https://3.basecamp.com/1234567/dock/tools/100"},
		{basecamp.ResourceKindUpload, "https://3.basecamp.com/1234567/uploads/100"},
		{basecamp.ResourceKindVault, "https://3.basecamp.com/1234567/vaults/100"},
		{basecamp.ResourceKindWebhook, "https://3.basecamp.com/1234567/webhooks/100"},
	}
	// The caller's own note and preferences have no ID for a command to act
	// on, so their URLs are refused.
	for _, u := range []string{"https://3.basecamp.com/1234567/my/notes", "https://3.basecamp.com/1234567/my/preferences"} {
		var refusal *RefusalError
		if _, err := Resolve(u); !errors.As(err, &refusal) {
			t.Errorf("Resolve(%q) err = %v, want a refusal", u, err)
		}
	}
	if len(routes) != len(kindTypes) {
		t.Errorf("%d routes here, %d kinds mapped: keep them in step", len(routes), len(kindTypes))
	}
	for _, r := range routes {
		res, err := resolver.ForAccount("1234567").ResolveURL(r.url)
		if err != nil || res.Resource == nil || res.Resource.Kind != r.kind {
			t.Errorf("%s: resolved %+v, %v; want kind %s", r.url, res, err, r.kind)
			continue
		}
		if p := Parse(r.url); p == nil || p.Type == "" || p.RecordingID == "" && p.ProjectID == "" {
			t.Errorf("%s (%s): Parse = %+v, want a Type and an ID", r.url, r.kind, p)
		}
	}
}

// bc3 writes an account slug as seven digits at least. A shorter one is no
// Basecamp URL, and the resolver refuses it.
func TestShortAccountSlugIsRefused(t *testing.T) {
	_, err := Resolve("https://3.basecamp.com/99999/buckets/1/todos/2")
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Outcome != basecamp.ResolvedUnrecognized {
		t.Fatalf("err = %v, want an unrecognized refusal", err)
	}
}

// Only the origins Basecamp writes its URLs on resolve: the production family,
// and the configured base URL's origin (TestConfiguredBaseURLResolves). A
// local bc3 is not trusted unless it is the configured one, nor are the upload
// hosts, which serve files rather than items. The hand-written parser read any
// host's path.
func TestOnlyBasecampOriginsResolve(t *testing.T) {
	for _, u := range []string{
		"https://3.basecamp.com.evil.example/1234567/buckets/1/todos/2",
		"https://3.basecampapi.evil.com/1234567/buckets/1/comments/456",
		"http://3.basecamp.com/1234567/buckets/1/todos/2",
		"https://storage.3.basecamp.com/1234567/blobs/abc/download/report.pdf",
		"https://basecamp.com/1234567/buckets/1/todos/2",
		"http://localhost:3000/1234567/buckets/1/todos/2",
		"http://3.basecamp.localhost:3001/1234567/buckets/1/todos/2",
		"https://storage.3.basecamp.com/0000099/buckets/42/uploads/7/download/report.pdf",
		"https://preview.3.basecamp.com/0000099/buckets/42/uploads/7/versions/3/representations/x",
	} {
		_, err := Resolve(u)
		var refusal *RefusalError
		if !errors.As(err, &refusal) || refusal.Outcome != basecamp.ResolvedForeign {
			t.Errorf("Resolve(%q) err = %v, want a foreign refusal", u, err)
		}
	}
	for _, u := range []string{
		"https://3.basecamp.com/1234567/buckets/1/todos/2",
		"https://app.basecamp.com/1234567/buckets/1/todos/2",
		"https://api.basecamp.com/1234567/buckets/1/todos/2.json",
		"https://3.basecampapi.com/1234567/buckets/1/todos/2.json",
	} {
		if p := Parse(u); p == nil || p.RecordingID != "2" {
			t.Errorf("Parse(%q) = %+v, want to-do 2", u, p)
		}
	}
}

// Links bc3 gives to one item that the resolver has no route for resolve to
// that item. Each is a link bc3 writes: journal and journal entry redirects,
// a wormhole's recording URL, the hill chart "Read the note" permalink
// (hills/_attribution.html.erb), a Template Library boardset, an upload's
// version download on the app host, as a local bc3 serves it, and a
// recording's subscription, comments and boosts URLs from its JSON.
func TestItemLinksBeyondTheRouteTable(t *testing.T) {
	for u, want := range map[string]Parsed{
		"https://app.basecamp.com/0000099/buckets/42/journal_entries/7":                       {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://app.basecamp.com/0000099/buckets/42/card_tables/wormholes/7":                 {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://app.basecamp.com/0000099/buckets/42/card_tables/wormholes/7/edit":            {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://app.basecamp.com/0000099/buckets/42/todosets/7/hills/versions#__recording_8": {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "8"},
		"https://app.basecamp.com/0000099/buckets/42/journals/7":                              {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://app.basecamp.com/0000099/buckets/42/boardsets/7.json":                        {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://app.basecamp.com/0000099/buckets/42/uploads/7/versions/3/download/edit":      {AccountID: "0000099", ProjectID: "42", Type: "uploads", RecordingID: "7"},
		"https://3.basecampapi.com/0000099/buckets/42/recordings/7/subscription.json":         {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://3.basecampapi.com/0000099/buckets/42/recordings/7/comments.json":             {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		"https://3.basecampapi.com/0000099/buckets/42/recordings/7/boosts.json":               {AccountID: "0000099", ProjectID: "42", Type: "recordings", RecordingID: "7"},
		" https://app.basecamp.com/0000099/buckets/42/todos/7\n":                              {AccountID: "0000099", ProjectID: "42", Type: "todos", RecordingID: "7"},
	} {
		p, err := Resolve(u)
		if err != nil || p == nil {
			t.Errorf("Resolve(%q) = %v, %v; want %+v", u, p, err, want)
			continue
		}
		got := Parsed{AccountID: p.AccountID, ProjectID: p.ProjectID, Type: p.Type, RecordingID: p.RecordingID}
		if got != want {
			t.Errorf("Resolve(%q) = %+v; want %+v", u, got, want)
		}
	}
	// A URL with no host, or an empty or out-of-range port, is still a URL,
	// and the SDK refuses it as written: no host is swapped before it looks.
	for _, u := range []string{
		"https:///0000099/buckets/42/schedule_entries/7",
		"https://app.basecamp.com:99999/0000099/buckets/42/todos/7",
		"https://app.basecamp.com:/0000099/buckets/42/todos/7",
		"https://localhost:99999/0000099/buckets/42/todos/7",
		"https://localhost:/0000099/buckets/42/todos/7",
	} {
		var refusal *RefusalError
		if _, err := Resolve(u); !IsURL(u) || !errors.As(err, &refusal) || refusal.Outcome != basecamp.ResolvedInvalid {
			t.Errorf("Resolve(%q) err = %v, want an invalid refusal", u, err)
		}
	}
}

// A project's URL names no recording, so it is never taken for one.
func TestExtractIDRefusesAProjectURL(t *testing.T) {
	for _, u := range []string{
		"https://app.basecamp.com/0099999/buckets/42",
		"https://app.basecamp.com/0099999/projects/42",
	} {
		var refusal *RefusalError
		if id, err := ExtractID(u); !errors.As(err, &refusal) {
			t.Errorf("ExtractID(%q) = %q, %v; want a refusal", u, id, err)
		}
	}
}

// Resolve has no client, so a URL resolves as its own account's. AccountID is
// the slug as bc3 writes it (AccountSlug's %07d, zero padding and all), which
// is also the slug as pasted: a slug with more padding than that is a spelling
// bc3 never writes, and is refused.
func TestAccountIsTheURLsOwn(t *testing.T) {
	for u, want := range map[string]string{
		"https://3.basecamp.com/2914079/buckets/1/todos/2": "2914079",
		"https://3.basecamp.com/0099999/buckets/1/todos/2": "0099999",
	} {
		if p := Parse(u); p == nil || p.AccountID != want {
			t.Errorf("Parse(%q) = %+v, want account %s", u, p, want)
		}
	}
	var refusal *RefusalError
	if _, err := Resolve("https://3.basecamp.com/00099999/buckets/1/todos/2"); !errors.As(err, &refusal) || refusal.Outcome != basecamp.ResolvedInvalid {
		t.Errorf("an over-padded slug: err = %v, want an invalid refusal", err)
	}
}

// The resolver answers GetRecording in bucket {ping} for both a Ping's line
// and a project recording; only the first is a Ping's.
func TestPingLineIsToldFromAProjectRecording(t *testing.T) {
	line := Parse("https://3.basecamp.com/1234567/circles/456@789")
	rec := Parse("https://3.basecamp.com/1234567/buckets/456/recordings/789")
	if line == nil || line.Type != "lines" || line.PingID != "456" || line.RecordingID != "789" {
		t.Errorf("ping line = %+v", line)
	}
	if rec == nil || rec.Type != "recordings" || rec.PingID != "" || rec.RecordingID != "789" || rec.ProjectID != "456" {
		t.Errorf("project recording = %+v", rec)
	}
}

// A URL that names no single item is refused by the extractors, not passed
// on as an ID; anything that is not a URL passes through.
func TestExtractorsRefuseURLsThatNameNoItem(t *testing.T) {
	for _, u := range []string{
		"https://3.basecamp.com/1234567/buckets/456/todolists",
		"https://3.basecamp.com/1234567/buckets/456/todos/789/unknown",
		"https://example.com/1234567/buckets/456/todos/789",
	} {
		var refusal *RefusalError
		if _, err := ExtractID(u); !errors.As(err, &refusal) {
			t.Errorf("ExtractID(%q) err = %v, want a refusal", u, err)
		}
		if _, _, err := ExtractWithProject(u); !errors.As(err, &refusal) {
			t.Errorf("ExtractWithProject(%q) err = %v, want a refusal", u, err)
		}
		if _, _, err := ExtractCommentWithProject(u); !errors.As(err, &refusal) {
			t.Errorf("ExtractCommentWithProject(%q) err = %v, want a refusal", u, err)
		}
		if _, err := ExtractIDs([]string{"1", u}); !errors.As(err, &refusal) {
			t.Errorf("ExtractIDs(%q) err = %v, want a refusal", u, err)
		}
	}
	for _, arg := range []string{"789", "my-project", "Launch plan"} {
		if got, err := ExtractID(arg); err != nil || got != arg {
			t.Errorf("ExtractID(%q) = %q, %v", arg, got, err)
		}
	}
}

// The configured base URL's origin (a staging API host) resolves as
// Basecamp's, as hostutil trusts it; other hosts stay foreign.
func TestConfiguredBaseURLResolves(t *testing.T) {
	const staged = "https://3.staging.basecampapi.example/1234567/buckets/1/todos/2.json"
	if _, err := Resolve(staged); err == nil {
		t.Fatalf("Resolve(%q) before TrustBaseURL resolved; want a foreign refusal", staged)
	}
	TrustBaseURL("https://3.staging.basecampapi.example")
	t.Cleanup(func() { TrustBaseURL("") })
	p, err := Resolve(staged)
	if err != nil || p.RecordingID != "2" {
		t.Fatalf("Resolve(%q) = %+v, %v; want todo 2", staged, p, err)
	}
	if _, err := Resolve("https://3.staging.basecamp.example/1234567/buckets/1/todos/2"); err == nil {
		t.Fatalf("an unconfigured host resolved")
	}
}

// A local bc3 resolves when it is the configured base URL's origin: scheme,
// host and port. A configured origin the SDK will not take (an IPv6 literal,
// plain http off localhost) trusts nothing more, and production URLs resolve
// under every configuration.
func TestLocalHostsResolveOnlyWhenConfigured(t *testing.T) {
	t.Cleanup(func() { TrustBaseURL("") })
	const prod = "https://3.basecamp.com/1234567/buckets/1/todos/2"
	for base, urls := range map[string]map[string]bool{
		"": {
			"http://localhost:3000/1234567/buckets/1/todos/2": false,
		},
		"http://localhost:3000": {
			"http://localhost:3000/1234567/buckets/1/todos/2.json":       true,
			"http://localhost:3001/1234567/buckets/1/todos/2":            false,
			"https://localhost:3000/1234567/buckets/1/todos/2":           false,
			"http://3.basecamp.localhost:3000/1234567/buckets/1/todos/2": false,
		},
		"http://3.basecamp.localhost:3001/": {
			"http://3.basecamp.localhost:3001/1234567/buckets/1/todos/2": true,
		},
		"http://[::1]:3001": {
			"http://[::1]:3001/1234567/buckets/1/todos/2": false,
		},
		"http://staging.example": {
			"http://staging.example/1234567/buckets/1/todos/2": false,
		},
	} {
		TrustBaseURL(base)
		urls[prod] = true
		for u, ok := range urls {
			p, err := Resolve(u)
			if ok && (err != nil || p.RecordingID != "2") {
				t.Errorf("base %q: Resolve(%q) = %+v, %v; want todo 2", base, u, p, err)
			}
			if !ok && err == nil {
				t.Errorf("base %q: Resolve(%q) = %+v; want a refusal", base, u, p)
			}
		}
	}
}

// A server-returned URL is read by its path on any host.
func TestServerURLResolvesOnItsOwnHost(t *testing.T) {
	p, err := ResolveServerURL("https://untrusted.example/1234567/buckets/1/card_tables/columns/888.json")
	if err != nil || p.Type != "columns" || p.RecordingID != "888" {
		t.Fatalf("ResolveServerURL = %+v, %v; want column 888", p, err)
	}
}
