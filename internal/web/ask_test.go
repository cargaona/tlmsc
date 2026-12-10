package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"tlmsc/internal/ask"
)

// replyModel is a fake model answering with canned replies in order.
type replyModel struct {
	replies []string
	calls   int
}

func (m *replyModel) Stream(ctx context.Context, req ask.Request, onText func(string)) (string, error) {
	if m.calls >= len(m.replies) {
		return "", fmt.Errorf("no more replies")
	}
	r := m.replies[m.calls]
	m.calls++
	onText(r)
	return r, nil
}

func TestAskHiddenWhenUnconfigured(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	body := e.do(httptest.NewRequest("GET", "/", nil)).Body.String()
	for _, s := range []string{`data-tab="ask"`, "ask.js", `id="ask-form"`} {
		if strings.Contains(body, s) {
			t.Errorf("page without Ask has %q", s)
		}
	}
	for _, req := range []*http.Request{
		httptest.NewRequest("GET", "/ask", nil),
		postForm("/ask", url.Values{"q": {"hi"}}),
		postForm("/ask/reset", nil),
	} {
		if rec := e.do(req); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", req.Method, req.URL.Path, rec.Code)
		}
	}
}

func TestAskStreamsAndWritesOnlyByTap(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	model := &replyModel{replies: []string{
		"Looking.\n```crate-actions\n{\"actions\":[{\"tool\":\"search_release\",\"args\":{\"query\":\"daft punk\"}}]}\n```",
		"<b>Homework</b> isn't in the library.\n```crate-actions\n{\"actions\":[" +
			"{\"tool\":\"request_download\",\"args\":{\"source\":\"deezer\",\"id\":\"555\"}}," +
			"{\"tool\":\"cancel_job\",\"args\":{\"id\":4}}," +
			"{\"tool\":\"inbox_accept\",\"args\":{\"id\":9}}," +
			"{\"tool\":\"<script>\",\"args\":{}}]}\n```",
	}}
	e.web.WithAsk(ask.New(model, e.svc, ask.Options{}))

	page := e.do(httptest.NewRequest("GET", "/", nil)).Body.String()
	mustContain(t, page, `data-tab="ask"`, `src="/static/ask.js?v=`, `id="ask-form"`, `class="nav-link" href="/ask" data-tab="ask"`)
	mustContain(t, e.do(httptest.NewRequest("GET", "/ask", nil)).Body.String(), `<body data-tab="ask">`)

	rec := e.do(postForm("/ask", url.Values{"q": {"get me homework"}}))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("POST /ask = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp == "" {
		t.Error("stream lacks the CSP")
	}
	body := rec.Body.String()
	mustContain(t, body, "event: text\n", "event: status\n", "event: actions\n", "event: done\n",
		// Model text travels as JSON data, shown by ask.js as text.
		"\"text\":\"\\u003cb\\u003eHomework\\u003c/b\\u003e",
		// Buttons: a Get form for /get, cancel and accept through the UI routes.
		`hx-post=\"/get\"`, `name=\"album_id\" value=\"555\"`, `Get Daft Punk – Homework`,
		`hx-post=\"/jobs/4/cancel\"`, `hx-post=\"/inbox/9/accept\"`,
		// The unknown tool is a note, escaped.
		"Ignored unknown action \\u0026#34;\\u0026lt;script\\u0026gt;\\u0026#34;.")
	if strings.Contains(body, "crate-actions") {
		t.Error("the actions block reached the page")
	}
	if model.calls != 2 {
		t.Errorf("%d model calls, want 2", model.calls)
	}

	// Nothing was requested: the only way to a job is tapping the button.
	jobs, err := e.store.List(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("Ask created jobs: %+v", jobs)
	}
	rec = e.do(htmx(postForm("/get", url.Values{"source": {"deezer"}, "album_id": {"555"}})))
	mustContain(t, rec.Body.String(), "Queued")
}

func TestAskNeedsSessionAndSameOrigin(t *testing.T) {
	const token = "tok"
	e := newTestEnv(t, token, testAlbums)
	model := &replyModel{replies: []string{"hi"}}
	e.web.WithAsk(ask.New(model, e.svc, ask.Options{}))

	if rec := e.do(postForm("/ask", url.Values{"q": {"hi"}})); rec.Code != http.StatusSeeOther {
		t.Errorf("POST /ask without a session = %d, want a redirect to login", rec.Code)
	}
	req := postForm("/ask", url.Values{"q": {"hi"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := e.do(req); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site POST /ask = %d, want 403", rec.Code)
	}
	if model.calls != 0 {
		t.Errorf("model called %d times without a valid request", model.calls)
	}
}

func TestAskErrorIsAnEvent(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	e.web.WithAsk(ask.New(&replyModel{}, e.svc, ask.Options{}))
	body := e.do(postForm("/ask", url.Values{"q": {"hi"}})).Body.String()
	mustContain(t, body, "event: error\n", "Couldn't get an answer", "event: done\n")
	if rec := e.do(postForm("/ask", url.Values{"q": {"  "}})); rec.Code != http.StatusBadRequest {
		t.Errorf("empty question = %d", rec.Code)
	}
	if rec := e.do(postForm("/ask/reset", nil)); rec.Code != http.StatusNoContent {
		t.Errorf("reset = %d", rec.Code)
	}
}
