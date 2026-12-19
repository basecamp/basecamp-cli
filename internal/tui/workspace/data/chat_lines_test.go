package data

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chatServer serves a chat's lines as Basecamp does: newest first, by offset,
// in pages that grow (15, 30, 50, then 100), with a Link to the next page, an
// X-Total-Count, and one ETag for every page that changes with any line, so a
// new line changes every page. It answers a matching If-None-Match with 304.
type chatServer struct {
	mu       sync.Mutex
	ids      []int64 // oldest first
	content  map[int64]string
	version  int
	requests []string // the URL of each request
	notMod   int
}

var chatServerPageSizes = []int{15, 30, 50, 100}

func newChatServer(count int) *chatServer {
	s := &chatServer{content: map[int64]string{}}
	s.add(count)
	return s
}

func (s *chatServer) add(count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last int64
	if len(s.ids) > 0 {
		last = s.ids[len(s.ids)-1]
	}
	for i := range count {
		id := last + int64(i) + 1
		s.ids = append(s.ids, id)
		s.content[id] = fmt.Sprintf("line %d", id)
	}
	s.version++
}

func (s *chatServer) edit(id int64, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.content[id] = content
	s.version++
}

func (s *chatServer) remove(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, held := range s.ids {
		if held == id {
			s.ids = append(s.ids[:i], s.ids[i+1:]...)
			break
		}
	}
	s.version++
}

func (s *chatServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *chatServer) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
	s.notMod = 0
}

func (s *chatServer) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req.URL.String())

	page := 1
	if p := req.URL.Query().Get("page"); p != "" {
		page, _ = strconv.Atoi(p)
	}
	start, size := 0, 0
	for i := 1; i <= page; i++ {
		start += size
		size = chatServerPageSizes[min(i, len(chatServerPageSizes))-1]
	}

	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	header.Set("X-Total-Count", strconv.Itoa(len(s.ids)))
	etag := fmt.Sprintf("\"v%d\"", s.version)
	header.Set("ETag", etag)
	if start+size < len(s.ids) {
		header.Set("Link", fmt.Sprintf("<https://3.basecampapi.com/99999/chats/700/lines.json?page=%d>; rel=\"next\"", page+1))
	}
	if req.Header.Get("If-None-Match") == etag {
		s.notMod++
		return &http.Response{StatusCode: http.StatusNotModified, Body: io.NopCloser(strings.NewReader("")), Header: header, Request: req}, nil
	}

	lines := []string{}
	for offset := start; offset < start+size && offset < len(s.ids); offset++ {
		id := s.ids[len(s.ids)-1-offset]
		lines = append(lines, fmt.Sprintf(`{"id":%d,"content":%q,"creator":{"name":"Jason Fried"},"created_at":"2026-10-19T15:45:00Z"}`, id, s.content[id]))
	}
	body := "[" + strings.Join(lines, ",") + "]"
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: header, Request: req}, nil
}

func chatServerCampfires(t *testing.T, s *chatServer, cfg *basecamp.Config) *basecamp.CampfiresService {
	t.Helper()
	if cfg == nil {
		cfg = &basecamp.Config{}
	}
	cfg.BaseURL = "https://3.basecampapi.com"
	sdk := basecamp.NewClient(cfg, hubCheckinsTestTokenProvider{},
		basecamp.WithTransport(s),
		basecamp.WithMaxRetries(1),
	)
	return sdk.ForAccount("99999").Campfires()
}

func lineIDs(lines []ChatLineInfo) []int64 {
	ids := make([]int64, 0, len(lines))
	for _, line := range lines {
		ids = append(ids, line.ID)
	}
	return ids
}

func idRange(from, to int64) []int64 {
	ids := make([]int64, 0, to-from+1)
	for id := from; id <= to; id++ {
		ids = append(ids, id)
	}
	return ids
}

func TestChatLinesPollReadsOneRequest(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()

	// Before: every poll walked the default hundred lines.
	_, err := campfires.ListLines(ctx, 700, nil)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count(), "a walk of a hundred lines")

	poller := &chatLinesPoller{}
	server.reset()
	first, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count(), "the first read still gathers a hundred lines")
	assert.Equal(t, idRange(56, 250), lineIDs(first.Lines))
	assert.Equal(t, 250, first.TotalCount)
	require.NotEmpty(t, first.Older)

	// After: a poll reads the first page, the URL the walk began with.
	server.add(1)
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	require.Equal(t, 1, server.count(), "a poll reads only the first page")
	assert.Equal(t, "https://3.basecampapi.com/99999/chats/700/lines.json", server.requests[0])
	assert.Equal(t, idRange(57, 251), lineIDs(polled.Lines), "the new line is last; the window keeps its size")
	assert.Equal(t, 251, polled.TotalCount)
	assert.Equal(t, first.Older, polled.Older)

	server.reset()
	_, err = poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count())
}

func TestChatLinesRereadTakesChangesPastTheFirstPage(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}
	_, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count())

	// Further back than the first page's 15 lines.
	server.edit(150, "edited")
	server.remove(120)
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count(), "a poll reads only the first page")
	assert.Contains(t, lineIDs(polled.Lines), int64(120))
	assert.Equal(t, "line 150", chatLineBody(polled.Lines, 150))

	server.reset()
	reread, err := poller.poll(RereadChatWindow(ctx), campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count(), "a reread reads the window as the first read did")
	assert.NotContains(t, lineIDs(reread.Lines), int64(120))
	assert.Equal(t, "edited", chatLineBody(reread.Lines, 150))
	assert.Len(t, reread.Lines, 195)
	assert.Equal(t, int64(55), reread.Lines[0].ID, "the window reaches back one line past the deletion")
	assertAscendingUnique(t, reread.Lines)

	server.add(1)
	server.reset()
	polled, err = poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count(), "polls after a reread read the first page again")
	assert.Equal(t, int64(251), polled.Lines[len(polled.Lines)-1].ID)
	assert.Equal(t, "edited", chatLineBody(polled.Lines, 150))
	assert.Len(t, polled.Lines, 195)
}

func TestChatLinesPollKeepsTheRiversWindow(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{window: chatLinesDepth}

	first, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count())
	assert.Equal(t, idRange(151, 250), lineIDs(first.Lines), "the newest hundred of the 195 read")

	server.add(5)
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count())
	assert.Equal(t, idRange(156, 255), lineIDs(polled.Lines))

	server.add(20) // more than the first page's 15
	server.reset()
	polled, err = poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 2, server.count())
	assert.Equal(t, idRange(176, 275), lineIDs(polled.Lines))

	server.add(300)
	server.reset()
	polled, err = poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count(), "too far behind: a full read, as the first")
	assert.Equal(t, idRange(476, 575), lineIDs(polled.Lines))
}

func TestHubKeepsAHundredLinesOnlyForTheRiver(t *testing.T) {
	server := newChatServer(250)
	sdk := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, hubCheckinsTestTokenProvider{},
		basecamp.WithTransport(server),
		basecamp.WithMaxRetries(1),
	)
	h := NewHub(NewMultiStore(sdk), "")
	h.EnsureAccount("99999")
	ctx := context.Background()

	river := h.BonfireLines(RoomID{AccountID: "99999", ProjectID: 42, ChatID: 700})
	river.Fetch(ctx)()
	assert.Len(t, river.Get().Data.Lines, 100)

	chat := h.ChatLines(42, 700)
	chat.Fetch(ctx)()
	assert.Len(t, chat.Get().Data.Lines, 195, "the chat view keeps all its first read gathers")
}

func chatLineBody(lines []ChatLineInfo, id int64) string {
	for _, line := range lines {
		if line.ID == id {
			return line.Body
		}
	}
	return ""
}

func TestChatLinesPollKeepsItsOwnCopy(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}
	first, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	// A view boosting a line changes the slice it was given.
	first.Lines[0].BoostsSummary.Count = 99
	first.Lines[len(first.Lines)-1].Body = "changed"

	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Zero(t, polled.Lines[0].BoostsSummary.Count)
	assert.Equal(t, "line 250", polled.Lines[len(polled.Lines)-1].Body)
}

func TestChatLinesPollTakesEditsAndDeletesOnTheFirstPage(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}
	_, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	server.edit(248, "edited")
	server.remove(245)
	server.add(2)
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count())

	ids := lineIDs(polled.Lines)
	assert.NotContains(t, ids, int64(245))
	assert.Equal(t, []int64{246, 247, 248, 249, 250, 251, 252}, ids[len(ids)-7:])
	for _, line := range polled.Lines {
		if line.ID == 248 {
			assert.Equal(t, "edited", line.Body)
		}
	}
	assertAscendingUnique(t, polled.Lines)
}

func TestChatLinesPollReadsOnWhenMoreThanAPageArrived(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}
	first, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	server.add(20) // more than the first page's 15
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 2, server.count(), "the first page and the next, which reaches the lines held")
	assert.Equal(t, idRange(76, 270), lineIDs(polled.Lines), "no gap and no repeats")
	assert.Equal(t, first.Older, polled.Older)
}

func TestChatLinesPollStartsOverWhenTooFarBehind(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}
	_, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	server.add(300)
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 4, server.count(), "a full read, as the first")
	assert.Equal(t, idRange(356, 550), lineIDs(polled.Lines), "only the newest lines: the held ones no longer join them")
	older, _, err := ReadOlderChatLines(ctx, campfires, 700, polled.Older, polled.Lines[0].ID)
	require.NoError(t, err)
	assert.Equal(t, int64(355), older[len(older)-1].ID, "Older leads on from the new lines")
}

func TestChatLinesPollOfAChatOnOnePage(t *testing.T) {
	server := newChatServer(10)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}

	first, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count())
	assert.Equal(t, idRange(1, 10), lineIDs(first.Lines))
	assert.Empty(t, first.Older)

	server.remove(3)
	server.add(1)
	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count())
	assert.Equal(t, []int64{1, 2, 4, 5, 6, 7, 8, 9, 10, 11}, lineIDs(polled.Lines))
	assert.Empty(t, polled.Older)
}

func TestChatLinesPollKeepsTheETagCache(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, &basecamp.Config{CacheEnabled: true, CacheDir: t.TempDir()})
	ctx := context.Background()
	poller := &chatLinesPoller{}
	first, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	server.reset()
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 1, server.count())
	assert.Equal(t, 1, server.notMod, "an unchanged chat answers the poll with 304")
	assert.Equal(t, lineIDs(first.Lines), lineIDs(polled.Lines))
	assert.Equal(t, 250, polled.TotalCount)

	server.add(1)
	server.reset()
	polled, err = poller.poll(ctx, campfires, 700)
	require.NoError(t, err)
	assert.Equal(t, 0, server.notMod)
	assert.Equal(t, int64(251), polled.Lines[len(polled.Lines)-1].ID)
}

func TestReadOlderChatLinesAfterLinesArrived(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)
	ctx := context.Background()
	poller := &chatLinesPoller{}
	_, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	// Lines arriving move every page back; the continuation now starts on
	// lines already held.
	server.add(10)
	polled, err := poller.poll(ctx, campfires, 700)
	require.NoError(t, err)

	older, next, err := ReadOlderChatLines(ctx, campfires, 700, polled.Older, polled.Lines[0].ID)
	require.NoError(t, err)
	assert.Equal(t, idRange(1, polled.Lines[0].ID-1), lineIDs(older), "lines just before those held, none repeated")
	assert.Empty(t, next)
}

func TestReadOlderChatLinesSkipsPagesAlreadyHeld(t *testing.T) {
	server := newChatServer(250)
	campfires := chatServerCampfires(t, server, nil)

	older, next, err := ReadOlderChatLines(context.Background(), campfires, 700,
		"https://3.basecampapi.com/99999/chats/700/lines.json?page=2", 100)
	require.NoError(t, err)
	assert.Equal(t, 3, server.count(), "pages 2 and 3 hold nothing older; page 4 does")
	assert.Equal(t, idRange(56, 99), lineIDs(older))
	assert.Equal(t, "https://3.basecampapi.com/99999/chats/700/lines.json?page=5", next)
}

func TestOverlayChatLines(t *testing.T) {
	lines := func(ids ...int64) []ChatLineInfo {
		out := make([]ChatLineInfo, 0, len(ids))
		for _, id := range ids {
			out = append(out, ChatLineInfo{ID: id})
		}
		return out
	}
	held := ChatLinesResult{Lines: lines(1, 2, 3, 4, 5), Older: "held"}

	merged, kept := OverlayChatLines(held, ChatLinesResult{Lines: lines(4, 6), Older: "fresh"})
	assert.Equal(t, []int64{1, 2, 3, 4, 6}, lineIDs(merged.Lines), "5 was deleted")
	assert.Equal(t, "held", merged.Older)
	assert.Equal(t, 3, kept)

	merged, kept = OverlayChatLines(held, ChatLinesResult{Lines: lines(7, 8), Older: "fresh"})
	assert.Equal(t, []int64{7, 8}, lineIDs(merged.Lines), "a gap: the held lines don't join")
	assert.Equal(t, "fresh", merged.Older)
	assert.Zero(t, kept)

	merged, _ = OverlayChatLines(held, ChatLinesResult{Lines: lines(2, 3)})
	assert.Equal(t, []int64{2, 3}, lineIDs(merged.Lines), "fresh with no Older is the whole chat")
	assert.Empty(t, merged.Older)
}

func assertAscendingUnique(t *testing.T, lines []ChatLineInfo) {
	t.Helper()
	for i := 1; i < len(lines); i++ {
		require.Less(t, lines[i-1].ID, lines[i].ID)
	}
}
