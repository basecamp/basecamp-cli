package data

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A todo's PUT replaces the whole todo, so a clear that sent only the cleared
// field would wipe every other one. These pin that the clears go through the
// SDK's merge-safe paths: the todo is read, then written back whole.
const clearTodoJSON = `{"id":5,"type":"Todo","title":"Ship it","content":"Ship it","description":"<div>notes</div>","due_on":"2026-12-10","starts_on":"2026-12-01","completed":false,"assignees":[{"id":7,"name":"A"}],"completion_subscribers":[{"id":8,"name":"B"}],"bucket":{"id":42,"name":"P","type":"Project"}}`

type clearTransport struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string]map[string]any
	routes map[string]string
}

func (c *clearTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	call := req.Method + " " + req.URL.Path
	c.mu.Lock()
	c.calls = append(c.calls, call)
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		req.Body.Close()
		if len(raw) > 0 {
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			c.bodies[call] = body
		}
	}
	c.mu.Unlock()
	body, ok := c.routes[call]
	status := http.StatusOK
	if !ok {
		status, body = http.StatusNotFound, `{"error":"Not Found"}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func clearHub(routes map[string]string) (*Hub, *clearTransport) {
	transport := &clearTransport{routes: routes, bodies: map[string]map[string]any{}}
	sdk := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, hubCheckinsTestTokenProvider{},
		basecamp.WithTransport(transport), basecamp.WithMaxRetries(1))
	return NewHub(NewMultiStore(sdk), ""), transport
}

func TestClearTodoDueOnKeepsTheRestOfTheTodo(t *testing.T) {
	h, transport := clearHub(map[string]string{
		"GET /99999/todos/5.json": clearTodoJSON,
		"PUT /99999/todos/5.json": clearTodoJSON,
	})

	require.NoError(t, h.ClearTodoDueOn(context.Background(), "99999", 42, 5))

	put := transport.bodies["PUT /99999/todos/5.json"]
	require.NotNil(t, put, "the clear writes the todo")
	// Each clear is an explicit "" on the wire: Basecamp keeps what a todo
	// PUT leaves out (bc3#15113), so leaving the dates out would keep them.
	due, sent := put["due_on"]
	require.True(t, sent, "the due date is cleared by sending it as \"\", not by leaving it out")
	assert.Equal(t, "", due, "the due date is cleared")
	starts, sent := put["starts_on"]
	require.True(t, sent, "the start date is cleared by sending it as \"\", not by leaving it out")
	assert.Equal(t, "", starts, "the start date is cleared with it, or Basecamp would make it the due date")
	assert.Equal(t, "Ship it", put["content"], "the title survives")
	assert.Equal(t, "<div>notes</div>", put["description"], "the notes survive")
	assert.Equal(t, []any{float64(7)}, put["assignee_ids"], "the assignees survive")
}

func TestClearTodoAssigneesKeepsTheRestOfTheTodo(t *testing.T) {
	h, transport := clearHub(map[string]string{
		"GET /99999/todos/5.json": clearTodoJSON,
		"PUT /99999/todos/5.json": clearTodoJSON,
	})

	require.NoError(t, h.ClearTodoAssignees(context.Background(), "99999", 42, 5))

	put := transport.bodies["PUT /99999/todos/5.json"]
	require.NotNil(t, put, "the clear writes the todo")
	assert.Equal(t, []any{}, put["assignee_ids"], "the assignees are cleared")
	assert.Equal(t, "Ship it", put["content"], "the title survives")
	assert.Equal(t, "2026-12-10", put["due_on"], "the due date survives")
}

func TestClearCardFieldsSendOnlyTheClear(t *testing.T) {
	cardJSON := `{"id":9,"type":"Kanban::Card","title":"Card","due_on":"2026-12-10"}`
	h, transport := clearHub(map[string]string{"PUT /99999/card_tables/cards/9.json": cardJSON})

	require.NoError(t, h.ClearCardDueOn(context.Background(), "99999", 42, 9))
	assert.Equal(t, map[string]any{"due_on": ""}, transport.bodies["PUT /99999/card_tables/cards/9.json"])

	require.NoError(t, h.ClearCardAssignees(context.Background(), "99999", 42, 9))
	assert.Equal(t, map[string]any{"assignee_ids": []any{}}, transport.bodies["PUT /99999/card_tables/cards/9.json"])
}
