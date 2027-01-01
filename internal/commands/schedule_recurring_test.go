package commands

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// recurringOccurrenceJSON is what Basecamp answers a read of recurring event
// 789 with: one of its occurrences.
const recurringOccurrenceJSON = `{"id": 1001, "status": "active", "type": "Schedule::Entry::Occurrence",
	"title": "Standup", "summary": "Standup", "starts_at": "2026-12-01T09:00:00Z", "ends_at": "2026-12-01T10:00:00Z",
	"app_url": "https://3.basecamp.com/99999/buckets/123/schedule_entries/789/occurrences/20261201",
	"recurrence_schedule": {"frequency": "every_week", "start_date": "2026-12-01"},
	"bucket": {"id": 123, "name": "Source", "type": "Project"},
	"parent": {"id": 789, "type": "Schedule::Entry", "title": "Standup", "app_url": "https://3.basecamp.com/99999/buckets/123/schedule_entries/789"}}`

// movedEntryJSON is the event at the ID it moved to.
const movedEntryJSON = `{"id": 790, "status": "active", "type": "Schedule::Entry", "title": "Kickoff", "summary": "Kickoff",
	"starts_at": "2026-12-01T09:00:00Z", "ends_at": "2026-12-01T10:00:00Z", "bucket": {"id": 123, "name": "Source", "type": "Project"}}`

// entryReadAPI answers every read of entry 789 with read and records each
// other request.
type entryReadAPI struct {
	read string

	mu    sync.Mutex
	other []string
}

func (a *entryReadAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, a.read
	if req.Method != http.MethodGet || req.URL.Path != "/99999/schedule_entries/789.json" {
		a.mu.Lock()
		a.other = append(a.other, req.Method+" "+req.URL.Path)
		a.mu.Unlock()
		status, body = http.StatusNotFound, `{"error": "not found"}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestScheduleUpdateRefusesAnEntryItCannotWriteBack(t *testing.T) {
	attachment := filepath.Join(t.TempDir(), "notes.txt")
	require.NoError(t, os.WriteFile(attachment, []byte("notes"), 0o600))

	for _, read := range []struct{ name, json, message, hint string }{
		{
			"recurring", recurringOccurrenceJSON,
			"Schedule entry #789 is a repeating event, which is changed by date",
			"Add --date <YYYY-MM-DD> to change one date, and --future to change every later one too: basecamp schedule update 789 --date <YYYY-MM-DD> --project 123 --profile work. Or edit it in Basecamp: https://3.basecamp.com/99999/buckets/123/schedule_entries/789",
		},
		{
			"moved", movedEntryJSON,
			"Schedule entry #789 has moved and is now #790",
			"Update it by its new ID: basecamp schedule update 790 --project 123 --profile work",
		},
	} {
		for name, args := range map[string][]string{
			"fields":                      {"--summary", "X"},
			"attachments":                 {"--attach", attachment},
			"description and attachments": {"--description", "Agenda", "--attach", attachment},
		} {
			t.Run(read.name+" "+name, func(t *testing.T) {
				api := &entryReadAPI{read: read.json}
				app, _ := setupMessagesMockApp(t, api)
				app.Config.ActiveProfile = "work"

				err := executeMessagesCommand(NewScheduleCmd(), app, append([]string{"update", "789"}, args...)...)

				var outErr *output.Error
				require.ErrorAs(t, err, &outErr)
				assert.Equal(t, output.CodeUsage, outErr.Code)
				assert.Equal(t, read.message, outErr.Message)
				assert.Equal(t, read.hint, outErr.Hint)
				assert.Empty(t, api.other, "nothing is uploaded or written")
			})
		}
	}
}

// A recurring event is updated only by date, so showing one suggests that.
func TestScheduleShowSuggestsUpdatingARecurringEventByDate(t *testing.T) {
	api := &entryReadAPI{read: recurringOccurrenceJSON}
	app, out := setupMessagesMockApp(t, api)
	app.Flags.Hints = true

	require.NoError(t, executeMessagesCommand(NewScheduleCmd(), app, "show", "789"))

	assert.Contains(t, out.String(), "basecamp schedule update 789 --date")
	assert.NotContains(t, out.String(), "basecamp schedule update 789 --summary")
	assert.Contains(t, out.String(), "basecamp schedule show 789 --date")
}
