package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/basecamp/mcp/gateway"

	"github.com/basecamp/basecamp-cli/internal/version"
)

// Name identifies the server in the MCP initialize handshake. The version is
// the CLI's own: `basecamp mcp` is the CLI serving MCP, not a separate
// product.
const Name = "basecamp-cli"

// Config selects the served tool surface.
type Config struct {
	// ReadOnly drops every write action from the catalog and refuses write
	// dispatch outright.
	ReadOnly bool
	// Domains narrows the served domains by key ("projects", "todos", ...).
	// Empty means all. Unknown keys are a startup error — fail closed.
	Domains []string
}

// Server wraps the toolkit gateway serving Basecamp's derived catalog,
// dispatching through the CLI's authenticated, account-scoped SDK client.
type Server struct {
	gw *gateway.Server
}

// New derives the catalog and hands it to the gateway, which applies the
// config's domain and read-only filters. Tool calls dispatch through api.
func New(api API, cfg Config) (*Server, error) {
	if api == nil {
		return nil, fmt.Errorf("mcpserver: API client is required")
	}

	cat, err := loadCatalog()
	if err != nil {
		return nil, fmt.Errorf("derive catalog: %w", err)
	}

	gw, err := gateway.New(cat.GatewayDomains(), gateway.Config{
		ReadOnly: cfg.ReadOnly,
		Domains:  cfg.Domains,
		Handler:  dispatcher{api: api}.handle,
	})
	if err != nil {
		return nil, err
	}

	return &Server{gw: gw}, nil
}

// Domains returns the served domains.
func (s *Server) Domains() []gateway.Domain {
	return s.gw.Domains()
}

// BuildMCPServer constructs the SDK MCP server with one gateway tool per
// served domain.
func (s *Server) BuildMCPServer(logger *slog.Logger) *mcp.Server {
	server := s.gw.BuildMCPServer(&mcp.Implementation{Name: Name, Version: version.Version}, logger)
	server.AddReceivingMiddleware(refuseStrayArguments)
	return server
}

// refuseStrayArguments refuses a tool call with fields beside params. The
// gateway reads only action and params and drops the rest, so a card moved with
// its column_id in a "body" of its own reached Basecamp without one.
func refuseStrayArguments(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok {
			if stray := strayArguments(call.Params.Arguments); len(stray) > 0 {
				return gateway.ErrorResult("unknown argument %s beside params. Nothing was sent to Basecamp. Put every field of the action directly in params, its body fields included: {\"action\": \"move_card\", \"params\": {\"cardId\": 1, \"column_id\": 2}}", strings.Join(stray, ", ")), nil
			}
		}
		return next(ctx, method, req)
	}
}

func strayArguments(arguments json.RawMessage) []string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(arguments, &fields) != nil {
		return nil // The gateway refuses arguments that aren't an object.
	}
	var stray []string
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if name != "action" && name != "params" {
			stray = append(stray, strconv.Quote(name))
		}
	}
	return stray
}
