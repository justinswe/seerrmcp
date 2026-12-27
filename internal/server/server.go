// Package server serves Seerr media requests as MCP tools over stateless HTTP.
package server

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/justinswe/std/errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"golang.org/x/time/rate"
)

const (
	// minTokenLength makes guessing the token hopeless.
	minTokenLength = 32
	// maxRequestBody caps a tool call, which is a few hundred bytes.
	maxRequestBody = 64 << 10
	// callsPerSecond and callBurst cap what the token can ask of Seerr.
	callsPerSecond = 5
	callBurst      = 30
)

// listTTL is how long a client may reuse the tool list, which changes only with a release.
const listTTL = time.Hour

// Options configures the MCP handler.
type Options struct {
	// Version is reported to clients as the server version.
	Version string
	// AuthToken is the bearer token every MCP request must present, at least 32 characters long.
	AuthToken string
	// SeerrURL is the address of Seerr, without the API path.
	SeerrURL string
	// SeerrAPIKey is the API key from the Seerr settings.
	SeerrAPIKey string
	// SeerrUserID is the Seerr user the tools act as, whose permissions limit them.
	SeerrUserID int
}

// NewHandler returns the HTTP handler for the MCP endpoint and the health probe.
func NewHandler(opts Options) (http.Handler, error) {
	token := strings.TrimSpace(opts.AuthToken)
	if len(token) < minTokenLength {
		return nil, errors.Errorf("--mcp-auth-token must have at least %d characters", minTokenLength)
	}
	seerr, err := newSeerrClient(opts.SeerrURL, opts.SeerrAPIKey, opts.SeerrUserID)
	if err != nil {
		return nil, err
	}
	mcpServer := newMCPServer(opts)
	mcpServer.AddReceivingMiddleware(limitRate)
	if err := addTools(mcpServer, seerr); err != nil {
		return nil, err
	}
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return mcpServer },
		&mcp.StreamableHTTPOptions{
			Stateless:                    true,
			JSONResponse:                 true,
			PropagateRequestCancellation: true,
			MaxRequestBodyBytes:          maxRequestBody,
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
		Instructions: instructions,
		// Naming the capabilities drops the SDK's default logging capability, which the spec deprecates.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = int(listTTL.Milliseconds())
			// Shared caches must not answer for an endpoint that needs a token.
			c.CacheScope = "private"
		},
	})
}

// limitRate refuses calls beyond the rate that agents need. It counts messages, because one HTTP request can hold many.
func limitRate(next mcp.MethodHandler) mcp.MethodHandler {
	limiter := rate.NewLimiter(callsPerSecond, callBurst)
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if !limiter.Allow() {
			return nil, errors.New("too many calls: wait a second and try again")
		}
		return next(ctx, method, req)
	}
}

// requireBearer rejects and logs requests that do not present the token.
func requireBearer(token string, next http.Handler) http.Handler {
	// Sampling keeps a flood of guesses from filling the log.
	log := zap.L().WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
		return zapcore.NewSamplerWithOptions(core, time.Second, 10, 100)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, presented, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		valid := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(presented)), []byte(token)) == 1
		if !strings.EqualFold(scheme, "Bearer") || !valid {
			// The Gateway adds the caller's address last; the caller may have written the rest.
			hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
			log.Warn("Rejected a request without a valid token", zap.String("remote_addr", r.RemoteAddr),
				zap.String("forwarded_for", shorten(strings.TrimSpace(hops[len(hops)-1]), 100)))
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
