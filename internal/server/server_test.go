package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const testToken = "0123456789abcdef0123456789abcdef"

// testOptions is a valid configuration for tests that never reach Seerr.
var testOptions = Options{Version: "test", AuthToken: testToken, SeerrURL: "http://seerr.invalid", SeerrAPIKey: "key", SeerrUserID: 2}

// newTestServer starts the handler on a local port.
func newTestServer(t *testing.T, opts Options) *httptest.Server {
	t.Helper()
	handler, err := NewHandler(opts)
	require.NoError(t, err)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// post sends one raw JSON-RPC body to the MCP endpoint.
func post(t *testing.T, srv *httptest.Server, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/mcp", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(text)
}

const legacyInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`

func TestNewHandlerRejectsIncompleteOptions(t *testing.T) {
	for flag, spoil := range map[string]func(*Options){
		"--mcp-auth-token": func(o *Options) { o.AuthToken = testToken[1:] + " " },
		"--seerr-url":      func(o *Options) { o.SeerrURL = "seerr:5055" },
		"--seerr-api-key":  func(o *Options) { o.SeerrAPIKey = "" },
		"--seerr-user-id":  func(o *Options) { o.SeerrUserID = 1 },
	} {
		opts := testOptions
		spoil(&opts)
		_, err := NewHandler(opts)
		require.ErrorContains(t, err, flag)
	}
}

func TestAuthorization(t *testing.T) {
	srv := newTestServer(t, testOptions)
	for header, want := range map[string]int{
		"":                    http.StatusUnauthorized,
		"Bearer":              http.StatusUnauthorized,
		"Bearer wrong":        http.StatusUnauthorized,
		"Basic " + testToken:  http.StatusUnauthorized,
		testToken:             http.StatusUnauthorized,
		"Bearer " + testToken: http.StatusOK,
		"bearer " + testToken: http.StatusOK,
	} {
		t.Run(header, func(t *testing.T) {
			resp, _ := post(t, srv, legacyInitialize, map[string]string{"Authorization": header})
			assert.Equal(t, want, resp.StatusCode)
			if want == http.StatusUnauthorized {
				assert.Equal(t, "Bearer", resp.Header.Get("WWW-Authenticate"))
			}
		})
	}
}

func TestOrigin(t *testing.T) {
	srv := newTestServer(t, testOptions)
	for origin, want := range map[string]int{
		"https://evil.example": http.StatusForbidden,
		srv.URL:                http.StatusOK,
	} {
		resp, _ := post(t, srv, legacyInitialize, map[string]string{"Authorization": "Bearer " + testToken, "Origin": origin})
		assert.Equal(t, want, resp.StatusCode, origin)
	}

	resp, _ := post(t, srv, legacyInitialize, map[string]string{"Origin": "https://evil.example"})
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "the origin is checked before the token")
}

func TestLegacyInitializeIsStatelessJSON(t *testing.T) {
	resp, body := post(t, newTestServer(t, testOptions), legacyInitialize, map[string]string{"Authorization": "Bearer " + testToken})

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	assert.Empty(t, resp.Header.Get("Mcp-Session-Id"))
	assert.Contains(t, body, `"protocolVersion":"2025-11-25"`)
	assert.NotContains(t, body, `"logging"`)
}

func TestOversizedBodyIsRejected(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"` + strings.Repeat("a", int(mcp.DefaultMaxRequestBodyBytes)) + `"}`
	resp, _ := post(t, newTestServer(t, testOptions), body, map[string]string{"Authorization": "Bearer " + testToken})
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}

func TestHealthzNeedsNoToken(t *testing.T) {
	srv := newTestServer(t, testOptions)
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

// bearerTransport adds the test token to every request.
type bearerTransport struct{}

func (bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+testToken)
	return http.DefaultTransport.RoundTrip(r)
}

// connect opens a client session with the newest protocol the SDK speaks.
func connect(t *testing.T, srv *httptest.Server) *mcp.ClientSession {
	t.Helper()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(
		context.Background(),
		&mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{}}},
		nil,
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestDiscoverOffersCurrentProtocol(t *testing.T) {
	session := connect(t, newTestServer(t, testOptions))

	discovered, err := session.Discover(t.Context(), nil)
	require.NoError(t, err)
	text, err := json.Marshal(discovered)
	require.NoError(t, err)
	assert.Contains(t, string(text), `"2026-07-28"`)
	assert.Contains(t, string(text), `"tools":{}`)
	assert.Contains(t, string(text), `"cacheScope":"private"`)
	assert.Contains(t, string(text), `"ttlMs":3600000`)
	assert.NotContains(t, string(text), `"logging"`)
}

func TestRejectedTokensAreLogged(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	t.Cleanup(zap.ReplaceGlobals(zap.New(core)))
	srv := newTestServer(t, testOptions)

	for range 50 {
		resp, _ := post(t, srv, "{}", map[string]string{"Authorization": "Bearer guess", "X-Forwarded-For": strings.Repeat("9", 200) + ", 203.0.113.7"})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}

	rejected := logs.FilterMessage("Rejected a request without a valid token")
	require.Positive(t, rejected.Len())
	assert.Less(t, rejected.Len(), 40, "a flood of guesses must not fill the log")
	assert.Equal(t, "203.0.113.7", rejected.All()[0].ContextMap()["forwarded_for"])
	assert.NotContains(t, fmt.Sprint(logs.All()), "guess")
}

func TestRateLimit(t *testing.T) {
	srv := newTestServer(t, testOptions)
	valid := map[string]string{"Authorization": "Bearer " + testToken}

	for range 2 * callBurst {
		resp, _ := post(t, srv, legacyInitialize, map[string]string{"Authorization": "Bearer guess"})
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
	_, text := post(t, srv, legacyInitialize, valid)
	require.NotContains(t, text, "too many calls", "guesses must not use up the limit")

	// One request can hold a batch of calls, and each of them counts.
	batch := make([]string, 10*callBurst)
	for i := range batch {
		batch[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i+1)
	}
	_, text = post(t, srv, "["+strings.Join(batch, ",")+"]", valid)
	answered := strings.Count(text, `"result":{`)
	assert.InDelta(t, callBurst, answered, callsPerSecond, "answered calls")
	assert.Equal(t, len(batch), answered+strings.Count(text, "too many calls"))
}

func TestLargeRequestIsRefused(t *testing.T) {
	srv := newTestServer(t, testOptions)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"request_media","arguments":{"media_id":"tv:1396","seasons":[1` + strings.Repeat(",1", maxRequestBody/2) + `]}}}`

	resp, _ := post(t, srv, body, map[string]string{"Authorization": "Bearer " + testToken})

	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}
