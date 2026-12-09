package mcpserver

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/basecamp/mcp/mcptest"
)

// Basecamp redirects a recurring event's update to one of its occurrences.
// The SDK does not follow it, and the tool says what the redirect means.
func TestReplaceScheduleEntryExplainsARecurringEvent(t *testing.T) {
	session, seen := compositeSession(t, map[string]http.HandlerFunc{
		"/999/schedule_entries/789": func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPut, r.Method)
			w.Header().Set("Location", "/999/schedule_entries/789/occurrences/20261201.json")
			w.WriteHeader(http.StatusFound)
		},
	})

	text, isError := mcptest.CallText(t, session, "basecamp_schedules", map[string]any{
		"action": "replace_schedule_entry",
		"params": map[string]any{
			"entryId":   789,
			"summary":   "Standup",
			"starts_at": "2026-12-01T09:00:00Z",
			"ends_at":   "2026-12-01T10:00:00Z",
		},
	})

	assert.True(t, isError)
	assert.Contains(t, text, "the schedule entry is a recurring event, which Basecamp's API can't update; nothing was changed")
	assert.Len(t, seen.seen(), 1)
}
