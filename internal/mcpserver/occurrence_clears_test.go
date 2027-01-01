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

// Basecamp saves the event all the same, without the repeat or on other dates.
func TestReplaceScheduleEntryOccurrenceRefusesARepeatBasecampCannotUse(t *testing.T) {
	type object = map[string]any
	week := object{"frequency": "every_week"}
	for name, tt := range map[string]struct {
		schedule, until any
		refusal         string
	}{
		"no change":                   {object{"frequency": "every_week", "days": []any{2}, "hour": 9, "minute": 0, "start_date": "2026-12-01", "week_instance": nil, "week_interval": nil, "month_interval": nil}, "2027-12-01", ""},
		"ended on purpose":            {nil, nil, ""},
		"every other month":           {object{"frequency": "custom_month", "month_interval": 2, "week_instance": -1}, nil, ""},
		"no week interval":            {object{"frequency": "custom_week"}, nil, "week_interval from 2 to 12"},
		"month interval out of range": {object{"frequency": "custom_month", "month_interval": 13, "days": []any{1}}, nil, "month_interval from 2 to 12"},
		"no day of the month":         {object{"frequency": "custom_month", "month_interval": 2}, nil, "one day of the month"},
		"two days of the month":       {object{"frequency": "custom_month", "month_interval": 2, "days": []any{1, 19}}, nil, "one day of the month"},
		"no such week":                {object{"frequency": "every_month", "week_instance": 5}, nil, "week_instance from 1 to 4"},
		"no such weekday":             {object{"frequency": "every_day", "days": []any{7}}, nil, "days of the week"},
		"unknown frequency":           {object{"frequency": "weekly"}, nil, "no frequency Basecamp knows"},
		"no frequency":                {object{}, nil, "no frequency Basecamp knows"},
		"not an object":               {"every_week", nil, "must be an object"},
		"not a date":                  {week, "next year", "recurs_until must be a date"},
	} {
		t.Run(name, func(t *testing.T) {
			session, seen := compositeSession(t, map[string]http.HandlerFunc{
				"/999/schedule_entries/789/occurrences/2026-12-01.json": func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"id": 790}`))
				},
			})
			text, isError := mcptest.CallText(t, session, "basecamp_schedules", object{
				"action": "replace_schedule_entry_occurrence", "params": object{
					"entryId": 789, "date": "2026-12-01", "summary": "Standup", "description": "",
					"starts_at": "2026-12-01T09:00:00Z", "ends_at": "2026-12-01T10:00:00Z",
					"participant_ids": []any{}, "all_day": false, "url": "", "highlighted": false,
					"apply_edits_to_future": true, "recurrence_schedule": tt.schedule, "recurs_until": tt.until,
				}})
			if tt.refusal == "" {
				assert.False(t, isError, text)
				assert.Len(t, seen.seen(), 1)
				return
			}
			assert.True(t, isError)
			assert.Contains(t, text, tt.refusal)
			assert.Empty(t, seen.seen())
		})
	}
}
