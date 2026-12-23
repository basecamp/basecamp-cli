package commands

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewAPICmd creates the api command for raw API access.
func NewAPICmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "api <verb> <path>",
		Short: "Raw API access",
		Long:  "Make raw API requests to any Basecamp endpoint. Useful for operations not covered by dedicated commands.",
		Example: `  basecamp api get projects.json
  basecamp api post buckets/123/todolists/456/todos.json -d '{"content":"Buy milk"}'`,
	}

	cmd.AddCommand(
		newAPIGetCmd(),
		newAPIPostCmd(),
		newAPIPutCmd(),
		newAPIDeleteCmd(),
	)

	return cmd
}

func newAPIGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <path>",
		Short: "GET request to API",
		Long:  "Make a raw GET request to any Basecamp API endpoint.",
		Example: `  basecamp api get projects.json
  basecamp api get buckets/123/todos/456.json
  basecamp api get https://3.basecampapi.com/999/projects.json`,
		Args: apiPathArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			path, err := parsePath(args[0], app.Config.BaseURL, app.Config.AccountID)
			if err != nil {
				return err
			}
			resp, err := app.Account().Get(cmd.Context(), path)
			if err != nil {
				return convertSDKError(err)
			}

			summary := apiSummary(resp.Data)
			breadcrumbs := apiBreadcrumbs(path)

			return app.OK(resp.Data,
				output.WithSummary(summary),
				output.WithBreadcrumbs(breadcrumbs...),
			)
		},
	}
}

func newAPIPostCmd() *cobra.Command {
	var data string

	cmd := &cobra.Command{
		Use:   "post <path>",
		Short: "POST request to API",
		Long: `Make a raw POST request to any Basecamp API endpoint.

Use --data @file to read the JSON body from a file, or --data - to read the JSON body from stdin:
  printf '{"content":"Buy milk"}' | basecamp api post buckets/1/todolists/2/todos.json --data -`,
		Example: `  basecamp api post buckets/123/todolists/456/todos.json -d '{"content":"Buy milk"}'
  basecamp api post buckets/123/message_boards/789/messages.json -d '{"subject":"Hello","content":"<p>World</p>"}'
  basecamp api post buckets/123/todolists/456/todos.json -d @todo.json`,
		Args: apiPathArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no data
			if data == "" {
				return missingArg(cmd, "--data")
			}

			app := appctx.FromContext(cmd.Context())

			// Refuse a foreign host before the pipe is drained; the rest of the
			// path parse needs the resolved account, so it follows.
			if err := rejectForeignAPIPath(args[0], app.Config.BaseURL); err != nil {
				return err
			}

			data, err := resolveAPIData(cmd, data)
			if err != nil {
				return err
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			path, err := parsePath(args[0], app.Config.BaseURL, app.Config.AccountID)
			if err != nil {
				return err
			}

			// Parse JSON data
			var body any
			if err := json.Unmarshal([]byte(data), &body); err != nil {
				return output.ErrUsageHint(
					"Invalid JSON data",
					fmt.Sprintf("JSON parse error: %v", err),
				)
			}

			resp, err := app.Account().Post(cmd.Context(), path, body)
			if err != nil {
				return convertSDKError(err)
			}

			summary := fmt.Sprintf("POST %s: %s", path, apiSummary(resp.Data))

			return app.OK(resp.Data,
				output.WithSummary(summary),
			)
		},
	}

	cmd.Flags().StringVarP(&data, "data", "d", "", "JSON request body (required); use @file to read from a file, or - for stdin")

	allowDash(cmd, "flag:data")

	return cmd
}

func newAPIPutCmd() *cobra.Command {
	var data string

	cmd := &cobra.Command{
		Use:   "put <path>",
		Short: "PUT request to API",
		Long: `Make a raw PUT request to any Basecamp API endpoint.

Use --data @file to read the JSON body from a file, or --data - to read the JSON body from stdin:
  printf '{"content":"Updated"}' | basecamp api put buckets/1/todos/2.json --data -`,
		Example: `  basecamp api put buckets/123/todos/456.json -d '{"content":"Updated todo"}'
  basecamp api put buckets/123/todos/456.json -d @todo.json`,
		Args: apiPathArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no data
			if data == "" {
				return missingArg(cmd, "--data")
			}

			app := appctx.FromContext(cmd.Context())

			// Refuse a foreign host before the pipe is drained; the rest of the
			// path parse needs the resolved account, so it follows.
			if err := rejectForeignAPIPath(args[0], app.Config.BaseURL); err != nil {
				return err
			}

			data, err := resolveAPIData(cmd, data)
			if err != nil {
				return err
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			path, err := parsePath(args[0], app.Config.BaseURL, app.Config.AccountID)
			if err != nil {
				return err
			}

			// Parse JSON data
			var body any
			if err := json.Unmarshal([]byte(data), &body); err != nil {
				return output.ErrUsageHint(
					"Invalid JSON data",
					fmt.Sprintf("JSON parse error: %v", err),
				)
			}

			resp, err := app.Account().Put(cmd.Context(), path, body)
			if err != nil {
				return convertSDKError(err)
			}

			summary := fmt.Sprintf("PUT %s: %s", path, apiSummary(resp.Data))

			return app.OK(resp.Data,
				output.WithSummary(summary),
			)
		},
	}

	cmd.Flags().StringVarP(&data, "data", "d", "", "JSON request body (required); use @file to read from a file, or - for stdin")

	allowDash(cmd, "flag:data")

	return cmd
}

func newAPIDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "delete <path>",
		Short:   "DELETE request to API",
		Long:    "Make a raw DELETE request to any Basecamp API endpoint.",
		Example: `  basecamp api delete buckets/123/todos/456.json`,
		Args:    apiPathArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			path, err := parsePath(args[0], app.Config.BaseURL, app.Config.AccountID)
			if err != nil {
				return err
			}
			resp, err := app.Account().Delete(cmd.Context(), path)
			if err != nil {
				return convertSDKError(err)
			}

			summary := fmt.Sprintf("DELETE %s", path)

			return app.OK(resp.Data,
				output.WithSummary(summary),
			)
		},
	}
}

// resolveAPIData resolves a --data value to the JSON text to send: "@file" reads
// the named file and "-" reads stdin, as does "@-" for callers used to curl.
// No JSON document starts with "@", so the prefix never hides a literal body.
func resolveAPIData(cmd *cobra.Command, data string) (string, error) {
	file, ok := strings.CutPrefix(data, "@")
	switch {
	case !ok:
		return resolveContentValue(cmd, data, -1, "--data")
	case file == "":
		return "", output.ErrUsageHint(
			"--data @ is missing a file name",
			"Name the file right after the @, as in --data @body.json",
		)
	case file == "-":
		return readStdinContent(cmd, "--data")
	}

	content, err := readFileContent(file, "--data")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(content) == "" {
		return "", output.ErrUsage(fmt.Sprintf("--data file %s is empty", file))
	}
	return content, nil
}

// apiPathArgs validates that exactly one positional arg (the API path) is given.
// Using a custom validator avoids the global transformArgError rewriting the
// message to "ID required" — the api argument is <path>, not <id>.
func apiPathArgs(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return output.ErrUsage("path required")
	}
	return nil
}

// accountSegmentPattern matches a leading /<account-id> segment in an API
// path so it can be dropped — the SDK re-prefixes the configured account. The
// trailing path is optional so a bare "/<account-id>" (no further segments)
// also matches, leaving m[2] empty.
var accountSegmentPattern = regexp.MustCompile(`^/([0-9]+)(/.*)?$`)

// parsePath normalizes the user-supplied API path against the configured base
// URL. It accepts relative paths ("projects.json", "/projects.json") and
// absolute Basecamp URLs whose host matches baseURL — from which the path is
// extracted and a leading /<account-id> segment dropped (the SDK re-prefixes
// the configured account). Absolute URLs on ANY other host are rejected so the
// bearer token is never attached to a request bound for a foreign host.
//
// A leading account segment must match the configured accountID: the SDK
// re-prefixes the configured account, so silently stripping a foreign account
// id would retarget the request (including DELETEs) at the wrong account.
// When accountID is empty (no configured account to compare against), the
// segment is stripped as before.
//
// All leading slashes and a mixed-case scheme are normalized first so neither
// "//https://evil/…" nor "HTTPS://evil/…" can smuggle an absolute URL past the
// host check (URL schemes are case-insensitive per RFC 3986 §3.1).
// rejectForeignAPIPath answers the half of parsePath that needs only the
// configured base URL: an absolute URL on another host is refused outright, so
// credentials never leave the configured host. The account-segment half needs a
// resolved account, so it stays in parsePath — this exists so the host check can
// run before a "-" drains stdin for an invocation that cannot be sent.
func rejectForeignAPIPath(input, baseURL string) error {
	candidate := strings.TrimLeft(input, "/")
	lower := strings.ToLower(candidate)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return nil
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		return output.ErrUsage("invalid API URL: " + input)
	}
	base, baseErr := url.Parse(baseURL)
	if baseErr != nil || base.Host == "" || !sameHostPort(u, base) {
		return output.ErrUsage("API path must be relative or a Basecamp URL on the configured host; refusing to send credentials to " + input)
	}
	return nil
}

func parsePath(input, baseURL, accountID string) (string, error) {
	candidate := strings.TrimLeft(input, "/")
	lower := strings.ToLower(candidate)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		u, err := url.Parse(candidate)
		if err != nil || u.Host == "" {
			return "", output.ErrUsage("invalid API URL: " + input)
		}
		base, baseErr := url.Parse(baseURL)
		if baseErr != nil || base.Host == "" || !sameHostPort(u, base) {
			return "", output.ErrUsage("API path must be relative or a Basecamp URL on the configured host; refusing to send credentials to " + input)
		}
		// Same host: use the path (+ query), dropping a leading /<account-id>
		// — but only when it matches the configured account.
		path := u.EscapedPath()
		if m := accountSegmentPattern.FindStringSubmatch(path); m != nil {
			if accountID != "" && m[1] != accountID {
				return "", output.ErrUsage(fmt.Sprintf("URL is for account %s; refusing to retarget to configured account %s", m[1], accountID))
			}
			// A bare "/<account-id>" leaves m[2] empty; the request targets the
			// account root, so normalize to "/" rather than an empty path.
			if path = m[2]; path == "" {
				path = "/"
			}
		}
		// A same-host URL with no path at all (e.g. "https://host" or a
		// query-only "https://host?foo=bar") leaves path empty since the
		// account-segment pattern can't match ""; normalize to the root.
		if path == "" {
			path = "/"
		}
		if u.RawQuery != "" {
			path += "?" + u.RawQuery
		}
		return path, nil
	}

	// Relative path — return without leading slashes; the SDK prefixes the
	// account path (keeping one here would double-slash and, on Windows,
	// MSYS/Git Bash converts /path to C:\...\path).
	return candidate, nil
}

// sameHostPort reports whether u and base address the same host: hostnames
// compared case-insensitively, ports compared after normalizing an omitted
// port to the scheme default. A matching hostname on a different port is
// still a different origin and must not receive credentials.
func sameHostPort(u, base *url.URL) bool {
	if !strings.EqualFold(u.Hostname(), base.Hostname()) {
		return false
	}
	return effectivePort(u) == effectivePort(base)
}

// effectivePort returns the URL's explicit port, or the scheme's default
// (80 for http, 443 for https) when omitted.
func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if strings.EqualFold(u.Scheme, "http") {
		return "80"
	}
	return "443"
}

// apiSummary generates a summary from the API response.
func apiSummary(data []byte) string {
	// Check if array response
	var arr []any
	if err := json.Unmarshal(data, &arr); err == nil {
		return fmt.Sprintf("%d items", len(arr))
	}

	// Single object - try to get type/title
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return "API response"
	}

	itemType, _ := obj["type"].(string)
	title := ""
	for _, key := range []string{"title", "name", "subject"} {
		if v, ok := obj[key].(string); ok && v != "" {
			title = v
			break
		}
	}

	// Truncate title if too long
	if len(title) > 50 {
		title = title[:47] + "..."
	}

	if itemType != "" && title != "" {
		return fmt.Sprintf("%s: %s", itemType, title)
	}
	if itemType != "" {
		return itemType
	}
	if title != "" {
		return title
	}
	return "API response"
}

// apiBreadcrumbs generates contextual breadcrumbs based on the path.
func apiBreadcrumbs(path string) []output.Breadcrumb {
	// Normalize for pattern matching — parsePath may return bare paths
	// (e.g. "projects.json") or slash-prefixed paths from full URLs.
	matchPath := path
	if !strings.HasPrefix(matchPath, "/") {
		matchPath = "/" + matchPath
	}

	var breadcrumbs []output.Breadcrumb

	// Projects list
	if strings.HasSuffix(matchPath, "/projects.json") {
		breadcrumbs = append(breadcrumbs,
			output.Breadcrumb{
				Action:      "details",
				Cmd:         "basecamp api get projects/<id>.json",
				Description: "Get project details",
			},
			output.Breadcrumb{
				Action:      "list",
				Cmd:         "basecamp projects list",
				Description: "List projects with formatting",
			},
		)
	}

	// Card table
	cardTablePattern := regexp.MustCompile(`/buckets/(\d+)/card_tables/(\d+)\.json`)
	if matches := cardTablePattern.FindStringSubmatch(matchPath); len(matches) > 1 {
		bucket := matches[1]
		breadcrumbs = append(breadcrumbs,
			output.Breadcrumb{
				Action:      "cards",
				Cmd:         fmt.Sprintf("basecamp cards --in %s", bucket),
				Description: "List cards",
			},
			output.Breadcrumb{
				Action:      "columns",
				Cmd:         fmt.Sprintf("basecamp cards columns --in %s", bucket),
				Description: "List columns",
			},
		)
		return breadcrumbs
	}

	// Bucket path
	bucketPattern := regexp.MustCompile(`/buckets/(\d+)`)
	if matches := bucketPattern.FindStringSubmatch(matchPath); len(matches) > 1 {
		bucket := matches[1]
		breadcrumbs = append(breadcrumbs,
			output.Breadcrumb{
				Action:      "project",
				Cmd:         fmt.Sprintf("basecamp api get projects/%s.json", bucket),
				Description: "Get project details",
			},
			output.Breadcrumb{
				Action:      "todos",
				Cmd:         fmt.Sprintf("basecamp todos --in %s", bucket),
				Description: "List todos",
			},
		)
	}

	return breadcrumbs
}
