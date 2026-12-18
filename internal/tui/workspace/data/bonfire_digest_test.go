package data

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bonfireLinesTransport serves a chat's lines 25 to a page, newest first, with
// a Link to the next page as Basecamp does, and counts the requests.
type bonfireLinesTransport struct {
	requests atomic.Int32
}

func (m *bonfireLinesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	m.requests.Add(1)
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	header.Set("X-Total-Count", "250")

	page := 1
	if p := req.URL.Query().Get("page"); p != "" {
		_, _ = fmt.Sscanf(p, "%d", &page)
	}
	header.Set("Link", fmt.Sprintf("<https://3.basecampapi.com/99999/chats/700/lines.json?page=%d>; rel=\"next\"", page+1))

	lines := make([]string, 0, 25)
	for i := range 25 {
		id := 250 - (page-1)*25 - i
		lines = append(lines, fmt.Sprintf(`{"id":%d,"content":"line %d","creator":{"name":"Jason Fried"},"created_at":"2026-10-19T15:45:00Z"}`, id, id))
	}
	body := "[" + strings.Join(lines, ",") + "]"
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: header, Request: req}, nil
}

func TestFetchRoomDigestReadsOnlyTheLatestLine(t *testing.T) {
	transport := &bonfireLinesTransport{}
	sdk := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, hubCheckinsTestTokenProvider{},
		basecamp.WithTransport(transport),
		basecamp.WithMaxRetries(1),
	)
	room := BonfireRoomConfig{RoomID: RoomID{AccountID: "99999", ProjectID: 1, ChatID: 700}, RoomName: "Campfire"}

	entry := fetchRoomDigest(context.Background(), sdk.ForAccount("99999"), room)

	assert.Equal(t, int32(1), transport.requests.Load(), "one request per room, not a walk of a hundred lines")
	assert.Equal(t, "line 250", entry.LastMessage)
	assert.Equal(t, "Jason Fried", entry.LastAuthor)
	assert.Equal(t, "Campfire", entry.RoomName)
	assert.NotZero(t, entry.LastAtTS)
}

func TestFetchRoomDigestWithoutClient(t *testing.T) {
	room := BonfireRoomConfig{RoomID: RoomID{AccountID: "99999", ChatID: 700}, RoomName: "Campfire"}

	entry := fetchRoomDigest(context.Background(), nil, room)

	assert.Equal(t, room.RoomID, entry.RoomID)
	require.Empty(t, entry.LastMessage)
}
