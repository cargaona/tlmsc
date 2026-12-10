package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"tlmsc/internal/api"
	"tlmsc/internal/mcpserver"
)

// TestMountedBesideAPIAndMCP builds the mux the way main does and checks
// the UI, the API and MCP each keep their own auth: the session cookie
// opens only the UI, the bearer token opens /api and /mcp.
func TestMountedBesideAPIAndMCP(t *testing.T) {
	const token = "s3cret-token"
	e := newTestEnv(t, token, testAlbums)
	apiServer := api.NewServer(e.svc, token)
	mux := http.NewServeMux()
	mux.Handle("/mcp", apiServer.RequireToken(mcpserver.NewHandler(e.svc)))
	mux.Handle("/", NewServer(e.svc, token, false).Handler(apiServer.Handler()))

	do := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := do(postForm("/login", url.Values{"token": {token}}))
	if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("login = %d, cookies %v", rec.Code, rec.Result().Cookies())
	}
	cookie := rec.Result().Cookies()[0]

	mcpInit := func(bearer string) *http.Request {
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		return req
	}
	withCookie := func(req *http.Request) *http.Request {
		req.AddCookie(cookie)
		return req
	}
	bearer := func(req *http.Request) *http.Request {
		req.Header.Set("Authorization", "Bearer "+token)
		return req
	}

	cases := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"UI with cookie", withCookie(httptest.NewRequest("GET", "/", nil)), 200},
		{"UI without cookie", httptest.NewRequest("GET", "/", nil), http.StatusSeeOther},
		{"UI queue with cookie", withCookie(htmx(httptest.NewRequest("GET", "/queue", nil))), 200},
		{"healthz", httptest.NewRequest("GET", "/healthz", nil), 200},
		{"API with bearer", bearer(httptest.NewRequest("GET", "/api/jobs", nil)), 200},
		{"API with only the cookie", withCookie(httptest.NewRequest("GET", "/api/jobs", nil)), 401},
		{"MCP with bearer", mcpInit(token), 200},
		{"MCP with only the cookie", withCookie(mcpInit("")), 401},
		{"MCP with a wrong bearer", mcpInit("wrong"), 401},
	}
	for _, c := range cases {
		if rec := do(c.req); rec.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, rec.Code, c.want)
		}
	}

	// A Get from the UI is visible to the API.
	e.svc.Search("daft punk")
	rec = do(withCookie(htmx(postForm("/get", url.Values{"source": {"deezer"}, "album_id": {"555"}}))))
	if !strings.Contains(rec.Body.String(), "Queued") {
		t.Fatalf("Get through the full mux: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(bearer(httptest.NewRequest("GET", "/api/jobs", nil)))
	if !strings.Contains(rec.Body.String(), `"album_id":"555"`) {
		t.Errorf("/api/jobs lacks the UI's job: %s", rec.Body.String())
	}
}
