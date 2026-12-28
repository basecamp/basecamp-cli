package views

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/tui/workspace"
	"github.com/basecamp/basecamp-cli/internal/tui/workspace/data"
)

func testRiverRoom(t *testing.T, fetches *int) (*River, data.BonfireRoomConfig, *data.Pool[data.ChatLinesResult]) {
	t.Helper()
	r := NewRiver(workspace.NewTestSessionWithHub())
	r.roomPool = data.NewPool[[]data.BonfireRoomConfig]("rooms", data.PoolConfig{},
		func(context.Context) ([]data.BonfireRoomConfig, error) { return nil, nil })
	room := data.BonfireRoomConfig{RoomID: data.RoomID{AccountID: "1", ProjectID: 2, ChatID: 3}}
	pool := data.NewPool[data.ChatLinesResult]("bonfire-lines:"+room.Key(), data.PoolConfig{
		FreshTTL: 5 * time.Second,
		StaleTTL: 30 * time.Second,
		PollBase: 15 * time.Second,
		PollMax:  2 * time.Minute,
	}, func(context.Context) (data.ChatLinesResult, error) {
		*fetches++
		return data.ChatLinesResult{}, nil
	})
	r.rooms = []data.BonfireRoomConfig{room}
	r.activeRoom = 1 // no active room: every room keeps the 15s config
	r.linePools[room.Key()] = pool
	return r, room, pool
}

func TestRiver_QuietRoomBacksOff(t *testing.T) {
	var fetches int
	r, room, pool := testRiverRoom(t, &fetches)

	pool.Set(data.ChatLinesResult{Lines: []data.ChatLineInfo{{ID: 100, Body: "hi"}}})
	r.onLinesUpdated(room)
	assert.Equal(t, 15*time.Second, pool.PollInterval(), "first load is neither hit nor miss")

	r.onLinesUpdated(room)
	r.onLinesUpdated(room)
	assert.Equal(t, 60*time.Second, pool.PollInterval(), "two fetches with nothing new back off twice")

	assert.Nil(t, r.updatePollFocus(), "an unchanged room config re-arms no timer")
	assert.Equal(t, 60*time.Second, pool.PollInterval(), "and keeps the backoff")

	pool.Set(data.ChatLinesResult{Lines: []data.ChatLineInfo{{ID: 100, Body: "hi"}, {ID: 101, Body: "again"}}})
	r.onLinesUpdated(room)
	assert.Equal(t, 15*time.Second, pool.PollInterval(), "a new line restores the base interval")
}

func TestRiver_EmptyRoomBacksOff(t *testing.T) {
	var fetches int
	r, room, pool := testRiverRoom(t, &fetches)

	pool.Set(data.ChatLinesResult{})
	r.onLinesUpdated(room)
	r.onLinesUpdated(room)
	assert.Equal(t, 30*time.Second, pool.PollInterval(), "an empty room backs off after its first load")
}

func TestRiver_FocusRearmsRoomPolls(t *testing.T) {
	var fetches int
	r, room, _ := testRiverRoom(t, &fetches)
	gen := r.pollGens[room.Key()]

	_, cmd := r.Update(workspace.FocusMsg{})
	assert.NotNil(t, cmd)
	assert.Equal(t, gen+1, r.pollGens[room.Key()], "returning to River re-arms each room's poll")
}

func TestRiver_RefreshFetchesRoomLines(t *testing.T) {
	var fetches int
	r, _, _ := testRiverRoom(t, &fetches)

	_, cmd := r.Update(workspace.RefreshMsg{})
	require.NotNil(t, cmd)
	batch, ok := cmd().(tea.BatchMsg)
	require.True(t, ok)
	for _, c := range batch {
		if c != nil {
			c()
		}
	}
	assert.Equal(t, 1, fetches, "refresh fetches each unmuted room's lines")
}
