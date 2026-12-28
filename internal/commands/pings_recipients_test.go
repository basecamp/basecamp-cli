package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPingsRecipientsSendsItsFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want url.Values
	}{
		{"default", []string{"recipients"}, url.Values{}},
		{"people only", []string{"recipients", "--people-only"}, url.Values{"people_only": {"true"}}},
		{"unnamed implies pings", []string{"recipients", "--include-unnamed"}, url.Values{"include_circle_entries": {"true"}, "include_unnamed_circles": {"true"}}},
		{"with pings", []string{"recipients", "--include-pings", "--include-unnamed"}, url.Values{"include_circle_entries": {"true"}, "include_unnamed_circles": {"true"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries []url.Values
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/99999/autocompletables/circles/people.json", r.URL.Path)
				queries = append(queries, r.URL.Query())
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[{"type": "Person", "id": 5, "name": "Alice", "avatar_url": "https://example.com/a.png", "value": 5}]`))
			}))
			t.Cleanup(server.Close)
			app, buf := newRequestLevelApp(t, server.URL)

			require.NoError(t, executeCommand(NewPingsCmd(), app, tc.args...))

			require.Len(t, queries, 1)
			for _, key := range []string{"people_only", "include_circle_entries", "include_unnamed_circles"} {
				assert.Equal(t, tc.want.Get(key), queries[0].Get(key), key)
			}
			var env struct {
				Summary string `json:"summary"`
				Data    []struct {
					Name string `json:"name"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
			assert.Equal(t, "1 you can ping", env.Summary)
			require.Len(t, env.Data, 1)
			assert.Equal(t, "Alice", env.Data[0].Name)
		})
	}
}
