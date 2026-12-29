package mcpserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/mcp/catalog"
)

func TestBuildRequestPathAndQuery(t *testing.T) {
	op := &catalog.Operation{
		Action: "list_todos",
		Method: "GET",
		Path:   "/buckets/{projectId}/todolists/{todolistId}/todos.json",
		Params: []catalog.Param{
			{Name: "projectId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "todolistId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "status", In: "query", Schema: map[string]any{"type": "string"}},
			{Name: "page", In: "query", Schema: map[string]any{"type": "integer"}},
		},
	}

	t.Run("substitutes and encodes", func(t *testing.T) {
		path, body, err := buildRequest(op, map[string]any{
			"projectId":  float64(123),
			"todolistId": "456",
			"status":     "completed",
			"page":       float64(2),
		})
		require.NoError(t, err)
		assert.Equal(t, "/buckets/123/todolists/456/todos.json?page=2&status=completed", path)
		assert.Nil(t, body)
	})

	t.Run("optional query params may be omitted", func(t *testing.T) {
		path, _, err := buildRequest(op, map[string]any{"projectId": "1", "todolistId": "2"})
		require.NoError(t, err)
		assert.Equal(t, "/buckets/1/todolists/2/todos.json", path)
	})

	t.Run("path params are escaped", func(t *testing.T) {
		path, _, err := buildRequest(op, map[string]any{"projectId": "a/b", "todolistId": "2"})
		require.NoError(t, err)
		assert.Equal(t, "/buckets/a%2Fb/todolists/2/todos.json", path)
	})

	t.Run("array values on non-array params are rejected", func(t *testing.T) {
		_, _, err := buildRequest(op, map[string]any{
			"projectId": "1", "todolistId": "2", "status": []any{"a", "b"},
		})
		assert.ErrorContains(t, err, `query parameter "status"`)
	})

	t.Run("missing path param", func(t *testing.T) {
		_, _, err := buildRequest(op, map[string]any{"projectId": "1"})
		assert.ErrorContains(t, err, `missing required path parameter "todolistId"`)
	})

	t.Run("non-scalar path param", func(t *testing.T) {
		_, _, err := buildRequest(op, map[string]any{"projectId": []any{1}, "todolistId": "2"})
		assert.ErrorContains(t, err, `path parameter "projectId"`)
	})

	t.Run("stray param on a body-less operation", func(t *testing.T) {
		_, _, err := buildRequest(op, map[string]any{"projectId": "1", "todolistId": "2", "content": "x"})
		assert.ErrorContains(t, err, `unknown parameter "content"`)
	})
}

// A path template with a fixed query keeps it, and the parameters join it
// rather than starting a second query string.
func TestBuildRequestQueryJoinsTemplateQuery(t *testing.T) {
	op := &catalog.Operation{
		Action: "ungroup_todolist_group",
		Method: "PUT",
		Path:   "/buckets/{projectId}/todolists/{todolistId}/groups/{groupId}.json?ungroup=true",
		Params: []catalog.Param{
			{Name: "projectId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "todolistId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "groupId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "parent_id", In: "query", Schema: map[string]any{"type": "integer"}},
		},
	}

	path, _, err := buildRequest(op, map[string]any{"projectId": "1", "todolistId": "3", "groupId": "2", "parent_id": float64(789)})
	require.NoError(t, err)
	assert.Equal(t, "/buckets/1/todolists/3/groups/2.json?ungroup=true&parent_id=789", path)

	path, _, err = buildRequest(op, map[string]any{"projectId": "1", "todolistId": "3", "groupId": "2"})
	require.NoError(t, err)
	assert.Equal(t, "/buckets/1/todolists/3/groups/2.json?ungroup=true", path)
}

func TestBuildRequestRailsArrayParams(t *testing.T) {
	op := &catalog.Operation{
		Action: "search",
		Method: "GET",
		Path:   "/search.json",
		Params: []catalog.Param{
			{Name: "q", In: "query", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "type_names[]", In: "query", Schema: map[string]any{"type": "array"}},
		},
	}

	t.Run("repeats the bracketed name per element", func(t *testing.T) {
		path, _, err := buildRequest(op, map[string]any{
			"q":            "milk",
			"type_names[]": []any{"Todo", "Message"},
		})
		require.NoError(t, err)
		assert.Equal(t, "/search.json?q=milk&type_names%5B%5D=Todo&type_names%5B%5D=Message", path)
	})

	t.Run("accepts a single scalar too", func(t *testing.T) {
		path, _, err := buildRequest(op, map[string]any{"q": "milk", "type_names[]": "Todo"})
		require.NoError(t, err)
		assert.Equal(t, "/search.json?q=milk&type_names%5B%5D=Todo", path)
	})

	t.Run("rejects non-scalar elements", func(t *testing.T) {
		_, _, err := buildRequest(op, map[string]any{"q": "milk", "type_names[]": []any{map[string]any{}}})
		assert.ErrorContains(t, err, `query parameter "type_names[]"`)
	})
}

func TestBuildRequestBody(t *testing.T) {
	op := &catalog.Operation{
		Action:       "create_todo",
		Method:       "POST",
		Path:         "/buckets/{projectId}/todolists/{todolistId}/todos.json",
		BodyRequired: true,
		Params: []catalog.Param{
			{Name: "projectId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
			{Name: "todolistId", In: "path", Required: true, Schema: map[string]any{"type": "string"}},
		},
		Body: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"content":     map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
			},
		},
	}

	t.Run("gathers remaining params into the body", func(t *testing.T) {
		path, body, err := buildRequest(op, map[string]any{
			"projectId":  "1",
			"todolistId": "2",
			"content":    "Buy milk",
		})
		require.NoError(t, err)
		assert.Equal(t, "/buckets/1/todolists/2/todos.json", path)
		assert.Equal(t, map[string]any{"content": "Buy milk"}, body)
	})

	// MCP tools take the API's own rich text, which is HTML. Nothing on this
	// path reads it as Markdown or guesses which it is: content goes out as
	// the client sent it.
	t.Run("rich text is sent exactly as given", func(t *testing.T) {
		for _, content := range []string{
			"## not a heading **not bold**",
			"<p>A</p><p>B</p>\n\n    <em>indented</em>",
		} {
			_, body, err := buildRequest(op, map[string]any{
				"projectId": "1", "todolistId": "2", "content": "t", "description": content,
			})
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"content": "t", "description": content}, body)
		}
	})

	t.Run("rejects properties the body schema does not declare", func(t *testing.T) {
		_, _, err := buildRequest(op, map[string]any{
			"projectId": "1", "todolistId": "2", "contnet": "typo",
		})
		assert.ErrorContains(t, err, `unknown parameter "contnet"`)
	})

	t.Run("required body is sent even when empty", func(t *testing.T) {
		_, body, err := buildRequest(op, map[string]any{"projectId": "1", "todolistId": "2"})
		require.NoError(t, err)
		assert.Equal(t, map[string]any{}, body)
	})

	t.Run("optional body is omitted when empty", func(t *testing.T) {
		optional := *op
		optional.BodyRequired = false
		_, body, err := buildRequest(&optional, map[string]any{"projectId": "1", "todolistId": "2"})
		require.NoError(t, err)
		assert.Nil(t, body)
	})
}

func TestScalarString(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want string
	}{
		{"abc", "abc"},
		{true, "true"},
		{float64(42), "42"},
		{float64(4.5), "4.5"},
	} {
		got, err := scalarString(tc.in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}

	_, err := scalarString(map[string]any{})
	assert.ErrorContains(t, err, "must be a string, number, or boolean")
}

func TestNextPage(t *testing.T) {
	link := func(value string) http.Header {
		h := http.Header{}
		h.Set("Link", value)
		return h
	}

	for _, tc := range []struct {
		name   string
		header http.Header
		next   any
		linked bool
	}{
		{"a next link", link(`<https://3.basecampapi.com/999/projects.json?page=4>; rel="next"`), 4, true},
		{"prev and next", link(`<https://x.test/a.json?page=1>; rel="prev", <https://x.test/a.json?page=2>; rel="next"`), 2, true},
		{"only prev", link(`<https://x.test/a.json?page=1>; rel="prev"`), nil, false},
		{"no Link header", http.Header{}, nil, false},
		// There is another page, so these must not read as the last one.
		{"a page that isn't a number", link(`<https://x.test/a.json?page=bogus>; rel="next"`), "bogus", true},
		{"a next link without page", link(`<https://x.test/a.json>; rel="next"`), "https://x.test/a.json", true},
	} {
		next, linked := nextPage(tc.header)
		assert.Equal(t, tc.next, next, tc.name)
		assert.Equal(t, tc.linked, linked, tc.name)
	}
}

// The catalog's own ungroup operation, whose path carries ?ungroup=true,
// sends parent_id as a parameter of its own.
func TestBuildRequestUngroupFromTheEmbeddedCatalog(t *testing.T) {
	cat, err := loadCatalog()
	require.NoError(t, err)
	var op *catalog.Operation
	for _, d := range cat.Domains {
		for i := range d.Operations {
			if d.Operations[i].Action == "ungroup_todolist_group" {
				op = d.Operations[i]
			}
		}
	}
	require.NotNil(t, op, "the catalog serves ungroup_todolist_group")

	params := map[string]any{"parent_id": float64(789)}
	for _, p := range op.Params {
		if p.In == "path" {
			params[p.Name] = "7"
		}
	}
	path, _, err := buildRequest(op, params)
	require.NoError(t, err)
	u, err := url.Parse(path)
	require.NoError(t, err)
	assert.Equal(t, "true", u.Query().Get("ungroup"))
	assert.Equal(t, "789", u.Query().Get("parent_id"))

	for _, parent := range []any{float64(456), "456", "0456"} {
		params["groupId"], params["parent_id"] = float64(456), parent
		_, _, err := buildRequest(op, params)
		assert.ErrorContains(t, err, "parent_id names the group being ungrouped", parent)
	}

	for _, name := range []string{"groupId", "parent_id"} {
		for _, id := range []any{" 456", "456x", "", float64(456.5), float64(-456), true, nil} {
			params["groupId"], params["parent_id"] = float64(456), float64(789)
			params[name] = id
			_, _, err := buildRequest(op, params)
			assert.ErrorContains(t, err, name, id)
		}
	}
}
