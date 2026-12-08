package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/names"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// --- A. Guard tests (no-network transport, guards fire before any request) ---

func TestTodolistDescriptionHelpDeclaresHTML(t *testing.T) {
	project := ""
	todosetID := ""
	commands := []*cobra.Command{
		newTodolistsCreateCmd(&project, &todosetID),
		newTodolistsUpdateCmd(&project),
	}

	for _, cmd := range commands {
		flag := cmd.Flags().Lookup("description")
		require.NotNil(t, flag)
		assert.Contains(t, flag.Usage, "rich text HTML")
	}
}

func TestTodolistsPositionSingleRequiresTo(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "789")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Equal(t, "--to is required (1 = top)", e.Message)
}

func TestTodolistsPositionRejectsZeroAndNegative(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")

	cases := []struct {
		name string
		args []string
	}{
		{"single --to 0", []string{"789", "--to", "0"}},
		{"single --to -1", []string{"789", "--to", "-1"}},
		{"bulk --to 0", []string{"701", "702", "--to", "0"}},
		{"bulk --to -1", []string{"701", "702", "--to", "-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := setupTestApp(t)
			project := ""
			cmd := newTodolistsPositionCmd(&project)
			err := executeCommand(cmd, app, tc.args...)

			require.NotNil(t, err)
			var e *output.Error
			require.True(t, errors.As(err, &e))
			assert.Equal(t, "--to must be at least 1 (1 = top)", e.Message)
		})
	}
}

func TestTodolistsPositionAcceptsPositionAlias(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	// --position 2 satisfies the requirement → guard does not fire; the command
	// reaches the network layer and fails there, not with the usage message.
	err := executeCommand(cmd, app, "789", "--position", "2")

	require.NotNil(t, err)
	var e *output.Error
	if errors.As(err, &e) {
		assert.NotEqual(t, "--to is required (1 = top)", e.Message)
		assert.NotEqual(t, "--to must be at least 1 (1 = top)", e.Message)
	}
}

func TestTodolistsPositionBulkRejectsNonOnePosition(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702", "--to", "2")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, "only supported at position 1")
}

func TestTodolistsPositionBulkAllowsOmittedAndExplicitOne(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")

	for _, args := range [][]string{
		{"701", "702"},
		{"701", "702", "--to", "1"},
	} {
		app, _ := setupTestApp(t)
		project := ""
		cmd := newTodolistsPositionCmd(&project)
		err := executeCommand(cmd, app, args...)

		// Guard must not fire: the error comes from the preflight network call.
		require.NotNil(t, err)
		var e *output.Error
		if errors.As(err, &e) {
			assert.NotContains(t, e.Message, "only supported at position 1")
			assert.NotEqual(t, "--to is required (1 = top)", e.Message)
		}
	}
}

func TestTodolistsPositionEmptyAfterExtraction(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	// A bare comma extracts to zero IDs — must report the missing-arg usage error.
	err := executeCommand(cmd, app, ",", "--to", "1")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Equal(t, "<id|url>... required", e.Message)
}

func TestTodolistsPositionInvalidID(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "abc", "--to", "1")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Equal(t, "Invalid todolist ID", e.Message)
}

func TestTodolistsPositionDuplicateID(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "701")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, "Duplicate todolist ID 701")
}

func TestTodolistsPositionURLArgPassesValidation(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	app, _ := setupTestApp(t)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	// A todolist URL should extract its ID and get past validation, reaching the
	// network layer (which fails) — not a "Invalid todolist ID" usage error.
	err := executeCommand(cmd, app,
		"https://3.basecamp.com/0099999/buckets/2/todolists/789", "--to", "1")

	require.NotNil(t, err)
	var e *output.Error
	if errors.As(err, &e) {
		assert.NotEqual(t, output.CodeUsage, e.Code, "the URL was refused: %s", e.Message)
	}
}

func TestTodolistsPositionRejectsWrongURLType(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")

	cases := []struct {
		name string
		url  string
	}{
		{"todo URL", "https://3.basecamp.com/0099999/buckets/2/todos/789"},
		{"card URL", "https://3.basecamp.com/0099999/buckets/2/card_tables/cards/789"},
		{"todolists collection URL", "https://3.basecamp.com/0099999/buckets/2/todolists"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := setupTestApp(t)
			project := ""
			cmd := newTodolistsPositionCmd(&project)
			err := executeCommand(cmd, app, tc.url, "--to", "1")

			require.NotNil(t, err)
			var e *output.Error
			require.True(t, errors.As(err, &e))
			assert.Contains(t, e.Message, "Expected a todolist URL")
		})
	}
}

// --- B. Request-level tests (httptest server records methods/paths/bodies) ---

type recordedRequest struct {
	method string
	path   string
	body   map[string]any
}

type requestRecorder struct {
	mu       sync.Mutex
	requests []recordedRequest
}

func (r *requestRecorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var body map[string]any
	if req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		if len(data) > 0 {
			_ = json.Unmarshal(data, &body)
		}
	}
	r.requests = append(r.requests, recordedRequest{
		method: req.Method,
		path:   req.URL.Path,
		body:   body,
	})
}

func (r *requestRecorder) puts() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []recordedRequest
	for _, req := range r.requests {
		if req.method == http.MethodPut {
			out = append(out, req)
		}
	}
	return out
}

// todolistGetResponse describes a canned Get response for a todolist ID.
type todolistGetResponse struct {
	status    int
	parentID  int64
	bucketID  int64
	completed bool
	nilParent bool
	nilBucket bool
}

// putHijack is a sentinel putStatus value that makes the server drop the
// connection mid-request, forcing a raw transport error.
const putHijack = -1

// newTodolistsPositionServer builds an httptest server. getResponses maps a
// todolist ID to its Get response; putStatus maps a todolist ID to the status
// its reposition PUT returns (defaults to 204 when absent). A putStatus value of
// putHijack simulates a transport failure by dropping the connection before any
// response, so the SDK surfaces a raw (non-*basecamp.Error) error.
func newTodolistsPositionServer(t *testing.T, rec *requestRecorder, getResponses map[int64]todolistGetResponse, putStatus map[int64]int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/position.json") {
			id := idFromPositionPath(r.URL.Path)
			status := http.StatusNoContent
			if s, ok := putStatus[id]; ok {
				status = s
			}
			if status == putHijack {
				// Drop the connection mid-request → client sees a transport
				// error, not an HTTP status.
				hj, ok := w.(http.Hijacker)
				require.True(t, ok, "test server must support hijacking")
				conn, _, err := hj.Hijack()
				require.NoError(t, err)
				_ = conn.Close()
				return
			}
			w.WriteHeader(status)
			if status >= 400 {
				// error_description becomes the SDK error Hint — lets tests
				// assert the underlying hint is preserved, not overwritten.
				fmt.Fprint(w, `{"error":"denied","error_description":"check your role"}`)
			}
			return
		}

		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/todolists/") {
			id := idFromGetPath(r.URL.Path)
			resp, ok := getResponses[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"error":"not found"}`)
				return
			}
			if resp.status != 0 && resp.status != http.StatusOK {
				w.WriteHeader(resp.status)
				fmt.Fprintf(w, `{"error":"not found"}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, todolistJSON(id, resp))
			return
		}

		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(server.Close)
	return server
}

func idFromPositionPath(path string) int64 {
	// .../todosets/todolists/{id}/position.json
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if p == "todolists" && i+1 < len(parts) {
			var id int64
			fmt.Sscanf(parts[i+1], "%d", &id)
			return id
		}
	}
	return 0
}

func idFromGetPath(path string) int64 {
	// .../todolists/{id}
	parts := strings.Split(path, "/")
	last := parts[len(parts)-1]
	last = strings.TrimSuffix(last, ".json")
	var id int64
	fmt.Sscanf(last, "%d", &id)
	return id
}

func todolistJSON(id int64, resp todolistGetResponse) string {
	parent := fmt.Sprintf(`,"parent":{"id":%d,"title":"Set","type":"Todoset"}`, resp.parentID)
	if resp.nilParent {
		parent = ""
	}
	bucket := fmt.Sprintf(`,"bucket":{"id":%d,"name":"Proj","type":"Project"}`, resp.bucketID)
	if resp.nilBucket {
		bucket = ""
	}
	return fmt.Sprintf(`{"id":%d,"name":"List %d","completed":%t%s%s}`,
		id, id, resp.completed, parent, bucket)
}

// newRequestLevelApp wires an app to a live test server URL.
func newRequestLevelApp(t *testing.T, serverURL string) (*appctx.App, *bytes.Buffer) {
	t.Helper()
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	buf := &bytes.Buffer{}
	cfg := &config.Config{AccountID: "99999"}
	authMgr := auth.NewManager(cfg, nil)
	sdkClient := basecamp.NewClient(
		&basecamp.Config{BaseURL: serverURL},
		&testTokenProvider{},
		basecamp.WithMaxRetries(1),
		// Keep any retry backoff near-instant so transport-failure tests
		// don't stall on exponential waits.
		basecamp.WithBaseDelay(time.Millisecond),
		basecamp.WithMaxJitter(0),
	)
	nameResolver := names.NewResolver(sdkClient, authMgr, cfg.AccountID)

	app := &appctx.App{
		Config: cfg,
		Auth:   authMgr,
		SDK:    sdkClient,
		Names:  nameResolver,
		Output: output.New(output.Options{Format: output.FormatJSON, Writer: buf}),
	}
	app.Flags.Hints = true // emit breadcrumbs (stripped otherwise)
	return app, buf
}

func TestTodolistsPositionBulkReverseOrderAndBodies(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {parentID: 10, bucketID: 20},
		703: {parentID: 10, bucketID: 20},
	}
	server := newTodolistsPositionServer(t, rec, gets, nil)
	app, buf := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702", "703")
	require.NoError(t, err)

	puts := rec.puts()
	require.Len(t, puts, 3)
	// Reverse apply order: 703, 702, 701; each body {"position":1}.
	assert.Equal(t, int64(703), idFromPositionPath(puts[0].path))
	assert.Equal(t, int64(702), idFromPositionPath(puts[1].path))
	assert.Equal(t, int64(701), idFromPositionPath(puts[2].path))
	for _, p := range puts {
		assert.Contains(t, p.path, "/todosets/todolists/")
		assert.Equal(t, float64(1), p.body["position"])
	}

	// Output shape: typed top→bottom order, not reversed.
	env := decodeEnvelope(t, buf)
	assert.True(t, env.OK)
	assert.Equal(t, true, env.Data["repositioned"])
	assert.Equal(t, float64(1), env.Data["position"])
	assert.Equal(t, []any{float64(701), float64(702), float64(703)}, env.Data["todolist_ids"])
}

func TestTodolistsPositionSingleBody(t *testing.T) {
	rec := &requestRecorder{}
	server := newTodolistsPositionServer(t, rec, nil, nil)
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "789", "--to", "3")
	require.NoError(t, err)

	puts := rec.puts()
	require.Len(t, puts, 1)
	assert.Equal(t, int64(789), idFromPositionPath(puts[0].path))
	assert.Equal(t, float64(3), puts[0].body["position"])
}

func TestTodolistsPositionRejectsDifferentParents(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {parentID: 11, bucketID: 20},
	}
	server := newTodolistsPositionServer(t, rec, gets, nil)
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, "different todoset")
	assert.Empty(t, rec.puts(), "no PUT should be issued when preflight fails")
}

func TestTodolistsPositionRejectsNilParentOrBucket(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {nilParent: true, bucketID: 20},
	}
	server := newTodolistsPositionServer(t, rec, gets, nil)
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, "missing its todoset or project context")
	assert.Empty(t, rec.puts())
}

func TestTodolistsPositionRejectsCompletedList(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {parentID: 10, bucketID: 20, completed: true},
	}
	server := newTodolistsPositionServer(t, rec, gets, nil)
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, "#702")
	assert.Contains(t, e.Message, "completed")
	assert.Empty(t, rec.puts())
}

func TestTodolistsPositionPreflightFailureMeansZeroMutations(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {status: http.StatusNotFound},
	}
	server := newTodolistsPositionServer(t, rec, gets, nil)
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702")

	require.NotNil(t, err)
	assert.Empty(t, rec.puts(), "a preflight Get failure must issue no PUTs")
}

func TestTodolistsPositionPartialFailureAccounting(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {parentID: 10, bucketID: 20},
		703: {parentID: 10, bucketID: 20},
	}
	// Apply order is 703, 702, 701. Fail on 702 (the second PUT).
	server := newTodolistsPositionServer(t, rec, gets, map[int64]int{702: http.StatusForbidden})
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702", "703")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	// One applied (703) before failing at 702.
	assert.Contains(t, e.Message, "Reordered 1 of 3 todolists; failed at #702")
	// Underlying error classification is preserved, not reclassified as usage.
	assert.Equal(t, "forbidden", e.Code)
	assert.Equal(t, http.StatusForbidden, e.HTTPStatus)
	// Both the original SDK hint and the rerun hint survive.
	assert.Contains(t, e.Hint, "check your role")
	assert.Contains(t, e.Hint, "Rerun the whole command")

	// Exactly two PUTs recorded: it stopped instead of continuing to 701.
	assert.Len(t, rec.puts(), 2)
}

// A single-list PUT failure means zero mutations: the error is surfaced with
// its own classification, with no accounting prefix and no false claim that the
// todoset is in an intermediate order.
func TestTodolistsPositionSingleFailureSurfacesUnderlyingError(t *testing.T) {
	rec := &requestRecorder{}
	server := newTodolistsPositionServer(t, rec, nil, map[int64]int{789: http.StatusNotFound})
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "789", "--to", "3")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Equal(t, "not_found", e.Code, "must not be reclassified as usage")
	assert.Equal(t, http.StatusNotFound, e.HTTPStatus)
	assert.NotContains(t, e.Message, "Reordered")
	assert.NotContains(t, e.Hint, "intermediate order")
	assert.Len(t, rec.puts(), 1)
}

// When the very first applied PUT in a bulk run fails, nothing has been
// mutated yet — the error is surfaced directly, with no accounting prefix and
// no intermediate-order claim, and exactly one PUT is recorded.
func TestTodolistsPositionBulkFirstPutFailureMeansZeroApplied(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {parentID: 10, bucketID: 20},
	}
	// Apply order is 702 then 701; fail on the first PUT (702).
	server := newTodolistsPositionServer(t, rec, gets, map[int64]int{702: http.StatusNotFound})
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Equal(t, "not_found", e.Code)
	assert.NotContains(t, e.Message, "Reordered")
	assert.NotContains(t, e.Hint, "intermediate order")
	assert.Len(t, rec.puts(), 1, "stopped after the first failing PUT")
}

// A raw transport failure after a successful PUT must still warn that the
// todoset is partially reordered: non-usage code, applied-count accounting, the
// rerun hint, and the raw cause preserved.
func TestTodolistsPositionPartialTransportFailureWarnsIntermediate(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 10, bucketID: 20},
		702: {parentID: 10, bucketID: 20},
		703: {parentID: 10, bucketID: 20},
	}
	// Apply order is 703, 702, 701. 703 succeeds; 702's connection is dropped.
	server := newTodolistsPositionServer(t, rec, gets, map[int64]int{702: putHijack})
	app, _ := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702", "703")

	require.NotNil(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.NotEqual(t, "usage", e.Code, "transport failure must not be classified as usage")
	assert.Contains(t, e.Message, "Reordered 1 of 3 todolists; failed at #702")
	assert.Contains(t, e.Hint, "intermediate order", "operator must be warned of the partial reorder")
	assert.NotNil(t, e.Cause, "raw transport cause preserved")
	// The transport failure may be retried, so assert on which lists were
	// touched rather than a raw request count: 703 applied, 702 attempted,
	// and 701 never reached (the loop stopped).
	touched := map[int64]bool{}
	for _, p := range rec.puts() {
		touched[idFromPositionPath(p.path)] = true
	}
	assert.True(t, touched[703], "703 should have been repositioned")
	assert.True(t, touched[702], "702 should have been attempted")
	assert.False(t, touched[701], "701 must not be attempted after the failure")
}

func TestTodolistsPositionBulkBreadcrumbUsesPreflightData(t *testing.T) {
	rec := &requestRecorder{}
	gets := map[int64]todolistGetResponse{
		701: {parentID: 55, bucketID: 66},
		702: {parentID: 55, bucketID: 66},
	}
	server := newTodolistsPositionServer(t, rec, gets, nil)
	app, buf := newRequestLevelApp(t, server.URL)
	// Configure an unrelated project — the breadcrumb must ignore it.
	app.Config.ProjectID = "999"

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "701", "702")
	require.NoError(t, err)

	env := decodeEnvelope(t, buf)
	require.NotEmpty(t, env.Breadcrumbs)
	joined := breadcrumbCmds(env)
	assert.Contains(t, joined, "--in 66")
	assert.Contains(t, joined, "--todoset 55")
	assert.NotContains(t, joined, "--in 999")
}

func TestTodolistsPositionSingleBreadcrumbContextKnown(t *testing.T) {
	rec := &requestRecorder{}
	server := newTodolistsPositionServer(t, rec, nil, nil)
	app, buf := newRequestLevelApp(t, server.URL)

	project := "myproj"
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "789", "--to", "1")
	require.NoError(t, err)

	env := decodeEnvelope(t, buf)
	require.NotEmpty(t, env.Breadcrumbs)
	joined := breadcrumbCmds(env)
	assert.Contains(t, joined, "basecamp todolists show 789 --in myproj")
	assert.Contains(t, joined, "basecamp todolists list --in myproj")
}

func TestTodolistsPositionSingleBreadcrumbProjectFromURL(t *testing.T) {
	rec := &requestRecorder{}
	server := newTodolistsPositionServer(t, rec, nil, nil)
	app, buf := newRequestLevelApp(t, server.URL)

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app,
		"https://3.basecamp.com/0099999/buckets/42/todolists/789", "--to", "1")
	require.NoError(t, err)

	env := decodeEnvelope(t, buf)
	require.NotEmpty(t, env.Breadcrumbs)
	joined := breadcrumbCmds(env)
	assert.Contains(t, joined, "--in 42")
}

func TestTodolistsPositionSingleBreadcrumbContextAbsent(t *testing.T) {
	rec := &requestRecorder{}
	server := newTodolistsPositionServer(t, rec, nil, nil)
	app, buf := newRequestLevelApp(t, server.URL)
	// No project anywhere.

	project := ""
	cmd := newTodolistsPositionCmd(&project)
	err := executeCommand(cmd, app, "789", "--to", "1")
	require.NoError(t, err)

	// Exactly one request: the PUT. No project-resolution GETs.
	require.Len(t, rec.requests, 1)
	assert.Equal(t, http.MethodPut, rec.requests[0].method)

	env := decodeEnvelope(t, buf)
	assert.Empty(t, env.Breadcrumbs, "no breadcrumbs when no project context is known")
}

// --- helpers ---

type testEnvelope struct {
	OK          bool             `json:"ok"`
	Data        map[string]any   `json:"data"`
	Summary     string           `json:"summary"`
	Breadcrumbs []map[string]any `json:"breadcrumbs"`
}

func decodeEnvelope(t *testing.T, buf *bytes.Buffer) testEnvelope {
	t.Helper()
	var env testEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	return env
}

func breadcrumbCmds(env testEnvelope) string {
	var b strings.Builder
	for _, bc := range env.Breadcrumbs {
		if cmd, ok := bc["cmd"].(string); ok {
			b.WriteString(cmd)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// --- Client-visibility create tests (from #554) ---

// mockTodolistCreateTransport resolves the todoset via the project dock and
// captures the POST body sent to create a todolist.
type mockTodolistCreateTransport struct {
	capturedBody []byte
}

func (t *mockTodolistCreateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		if strings.Contains(req.URL.Path, "/projects.json") {
			body = `[{"id": 123, "name": "Test Project"}]`
		} else if strings.Contains(req.URL.Path, "/projects/") {
			body = `{"id": 123, "dock": [{"name": "todoset", "id": 777, "enabled": true}]}`
		} else {
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	if req.Method == "POST" && strings.Contains(req.URL.Path, "/todolists.json") {
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			t.capturedBody = body
			req.Body.Close()
		}
		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(`{"id": 999, "name": "My list"}`)),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

func TestTodolistsCreateHasVisibleToClientsFlag(t *testing.T) {
	cmd := NewTodolistsCmd()
	createCmd, _, err := cmd.Find([]string{"create"})
	require.NoError(t, err)

	flag := createCmd.Flags().Lookup("visible-to-clients")
	require.NotNil(t, flag, "expected --visible-to-clients flag on todolists create")
}

func TestTodolistsCreateDefaultOmitsVisibleToClients(t *testing.T) {
	transport := &mockTodolistCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewTodolistsCmd()
	err := executeMessagesCommand(cmd, app, "create", "My list")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))

	_, ok := body["visible_to_clients"]
	assert.False(t, ok, "expected visible_to_clients to be omitted when flag is not set")
}

func TestTodolistsCreateVisibleToClientsTrue(t *testing.T) {
	transport := &mockTodolistCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewTodolistsCmd()
	err := executeMessagesCommand(cmd, app, "create", "My list", "--visible-to-clients")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))

	assert.Equal(t, true, body["visible_to_clients"])
}

func TestTodolistsCreateVisibleToClientsFalse(t *testing.T) {
	transport := &mockTodolistCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewTodolistsCmd()
	err := executeMessagesCommand(cmd, app, "create", "My list", "--visible-to-clients=false")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))

	val, ok := body["visible_to_clients"]
	require.True(t, ok, "expected visible_to_clients present for explicit --visible-to-clients=false")
	assert.Equal(t, false, val)
}
