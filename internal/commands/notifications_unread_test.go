package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// notificationsUnreadServer lists two read notifications and records the
// writes made after the listing.
func notificationsUnreadServer(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var writes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"unreads": [], "reads": [` +
				`{"id": 11, "readable_sgid": "sgid-eleven", "title": "A"},` +
				`{"id": 12, "readable_sgid": "sgid-twelve", "title": "B"}` +
				`], "memories": []}`))
			return
		}
		writes = append(writes, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server, &writes
}

func TestNotificationsUnreadMarksEachNotificationUnread(t *testing.T) {
	server, writes := notificationsUnreadServer(t)
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewNotificationsCmd(), app, "unread", "11", "12"))

	assert.Equal(t, []string{
		"POST /99999/my/unreads/sgid-eleven.json",
		"POST /99999/my/unreads/sgid-twelve.json",
	}, *writes)
	var env struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	assert.Equal(t, float64(2), env.Data["marked_unread"])
}

func TestNotificationsUnreadRefusesAnIDNotOnThePage(t *testing.T) {
	server, writes := notificationsUnreadServer(t)
	app, _ := newRequestLevelApp(t, server.URL)

	err := executeCommand(NewNotificationsCmd(), app, "unread", "11", "99")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "99")
	assert.Empty(t, *writes, "nothing is marked when an ID is not found")
}

func TestNotificationsReadStillMarksThroughTheBulkRead(t *testing.T) {
	server, writes := notificationsUnreadServer(t)
	app, _ := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewNotificationsCmd(), app, "read", "12"))

	require.Len(t, *writes, 1)
	assert.True(t, strings.HasPrefix((*writes)[0], "PUT "), (*writes)[0])
}

func TestNotificationsUnreadNamesWhatWasMarkedWhenOneFails(t *testing.T) {
	var writes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"unreads": [], "reads": [` +
				`{"id": 11, "readable_sgid": "sgid-eleven", "title": "A"},` +
				`{"id": 12, "readable_sgid": "sgid-twelve", "title": "B"}` +
				`], "memories": []}`))
			return
		}
		writes++
		if writes == 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error": "Not found"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	app, _ := newRequestLevelApp(t, server.URL)

	err := executeCommand(NewNotificationsCmd(), app, "unread", "11", "12")

	require.Error(t, err)
	// The structured error, which JSON output carries, keeps the account.
	assert.Contains(t, output.AsError(err).Message, "marked 11 unread, then 12 failed")
}
