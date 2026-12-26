package views

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/basecamp/basecamp-cli/internal/tui/workspace"
	"github.com/basecamp/basecamp-cli/internal/tui/workspace/data"
)

func TestRiver_QuietRoomBacksOff(t *testing.T) {
	r := NewRiver(workspace.NewTestSessionWithHub())
	room := data.BonfireRoomConfig{RoomID: data.RoomID{AccountID: "1", ProjectID: 2, ChatID: 3}}
	pool := data.NewPool[data.ChatLinesResult]("bonfire-lines:"+room.Key(), data.PoolConfig{
		PollBase: 15 * time.Second,
		PollMax:  2 * time.Minute,
	}, func(context.Context) (data.ChatLinesResult, error) {
		return data.ChatLinesResult{}, nil
	})
	r.rooms = []data.BonfireRoomConfig{room}
	r.linePools[room.Key()] = pool

	pool.Set(data.ChatLinesResult{Lines: []data.ChatLineInfo{{ID: 100, Body: "hi"}}})
	r.onLinesUpdated(room)
	assert.Equal(t, 15*time.Second, pool.PollInterval(), "first load is neither hit nor miss")

	r.onLinesUpdated(room)
	r.onLinesUpdated(room)
	assert.Equal(t, 60*time.Second, pool.PollInterval(), "two fetches with nothing new back off twice")

	pool.Set(data.ChatLinesResult{Lines: []data.ChatLineInfo{{ID: 100, Body: "hi"}, {ID: 101, Body: "again"}}})
	r.onLinesUpdated(room)
	assert.Equal(t, 15*time.Second, pool.PollInterval(), "a new line restores the base interval")
}
