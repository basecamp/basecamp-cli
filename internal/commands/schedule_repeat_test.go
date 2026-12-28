package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// mockScheduleRepeatTransport answers as someone in Chicago, and echoes the
// recurrence it was sent unless drop is set.
type mockScheduleRepeatTransport struct {
	mockScheduleCreateTransport
	drop         bool
	profileReads int
}

func (tr *mockScheduleRepeatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/my/profile.json") {
		tr.profileReads++
		return repeatResponse(200, `{"id": 1, "name": "Ann", "time_zone": "America/Chicago"}`), nil
	}
	resp, err := tr.mockScheduleCreateTransport.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || tr.drop {
		return resp, err
	}
	resp.Body.Close()
	return repeatResponse(201, `{"id": 999, "summary": "Event", "starts_at": "2027-06-05T01:00:00Z", "ends_at": "2027-06-05T02:00:00Z",
		"recurrence_schedule": {"frequency": "every_week", "days": [5], "hour": 20, "minute": 0, "start_date": "2027-06-04", "duration": 3600}}`), nil
}

func repeatResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}
}

func TestScheduleCreateRepeat(t *testing.T) {
	// 01:00 UTC on Saturday June 5 is still Friday in Chicago.
	timed := []string{"--starts-at", "2027-06-05T01:00:00Z", "--ends-at", "2027-06-05T02:00:00Z"}
	allDay := []string{"--all-day", "--starts-at", "2027-06-04", "--ends-at", "2027-06-04"}

	for _, tc := range []struct {
		name         string
		times        []string
		flags        []string
		recurrence   map[string]any
		until        any
		timeZone     any
		profileReads int
	}{
		{name: "no repeat", times: timed},
		{name: "profile time zone", times: timed, flags: []string{"--repeat", "every friday"}, recurrence: map[string]any{"frequency": "every_week"}, timeZone: "America/Chicago", profileReads: 1},
		{name: "named time zone", times: timed, flags: []string{"--repeat", "every saturday", "--time-zone", "Asia/Tokyo"}, recurrence: map[string]any{"frequency": "every_week"}, timeZone: "Asia/Tokyo"},
		{name: "until", times: timed, flags: []string{"--repeat", "every 3 weeks", "--repeat-until", "2027-12-31"}, recurrence: map[string]any{"frequency": "custom_week", "week_interval": float64(3)}, until: "2027-12-31", timeZone: "America/Chicago", profileReads: 1},
		{name: "all-day", times: allDay, flags: []string{"--repeat", "every year"}, recurrence: map[string]any{"frequency": "every_year"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &mockScheduleRepeatTransport{}
			app, out := newTestAppWithTransport(t, tr)
			args := append([]string{"create", "Event"}, append(tc.times, tc.flags...)...)
			require.NoError(t, executeRecordingCommand(NewScheduleCmd(), app, args...))

			var body map[string]any
			require.NoError(t, json.Unmarshal(tr.capturedBody, &body))
			for key, expected := range map[string]any{"recurs_until": tc.until, "time_zone_name": tc.timeZone} {
				if expected == nil {
					assert.NotContains(t, body, key)
				} else {
					assert.Equal(t, expected, body[key])
				}
			}
			if tc.recurrence == nil {
				assert.NotContains(t, body, "recurrence_schedule")
			} else {
				assert.Equal(t, tc.recurrence, body["recurrence_schedule"])
				assert.Contains(t, out.String(), "Created repeating schedule entry #999")
			}
			assert.Equal(t, tc.profileReads, tr.profileReads)
		})
	}
}

func TestScheduleCreateRepeatRefusals(t *testing.T) {
	timed := []string{"--starts-at", "2027-06-05T01:00:00Z", "--ends-at", "2027-06-05T02:00:00Z"}
	bare := []string{"--starts-at", "2027-06-04", "--ends-at", "2027-06-04"}

	for _, tc := range []struct {
		name  string
		times []string
		flags []string
		want  string
	}{
		{"until alone", timed, []string{"--repeat-until", "2027-12-31"}, "--repeat-until needs --repeat"},
		{"time zone alone", timed, []string{"--time-zone", "Asia/Tokyo"}, "--time-zone needs --repeat"},
		{"bad until", timed, []string{"--repeat", "every week", "--repeat-until", "whenever"}, "Invalid --repeat-until"},
		{"until on the first date", timed, []string{"--repeat", "every week", "--repeat-until", "2027-06-04"}, "It wouldn't repeat"},
		{"bad time zone", timed, []string{"--repeat", "every week", "--time-zone", "Mars/Olympus"}, "Invalid --time-zone"},
		{"empty time zone", timed, []string{"--repeat", "every week", "--time-zone", ""}, "Invalid --time-zone"},
		{"time zone on all-day", bare, []string{"--all-day", "--repeat", "every week", "--time-zone", "Asia/Tokyo"}, "applies to timed events"},
		{"dates without all-day", bare, []string{"--repeat", "every week"}, "needs --all-day"},
		{"empty repeat", timed, []string{"--repeat", ""}, "Can't read --repeat"},
		{"day of another zone", timed, []string{"--repeat", "every saturday"}, "starts on Friday, 2027-06-04"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &mockScheduleRepeatTransport{}
			app, _ := newTestAppWithTransport(t, tr)
			err := executeRecordingCommand(NewScheduleCmd(), app, append([]string{"create", "Event"}, append(tc.times, tc.flags...)...)...)
			var usage *output.Error
			require.ErrorAs(t, err, &usage)
			assert.Equal(t, output.CodeUsage, usage.Code)
			assert.Contains(t, usage.Message, tc.want)
			assert.Empty(t, tr.capturedBody, "nothing is created")
		})
	}
}

func TestScheduleCreateSaysWhenRepeatWasDropped(t *testing.T) {
	tr := &mockScheduleRepeatTransport{drop: true}
	app, out := newTestAppWithTransport(t, tr)
	require.NoError(t, executeRecordingCommand(NewScheduleCmd(), app, "create", "Event",
		"--starts-at", "2027-06-05T01:00:00Z", "--ends-at", "2027-06-05T02:00:00Z", "--repeat", "every week"))
	assert.Contains(t, out.String(), "doesn't repeat")
	assert.NotContains(t, out.String(), "Created repeating")
}
