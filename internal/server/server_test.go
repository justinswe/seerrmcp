package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testToken = "secret"

// newTestServer starts the handler on a local port.
func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	handler, err := NewHandler(Options{Version: "test", AuthToken: testToken})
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

func TestNewHandlerRequiresToken(t *testing.T) {
	_, err := NewHandler(Options{AuthToken: " "})
	require.ErrorContains(t, err, "--mcp-auth-token")
}

func TestAuthorization(t *testing.T) {
	srv := newTestServer(t)
	for header, want := range map[string]int{
		"":              http.StatusUnauthorized,
		"Bearer":        http.StatusUnauthorized,
		"Bearer wrong":  http.StatusUnauthorized,
		"Basic secret":  http.StatusUnauthorized,
		"secret":        http.StatusUnauthorized,
		"Bearer secret": http.StatusOK,
		"bearer secret": http.StatusOK,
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
	srv := newTestServer(t)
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
	resp, body := post(t, newTestServer(t), legacyInitialize, map[string]string{"Authorization": "Bearer " + testToken})

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	assert.Empty(t, resp.Header.Get("Mcp-Session-Id"))
	assert.Contains(t, body, `"protocolVersion":"2025-11-25"`)
	assert.NotContains(t, body, `"logging"`)
}

func TestOversizedBodyIsRejected(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"` + strings.Repeat("a", int(mcp.DefaultMaxRequestBodyBytes)) + `"}`
	resp, _ := post(t, newTestServer(t), body, map[string]string{"Authorization": "Bearer " + testToken})
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}

func TestHealthzNeedsNoToken(t *testing.T) {
	srv := newTestServer(t)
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
	session := connect(t, newTestServer(t))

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
