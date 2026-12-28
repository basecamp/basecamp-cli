package data

import (
	"context"
	"slices"
	"sync"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

// chatLinesDepth is how many lines a chat's first read gathers, and how far
// a poll reads back to rejoin the lines it holds before it starts over.
const chatLinesDepth = basecamp.DefaultCampfireLineLimit

// chatOlderPages bounds how many pages one scroll back reads past lines the
// view already holds before handing the rest to the next scroll.
const chatOlderPages = 5

// chatLinesPoller keeps a chat's newest lines current by reading its first
// page. Lines come newest first, paged by offset, so a new line shifts every
// page: reading only the first keeps a poll to one request (a 304 from the
// ETag cache when nothing changed) where walking a hundred lines took several.
//
// It keeps the lines it last returned itself rather than reading the pool,
// whose snapshot is emptied once its stale window passes and on Clear: the
// lines it held are still the place to merge into.
//
// window, when set, is how many of the newest lines it keeps. The River never
// reads back past a room's newest lines, so it keeps chatLinesDepth rather
// than all a first read gathers (four pages, up to 195 lines). Older still
// leads on from the last line read, past those let go; nothing reads it there.
type chatLinesPoller struct {
	mu     sync.Mutex
	held   ChatLinesResult
	window int
}

func (p *chatLinesPoller) poll(ctx context.Context, campfires *basecamp.CampfiresService, chatID int64) (ChatLinesResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	held := p.held.Lines
	if RereadsChatWindow(ctx) {
		held = nil
	}
	fresh, err := readNewestChatLines(ctx, campfires, chatID, held)
	if err != nil {
		return ChatLinesResult{}, err
	}
	merged, kept := OverlayChatLines(p.held, fresh)
	if kept > 0 && merged.Older != "" && len(merged.Lines) > len(p.held.Lines) {
		// Older still reads from where the held lines ended, and that point has
		// moved back one line for each line that arrived. Dropping as many of
		// the oldest keeps the window the same size and its end on that point.
		merged.Lines = merged.Lines[len(merged.Lines)-len(p.held.Lines):]
	}
	if p.window > 0 && len(merged.Lines) > p.window {
		merged.Lines = merged.Lines[len(merged.Lines)-p.window:]
	}
	// The pool hands what it returns to views, which change their lines in
	// place (an optimistic boost count); the next poll reads its own copy.
	p.held = merged
	p.held.Lines = slices.Clone(merged.Lines)
	return merged, nil
}

type chatWindowRereadKey struct{}

// RereadChatWindow marks a fetch of a chat's lines as a reread of its whole
// window, as its first read gathered it, rather than a poll of its first
// page: an edit, deletion or boost further back than that page shows only on
// a reread. A refresh asks for one; polls never do.
func RereadChatWindow(ctx context.Context) context.Context {
	return context.WithValue(ctx, chatWindowRereadKey{}, true)
}

// RereadsChatWindow reports whether ctx asks for a reread of the window.
func RereadsChatWindow(ctx context.Context) bool {
	reread, _ := ctx.Value(chatWindowRereadKey{}).(bool)
	return reread
}

// readNewestChatLines reads a chat's first page and, while that doesn't reach
// back to the newest held line, the pages after it, up to chatLinesDepth
// lines: that's the whole first read when nothing is held, and a fuller read
// when more than a page of lines arrived since the last. Every page it reads
// is the URL a walk of ListLines reads, so each keeps its ETag.
func readNewestChatLines(ctx context.Context, campfires *basecamp.CampfiresService, chatID int64, held []ChatLineInfo) (ChatLinesResult, error) {
	var newest int64
	if len(held) > 0 {
		newest = held[len(held)-1].ID
	}

	var lines []basecamp.CampfireLine
	var total int
	next := ""
	for {
		page, err := campfires.ListLinesPage(ctx, chatID, nil, next)
		if err != nil {
			return ChatLinesResult{}, err
		}
		if next == "" && page.TotalCount != nil {
			total = *page.TotalCount
		}
		lines = append(lines, page.Items...)
		next = page.Next

		reachesHeld := newest > 0 && len(lines) > 0 && lines[len(lines)-1].ID <= newest
		if next == "" || reachesHeld || len(lines) >= chatLinesDepth {
			break
		}
	}
	return ChatLinesResult{Lines: ChatLinesNewestLast(lines), TotalCount: total, Older: next}, nil
}

// OverlayChatLines lays fresh, the newest lines of a chat, over held, the
// lines read before, both oldest first. fresh is the truth for every line
// from its oldest on: a line held in that range is replaced by fresh's copy,
// or dropped when fresh has none, which is how edits and deletions arrive.
// Held lines older than that are kept when fresh reaches back to them, and
// then Older stays held's; otherwise fresh stands alone, with its own Older.
// It reports how many held lines it kept.
func OverlayChatLines(held, fresh ChatLinesResult) (ChatLinesResult, int) {
	if len(fresh.Lines) == 0 || fresh.Older == "" || len(held.Lines) == 0 {
		return fresh, 0
	}
	oldest := fresh.Lines[0].ID
	if oldest > held.Lines[len(held.Lines)-1].ID {
		return fresh, 0
	}

	kept := 0
	for kept < len(held.Lines) && held.Lines[kept].ID < oldest {
		kept++
	}
	if kept == 0 {
		return fresh, 0
	}

	lines := make([]ChatLineInfo, 0, kept+len(fresh.Lines))
	lines = append(lines, held.Lines[:kept]...)
	lines = append(lines, fresh.Lines...)
	return ChatLinesResult{Lines: lines, TotalCount: fresh.TotalCount, Older: held.Older}, kept
}

// ReadOlderChatLines reads the lines before the oldest the view holds,
// starting from the continuation from. The pages have moved back by however
// many lines arrived since from was read, so a page can repeat lines already
// held: those are skipped, and a page of nothing else leads to the next, for
// up to chatOlderPages. It returns the lines found, oldest first, and the
// continuation to read from next, empty once the chat's first line is read.
func ReadOlderChatLines(ctx context.Context, campfires *basecamp.CampfiresService, chatID int64, from string, before int64) ([]ChatLineInfo, string, error) {
	var older []basecamp.CampfireLine
	next := from
	for range chatOlderPages {
		page, err := campfires.ListLinesPage(ctx, chatID, nil, next)
		if err != nil {
			return nil, "", err
		}
		for _, line := range page.Items {
			if before == 0 || line.ID < before {
				older = append(older, line)
			}
		}
		next = page.Next
		if len(older) > 0 || next == "" {
			break
		}
	}
	return ChatLinesNewestLast(older), next, nil
}

// ChatLinesNewestLast converts lines as the API lists them, newest first, to
// ChatLineInfo in the order the views show them, oldest first.
func ChatLinesNewestLast(lines []basecamp.CampfireLine) []ChatLineInfo {
	infos := mapChatLines(lines)
	for i, j := 0, len(infos)-1; i < j; i, j = i+1, j-1 {
		infos[i], infos[j] = infos[j], infos[i]
	}
	return infos
}
