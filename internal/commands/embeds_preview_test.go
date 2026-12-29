package commands

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

type previewUpstream struct {
	status   int
	reply    string
	header   http.Header
	requests []string
}

func (u *previewUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.requests = append(u.requests, req.Method+" "+req.URL.RequestURI()+" "+string(body))
	header := http.Header{"Content-Type": {"application/json"}}
	maps.Copy(header, u.header)
	return jsonResponse(u.status, u.reply, header), nil
}

func TestEmbedsPreviewShowsWhatThePageSays(t *testing.T) {
	upstream := &previewUpstream{status: http.StatusOK,
		reply: `{"title":"37signals","url":"https://37signals.com/","description":"Software","image":"https://37signals.com/a.png"}`}
	app, out := setupProjectsMockApp(t, upstream)

	require.NoError(t, executeCommand(NewEmbedsCmd(), app, "preview", "https://37signals.com"))
	assert.Equal(t, []string{`POST /99999/unfurl_link.json {"url":"https://37signals.com"}`}, upstream.requests)

	var envelope struct {
		Data    map[string]any `json:"data"`
		Summary string         `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Equal(t, map[string]any{"title": "37signals", "url": "https://37signals.com/", "description": "Software",
		"image": "https://37signals.com/a.png"}, envelope.Data)
	assert.Equal(t, "Preview of https://37signals.com/", envelope.Summary)
}

func TestEmbedsPreviewOfAPageWithNoneSucceeds(t *testing.T) {
	for name, format := range map[string]output.Format{"json": output.FormatJSON, "markdown": output.FormatMarkdown, "styled": output.FormatStyled} {
		t.Run(name, func(t *testing.T) {
			app, out := setupProjectsMockApp(t, &previewUpstream{status: http.StatusNoContent})
			app.Output = output.New(output.Options{Format: format, Writer: out})

			require.NoError(t, executeCommand(NewEmbedsCmd(), app, "preview", "https://example.com"))
			assert.Contains(t, out.String(), "No preview for https://example.com")
			if format == output.FormatJSON {
				var envelope map[string]any
				require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
				assert.Equal(t, true, envelope["ok"])
				assert.NotContains(t, envelope, "data")
			}
		})
	}
}

func TestEmbedsPreviewPastTheHoursLimitIsNotRetryable(t *testing.T) {
	upstream := &previewUpstream{status: http.StatusTooManyRequests, reply: `{"error":"Rate limit exceeded"}`}
	app, _ := setupProjectsMockApp(t, upstream)

	var outErr *output.Error
	require.ErrorAs(t, executeCommand(NewEmbedsCmd(), app, "preview", "https://example.com"), &outErr)
	assert.Equal(t, output.CodeRateLimit, outErr.Code)
	assert.False(t, outErr.Retryable)
	assert.Contains(t, outErr.Message, "50 link previews")
	assert.Len(t, upstream.requests, 1)
}

func TestEmbedsPreviewThrottledWithARetryTimeStaysRetryable(t *testing.T) {
	app, _ := setupProjectsMockApp(t, &previewUpstream{status: http.StatusTooManyRequests, reply: `{}`,
		header: http.Header{"Retry-After": {"1"}}})

	var outErr *output.Error
	require.ErrorAs(t, executeCommand(NewEmbedsCmd(), app, "preview", "https://example.com"), &outErr)
	assert.Equal(t, output.CodeRateLimit, outErr.Code)
	assert.True(t, outErr.Retryable)
	assert.NotContains(t, outErr.Message, "50 link previews")
}

func TestEmbedsPreviewWithoutAURLAsksForNothing(t *testing.T) {
	upstream := &previewUpstream{status: http.StatusOK, reply: `{}`}
	app, _ := setupProjectsMockApp(t, upstream)

	_ = executeCommand(NewEmbedsCmd(), app, "preview", " ")
	assert.Empty(t, upstream.requests)
}
