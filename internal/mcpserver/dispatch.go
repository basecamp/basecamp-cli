package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/mcp/catalog"
	"github.com/basecamp/mcp/gateway"
)

// API is the slice of the basecamp-sdk client the dispatcher drives. The
// CLI's *basecamp.AccountClient satisfies it; the client carries auth, token
// refresh, retry, account scoping, and base URL resolution, so the
// dispatcher only assembles paths and bodies.
//
// The four verbs serve every model operation but the feed's two poll lanes.
// The recordings and comments services serve the composite actions (see
// composite.go and filing.go), which are SDK compositions rather than single
// requests and so cannot be assembled from a method and a path. The event feed service serves
// poll_events and poll_inbox, whose refusals carry the data a consumer resumes
// from and whose bodies the verbs above throw away (see feed.go).
//
// Every one of them is required rather than probed for. The catalog derives
// from the model and always carries these actions, so a client that satisfied
// only the verbs would advertise actions it then failed as internal errors —
// a promise nothing keeps. Required here, that mismatch cannot exist, and the
// compiler is what says so.
type API interface {
	Get(ctx context.Context, path string) (*basecamp.Response, error)
	Post(ctx context.Context, path string, body any) (*basecamp.Response, error)
	Put(ctx context.Context, path string, body any) (*basecamp.Response, error)
	Delete(ctx context.Context, path string) (*basecamp.Response, error)

	Recordings() *basecamp.RecordingsService
	Comments() *basecamp.CommentsService
	EventFeed() *basecamp.EventFeedService

	// The typed reads and the project dock that move and copy resolve a
	// recording and its destination through (see filing.go).
	Projects() *basecamp.ProjectsService
	Cards() *basecamp.CardsService
	CardColumns() *basecamp.CardColumnsService
	Messages() *basecamp.MessagesService
	Documents() *basecamp.DocumentsService
	Uploads() *basecamp.UploadsService
	CloudFiles() *basecamp.CloudFilesService
	GoogleDocuments() *basecamp.GoogleDocumentsService
	Vaults() *basecamp.VaultsService
	Schedules() *basecamp.SchedulesService
	Checkins() *basecamp.CheckinsService
	Forwards() *basecamp.ForwardsService
	Todolists() *basecamp.TodolistsService
	Todos() *basecamp.TodosService

	// Embeds for the URLs in rich text (see richtext.go).
	Embeds() *basecamp.EmbedsService
}

// The CLI hands its account-scoped client straight to New.
var _ API = (*basecamp.AccountClient)(nil)

// dispatcher turns catalog operations into basecamp-sdk requests.
//
// Calling convention: the tool call's params object carries the operation's
// path and query parameters by name, and every remaining entry becomes a
// request body property. The describe action serves the schema for all
// three. Failures are in-band isError results per MCP convention.
type dispatcher struct {
	api API
}

func (d dispatcher) handle(ctx context.Context, dom gateway.Domain, op gateway.Operation, params map[string]any) (*mcp.CallToolResult, error) {
	domain, ok := dom.(*catalog.Domain)
	if !ok {
		return gateway.ErrorResult("internal error: domain %q is not a catalog domain", dom.Name()), nil
	}
	full, ok := domain.Operation(op.Action)
	if !ok {
		return gateway.ErrorResult("internal error: action %q not in domain %q", op.Action, dom.Name()), nil
	}

	// Composite actions are SDK compositions, not model operations: they
	// have no method and no path to assemble, so they are served before
	// buildRequest ever looks for one.
	if composite, ok := compositeHandlers[dom.Name()+"."+op.Action]; ok {
		return composite(ctx, d.api, full, params)
	}
	// Rich text becomes HTML before mentions are folded into it: the mention
	// markup goes inside the first block, which Markdown doesn't have yet.
	notes, err := convertRichText(ctx, d.api, full, params)
	if err != nil {
		return gateway.ErrorResult("%v", err), nil
	}
	// A model operation may still carry a composite parameter, consumed
	// here rather than sent: mentions on messages.create_comment.
	if err := expandMentions(ctx, d.api, dom.Name(), op.Action, params); err != nil {
		return gateway.ErrorResult("%v", err), nil
	}

	if isFeedOperation(full.ID) {
		// The feed's refusals carry the data a consumer resumes from, which
		// the raw path throws away; see feed.go.
		return d.dispatchFeed(ctx, full, params), nil
	}

	result, err := d.request(ctx, full, params)
	if err != nil {
		return nil, err
	}
	return withNotes(result, notes), nil
}

// request sends a model operation and renders Basecamp's answer.
func (d dispatcher) request(ctx context.Context, full *catalog.Operation, params map[string]any) (*mcp.CallToolResult, error) {
	path, body, err := buildRequest(full, params)
	if err != nil {
		return gateway.ErrorResult("%v", err), nil
	}

	resp, err := d.call(ctx, full.Method, path, body)
	if err != nil {
		if apiErr, ok := errors.AsType[*basecamp.Error](err); ok &&
			full.ID == "ReplaceScheduleEntry" && apiErr.HTTPStatus >= 300 && apiErr.HTTPStatus < 400 {
			// Basecamp redirects a recurring event's update to one of its
			// occurrences, and the SDK follows no redirect of a write.
			return gateway.ErrorResult("%v. Nothing was changed. If the event recurs, that is why: this action can't update a recurring event, so edit it in Basecamp", err), nil
		}
		return gateway.ErrorResult("%v", err), nil
	}
	if data := bytes.TrimSpace(resp.Data); len(data) == 0 || bytes.Equal(data, []byte("null")) {
		// Completions, repositions, and deletes answer 204 with no body
		// (the SDK normalizes those to JSON null); surface the status so
		// the caller knows the write landed.
		result := map[string]any{"status": resp.StatusCode}
		if location := resp.Headers.Get("Location"); location != "" {
			result["location"] = location
		}
		return gateway.JSONResult(result)
	}
	if next := nextPage(resp.Headers); next > 0 {
		// Paginated listings surface the Link rel="next" page to pass back
		// as the action's page parameter.
		wrapped, err := json.Marshal(map[string]any{"next_page": next, "results": resp.Data})
		if err == nil {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(wrapped)}}}, nil
		}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(resp.Data)}}}, nil
}

// nextPage extracts the page number from a geared_pagination Link
// rel="next" header, 0 when there is none. Basecamp pages by number: when a
// listing has more, the result is wrapped as {"next_page": N, "results": ...}
// and the caller passes N back as the action's page parameter — a number, to
// match the page parameter's integer schema.
func nextPage(headers http.Header) int {
	for _, link := range headers.Values("Link") {
		for part := range strings.SplitSeq(link, ",") {
			if !strings.Contains(part, `rel="next"`) {
				continue
			}
			start := strings.Index(part, "<")
			end := strings.Index(part, ">")
			if start < 0 || end <= start+1 {
				continue
			}
			u, err := url.Parse(part[start+1 : end])
			if err != nil {
				continue
			}
			if page, err := strconv.Atoi(u.Query().Get("page")); err == nil && page > 0 {
				return page
			}
		}
	}
	return 0
}

func (d dispatcher) call(ctx context.Context, method, path string, body any) (*basecamp.Response, error) {
	switch method {
	case "GET":
		return d.api.Get(ctx, path)
	case "POST":
		return d.api.Post(ctx, path, body)
	case "PUT":
		return d.api.Put(ctx, path, body)
	case "DELETE":
		// No catalog DELETE takes a body; buildRequest already rejected
		// stray params for body-less operations.
		return d.api.Delete(ctx, path)
	default:
		return nil, fmt.Errorf("internal error: unsupported method %s", method)
	}
}

// buildRequest resolves the operation's path template and query string from
// params and gathers the remaining entries into the request body. Missing
// path parameters, stray parameters, and non-scalar path or query values are
// errors pointing at the describe action.
func buildRequest(op *catalog.Operation, params map[string]any) (string, any, error) {
	if op.Action == "ungroup_todolist_group" {
		if err := refuseUngroupIntoItself(params); err != nil {
			return "", nil, err
		}
	}

	consumed := map[string]bool{}

	path := op.Path
	for _, p := range op.Params {
		if p.In != "path" {
			continue
		}
		raw, ok := params[p.Name]
		if !ok {
			return "", nil, fmt.Errorf("missing required path parameter %q for action %q (describe the action for its schema)", p.Name, op.Action)
		}
		value, err := scalarString(raw)
		if err != nil {
			return "", nil, fmt.Errorf("path parameter %q: %w", p.Name, err)
		}
		path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(value))
		consumed[p.Name] = true
	}

	query := url.Values{}
	for _, p := range op.Params {
		if p.In != "query" {
			continue
		}
		raw, ok := params[p.Name]
		if !ok {
			if p.Required {
				return "", nil, fmt.Errorf("missing required query parameter %q for action %q (describe the action for its schema)", p.Name, op.Action)
			}
			continue
		}
		// Rails-style array parameters (assignee_ids[], type_names[], ...)
		// repeat the bracketed name once per element.
		if items, isArray := raw.([]any); isArray {
			if !strings.HasSuffix(p.Name, "[]") {
				return "", nil, fmt.Errorf("query parameter %q: must be a string, number, or boolean, got %T", p.Name, raw)
			}
			for _, item := range items {
				value, err := scalarString(item)
				if err != nil {
					return "", nil, fmt.Errorf("query parameter %q: %w", p.Name, err)
				}
				query.Add(p.Name, value)
			}
		} else {
			value, err := scalarString(raw)
			if err != nil {
				return "", nil, fmt.Errorf("query parameter %q: %w", p.Name, err)
			}
			query.Set(p.Name, value)
		}
		consumed[p.Name] = true
	}

	body := map[string]any{}
	for name, value := range params {
		if consumed[name] {
			continue
		}
		if op.Body == nil {
			return "", nil, fmt.Errorf("unknown parameter %q for action %q (describe the action for its schema)", name, op.Action)
		}
		if !bodyAllows(op, name) {
			return "", nil, fmt.Errorf("unknown parameter %q for action %q (describe the action for its body schema)", name, op.Action)
		}
		body[name] = value
	}

	if len(query) > 0 {
		// A template may carry a fixed query of its own
		// (todolists/{id}.json?ungroup=true); the parameters join it.
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		path += separator + query.Encode()
	}
	if len(body) == 0 && (op.Body == nil || !op.BodyRequired) {
		return path, nil, nil
	}
	return path, body, nil
}

// bodyAllows reports whether the operation's body schema accepts a property
// named name. A schema without declared properties passes everything
// through; otherwise unknown names are rejected unless additionalProperties
// allows them. This is a typo guard, not schema validation: types, required
// properties, and nested constraints are the API's to enforce, and its
// errors come back in-band.
func bodyAllows(op *catalog.Operation, name string) bool {
	properties, ok := op.Body["properties"].(map[string]any)
	if !ok {
		return true
	}
	if _, ok := properties[name]; ok {
		return true
	}
	if extra, present := op.Body["additionalProperties"]; present {
		allowed, isBool := extra.(bool)
		return !isBool || allowed
	}
	return false
}

// refuseUngroupIntoItself stops a group's to-dos being moved to the group they
// are already in, which Basecamp would trash with them in it. Basecamp reads an
// ID leniently (" 456", "456x"), so a parent_id that isn't a plain one is
// refused too, rather than sent on as some other record's.
func refuseUngroupIntoItself(params map[string]any) error {
	parent, ok := params["parent_id"]
	if !ok {
		return nil
	}

	parentID, err := recordID(parent)
	if err != nil {
		return fmt.Errorf("parameter \"parent_id\": %w", err)
	}
	groupID, err := recordID(params["groupId"])
	if err != nil {
		return fmt.Errorf("parameter \"groupId\": %w", err)
	}
	if parentID == groupID {
		return fmt.Errorf("parent_id names the group being ungrouped: name another to-do list or group, or leave it out to use the list that holds the group")
	}
	return nil
}

func recordID(value any) (int64, error) {
	text, err := scalarString(value)
	if err != nil {
		return 0, err
	}
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("must be an ID, got %q", text)
	}
	return id, nil
}

// scalarString renders a JSON-decoded path or query value for the wire.
func scalarString(value any) (string, error) {
	switch v := value.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	default:
		return "", fmt.Errorf("must be a string, number, or boolean, got %T", value)
	}
}
