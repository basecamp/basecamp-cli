package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportsScheduleMineReadsTheCallersOwnSchedule(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		path string
	}{
		{"account", []string{"schedule", "--start", "2026-12-01", "--end", "2026-12-31"}, "/99999/reports/schedules/upcoming.json"},
		{"mine", []string{"schedule", "--mine", "--start", "2026-12-01", "--end", "2026-12-31"}, "/99999/my/schedules/upcoming.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.URL.Path+"?"+r.URL.RawQuery)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"schedule_entries": [{"id": 7, "summary": "Standup", "starts_at": "2026-12-02T09:00:00Z", "ends_at": "2026-12-02T09:15:00Z", "highlighted": true, "parent": {"id": 70, "title": "Celebrations"}}], "recurring_schedule_entry_occurrences": [], "assignables": []}`))
			}))
			t.Cleanup(server.Close)
			app, buf := newRequestLevelApp(t, server.URL)

			require.NoError(t, executeCommand(NewReportsCmd(), app, tc.args...))

			require.Len(t, calls, 1)
			assert.Contains(t, calls[0], tc.path+"?")
			assert.Contains(t, calls[0], "window_starts_on=2026-12-01")
			assert.Contains(t, calls[0], "window_ends_on=2026-12-31")
			var env struct {
				Summary string `json:"summary"`
				Data    struct {
					ScheduleEntries []struct {
						ID          int64 `json:"id"`
						Highlighted bool  `json:"highlighted"`
						Parent      struct {
							ID    int64  `json:"id"`
							Title string `json:"title"`
						} `json:"parent"`
					} `json:"schedule_entries"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
			assert.Equal(t, "1 upcoming items (1 entries)", env.Summary)
			require.Len(t, env.Data.ScheduleEntries, 1)
			entry := env.Data.ScheduleEntries[0]
			assert.Equal(t, int64(7), entry.ID)
			assert.True(t, entry.Highlighted)
			assert.Equal(t, int64(70), entry.Parent.ID)
			assert.Equal(t, "Celebrations", entry.Parent.Title)
		})
	}
}
