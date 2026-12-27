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

	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// progressTransport records the query of each progress.json request.
type progressTransport struct {
	queries []url.Values
	next    bool // answer as if another page follows
}

func (p *progressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := http.Header{"Content-Type": []string{"application/json"}}
	switch req.URL.Path {
	case "/99999/projects.json":
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`[{"id":10,"name":"Marketing"},{"id":20,"name":"Design, Web"}]`)), Request: req}, nil
	case "/99999/people.json":
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(`[{"id":30,"name":"Jane Smith","email_address":"jane@example.com"},{"id":40,"name":"Sam Lee","email_address":"sam@example.com"}]`)), Request: req}, nil
	}
	if req.URL.Path != "/99999/reports/progress.json" {
		return &http.Response{StatusCode: http.StatusNotFound, Header: header, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
	}
	p.queries = append(p.queries, req.URL.Query())
	if p.next {
		header.Set("Link", `<https://3.basecampapi.com/99999/reports/progress.json?page=99>; rel="next"`)
	}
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

func TestTimelineReadsARange(t *testing.T) {
	for name, tc := range map[string]struct {
		args    []string
		until   string
		summary string
	}{
		"both ends":     {[]string{"--since", "2026-08-01", "--until", "2026-08-30"}, "2026-08-30", "0 events from 2026-08-01 through 2026-08-30"},
		"one day":       {[]string{"--since", "2026-08-01", "--until", "2026-08-01"}, "2026-08-01", "0 events from 2026-08-01 through 2026-08-01"},
		"through today": {[]string{"--since", "2026-08-01"}, "", "0 events since 2026-08-01"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &progressTransport{}
			app, buf := newTestAppWithTransport(t, transport)
			app.Flags.Hints = true

			require.NoError(t, executeCommand(NewTimelineCmd(), app, append(tc.args, "--all")...))

			require.Len(t, transport.queries, 1)
			query := transport.queries[0]
			assert.Equal(t, "2026-08-01", query.Get("since"))
			assert.Equal(t, tc.until, query.Get("until"))
			assert.Equal(t, tc.until != "", query.Has("until"))
			assert.False(t, query.Has("date"))
			summary, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
			assert.Equal(t, tc.summary, summary)
			assert.Equal(t, "basecamp timeline --date 2026-07-31", breadcrumb)
		})
	}
}

func TestTimelinePagePointsToTheNext(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		next bool
		want string
	}{
		"range":     {[]string{"--since", "2026-08-01", "--until", "2026-08-30", "--page", "3"}, true, "basecamp timeline --since 2026-08-01 --until 2026-08-30 --page 4"},
		"day":       {[]string{"--date", "2026-08-30", "--page", "3"}, true, "basecamp timeline --date 2026-08-30 --page 4"},
		"today":     {[]string{"--page", "3"}, true, "basecamp timeline --page 4"},
		"last page": {[]string{"--date", "2026-08-30", "--page", "3"}, false, "basecamp timeline --date 2026-08-29"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &progressTransport{next: tc.next}
			app, buf := newTestAppWithTransport(t, transport)
			app.Flags.Hints = true

			require.NoError(t, executeCommand(NewTimelineCmd(), app, tc.args...))

			require.Len(t, transport.queries, 1)
			assert.Equal(t, "3", transport.queries[0].Get("page"))
			_, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
			assert.Equal(t, tc.want, breadcrumb)
		})
	}
}

func TestTimelineNextPageKeepsTheProfileAndAccount(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &progressTransport{next: true})
	app.Flags.Hints = true
	app.Config.ActiveProfile = "work"
	app.Config.Sources = map[string]string{"account_id": string(config.SourceFlag)}

	require.NoError(t, executeCommand(NewTimelineCmd(), app, "--date", "2026-08-30", "--page", "3"))

	_, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
	assert.Equal(t, "basecamp timeline --date 2026-08-30 --profile work --account 99999 --page 4", breadcrumb)
}

func TestTimelineSinceCountsBackFromTodayInUTC(t *testing.T) {
	// Still October 22 on this machine.
	now := time.Date(2026, 10, 22, 20, 30, 0, 0, time.FixedZone("UTC-4", -4*60*60))
	for since, want := range map[string]string{
		"1d":  "2026-10-22",
		"10d": "2026-10-13",
		"4w":  "2026-09-25",
		"4W":  "2026-09-25",
	} {
		opts, err := timelineDays{since: since}.options(now)
		require.NoError(t, err, since)
		assert.Equal(t, want, opts.Since.String(), since)
	}
	for _, since := range []string{"0d", "-4w", "4", "w", "4m", "4 weeks", "99999d"} {
		_, err := timelineDays{since: since}.options(now)
		assert.Error(t, err, since)
	}
	for _, days := range []timelineDays{{date: "4w"}, {since: "4w", until: "1w"}, {since: "1d", until: "2026-10-01"}} {
		_, err := days.options(now)
		assert.Error(t, err, days)
	}
}

func TestTimelineFilters(t *testing.T) {
	for name, tc := range map[string]struct {
		args     []string
		projects []string
		people   []string
		summary  string
		previous string
	}{
		"names and IDs": {
			[]string{"--projects", "Marketing,20", "--people", "jane@example.com", "--people", "Sam Lee", "--since", "2026-08-01", "--until", "2026-08-30"},
			[]string{"10", "20"}, []string{"30", "40"},
			"0 events in 2 projects by 2 people from 2026-08-01 through 2026-08-30",
			"basecamp timeline --date 2026-07-31 --projects 10,20 --people 30,40",
		},
		"repeats and a name with a comma": {
			[]string{"--projects", `"Design, Web",20`, "--date", "2026-08-30"},
			[]string{"20"}, nil,
			"0 events in 1 project on 2026-08-30",
			"basecamp timeline --date 2026-08-29 --projects 20",
		},
		"undated": {
			[]string{"--people", "30"},
			nil, []string{"30"},
			"0 events by 1 person today",
			"basecamp timeline --date <YYYY-MM-DD> --people 30",
		},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &progressTransport{}
			app, buf := newTestAppWithTransport(t, transport)
			app.Flags.Hints = true

			require.NoError(t, executeCommand(NewTimelineCmd(), app, tc.args...))

			require.Len(t, transport.queries, 1)
			assert.Equal(t, tc.projects, transport.queries[0]["project_ids[]"])
			assert.Equal(t, tc.people, transport.queries[0]["people_ids[]"])
			summary, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
			assert.Equal(t, tc.summary, summary)
			assert.Equal(t, tc.previous, breadcrumb)
		})
	}
}

func TestTimelineNextPageKeepsTheFilters(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &progressTransport{next: true})
	app.Flags.Hints = true

	require.NoError(t, executeCommand(NewTimelineCmd(), app, "--since", "2026-08-01", "--projects", "Marketing", "--people", "30", "--page", "1"))

	_, breadcrumb := summaryAndFirstBreadcrumb(t, buf)
	assert.Equal(t, "basecamp timeline --since 2026-08-01 --projects 10 --people 30 --page 2", breadcrumb)
}

// The wrapped flags must stay visible to the guard that refuses a piped "-".
func TestTimelineFiltersRefuseStdin(t *testing.T) {
	for _, flag := range []string{"--projects", "--people"} {
		transport := &progressTransport{}
		app, _ := newTestAppWithTransport(t, transport)
		cmd := NewTimelineCmd()
		InstallDashGuard(cmd)
		cmd.SetIn(strings.NewReader("10"))

		err := executeCommand(cmd, app, flag, "-")

		assert.ErrorContains(t, err, "does not read stdin", flag)
		assert.ErrorContains(t, err, flag)
		assert.Empty(t, transport.queries, flag)
	}
}

// A filter that matches nothing must not read the unfiltered feed.
func TestTimelineUnknownFilterReadsNothing(t *testing.T) {
	for _, args := range [][]string{{"--projects", "Nowhere"}, {"--people", "Nobody"}, {"--projects", "0"}, {"--people", "0"}} {
		transport := &progressTransport{}
		app, _ := newTestAppWithTransport(t, transport)

		require.Error(t, executeCommand(NewTimelineCmd(), app, args...), args)
		assert.Empty(t, transport.queries, args)
	}
}

func TestTimelineDateRefusals(t *testing.T) {
	for name, args := range map[string][]string{
		"not a date":   {"--date", "someday"},
		"blank":        {"--date", " "},
		"empty":        {"--date", ""},
		"empty for me": {"--date", "", "me"},
		"since empty":  {"--since", ""},
		"until empty":  {"--since", "2026-08-01", "--until", ""},
		"in future":    {"--date", "+2"},
		"for project":  {"--date", "2026-08-30", "--in", "123"},
		"for person":   {"--date", "2026-08-30", "me"},

		"since not a date":    {"--since", "someday"},
		"until not a date":    {"--since", "2026-08-01", "--until", "someday"},
		"until blank":         {"--since", "2026-08-01", "--until", " "},
		"since in future":     {"--since", "+2"},
		"until without since": {"--until", "2026-08-30"},
		"since after until":   {"--since", "2026-08-30", "--until", "2026-08-29"},
		"date with since":     {"--date", "2026-08-30", "--since", "2026-08-01"},
		"date with until":     {"--date", "2026-08-30", "--until", "2026-08-31"},
		"range for project":   {"--since", "2026-08-01", "--in", "123"},
		"range for person":    {"--since", "2026-08-01", "--person", "123"},
		"range for me":        {"--since", "2026-08-01", "me"},
		"negative page":       {"--page", "-1"},

		"projects empty":       {"--projects", ""},
		"projects with a gap":  {"--projects", "10,,20"},
		"people empty":         {"--people", ""},
		"projects empty first": {"--projects", "", "--projects", "10"},
		"projects empty last":  {"--projects", "10", "--projects", ""},
		"people empty last":    {"--people", "30", "--people", ""},
		"projects for project": {"--projects", "10", "--in", "123"},
		"people for person":    {"--people", "30", "--person", "123"},
		"people for me":        {"--people", "30", "me"},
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

// The feed's days are UTC, so today and yesterday are UTC's, whatever this
// machine's date. A date one day past UTC's today is already today on machines
// ahead of UTC, so it's read, not refused.
func TestTimelineDayIsUTC(t *testing.T) {
	for name, now := range map[string]time.Time{
		"machine a day behind": time.Date(2026, 10, 22, 20, 30, 0, 0, time.FixedZone("UTC-4", -4*60*60)),
		"machine a day ahead":  time.Date(2026, 10, 24, 0, 30, 0, 0, time.FixedZone("UTC+9", 9*60*60)),
	} {
		t.Run(name, func(t *testing.T) {
			for date, want := range map[string]string{
				"today":      "2026-10-23",
				"yesterday":  "2026-10-22",
				"2026-10-24": "2026-10-24",
			} {
				day, err := timelineDay("--date", date, now)
				require.NoError(t, err)
				assert.Equal(t, want, day.String(), date)
			}

			_, err := timelineDay("--date", "2026-10-25", now)
			assert.ErrorContains(t, err, "in the future")
		})
	}
}

func TestTimelineBreadcrumbsKeepTheProfileAndAccount(t *testing.T) {
	for name, args := range map[string][]string{
		"undated": nil,
		"dated":   {"--date", "2026-08-30"},
	} {
		t.Run(name, func(t *testing.T) {
			app, buf := newTestAppWithTransport(t, &progressTransport{})
			app.Flags.Hints = true
			app.Config.ActiveProfile = "work"
			app.Config.Sources = map[string]string{"account_id": string(config.SourceFlag)}

			require.NoError(t, executeCommand(NewTimelineCmd(), app, args...))

			var envelope struct {
				Breadcrumbs []struct {
					Cmd string `json:"cmd"`
				} `json:"breadcrumbs"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
			require.Len(t, envelope.Breadcrumbs, 3)
			for _, b := range envelope.Breadcrumbs {
				assert.True(t, strings.HasSuffix(b.Cmd, " --profile work --account 99999"), b.Cmd)
			}
		})
	}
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
