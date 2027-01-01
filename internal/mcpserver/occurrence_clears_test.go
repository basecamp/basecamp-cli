package mcpserver

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/basecamp/mcp/mcptest"
)

// Basecamp clears what a change to one date leaves out, so the tool sends
// nothing until each of those fields is named.
func TestReplaceScheduleEntryOccurrenceRefusesUnnamedClears(t *testing.T) {
	var sent map[string]any
	session, seen := compositeSession(t, map[string]http.HandlerFunc{
		"/999/schedule_entries/789/occurrences/2026-12-01.json": func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPut, r.Method)
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&sent))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id": 790}`))
		},
	})
	call := func(extra map[string]any) (string, bool) {
		params := map[string]any{"entryId": 789, "date": "2026-12-01", "summary": "Standup",
			"starts_at": "2026-12-01T09:00:00Z", "ends_at": "2026-12-01T10:00:00Z"}
		maps.Copy(params, extra)
		return mcptest.CallText(t, session, "basecamp_schedules", map[string]any{
			"action": "replace_schedule_entry_occurrence", "params": params})
	}

	text, isError := call(map[string]any{"description": "https://www.youtube.com/watch?v=dQw4w9WgXcQ"})
	assert.True(t, isError)
	assert.Contains(t, text, "leaves out participant_ids, all_day, url, highlighted, and Basecamp would clear that")
	assert.Empty(t, seen.seen(), "no embed is made for a refused call")

	named := map[string]any{"description": "", "participant_ids": []any{}, "all_day": false, "url": "", "highlighted": false}
	text, isError = call(named)
	assert.False(t, isError, text)
	assert.Len(t, seen.seen(), 1)
	for field, value := range named {
		assert.Contains(t, sent, field)
		assert.Equal(t, value, sent[field], field)
	}

	named["apply_edits_to_future"] = true
	text, isError = call(named)
	assert.True(t, isError)
	assert.Contains(t, text, "leaves out recurrence_schedule, recurs_until")
	assert.Len(t, seen.seen(), 1)
}
