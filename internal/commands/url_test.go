package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// TestURLParsing tests the URL parsing logic via the command interface.
// These tests mirror the bash url.bats tests.

// parseURLWithOutput is a helper that runs URL parsing and captures output.
func parseURLWithOutput(t *testing.T, url string) (output.Response, error) {
	t.Helper()
	return parseURLWithConfig(t, url, &config.Config{AccountID: "99999"})
}

func parseURLWithConfig(t *testing.T, url string, cfg *config.Config) (output.Response, error) {
	t.Helper()

	var buf bytes.Buffer
	app := &appctx.App{
		Config: cfg,
		Output: output.New(output.Options{
			Format: output.FormatJSON,
			Writer: &buf,
		}),
		Flags: appctx.GlobalFlags{Hints: true},
	}

	err := runURLParse(app, url)
	if err != nil {
		return output.Response{}, err
	}

	var resp output.Response
	err = json.Unmarshal(buf.Bytes(), &resp)
	require.NoError(t, err, "failed to unmarshal response (raw: %s)", buf.String())
	return resp, nil
}

// getParsedURL extracts ParsedURL from response data.
func getParsedURL(t *testing.T, resp output.Response) ParsedURL {
	t.Helper()
	dataBytes, err := json.Marshal(resp.Data)
	require.NoError(t, err, "failed to marshal data")
	var parsed ParsedURL
	err = json.Unmarshal(dataBytes, &parsed)
	require.NoError(t, err, "failed to unmarshal ParsedURL")
	return parsed
}

// =============================================================================
// Basic URL Parsing
// =============================================================================

func TestURLParseFullMessageURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/2914079/buckets/41746046/messages/9478142982")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.AccountID, "2914079", "account_id")
	assertStringPtr(t, parsed.ProjectID, "41746046", "project_id")
	assertStringPtr(t, parsed.Type, "messages", "type")
	assertStringPtr(t, parsed.RecordingID, "9478142982", "recording_id")
}

func TestURLParseWithCommentFragment(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/2914079/buckets/41746046/messages/9478142982#__recording_9488783598")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.AccountID, "2914079", "account_id")
	assertStringPtr(t, parsed.ProjectID, "41746046", "project_id")
	assertStringPtr(t, parsed.Type, "messages", "type")
	assertStringPtr(t, parsed.RecordingID, "9478142982", "recording_id")
	assertStringPtr(t, parsed.CommentID, "9488783598", "comment_id")
}

// =============================================================================
// Different Recording Types
// =============================================================================

func TestURLParseTodoURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/todos/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "todos", "type")
	assertStringPtr(t, parsed.TypeSingular, "todo", "type_singular")
	assertStringPtr(t, parsed.RecordingID, "789", "recording_id")
}

func TestURLParseTodolistURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/todolists/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "todolists", "type")
	assertStringPtr(t, parsed.TypeSingular, "todolist", "type_singular")
}

func TestURLParseDocumentURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/documents/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "documents", "type")
	assertStringPtr(t, parsed.TypeSingular, "document", "type_singular")
}

func TestURLParseChatURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/chats/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "chats", "type")
	assertStringPtr(t, parsed.TypeSingular, "chat", "type_singular")
}

func TestURLParseCardURLWithNestedPath(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/2914079/buckets/27/card_tables/cards/9486682178#__recording_9500689518")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.AccountID, "2914079", "account_id")
	assertStringPtr(t, parsed.ProjectID, "27", "project_id")
	assertStringPtr(t, parsed.Type, "cards", "type")
	assertStringPtr(t, parsed.TypeSingular, "card", "type_singular")
	assertStringPtr(t, parsed.RecordingID, "9486682178", "recording_id")
	assertStringPtr(t, parsed.CommentID, "9500689518", "comment_id")
}

func TestURLParseColumnURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/card_tables/columns/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "columns", "type")
	assertStringPtr(t, parsed.TypeSingular, "column", "type_singular")
	assertStringPtr(t, parsed.RecordingID, "789", "recording_id")
}

func TestURLParseColumnListURL(t *testing.T) {
	// bc3 serves no card_tables/lists/{id} page and writes no such link; a
	// column is card_tables/columns/{id}.
	_, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/card_tables/lists/789")
	require.Error(t, err)
}

func TestURLParseStepURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/card_tables/steps/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "steps", "type")
	assertStringPtr(t, parsed.TypeSingular, "step", "type_singular")
	assertStringPtr(t, parsed.RecordingID, "789", "recording_id")
}

func TestURLParseUploadURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/uploads/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "uploads", "type")
	assertStringPtr(t, parsed.TypeSingular, "upload", "type_singular")
}

func TestURLParseScheduleURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/schedule_entries/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "schedule_entries", "type")
	assertStringPtr(t, parsed.TypeSingular, "schedule_entry", "type_singular")
}

func TestURLParseVaultURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/vaults/789")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.Type, "vaults", "type")
	assertStringPtr(t, parsed.TypeSingular, "vault", "type_singular")
}

// =============================================================================
// Project URLs
// =============================================================================

func TestURLParseProjectURL(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/2914079/projects/41746046")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assertStringPtr(t, parsed.AccountID, "2914079", "account_id")
	assertStringPtr(t, parsed.ProjectID, "41746046", "project_id")
	assertStringPtr(t, parsed.Type, "project", "type")
}

// =============================================================================
// Type List URLs (no recording_id)
// =============================================================================

// A list names no single item: the resolver refuses it, where the
// hand-written parser reported its type and project.
func TestURLParseTypeListURL(t *testing.T) {
	_, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/todos")
	var outErr *output.Error
	require.True(t, errors.As(err, &outErr), "expected *output.Error, got %T", err)
	assert.Equal(t, output.CodeUsage, outErr.Code)
	assert.Contains(t, outErr.Message, "not an individual item")
}

func TestURLParseTypeListURLWithTrailingSlash(t *testing.T) {
	_, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/messages/")
	var outErr *output.Error
	require.True(t, errors.As(err, &outErr), "expected *output.Error, got %T", err)
	assert.Equal(t, output.CodeUsage, outErr.Code)
	assert.Contains(t, outErr.Message, "not an individual item")
}

// =============================================================================
// Account Only URLs
// =============================================================================

// An account's home names no single item either.
func TestURLParseAccountOnlyURL(t *testing.T) {
	_, err := parseURLWithOutput(t, "https://3.basecamp.com/2914079")
	var outErr *output.Error
	require.True(t, errors.As(err, &outErr), "expected *output.Error, got %T", err)
	assert.Equal(t, output.CodeUsage, outErr.Code)
	assert.Contains(t, outErr.Message, "not an individual item")
}

// =============================================================================
// Fragment Variations
// =============================================================================

// Only a #__recording_{id} fragment names a recording; bc3 writes no other.
func TestURLParseNumericOnlyFragment(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/messages/789#111")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	assert.Nil(t, parsed.CommentID, "a bare numeric fragment is not a comment")
}

func TestURLParseNonNumericFragment(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/messages/789#section-header")
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	// Non-numeric fragment should not be parsed as comment_id
	assert.Nil(t, parsed.CommentID, "comment_id should be nil for non-numeric fragment")
}

// =============================================================================
// Error Cases
// =============================================================================

func TestURLParseFailsForNonBasecampURL(t *testing.T) {
	_, err := parseURLWithOutput(t, "https://github.com/test/repo")
	require.Error(t, err, "expected error for non-Basecamp URL")

	var outErr *output.Error
	require.True(t, errors.As(err, &outErr), "expected *output.Error, got %T", err)
	assert.Equal(t, output.CodeUsage, outErr.Code)
}

func TestURLParseFailsForInvalidPath(t *testing.T) {
	// A valid Basecamp domain but unparseable path
	_, err := parseURLWithOutput(t, "https://3.basecamp.com/notanumber/invalid")
	require.Error(t, err, "expected error for invalid path")
}

// =============================================================================
// Summary Tests
// =============================================================================

func TestURLParseSummaryForMessageWithComment(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/messages/789#__recording_111")
	require.NoError(t, err)

	expected := "Message #789 in project #456, comment #111"
	assert.Equal(t, expected, resp.Summary)
}

func TestURLParseSummaryForTodo(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/todos/789")
	require.NoError(t, err)

	expected := "Todo #789 in project #456"
	assert.Equal(t, expected, resp.Summary)
}

func TestURLParseSummaryForProject(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/projects/456")
	require.NoError(t, err)

	expected := "Project #456"
	assert.Equal(t, expected, resp.Summary)
}

// =============================================================================
// Breadcrumb Tests
// =============================================================================

func TestURLParseBreadcrumbsForMessage(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/messages/789")
	require.NoError(t, err)

	assert.GreaterOrEqual(t, len(resp.Breadcrumbs), 3, "expected at least 3 breadcrumbs")

	// Should have show, comment, comments
	actions := make(map[string]bool)
	for _, bc := range resp.Breadcrumbs {
		actions[bc.Action] = true
	}

	for _, expected := range []string{"show", "comment", "comments"} {
		assert.True(t, actions[expected], "missing breadcrumb action %q", expected)
	}
}

func TestURLParseBreadcrumbsIncludeShowComment(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/messages/789#__recording_111")
	require.NoError(t, err)

	var hasShowComment bool
	for _, bc := range resp.Breadcrumbs {
		if bc.Action == "show-comment" {
			hasShowComment = true
			break
		}
	}

	assert.True(t, hasShowComment, "expected show-comment breadcrumb when comment_id is present")
}

func TestURLParseBreadcrumbsForColumn(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/card_tables/columns/789")
	require.NoError(t, err)

	actions := make(map[string]bool)
	for _, bc := range resp.Breadcrumbs {
		actions[bc.Action] = true
	}

	// Column should have show, columns
	assert.True(t, actions["show"], "missing 'show' breadcrumb for column")
	assert.True(t, actions["columns"], "missing 'columns' breadcrumb for column")
}

func TestURLParseBreadcrumbsForStep(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/0000123/buckets/456/card_tables/steps/789")
	require.NoError(t, err)

	actions := make(map[string]bool)
	for _, bc := range resp.Breadcrumbs {
		actions[bc.Action] = true
	}

	// Step should have complete, uncomplete
	assert.True(t, actions["complete"], "missing 'complete' breadcrumb for step")
	assert.True(t, actions["uncomplete"], "missing 'uncomplete' breadcrumb for step")
}

// =============================================================================
// Command Interface Tests
// =============================================================================

func TestURLCmdCreation(t *testing.T) {
	cmd := NewURLCmd()
	require.NotNil(t, cmd, "NewURLCmd returned nil")
	assert.Equal(t, "url <url>", cmd.Use)
	assert.NotEmpty(t, cmd.Short, "command should have short description")

	// Should have parse subcommand
	parseCmd, _, err := cmd.Find([]string{"parse"})
	require.NoError(t, err, "expected parse subcommand")
	require.NotNil(t, parseCmd, "parse subcommand not found")
	assert.Equal(t, "parse <url>", parseCmd.Use)
}

// =============================================================================
// Helper Functions
// =============================================================================

func assertStringPtr(t *testing.T, got *string, want, name string) {
	t.Helper()
	require.NotNil(t, got, "%s is nil, want %q", name, want)
	assert.Equal(t, want, *got, "%s mismatch", name)
}

// An occurrence URL's recording_id is the whole series, so the response says
// so and points at the occurrence instead of suggesting a comment on the series.
func TestURLParseOccurrenceURL(t *testing.T) {
	url := "https://3.basecamp.com/2914079/buckets/41746046/schedule_entries/789/occurrences/20261022"
	resp, err := parseURLWithOutput(t, url)
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	require.NotNil(t, parsed.OccurrenceDate)
	assert.Equal(t, "20261022", *parsed.OccurrenceDate)
	assert.Equal(t, "789", *parsed.RecordingID)
	assert.Contains(t, resp.Notice, "whole series")
	assert.Contains(t, resp.Notice, "basecamp show "+url+" prints")

	cmds := make([]string, 0, len(resp.Breadcrumbs))
	for _, b := range resp.Breadcrumbs {
		cmds = append(cmds, b.Cmd)
	}
	assert.Equal(t, []string{"basecamp show " + url}, cmds)
	for _, c := range cmds {
		assert.NotContains(t, c, "comments create 789", "a comment on the series ID would miss the occurrence")
	}
}

func TestURLParseOmitsOccurrenceDateForOtherURLs(t *testing.T) {
	resp, err := parseURLWithOutput(t, "https://3.basecamp.com/2914079/buckets/41746046/schedule_entries/789")
	require.NoError(t, err)
	data, ok := resp.Data.(map[string]any)
	require.True(t, ok, "want an object, got %T", resp.Data)
	assert.NotContains(t, data, "occurrence_date")
	assert.Empty(t, resp.Notice)
}

// show resolves a comment fragment first, so the occurrence breadcrumb drops
// it to read the occurrence.
func TestURLParseOccurrenceCommentURL(t *testing.T) {
	url := "https://3.basecamp.com/2914079/buckets/41746046/schedule_entries/789/occurrences/20261022#__recording_555"
	resp, err := parseURLWithOutput(t, url)
	require.NoError(t, err)

	parsed := getParsedURL(t, resp)
	require.NotNil(t, parsed.CommentID)
	assert.Equal(t, "555", *parsed.CommentID)
	require.NotEmpty(t, resp.Breadcrumbs)
	assert.Equal(t, "basecamp show "+strings.TrimSuffix(url, "#__recording_555"), resp.Breadcrumbs[0].Cmd)
}

func TestURLParseAccountScopedOccurrenceURL(t *testing.T) {
	const occurrence = "https://3.basecampapi.com/0099999/schedule_entries/789/occurrences/20261022.json"
	for _, url := range []string{occurrence, occurrence + "#__recording_555"} {
		t.Run(url, func(t *testing.T) {
			resp, err := parseURLWithOutput(t, url)
			require.NoError(t, err)

			require.NotNil(t, getParsedURL(t, resp).OccurrenceDate)
			cmds := make([]string, 0, len(resp.Breadcrumbs))
			for _, b := range resp.Breadcrumbs {
				cmds = append(cmds, b.Cmd)
			}
			assert.Equal(t, []string{"basecamp show " + occurrence}, cmds)
			assert.Contains(t, resp.Notice, "basecamp show "+occurrence+" prints")
		})
	}
}

func TestURLParseReplyBreadcrumbNamesAnAccountOnlyThisRunHas(t *testing.T) {
	saved := &config.Config{AccountID: "99999"}
	fromFlag := &config.Config{AccountID: "99999", Sources: map[string]string{"account_id": string(config.SourceFlag)}}
	for name, tc := range map[string]struct {
		account string
		cfg     *config.Config
		want    string
	}{
		"saved account":       {"0099999", saved, "basecamp comments reply 456 <text>"},
		"another account":     {"99999999", saved, "basecamp comments reply 456 <text> --account 99999999"},
		"account from a flag": {"0099999", fromFlag, "basecamp comments reply 456 <text> --account 0099999"},
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := parseURLWithConfig(t, "https://3.basecamp.com/"+tc.account+"/buckets/1/messages/2#__recording_456", tc.cfg)
			require.NoError(t, err)
			var got string
			for _, b := range resp.Breadcrumbs {
				if b.Action == "reply" {
					got = b.Cmd
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}
