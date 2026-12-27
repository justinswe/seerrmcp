// Package server serves MCP over stateless HTTP.
package server

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/justinswe/std/errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listTTL is how long a client may reuse the tool list, which changes only with a release.
const listTTL = time.Hour

// Options configures the MCP handler.
type Options struct {
	// Version is reported to clients as the server version.
	Version string
	// AuthToken is the bearer token every MCP request must present.
	AuthToken string
}

// NewHandler returns the HTTP handler for the MCP endpoint and the health probe.
func NewHandler(opts Options) (http.Handler, error) {
	token := strings.TrimSpace(opts.AuthToken)
	if token == "" {
		return nil, errors.New("--mcp-auth-token is required")
	}
	mcpServer := newMCPServer(opts)
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return mcpServer },
		&mcp.StreamableHTTPOptions{
			Stateless:                    true,
			JSONResponse:                 true,
			PropagateRequestCancellation: true,
		},
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	// The spec requires a 403 for a foreign Origin, so that check runs before authentication.
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(requireBearer(token, streamable)))
	return mux, nil
}

// newMCPServer builds the MCP server that answers every request.
func newMCPServer(opts Options) *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "seerrmcp", Version: opts.Version}, &mcp.ServerOptions{
		// Naming the capabilities drops the SDK's default logging capability, which the spec deprecates.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = int(listTTL.Milliseconds())
			// Shared caches must not answer for an endpoint that needs a token.
			c.CacheScope = "private"
		},
	})
}

// requireBearer rejects requests that do not present the token.
func requireBearer(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, presented, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		valid := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(presented)), []byte(token)) == 1
		if !strings.EqualFold(scheme, "Bearer") || !valid {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
