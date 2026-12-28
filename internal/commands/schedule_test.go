package commands

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// TestScheduleCreateHasSubscribeFlags tests that schedule create has --subscribe and --no-subscribe flags.
func TestScheduleCreateHasSubscribeFlags(t *testing.T) {
	cmd := NewScheduleCmd()

	createCmd, _, err := cmd.Find([]string{"create"})
	require.NoError(t, err)

	flag := createCmd.Flags().Lookup("subscribe")
	require.NotNil(t, flag, "expected --subscribe flag on schedule create")

	flag = createCmd.Flags().Lookup("no-subscribe")
	require.NotNil(t, flag, "expected --no-subscribe flag on schedule create")
}

// TestScheduleCreateSubscribeEmptyIsError tests that --subscribe "" is rejected on schedule create.
func TestScheduleCreateSubscribeEmptyIsError(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "123"

	cmd := NewScheduleCmd()

	err := executeMessagesCommand(cmd, app, "create", "Standup",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z",
		"--subscribe", "")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "at least one person")
}

// TestScheduleCreateSubscribeMutualExclusion tests that --subscribe and --no-subscribe are mutually exclusive.
func TestScheduleCreateSubscribeMutualExclusion(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "123"

	cmd := NewScheduleCmd()

	err := executeMessagesCommand(cmd, app, "create", "Standup",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z",
		"--subscribe", "me", "--no-subscribe")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "mutually exclusive")
}

// =============================================================================
// Schedule Description HTML Conversion Tests
// =============================================================================

// mockScheduleCreateTransport handles resolver and dock API calls, and captures the POST/PUT body.
type mockScheduleCreateTransport struct {
	capturedBody []byte
}

func (t *mockScheduleCreateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		if strings.Contains(req.URL.Path, "/projects.json") {
			body = `[{"id": 123, "name": "Test Project"}]`
		} else if strings.Contains(req.URL.Path, "/projects/") {
			body = `{"id": 123, "dock": [{"name": "schedule", "id": 777, "enabled": true}]}`
		} else if strings.Contains(req.URL.Path, "/schedule_entries/") {
			// UpdateEntry is a merge-safe composite since SDK v0.13.0: it GETs
			// the entry first and refuses one missing required fields, so the
			// stub must serve a complete entry rather than `{}`. Populated
			// options and distinct API/join URLs catch accidental overwrites
			// during unrelated edits.
			body = `{"id": 999, "summary": "Event", "starts_at": "2026-03-04T09:00:00Z", "ends_at": "2026-03-04T09:30:00Z", "all_day": false, "participants": [], "url": "https://3.basecampapi.com/99999/buckets/123/schedule_entries/999.json", "join_url": "https://meet.example.com/existing", "highlighted": true}`
		} else {
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	if req.Method == "POST" || req.Method == "PUT" {
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			t.capturedBody = body
			req.Body.Close()
		}
		mockResp := `{"id": 999, "summary": "Event", "starts_at": "2026-03-04T09:00:00Z", "ends_at": "2026-03-04T09:30:00Z"}`
		status := 201
		if req.Method == "PUT" {
			status = 200
		}
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(mockResp)),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

func TestScheduleCreateDescriptionIsHTML(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "create", "Event",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z",
		"--description", "**details**")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	desc, ok := body["description"].(string)
	require.True(t, ok)
	assert.Contains(t, desc, "<strong>details</strong>")
}

func TestScheduleUpdateDescriptionIsHTML(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--description", "**details**")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	desc, ok := body["description"].(string)
	require.True(t, ok)
	assert.Contains(t, desc, "<strong>details</strong>")
}

// --notify=false is not sent (the SDK sends notify only when true), so on its
// own it is no change, not an empty PUT Basecamp would refuse with a 400.
func TestScheduleUpdateNotifyFalseAloneIsNoChange(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	// noChanges shows help outside machine output, so no error here.
	require.NoError(t, executeMessagesCommand(cmd, app, "update", "999", "--notify=false"))
	assert.Nil(t, transport.capturedBody, "no update may be sent")
}

func TestScheduleUpdateNotifyFalseBesideAFieldSendsTheField(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--summary", "Moved", "--notify=false")
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))
	assert.Equal(t, map[string]any{"summary": "Moved"}, body)
}

func TestScheduleCreateHasVisibleToClientsFlag(t *testing.T) {
	cmd := NewScheduleCmd()
	createCmd, _, err := cmd.Find([]string{"create"})
	require.NoError(t, err)

	flag := createCmd.Flags().Lookup("visible-to-clients")
	require.NotNil(t, flag, "expected --visible-to-clients flag on schedule create")
}

func TestScheduleCreateDefaultOmitsVisibleToClients(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "create", "Event",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))

	_, ok := body["visible_to_clients"]
	assert.False(t, ok, "expected visible_to_clients to be omitted when flag is not set")
}

func TestScheduleCreateVisibleToClientsTrue(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "create", "Event",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z",
		"--visible-to-clients")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))

	assert.Equal(t, true, body["visible_to_clients"])
}

func TestScheduleCreateVisibleToClientsFalse(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "create", "Event",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z",
		"--visible-to-clients=false")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))

	val, ok := body["visible_to_clients"]
	require.True(t, ok, "expected visible_to_clients present for explicit --visible-to-clients=false")
	assert.Equal(t, false, val)
}

func TestScheduleCreateLocalImageErrors(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "create", "Event",
		"--starts-at", "2026-03-04T09:00:00Z",
		"--ends-at", "2026-03-04T09:30:00Z",
		"--description", "![alt](./missing.png)")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing.png")
}

func TestScheduleUpdateLocalImageErrors(t *testing.T) {
	transport := &mockScheduleCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--description", "![alt](./missing.png)")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing.png")
}

// =============================================================================
// Schedule Show Occurrence URL Tests
// =============================================================================

// mockScheduleShowTransport tracks GET requests to verify occurrence routing.
type mockScheduleShowTransport struct {
	requests []string
}

func (t *mockScheduleShowTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req.URL.Path)

	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	body := `{"id": 789, "summary": "Recurring Event", "starts_at": "2025-12-29T09:00:00Z", "ends_at": "2025-12-29T10:00:00Z"}`
	if strings.Contains(req.URL.Path, "/projects.json") {
		body = `[{"id": 456, "name": "Test Project"}]`
	} else if strings.Contains(req.URL.Path, "/projects/") {
		body = `{"id": 456, "dock": [{"name": "schedule", "id": 777, "enabled": true}]}`
	}

	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     header,
	}, nil
}

func TestScheduleShowOccurrenceURLExtractsDate(t *testing.T) {
	transport := &mockScheduleShowTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "show",
		"https://3.basecamp.com/0099999/buckets/456/schedule_entries/789/occurrences/20251229")
	require.NoError(t, err)

	// Verify the occurrence endpoint was called, not the plain entry endpoint
	var hitOccurrence bool
	for _, path := range transport.requests {
		if strings.Contains(path, "/schedule_entries/789/occurrences/20251229") {
			hitOccurrence = true
		}
	}
	assert.True(t, hitOccurrence,
		"occurrence URL should hit the occurrence endpoint; got requests: %v", transport.requests)
}

func TestScheduleShowOccurrenceURLDateFlagTakesPrecedence(t *testing.T) {
	transport := &mockScheduleShowTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	// --date flag should override the date from the URL
	err := executeMessagesCommand(cmd, app, "show",
		"https://3.basecamp.com/0099999/buckets/456/schedule_entries/789/occurrences/20251229",
		"--date", "20260101")
	require.NoError(t, err)

	var hitFlagDate bool
	for _, path := range transport.requests {
		if strings.Contains(path, "/occurrences/20260101") {
			hitFlagDate = true
		}
	}
	assert.True(t, hitFlagDate,
		"--date flag should take precedence over URL date; got requests: %v", transport.requests)
}

func TestScheduleShowPlainEntryURLNoOccurrence(t *testing.T) {
	transport := &mockScheduleShowTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewScheduleCmd()
	err := executeMessagesCommand(cmd, app, "show",
		"https://3.basecamp.com/0099999/buckets/456/schedule_entries/789")
	require.NoError(t, err)

	var hitPlainEntry bool
	for _, path := range transport.requests {
		if strings.Contains(path, "/schedule_entries/789") && !strings.Contains(path, "/occurrences/") {
			hitPlainEntry = true
		}
	}
	assert.True(t, hitPlainEntry,
		"plain entry URL should not hit the occurrence endpoint; got requests: %v", transport.requests)
}
