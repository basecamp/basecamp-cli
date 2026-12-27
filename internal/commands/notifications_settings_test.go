package commands

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	notificationSettingsPath = "/99999/my/notifications.json"
	notificationSnoozePath   = "/99999/my/notifications/snooze.json"
)

func notificationSettingsRoute(method, path, body string) stubRoute {
	return stubRoute{method: method, path: path, status: http.StatusOK, body: body}
}

type notificationSettingsEnvelope struct {
	Data struct {
		State          string  `json:"state"`
		SortPingsFirst bool    `json:"sort_pings_first"`
		RefreshAt      *string `json:"refresh_at"`
	} `json:"data"`
	Summary string `json:"summary"`
}

func decodeNotificationSettings(t *testing.T, raw []byte) notificationSettingsEnvelope {
	t.Helper()
	var envelope notificationSettingsEnvelope
	require.NoError(t, json.Unmarshal(raw, &envelope))
	return envelope
}

func TestNotificationsSettingsReads(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, notificationSettingsRoute(http.MethodGet, notificationSettingsPath,
		`{"state":"on","hide_badge_counts":false,"sort_pings_first":true}`))

	require.NoError(t, executeRecordingCommand(NewNotificationsCmd(), app, "settings"))

	call := transport.last(t)
	assert.Equal(t, http.MethodGet, call.Method)
	assert.Equal(t, notificationSettingsPath, call.Path)

	envelope := decodeNotificationSettings(t, out.Bytes())
	assert.Equal(t, "on", envelope.Data.State)
	assert.Equal(t, "Notifications are on; Pings come first", envelope.Summary)
}

// --pings-first=false is a change too: the flag being set, not its value,
// decides between the read and the write.
func TestNotificationsSettingsPingsFirstWrites(t *testing.T) {
	for _, tc := range []struct {
		arg  string
		want bool
	}{
		{"--pings-first", true},
		{"--pings-first=false", false},
	} {
		t.Run(tc.arg, func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t, notificationSettingsRoute(http.MethodPut, notificationSettingsPath,
				`{"state":"on","hide_badge_counts":false,"sort_pings_first":false}`))

			require.NoError(t, executeRecordingCommand(NewNotificationsCmd(), app, "settings", tc.arg))

			call := transport.last(t)
			assert.Equal(t, http.MethodPut, call.Method)
			assert.Equal(t, notificationSettingsPath, call.Path)
			var body map[string]any
			require.NoError(t, json.Unmarshal([]byte(call.Body), &body))
			assert.Equal(t, tc.want, body["sort_pings_first"])
		})
	}
}

func TestNotificationsOnPosts(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, notificationSettingsRoute(http.MethodPost, notificationSettingsPath,
		`{"state":"off_by_schedule","hide_badge_counts":false,"sort_pings_first":false,"refresh_in":60,"refresh_at":"2026-12-17T09:00:00Z"}`))

	require.NoError(t, executeRecordingCommand(NewNotificationsCmd(), app, "on"))

	call := transport.last(t)
	assert.Equal(t, http.MethodPost, call.Method)
	assert.Equal(t, notificationSettingsPath, call.Path)

	// On answers the state that holds, which is not always "on".
	envelope := decodeNotificationSettings(t, out.Bytes())
	assert.Equal(t, "off_by_schedule", envelope.Data.State)
	assert.Equal(t, "Notifications are off outside your scheduled hours until 2026-12-17T09:00:00Z", envelope.Summary)
}

func TestNotificationsOffDeletes(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, notificationSettingsRoute(http.MethodDelete, notificationSettingsPath,
		`{"state":"off_by_choice","hide_badge_counts":false,"sort_pings_first":false}`))

	require.NoError(t, executeRecordingCommand(NewNotificationsCmd(), app, "off"))

	call := transport.last(t)
	assert.Equal(t, http.MethodDelete, call.Method)
	assert.Equal(t, notificationSettingsPath, call.Path)
	assert.Equal(t, "Notifications are off", decodeNotificationSettings(t, out.Bytes()).Summary)
}

func TestNotificationsSnoozeSendsSeconds(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, notificationSettingsRoute(http.MethodPut, notificationSnoozePath,
		`{"state":"snoozed","hide_badge_counts":false,"sort_pings_first":false,"refresh_in":5400,"refresh_at":"2026-12-17T09:00:00Z"}`))

	require.NoError(t, executeRecordingCommand(NewNotificationsCmd(), app, "snooze", "1h30m"))

	call := transport.last(t)
	assert.Equal(t, http.MethodPut, call.Method)
	assert.Equal(t, notificationSnoozePath, call.Path)
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(call.Body), &body))
	assert.InDelta(t, 5400, body["duration"], 0)
	assert.Equal(t, "Notifications are snoozed until 2026-12-17T09:00:00Z", decodeNotificationSettings(t, out.Bytes()).Summary)
}

// Zero or less would end a snooze rather than start one, so the command
// refuses it before any request.
func TestNotificationsSnoozeRejectsBadDurations(t *testing.T) {
	for _, arg := range []string{"0s", "-5m", "soon", "1000000h"} {
		t.Run(arg, func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t)

			// "--" so a negative duration reaches the command rather than flag parsing.
			err := executeRecordingCommand(NewNotificationsCmd(), app, "snooze", "--", arg)
			requireBookmarksUsageError(t, err)
			assert.Empty(t, transport.recorded())
		})
	}
}

func TestSnoozeSecondsRoundsUp(t *testing.T) {
	seconds, err := snoozeSeconds("1500ms")
	require.NoError(t, err)
	assert.Equal(t, int32(2), seconds)
}
