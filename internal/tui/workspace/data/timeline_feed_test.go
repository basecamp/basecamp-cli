package data

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// activityDaysTransport serves progress.json the way bc3 does: one UTC day per
// request, the one `date` names.
type activityDaysTransport struct {
	days  map[string][]int64
	fails string // the date whose request is refused
	asked []string
}

func (m *activityDaysTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	if req.URL.Path != "/99999/reports/progress.json" {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`)), Header: header, Request: req}, nil
	}
	date := req.URL.Query().Get("date")
	m.asked = append(m.asked, date)
	if m.fails != "" && date == m.fails {
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(`{}`)), Header: header, Request: req}, nil
	}
	events := make([]string, 0, len(m.days[date]))
	for _, id := range m.days[date] {
		events = append(events, `{"id":`+strconv.FormatInt(id, 10)+`,"created_at":"`+date+`T12:00:00Z","kind":"todo_created","action":"created","target":"Todo","title":"x"}`)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[" + strings.Join(events, ",") + "]")), Header: header, Request: req}, nil
}

func fetchActivityDays(t *testing.T, transport *activityDaysTransport) []int64 {
	t.Helper()
	return fetchActivityDaysAt(t, transport, time.Date(2026, 10, 23, 0, 30, 0, 0, time.UTC))
}

func fetchActivityDaysAt(t *testing.T, transport *activityDaysTransport, now time.Time) []int64 {
	t.Helper()
	ids, err := tryActivityDaysAt(t, transport, now)
	require.NoError(t, err)
	return ids
}

func tryActivityDaysAt(t *testing.T, transport *activityDaysTransport, now time.Time) ([]int64, error) {
	t.Helper()
	originalNow := hubNow
	hubNow = func() time.Time { return now }
	t.Cleanup(func() { hubNow = originalNow })

	sdk := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, hubCheckinsTestTokenProvider{},
		basecamp.WithTransport(transport),
		basecamp.WithMaxRetries(1),
	)
	events, err := fetchTimelineEvents(context.Background(), sdk.ForAccount("99999"), AccountInfo{ID: "99999", Name: "Acme"})
	ids := make([]int64, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.ID)
	}
	return ids, err
}

func TestFetchTimelineEventsReachesPastMidnight(t *testing.T) {
	transport := &activityDaysTransport{days: map[string][]int64{
		"2026-10-23": {1},
		"2026-10-22": {2, 3},
		"2026-10-20": {4},
	}}

	assert.Equal(t, []int64{1, 2, 3, 4}, fetchActivityDays(t, transport))
}

func TestFetchTimelineEventsStopsOnceTheFeedIsFull(t *testing.T) {
	today := make([]int64, timelineFeedSize)
	for i := range today {
		today[i] = int64(i + 1)
	}
	transport := &activityDaysTransport{days: map[string][]int64{
		"2026-10-23": today,
		"2026-10-22": {1000},
	}}

	assert.Len(t, fetchActivityDays(t, transport), timelineFeedSize)
	assert.Equal(t, []string{"2026-10-23"}, transport.asked)
}

func TestFetchTimelineEventsStopsAtTheLookback(t *testing.T) {
	transport := &activityDaysTransport{days: map[string][]int64{
		"2026-10-16": {1},
	}}

	assert.Empty(t, fetchActivityDays(t, transport))
	assert.Equal(t, []string{"2026-10-23", "2026-10-22", "2026-10-21", "2026-10-20", "2026-10-19", "2026-10-18", "2026-10-17"}, transport.asked)
}

// The feed's days are UTC, so the week read is the same wherever this machine
// is, even when its own date is a day ahead or behind.
func TestFetchTimelineEventsReadsTheSameDaysInAnyTimeZone(t *testing.T) {
	for name, now := range map[string]time.Time{
		"a day ahead":  time.Date(2026, 10, 24, 0, 30, 0, 0, time.FixedZone("UTC+9", 9*60*60)),
		"a day behind": time.Date(2026, 10, 22, 20, 30, 0, 0, time.FixedZone("UTC-4", -4*60*60)),
	} {
		t.Run(name, func(t *testing.T) {
			transport := &activityDaysTransport{days: map[string][]int64{
				"2026-10-23": {1},
				"2026-10-17": {2},
			}}

			assert.Equal(t, []int64{1, 2}, fetchActivityDaysAt(t, transport, now))
			assert.Equal(t, []string{"2026-10-23", "2026-10-22", "2026-10-21", "2026-10-20", "2026-10-19", "2026-10-18", "2026-10-17"}, transport.asked)
		})
	}
}

func TestFetchTimelineEventsKeepsTheDaysReadBeforeAFailure(t *testing.T) {
	transport := &activityDaysTransport{fails: "2026-10-21", days: map[string][]int64{
		"2026-10-23": {1},
		"2026-10-22": {2},
		"2026-10-20": {3},
	}}

	assert.Equal(t, []int64{1, 2}, fetchActivityDays(t, transport))
	assert.Equal(t, []string{"2026-10-23", "2026-10-22", "2026-10-21"}, transport.asked)
}

func TestFetchTimelineEventsReportsAFailureWithNothingRead(t *testing.T) {
	transport := &activityDaysTransport{fails: "2026-10-22"}

	_, err := tryActivityDaysAt(t, transport, time.Date(2026, 10, 23, 0, 30, 0, 0, time.UTC))

	assert.Error(t, err)
}

func fetchHubTimeline(t *testing.T, transport http.RoundTripper, accounts ...string) Snapshot[[]TimelineEventInfo] {
	t.Helper()
	originalNow := hubNow
	hubNow = func() time.Time { return time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { hubNow = originalNow })

	ms := NewMultiStore(basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, hubCheckinsTestTokenProvider{},
		basecamp.WithTransport(transport),
		basecamp.WithMaxRetries(1),
	))
	infos := make([]AccountInfo, 0, len(accounts))
	for _, id := range accounts {
		infos = append(infos, AccountInfo{ID: id, Name: id})
	}
	ms.SetAccountsForTest(infos)
	pool := NewHub(ms, "").Timeline()
	pool.Fetch(context.Background())()
	return pool.Get()
}

func TestHubTimelineReportsAFailureWhenNoAccountHasEvents(t *testing.T) {
	snap := fetchHubTimeline(t, &activityDaysTransport{fails: "2026-10-22"}, "99999")

	assert.Error(t, snap.Err)
}

func TestHubTimelineKeepsTheAccountsThatLoaded(t *testing.T) {
	// The transport serves account 99999 only; 11111 gets a 404.
	transport := &activityDaysTransport{days: map[string][]int64{"2026-10-23": {1}}}

	snap := fetchHubTimeline(t, transport, "11111", "99999")

	require.NoError(t, snap.Err)
	require.Len(t, snap.Data, 1)
	assert.Equal(t, int64(1), snap.Data[0].ID)
}
