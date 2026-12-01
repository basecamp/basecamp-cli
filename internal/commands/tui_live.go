package commands

import (
	"context"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/eventfeed"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/tui/workspace"
)

// liveReadings rings whenever the account's event feed delivers an event, so
// the workspace re-reads the sidebar's notifications.
//
// The feed says what happened in the account, not what happened to the
// reader's notifications, so every event rings and the re-read sorts out
// whether anything changed. Marking something read elsewhere is not an event:
// the sidebar catches up on that at the next ring.
//
// The workspace calls this off the drawing loop and retries it on a backoff of
// its own, so a failure costs a stale sidebar rather than a broken screen. An
// account nobody has settled on yet has nothing to follow — the picker is still
// up — and answering with an error is what the workspace expects for that.
func liveReadings(app *appctx.App) workspace.ReadingsWatcher {
	return func(ctx context.Context) (<-chan struct{}, error) {
		if err := app.RequireAccount(); err != nil {
			return nil, err
		}

		live, err := eventfeed.NewLive(&basecamp.Config{BaseURL: app.Config.BaseURL}, app.Auth, app.Config.AccountID, eventfeed.AccountLane, connectSDKOptions()...)
		if err != nil {
			return nil, err
		}

		feed, err := live.Connect(eventfeed.WithStart(eventfeed.StartPresent()))
		if err != nil {
			return nil, err
		}

		changes := make(chan struct{}, 1)
		go func() {
			defer close(changes)
			for _, err := range feed.Events(ctx) {
				if err != nil {
					return
				}
				select {
				case changes <- struct{}{}:
				default:
				}
			}
		}()

		return changes, nil
	}
}
