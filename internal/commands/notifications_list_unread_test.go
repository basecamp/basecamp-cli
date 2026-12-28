package commands

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

func testReadableSGID(n int) string {
	return fmt.Sprintf("QmFzZTY0%d==--%040x", n, n)
}

func testReadableIdentifier(gid string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(gid))
}

// listUnreadJSON lists unreads from a server that answers with the
// given bodies.
func listUnreadJSON(t *testing.T, readings, unreads string) (notice, summary string, rows []map[string]any) {
	t.Helper()
	app, _ := setupRecordingTestApp(t,
		stubRoute{method: http.MethodGet, path: "/99999/my/readings.json", status: http.StatusOK, body: readings},
		stubRoute{method: http.MethodGet, path: "/99999/my/unreads.json", status: http.StatusOK, body: unreads},
	)
	buf := &bytes.Buffer{}
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})

	require.NoError(t, executeRecordingCommand(NewNotificationsCmd(), app, "list", "--unread"))

	var envelope struct {
		Summary string           `json:"summary"`
		Notice  string           `json:"notice"`
		Data    []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope), buf.String())
	return envelope.Notice, envelope.Summary, envelope.Data
}

func TestNotificationsListUnreadReachesPastTheCap(t *testing.T) {
	detailed := make([]string, 0, maxNotificationUnreads)
	all := make([]string, 0, 150)
	for i := range 150 {
		sgid := testReadableSGID(i)
		identifier := testReadableIdentifier(fmt.Sprintf("gid://bc3/Recording/%d", 5000+i))
		if i < maxNotificationUnreads {
			detailed = append(detailed, fmt.Sprintf(
				`{"id":%d,"title":"Item %d","section":"inbox","readable_sgid":%q,"readable_identifier":%q}`, i+1, i, sgid, identifier))
		}
		all = append(all, fmt.Sprintf(`{"section":"inbox","readable":%q,"identifier":%q}`, sgid, identifier))
	}

	notice, summary, rows := listUnreadJSON(t,
		`{"unreads":[`+strings.Join(detailed, ",")+`],"reads":[]}`,
		`[`+strings.Join(all, ",")+`]`)

	assert.Equal(t, "150 unread notification(s)", summary)
	assert.Contains(t, notice, "50 of these have no ID or title")
	// Tables have no room for an sgid, so the notice says where to get one.
	assert.Contains(t, notice, "list --unread --json")
	require.Len(t, rows, 150)

	assert.Equal(t, float64(1), rows[0]["id"])
	assert.Equal(t, "Item 0", rows[0]["title"])
	assert.Equal(t, float64(5000), rows[0]["recording_id"])

	// Past the cap a row holds only what the server sent, not zero values.
	assert.Equal(t, map[string]any{
		"section":             "inbox",
		"readable_sgid":       testReadableSGID(149),
		"readable_identifier": testReadableIdentifier("gid://bc3/Recording/5149"),
		"recording_id":        float64(5149),
	}, rows[149])
}

func TestNotificationsListUnreadMatchesDetailsBySection(t *testing.T) {
	sgid := testReadableSGID(1)
	identifier := testReadableIdentifier("gid://bc3/Reminder/7")
	notice, _, rows := listUnreadJSON(t,
		fmt.Sprintf(`{"unreads":[`+
			`{"id":1,"section":"inbox","readable_sgid":%q},{"id":2,"section":"bubbles","readable_sgid":%q}],"reads":[]}`, sgid, sgid),
		fmt.Sprintf(`[{"section":"bubbles","readable":%q,"identifier":%q},{"section":"inbox","readable":%q,"identifier":%q}]`,
			sgid, identifier, sgid, identifier))

	assert.Empty(t, notice)
	require.Len(t, rows, 2)
	assert.Equal(t, float64(2), rows[0]["id"])
	assert.Equal(t, float64(1), rows[1]["id"])
	assert.NotContains(t, rows[0], "recording_id", "a reminder is not a recording")
}

func TestNotificationsListUnreadWithNothingUnreadIsAnEmptyList(t *testing.T) {
	notice, summary, rows := listUnreadJSON(t, `{"unreads":[],"reads":[]}`, `[]`)

	assert.Equal(t, "0 unread notification(s)", summary)
	assert.Empty(t, notice)
	assert.Equal(t, []map[string]any{}, rows)
}

func TestNotificationsListUnreadRefusesTheReadPagingFlags(t *testing.T) {
	for _, args := range [][]string{{"--page", "2"}, {"--limit-bubble-ups"}} {
		app, transport := setupRecordingTestApp(t)
		err := executeRecordingCommand(NewNotificationsCmd(), app, append([]string{"list", "--unread"}, args...)...)
		require.Error(t, err)
		assert.Equal(t, output.CodeUsage, output.AsError(err).Code)
		assert.Empty(t, transport.requests)
	}
}

// notificationsBatchServer lists one notification, ID 11, and records the size
// of each mark-read batch. It fails the batch numbered failAt, counting from 1.
func notificationsBatchServer(t *testing.T, failAt int) (server *httptest.Server, batches *[][]string, listings *int) {
	t.Helper()
	batches, listings = &[][]string{}, new(int)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			*listings++
			_, _ = w.Write([]byte(`{"unreads":[{"id":11,"readable_sgid":"sgid-eleven"}],"reads":[]}`))
			return
		}
		var body struct {
			Readables []string `json:"readables"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		*batches = append(*batches, body.Readables)
		if len(*batches) == failAt {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"nope"}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, batches, listings
}

func TestNotificationsReadTakesReadableSGIDs(t *testing.T) {
	server, batches, listings := notificationsBatchServer(t, 0)
	app, _ := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewNotificationsCmd(), app, "read", testReadableSGID(1)))
	assert.Equal(t, [][]string{{testReadableSGID(1)}}, *batches)
	assert.Zero(t, *listings, "an sgid needs no lookup")

	require.NoError(t, executeCommand(NewNotificationsCmd(), app, "read", testReadableSGID(2), "11"))
	assert.Equal(t, []string{testReadableSGID(2), "sgid-eleven"}, (*batches)[1])
	assert.Equal(t, 1, *listings)

	err := executeCommand(NewNotificationsCmd(), app, "read", "QmFz--123")
	require.Error(t, err, "a cut-off sgid is refused")
	assert.Len(t, *batches, 2)
}

func TestNotificationsReadSplitsWhatTheServerWouldRefuse(t *testing.T) {
	args := make([]string, 0, maxMarkAsReadBatch+2)
	args = append(args, "read")
	for i := range maxMarkAsReadBatch + 1 {
		args = append(args, testReadableSGID(i))
	}

	server, batches, _ := notificationsBatchServer(t, 0)
	app, _ := newRequestLevelApp(t, server.URL)
	require.NoError(t, executeCommand(NewNotificationsCmd(), app, args...))
	require.Len(t, *batches, 2)
	assert.Len(t, (*batches)[0], maxMarkAsReadBatch)
	assert.Len(t, (*batches)[1], 1)

	server, _, _ = notificationsBatchServer(t, 2)
	app, _ = newRequestLevelApp(t, server.URL)
	err := executeCommand(NewNotificationsCmd(), app, args...)
	require.Error(t, err)
	assert.Contains(t, output.AsError(err).Message, "marked the first 500 read, then failed")
}
