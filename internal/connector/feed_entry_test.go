package connector

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/eventfeed"
)

// historyFeed answers since= the way Basecamp's feed does: a page of the
// events after an id, in id order, reading at most a window of the account's
// events at a time, with a next link while more is left, and a 410 below the
// epoch. hidden events are ones the agent cannot see: they fill a window and
// are never served.
type historyFeed struct {
	events []eventfeed.Event
	hidden map[int64]bool
	epoch  int64
	page   int
	window int

	polls  int
	failAt int // the poll that fails; zero for none
}

const historyNext = "https://3.basecampapi.com/2914079/events.json?after="

func (f *historyFeed) Poll(_ context.Context, cursor eventfeed.Cursor, _ eventfeed.Filters) (eventfeed.PollPage, error) {
	f.polls++
	if f.polls == f.failAt {
		return eventfeed.PollPage{}, &eventfeed.PollError{Kind: eventfeed.PollTransient}
	}
	raw := cursor.Since
	if cursor.PageURL != "" {
		raw = strings.TrimPrefix(cursor.PageURL, historyNext)
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return eventfeed.PollPage{}, fmt.Errorf("unexpected cursor %+v", cursor)
	}
	switch {
	case after == 0:
		after = f.epoch
	case after < f.epoch:
		return eventfeed.PollPage{}, &eventfeed.PollError{Kind: eventfeed.PollGone, EpochAfterID: f.epoch, ResumeURL: historyNext + strconv.FormatInt(f.epoch, 10)}
	}
	var page eventfeed.PollPage
	scanned, last := 0, after
	for _, ev := range f.events {
		if ev.ID <= after {
			continue
		}
		if scanned == f.window || len(page.Events) == f.page {
			page.Next = historyNext + strconv.FormatInt(last, 10)
			break
		}
		scanned++
		last = ev.ID
		if !f.hidden[ev.ID] {
			page.Events = append(page.Events, ev)
		}
	}
	page.Position = "position-" + strconv.FormatInt(last, 10)
	return page, nil
}

var historyNow = time.Date(2026, 12, 28, 15, 0, 0, 0, time.UTC)

// history is n events over the span before historyNow, evenly spaced, idStep
// ids apart.
func history(n int, span time.Duration, firstID, idStep int64) *historyFeed {
	f := &historyFeed{page: 100, window: 1000}
	for i := range n {
		ev := testEvent(firstID + int64(i)*idStep)
		ev.CreatedAt = historyNow.Add(-span + span/time.Duration(n)*time.Duration(i))
		f.events = append(f.events, ev)
	}
	return f
}

// assertEntersNear says entry skips nothing made since cutoff, and at most
// slack of older events is read again.
func assertEntersNear(t *testing.T, f *historyFeed, entry int64, cutoff time.Time) {
	t.Helper()
	for _, ev := range f.events {
		if ev.ID <= entry {
			require.True(t, ev.CreatedAt.Before(cutoff), "event %d, made at %s, is skipped", ev.ID, ev.CreatedAt)
		} else if !f.hidden[ev.ID] {
			require.False(t, ev.CreatedAt.Before(cutoff.Add(-entryBand-time.Hour)), "event %d, made at %s, is walked again", ev.ID, ev.CreatedAt)
		}
	}
}

func TestAStaleStartEntersNearTheCatchUpInAFewPolls(t *testing.T) {
	cutoff := historyNow.Add(-4 * time.Hour)
	for name, tc := range map[string]struct {
		feed *historyFeed
		from int64
	}{
		"a month, ids shared with a busy Basecamp": {history(20_000, 30*24*time.Hour, 17_000_000_000, 9001), 17_000_000_000},
		"a month, ids close together":              {history(20_000, 30*24*time.Hour, 1_000, 1), 1_000},
		"from the beginning of served history":     {history(20_000, 30*24*time.Hour, 17_000_000_000, 9001), 0},
	} {
		t.Run(name, func(t *testing.T) {
			entry, err := findEntry(context.Background(), tc.feed, "https://3.basecampapi.com", tc.from, cutoff)
			require.NoError(t, err)
			assert.Greater(t, entry, tc.from)
			assertEntersNear(t, tc.feed, entry, cutoff)
			assert.Less(t, tc.feed.polls, 50, "the search costs less than the 200 pages it saves")
		})
	}
}

func TestTheEntryIsFoundAcrossAnEpochAndHistoryTheAgentCannotSee(t *testing.T) {
	cutoff := historyNow.Add(-4 * time.Hour)
	feed := history(20_000, 30*24*time.Hour, 17_000_000_000, 9001)
	feed.epoch = feed.events[5_000].ID
	feed.hidden = map[int64]bool{}
	for i, ev := range feed.events {
		// Everything but one event in forty.
		feed.hidden[ev.ID] = i%40 != 0
	}
	entry, err := findEntry(context.Background(), feed, "https://3.basecampapi.com", feed.events[10].ID, cutoff)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, entry, feed.epoch)
	assertEntersNear(t, feed, entry, cutoff)
}

// Served history that begins inside the catch-up has lost requests this run
// owed an answer. The start is left where it was, so the feed is refused there
// and the gap is recorded for connect status and doctor.
func TestHistoryLostInsideTheCatchUpIsRecordedAsAGap(t *testing.T) {
	ledger := newTestLedger(t)
	feed := history(6_000, 30*24*time.Hour, 17099838001, 11)
	lost := len(feed.events) - 5
	feed.epoch = feed.events[lost].ID
	require.True(t, feed.events[lost].CreatedAt.After(historyNow.Add(-4*time.Hour)))
	intake, transport, minter, _ := newFeedIntake(t, ledger, Options{CatchUpSince: historyNow.Add(-4 * time.Hour)})
	intake.opts.PollsFor = func() eventfeed.PollSource { return feed }
	minter.ScriptTicket(ticket())
	ledger.now = func() time.Time { return historyNow.Add(-30 * 24 * time.Hour) }
	require.NoError(t, ledger.NotePollServed(context.Background(), intake.key, 17099838000))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runInBackground(ctx, t, intake)
	subscribedConn(t, transport)
	newest := feed.events[len(feed.events)-1].ID
	require.Eventually(t, func() bool {
		_, ok, err := ledger.Get(ctx, newest)
		return err == nil && ok
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	awaitReturn(t, done, "Run should return on shutdown")
	gaps, err := ledger.Gaps(context.Background())
	require.NoError(t, err)
	require.Len(t, gaps, 1)
	require.NotNil(t, gaps[0].EpochAfterID)
	assert.Equal(t, feed.epoch, *gaps[0].EpochAfterID)
}

func TestNothingIsSkippedWhenNothingAfterTheEntryIsOld(t *testing.T) {
	cutoff := historyNow.Add(-4 * time.Hour)
	recent := history(50, time.Hour, 500, 3)
	entry, err := findEntry(context.Background(), recent, "https://3.basecampapi.com", 400, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(400), entry)

	empty := &historyFeed{page: 100, window: 1000}
	entry, err = findEntry(context.Background(), empty, "https://3.basecampapi.com", 400, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(400), entry, "never a guessed id past the head, which would serve nothing from then on")
	assert.Equal(t, 1, empty.polls)
}

// A quiet account whose last event is old: the entry is that event, not an id
// past it.
func TestTheEntryIsNeverPastTheLastEvent(t *testing.T) {
	feed := history(3_000, 24*time.Hour, 1_000, 7)
	for i := range feed.events {
		feed.events[i].CreatedAt = feed.events[i].CreatedAt.Add(-48 * time.Hour)
	}
	entry, err := findEntry(context.Background(), feed, "https://3.basecampapi.com", 1_000, historyNow.Add(-4*time.Hour))
	require.NoError(t, err)
	assert.LessOrEqual(t, entry, feed.events[len(feed.events)-1].ID)
	assert.Greater(t, entry, int64(1_000))
}

// However the feed is shaped and wherever a poll fails, no event the run
// would hand off is before the entry.
func TestNoShapeOfFeedMakesTheEntrySkipARequest(t *testing.T) {
	for seed := range uint64(400) {
		rng := rand.New(rand.NewPCG(seed, 7)) //nolint:gosec // a reproducible shape, not a secret
		feed := &historyFeed{page: 1 + rng.IntN(20), window: 20 + rng.IntN(50), hidden: map[int64]bool{}}
		id, at := int64(rng.IntN(1_000_000)), historyNow.Add(-time.Duration(rng.IntN(60*24))*time.Hour)
		for at.Before(historyNow) && len(feed.events) < 3_000 {
			id += 1 + rng.Int64N(1+rng.Int64N(100_000))
			gap := time.Duration(rng.IntN(30)) * time.Minute
			if rng.IntN(60) == 0 {
				gap = time.Duration(rng.IntN(72)) * time.Hour // a weekend
			}
			at = at.Add(gap)
			ev := testEvent(id)
			ev.CreatedAt = at
			feed.events = append(feed.events, ev)
			feed.hidden[id] = rng.IntN(3) == 0
		}
		if rng.IntN(3) == 0 {
			feed.failAt = 1 + rng.IntN(20)
		}
		if rng.IntN(3) == 0 {
			feed.epoch = feed.events[rng.IntN(len(feed.events))].ID
		}
		cutoff := historyNow.Add(-time.Duration(rng.IntN(48)) * time.Hour)
		from := int64(0)
		if first := feed.events[0]; first.CreatedAt.Before(cutoff) && rng.IntN(2) == 0 {
			from = first.ID
		}
		entry, err := findEntry(context.Background(), feed, "https://3.basecampapi.com", from, cutoff)
		if feed.failAt == 0 {
			require.NoError(t, err, "seed %d", seed)
		}
		for _, ev := range feed.events {
			if ev.ID <= entry && ev.ID > feed.epoch {
				require.True(t, ev.CreatedAt.Before(cutoff), "seed %d: event %d is skipped", seed, ev.ID)
			}
		}
		require.LessOrEqual(t, entry, max(from, feed.events[len(feed.events)-1].ID), "seed %d", seed)
	}
}

// staleIntake is an intake whose position was saved at read, over a ledger
// that has read up to id 17099838000.
func staleIntake(t *testing.T, read time.Time, opts Options) (*Intake, *Ledger) {
	t.Helper()
	ledger := newTestLedger(t)
	if opts.CatchUpSince.IsZero() {
		opts.CatchUpSince = historyNow.Add(-4 * time.Hour)
	}
	intake, _, _, _ := newFeedIntake(t, ledger, opts)
	ledger.now = func() time.Time { return read }
	require.NoError(t, ledger.NotePollServed(context.Background(), intake.key, 17099838000))
	require.NoError(t, ledger.Save(context.Background(), intake.key, "stored-position"))
	return intake, ledger
}

func TestOnlyAPositionOlderThanTheCatchUpIsLeft(t *testing.T) {
	for name, tc := range map[string]struct {
		read    time.Time
		replays bool
		skips   bool
	}{
		"a minute ago":                        {historyNow.Add(-time.Minute), false, false},
		"inside the catch-up":                 {historyNow.Add(-4 * time.Hour), false, false},
		"a day ago":                           {historyNow.Add(-24 * time.Hour), false, true},
		"a minute ago, replaying all history": {historyNow.Add(-time.Minute), true, true},
	} {
		t.Run(name, func(t *testing.T) {
			intake, _ := staleIntake(t, tc.read, Options{})
			feed := history(5_000, 10*24*time.Hour, 17099838000, 11)
			intake.opts.PollsFor = func() eventfeed.PollSource { return feed }
			entry, err := intake.skipStale(context.Background(), 17099838000, tc.replays)
			require.NoError(t, err)
			if !tc.skips {
				assert.Zero(t, entry)
				assert.Zero(t, feed.polls, "an ordinary restart costs no extra poll")
				return
			}
			assertEntersNear(t, feed, entry, historyNow.Add(-4*time.Hour))
		})
	}
}

func TestAStaleStartWithNothingToSkipResumesFromItsPosition(t *testing.T) {
	intake, _ := staleIntake(t, historyNow.Add(-24*time.Hour), Options{})
	intake.opts.PollsFor = func() eventfeed.PollSource { return &historyFeed{page: 100, window: 1000} }
	entry, err := intake.skipStale(context.Background(), 17099838000, false)
	require.NoError(t, err)
	assert.Zero(t, entry)
}

// Through the real feed: the first poll the feed makes is after the entry the
// search found, and a request from inside the catch-up arrives.
func TestAStartOnAMonthOldPositionWalksOnlyTheCatchUp(t *testing.T) {
	ledger := newTestLedger(t)
	feed := history(6_000, 30*24*time.Hour, 17099838000, 11)
	intake, transport, minter, _ := newFeedIntake(t, ledger, Options{CatchUpSince: historyNow.Add(-4 * time.Hour)})
	intake.opts.PollsFor = func() eventfeed.PollSource { return feed }
	minter.ScriptTicket(ticket())
	ledger.now = func() time.Time { return historyNow.Add(-30 * 24 * time.Hour) }
	require.NoError(t, ledger.NotePollServed(context.Background(), intake.key, 17099838000))
	require.NoError(t, ledger.Save(context.Background(), intake.key, "stored-position"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runInBackground(ctx, t, intake)
	subscribedConn(t, transport)
	newest := feed.events[len(feed.events)-1].ID
	require.Eventually(t, func() bool {
		_, ok, err := ledger.Get(ctx, newest)
		return err == nil && ok
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	awaitReturn(t, done, "Run should return on shutdown")

	var seen, due int
	for _, ev := range feed.events {
		_, ok, err := ledger.Get(context.Background(), ev.ID)
		require.NoError(t, err)
		if ok {
			seen++
		}
		if !ev.CreatedAt.Before(historyNow.Add(-4 * time.Hour)) {
			due++
			assert.True(t, ok, "event %d was made inside the catch-up", ev.ID)
		}
	}
	assert.Positive(t, due)
	assert.Less(t, seen, due+30, "the month before the catch-up is not walked")
}

// An explicit --since is the person's: nothing moves it.
func TestAnExplicitSinceIsNotSkippedPast(t *testing.T) {
	ledger := newTestLedger(t)
	feed := history(300, 30*24*time.Hour, 17099838001, 11)
	intake, transport, minter, _ := newFeedIntake(t, ledger, Options{SinceEventID: 17099838000, CatchUpSince: historyNow.Add(-4 * time.Hour)})
	intake.opts.PollsFor = func() eventfeed.PollSource { return feed }
	// A stored position that would be left behind without --since.
	ledger.now = func() time.Time { return historyNow.Add(-30 * 24 * time.Hour) }
	require.NoError(t, ledger.NotePollServed(context.Background(), intake.key, 17099838000))
	require.NoError(t, ledger.Save(context.Background(), intake.key, "stored-position"))
	ledger.now = time.Now
	minter.ScriptTicket(ticket())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runInBackground(ctx, t, intake)
	subscribedConn(t, transport)
	require.Eventually(t, func() bool {
		_, ok, err := ledger.Get(ctx, feed.events[0].ID)
		return err == nil && ok
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	awaitReturn(t, done, "Run should return on shutdown")
}

func TestAFailedLookKeepsWhatItFound(t *testing.T) {
	feed := history(20_000, 30*24*time.Hour, 17_000_000_000, 9001)
	feed.failAt = 8
	entry, err := findEntry(context.Background(), feed, "https://3.basecampapi.com", 17_000_000_000, historyNow.Add(-4*time.Hour))
	var pollErr *eventfeed.PollError
	require.True(t, errors.As(err, &pollErr))
	assert.Greater(t, entry, int64(17_000_000_000))
}
