// Package exposure tells whether moving or copying a recording would show it
// to clients who can't see it where it is. Basecamp gives a recording the
// client visibility of the place it lands in, without asking.
package exposure

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// API is the part of the SDK's account client the check reads through.
type API interface {
	Recordings() *basecamp.RecordingsService
	CardTables() *basecamp.CardTablesService
}

// ErrUnknownDestination is a wormhole whose destination Basecamp doesn't name,
// as when the person can't see it.
var ErrUnknownDestination = errors.New("the wormhole's destination can't be read")

// SourceError is a failed read of the recording that would move, or of what it
// is in, rather than of where it would go.
type SourceError struct{ err error }

func (e *SourceError) Error() string { return e.err.Error() }
func (e *SourceError) Unwrap() error { return e.err }

// maxDepth bounds the walk up to the place that decides.
const maxDepth = 64

// Exposure is a recording hidden from clients that would go where they can see
// it. Place is what decides that: the card table a column is in, or the folder
// at the top of Docs & Files that holds the one named.
type Exposure struct {
	Source *basecamp.Recording
	Place  *basecamp.Recording
}

// Check returns the exposure that putting a recording in a card table, column,
// folder or check-in question would cause, or nil when clients would see no
// more than they do now.
//
// A recording's own visible_to_clients can lag behind the place that decides
// it, which Basecamp updates first, so the deciding place answers.
func Check(ctx context.Context, api API, sourceID, placeID int64) (*Exposure, error) {
	w := walk{api: api, read: map[int64]*basecamp.Recording{}}
	place, err := w.decider(ctx, placeID)
	if err != nil || (place != nil && !place.VisibleToClients) {
		return nil, err
	}
	source, err := w.get(ctx, sourceID)
	if err != nil {
		return nil, &SourceError{err}
	}
	kept := KeptHidden(source.Status, source.VisibleToClients)
	if place == nil && !kept {
		return nil, nil
	}
	var home *basecamp.Recording
	if source.Parent != nil {
		if home, err = w.decider(ctx, source.Parent.ID); err != nil {
			return nil, &SourceError{err}
		}
	}
	if place == nil {
		// At the top of Docs & Files it takes the visibility of the folder it
		// came from, in the same project, and is hidden in another.
		if home == nil || !home.VisibleToClients || !w.sameProject(sourceID, placeID) {
			return nil, nil
		}
		return &Exposure{Source: source, Place: home}, nil
	}
	seen := source.VisibleToClients
	if home != nil {
		seen = home.VisibleToClients
	}
	if seen && !kept {
		return nil, nil
	}
	return &Exposure{Source: source, Place: place}, nil
}

// sameProject compares two recordings already read. A project left out of
// either counts as the same.
func (w walk) sameProject(a, b int64) bool {
	x, y := w.read[a].Bucket, w.read[b].Bucket
	return x == nil || y == nil || x.ID == y.ID
}

// KeptHidden reports whether a recording is hidden from clients whatever the
// place it is in shows them. Sharing a place skips what is in its trash: a
// trashed recording, or an archived one or a draft in something trashed.
// Moving or copying one takes it out of there, and shows it if the place it
// lands in is visible, its own included.
func KeptHidden(status basecamp.RecordingStatus, visible bool) bool {
	return !visible && status != "" && string(status) != "active"
}

type walk struct {
	api  API
	read map[int64]*basecamp.Recording
}

func (w walk) get(ctx context.Context, id int64) (*basecamp.Recording, error) {
	if r, ok := w.read[id]; ok {
		return r, nil
	}
	r, err := w.api.Recordings().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	w.read[id] = r
	return r, nil
}

// decider returns the recording whose visibility to clients what is in id
// takes on, or nil when that keeps its own, as at the top of Docs & Files. A
// card table decides for everything on it. Otherwise it is the recording just
// below the project's tool.
func (w walk) decider(ctx context.Context, id int64) (*basecamp.Recording, error) {
	var below *basecamp.Recording
	for range maxDepth {
		r, err := w.get(ctx, id)
		if err != nil {
			return nil, err
		}
		switch {
		case string(r.Type) == "Kanban::Wormhole":
			if id, err = w.wormholeDestination(ctx, r); err != nil {
				return nil, err
			}
			continue
		case string(r.Type) == "Kanban::Board":
			return r, nil
		case r.Parent == nil:
			return below, nil
		}
		below, id = r, r.Parent.ID
	}
	return nil, fmt.Errorf("%d is too deep to tell whether clients can see it", id)
}

// wormholeDestination is the column a wormhole sends a card to. Only its card
// table lists that.
func (w walk) wormholeDestination(ctx context.Context, r *basecamp.Recording) (int64, error) {
	if r.Parent == nil {
		return 0, ErrUnknownDestination
	}
	table, err := w.api.CardTables().Get(ctx, r.Parent.ID)
	if err != nil {
		return 0, err
	}
	for _, wormhole := range table.Wormholes {
		if wormhole.ID != r.ID || wormhole.DestinationURL == nil {
			continue
		}
		// The destination is the server's own URL: only its path is read.
		dest, _ := urlarg.ResolveServerURL(*wormhole.DestinationURL)
		if dest == nil {
			continue
		}
		if id, err := strconv.ParseInt(dest.RecordingID, 10, 64); err == nil && id > 0 {
			return id, nil
		}
	}
	return 0, ErrUnknownDestination
}
