package connector

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/eventfeed"
)

// A connector that was down for longer than it catches up on
// (HandoffOptions.CatchUp) has nothing to do with the feed from before that:
// every request in it is closed unread. Walking it anyway kept a request made
// just now waiting behind weeks of history. So a start whose position is older
// than the catch-up enters the feed near the catch-up's beginning instead.
//
// The feed has no way in by time, only after an event id, but ids and times
// rise together, so the id is searched for: step forward from the last id the
// connector is known to have read, twice as far each time, until a poll serves
// events recent enough, then close in between the two.
//
// Everything about it errs towards entering too early, which costs reads the
// ledger's dedupe absorbs. The entry is always an event the feed served, dated
// before the catch-up, never a guessed id: one past the feed's head would be
// accepted and serve nothing from then on.

const (
	// entrySlack is how much earlier than the catch-up the entry is, for ids
	// and times that are not in quite the same order and for a clock here
	// that is not quite Basecamp's.
	entrySlack = 5 * time.Minute
	// entryBand is how much earlier than that is near enough to stop looking.
	entryBand = 30 * time.Minute
	// entryFirstStep is the first step forward, in ids. Ids are shared by
	// every account, so an hour of one account's events spans many.
	entryFirstStep = 1 << 16
	// maxEntryPolls bounds the search: 48 doublings pass any id there is.
	maxEntryPolls = 96
	// maxEntryPages is how many pages with nothing the agent can see one
	// look follows before it gives up on knowing how old that part is.
	maxEntryPages = 5
)

// entryLook is what the feed serves just after one id.
type entryLook struct {
	events []eventfeed.Event
	// head says the walk ends here: nothing more follows events.
	head bool
	// epoch is the id the feed's served history starts after, when the id
	// asked about is before it.
	epoch int64
}

// lookAfter polls what follows id, unfiltered: whatever the agent can see
// dates that part of the feed, and a filter would only leave less to go by.
func lookAfter(ctx context.Context, polls eventfeed.PollSource, origin string, id int64) (entryLook, error) {
	cursor := eventfeed.Cursor{Since: strconv.FormatInt(id, 10)}
	for range maxEntryPages {
		page, err := polls.Poll(ctx, cursor, eventfeed.Filters{})
		if err != nil {
			var pollErr *eventfeed.PollError
			if errors.As(err, &pollErr) && pollErr.Kind == eventfeed.PollGone && pollErr.EpochAfterID > id {
				return entryLook{epoch: pollErr.EpochAfterID}, nil
			}
			return entryLook{}, err
		}
		if len(page.Events) > 0 || page.Next == "" {
			return entryLook{events: page.Events, head: page.Next == ""}, nil
		}
		if err := sameOrigin(origin, page.Next); err != nil {
			return entryLook{}, err
		}
		cursor = eventfeed.Cursor{PageURL: page.Next}
	}
	return entryLook{}, nil
}

// findEntry is the id of an event made before cutoff, and not long before it,
// for the feed to be entered after: from or later. It returns from when nothing
// after it can be skipped, and the best it had found, with the error, when a
// poll fails: that is still a safe entry, only an earlier one.
//
// Served history can also begin after from. Unless an event past that
// beginning is older than the cutoff, requests this run would catch up on may
// be among what is gone: from is returned, so that the feed is refused there
// itself and records the gap.
func findEntry(ctx context.Context, polls eventfeed.PollSource, origin string, from int64, cutoff time.Time) (int64, error) {
	entry, epoch, err := searchEntry(ctx, polls, origin, from, cutoff)
	if entry == epoch {
		return from, err
	}
	return entry, err
}

// searchEntry is findEntry's search: the entry, and the id served history was
// found to begin after, zero when it was not met.
func searchEntry(ctx context.Context, polls eventfeed.PollSource, origin string, from int64, cutoff time.Time) (entry, epoch int64, err error) {
	var (
		// low is known to be before the cutoff; high, once set, is known to
		// be too late or not known to be early enough.
		low, high = from, int64(0)
		at        = from
		step      = int64(entryFirstStep)
	)
	for range maxEntryPolls {
		look, err := lookAfter(ctx, polls, origin, at)
		if err != nil {
			return low, epoch, err
		}
		old := 0
		for old < len(look.events) && look.events[old].CreatedAt.Before(cutoff) {
			old++
		}
		switch {
		case look.epoch > 0:
			epoch = look.epoch
			low = max(low, epoch)
		case old == 0:
			if at == low {
				// What follows low is recent already, or nothing does.
				return low, epoch, nil
			}
			high = at
		default:
			last := look.events[old-1]
			low = max(low, last.ID)
			if old < len(look.events) || look.head || !last.CreatedAt.Before(cutoff.Add(-entryBand)) {
				return low, epoch, nil
			}
		}
		if high == 0 {
			at = low + step
			step *= 2
			continue
		}
		if high-low <= 1 {
			return low, epoch, nil
		}
		at = low + (high-low)/2
	}
	return low, epoch, nil
}
