package commands

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const cardAssignmentsPath = "/99999/card_tables/cards/789/assignments.json"

func cardAssignRoute() stubRoute {
	return stubRoute{method: http.MethodPost, path: cardAssignmentsPath, status: http.StatusOK,
		body: `{"id":789,"title":"Card","type":"Kanban::Card","assignees":[{"id":1002,"name":"Jane Smith"}]}`}
}

func TestCardsReassignPostsTheOnePerson(t *testing.T) {
	for _, tc := range []struct {
		to, want string
	}{
		{"1002", "1002"},
		{"me", "me"},
		{"ME", "me"},
	} {
		t.Run(tc.to, func(t *testing.T) {
			app, transport, out := setupPersonalFeedApp(t, cardAssignRoute())

			require.NoError(t, executeRecordingCommand(NewCardsCmd(), app, "reassign", "789", "--to", tc.to))

			call := transport.last(t)
			assert.Equal(t, http.MethodPost, call.Method)
			assert.Equal(t, cardAssignmentsPath, call.Path)
			var body map[string]any
			require.NoError(t, json.Unmarshal([]byte(call.Body), &body))
			assert.Contains(t, []any{tc.want}, body["assignee_id"], call.Body)

			var envelope struct {
				Summary string `json:"summary"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
			assert.Equal(t, "Assigned card #789 to Jane Smith", envelope.Summary)
		})
	}
}

func TestCardsReassignAcceptsACardURL(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, cardAssignRoute())

	require.NoError(t, executeRecordingCommand(NewCardsCmd(), app, "reassign",
		"https://3.basecamp.com/0099999/buckets/89/card_tables/cards/789", "--to", "1002"))

	assert.Equal(t, cardAssignmentsPath, transport.last(t).Path)
}

// Without --to there is no one to give the card to: the command shows its
// usage and sends nothing.
func TestCardsReassignNeedsSomeone(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t)

	_ = executeRecordingCommand(NewCardsCmd(), app, "reassign", "789")
	assert.Empty(t, transport.recorded())
}
