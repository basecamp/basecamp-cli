package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// progressTransport records the query of each progress.json request.
type progressTransport struct {
	queries []url.Values
}

func (p *progressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := http.Header{"Content-Type": []string{"application/json"}}
	if req.URL.Path != "/99999/reports/progress.json" {
		return &http.Response{StatusCode: http.StatusNotFound, Header: header, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
	}
	p.queries = append(p.queries, req.URL.Query())
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`[]`)), Request: req}, nil
}

func summaryAndFirstBreadcrumb(t *testing.T, buf *bytes.Buffer) (string, string) {
	t.Helper()
	var envelope struct {
		Summary     string `json:"summary"`
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.NotEmpty(t, envelope.Breadcrumbs)
	return envelope.Summary, envelope.Breadcrumbs[0].Cmd
}

func TestTimelineDateReadsThatDay(t *testing.T) {
	transport := &progressTransport{}
	app, buf := newTestAppWithTransport(t, transport)
	app.Flags.Hints = true

	require.NoError(t, executeCommand(NewTimelineCmd(), app, "--date", "2026-08-30"))

	require.Len(t, transport.queries, 1)
	assert.Equal(t, "2026-08-30", transport.queries[0].Get("date"))
	summary, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
	assert.Equal(t, "0 events on 2026-08-30", summary)
	assert.Equal(t, "basecamp timeline --date 2026-08-29", breadcrumb)
}

func TestTimelineWithoutDateReadsToday(t *testing.T) {
	transport := &progressTransport{}
	app, buf := newTestAppWithTransport(t, transport)
	app.Flags.Hints = true

	require.NoError(t, executeCommand(NewTimelineCmd(), app))

	require.Len(t, transport.queries, 1)
	assert.False(t, transport.queries[0].Has("date"))
	// Undated, the day is Basecamp's today, which this machine's clock can't
	// name, so the breadcrumb can't name the day before it either.
	summary, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
	assert.Equal(t, "0 events today", summary)
	assert.Equal(t, "basecamp timeline --date <YYYY-MM-DD>", breadcrumb)
}

func TestTimelineDateRefusals(t *testing.T) {
	for name, args := range map[string][]string{
		"not a date":   {"--date", "someday"},
		"blank":        {"--date", " "},
		"empty":        {"--date", ""},
		"in future":    {"--date", "+2"},
		"for project":  {"--date", "2026-08-30", "--in", "123"},
		"for person":   {"--date", "2026-08-30", "me"},
		"empty for me": {"--date", "", "me"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &progressTransport{}
			app, _ := newTestAppWithTransport(t, transport)

			err := executeCommand(NewTimelineCmd(), app, args...)

			var e *output.Error
			require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
			assert.Equal(t, output.CodeUsage, e.Code)
			assert.Empty(t, transport.queries)
		})
	}
}

// The feed's days are UTC, which can be a day ahead of this machine's, so the
// machine's tomorrow may already have activity.
func TestTimelineDateAllowsADayAheadOfThisMachine(t *testing.T) {
	transport := &progressTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	require.NoError(t, executeCommand(NewTimelineCmd(), app, "--date", "tomorrow"))

	require.Len(t, transport.queries, 1)
	assert.NotEmpty(t, transport.queries[0].Get("date"))
}

func TestTimelineDayStopsADayPastThisMachine(t *testing.T) {
	now := time.Date(2026, 10, 23, 20, 0, 0, 0, time.Local)

	day, err := timelineDay("2026-10-24", now)
	require.NoError(t, err)
	assert.Equal(t, "2026-10-24", day.String())

	_, err = timelineDay("2026-10-25", now)
	assert.ErrorContains(t, err, "in the future")
}

// Chile starts daylight saving at midnight on 2026-09-06, so that day has no
// midnight and local-midnight arithmetic lands a day early.
func TestTimelineDateBreadcrumbAcrossAMidnightClockChange(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	originalLocal := time.Local
	time.Local = santiago
	t.Cleanup(func() { time.Local = originalLocal })

	transport := &progressTransport{}
	app, buf := newTestAppWithTransport(t, transport)
	app.Flags.Hints = true

	require.NoError(t, executeCommand(NewTimelineCmd(), app, "--date", "2026-09-06"))

	_, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
	assert.Equal(t, "basecamp timeline --date 2026-09-05", breadcrumb)
}
