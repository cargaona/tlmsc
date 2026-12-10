package web

import (
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"tlmsc/internal/store"
)

func addInbox(t *testing.T, e *testEnv, items ...*store.InboxItem) {
	t.Helper()
	for _, it := range items {
		if ok, err := e.store.AddInbox(it); !ok || err != nil {
			t.Fatalf("AddInbox(%+v) = %v, %v", it, ok, err)
		}
	}
}

func TestInboxOnPage(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	a := &store.InboxItem{Origin: "fresh", Artist: "Fresh Artist", Title: "Fresh Album", DeezerID: "77", ReleaseDate: "2026-12-01", CoverURL: "https://caa/1.jpg"}
	b := &store.InboxItem{Origin: "friend:contre95", Artist: "Friend Artist", Title: "No Match"}
	addInbox(t, e, a, b)

	rec := e.do(httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	mustContain(t, body,
		`data-tab="inbox"`, `id="inbox-count" class="count">2<`, `id="inbox-count-top" class="count top-count">2<`,
		`id="inbox-`+strconv.FormatInt(a.ID, 10)+`"`, "Fresh Album", "Fresh Artist", "2026-12-01", `src="https://caa/1.jpg"`,
		"New release", "via contre95", "No match",
		`hx-post="/inbox/`+strconv.FormatInt(a.ID, 10)+`/accept"`, `hx-post="/inbox/`+strconv.FormatInt(b.ID, 10)+`/dismiss"`)
	if strings.Contains(body, `hx-post="/inbox/`+strconv.FormatInt(b.ID, 10)+`/accept"`) {
		t.Error("unmatched item has an accept button")
	}
	if strings.Contains(body, "<script>") {
		t.Error("inline script on the page")
	}

	// /inbox without htmx is the page opened on the inbox.
	rec = e.do(httptest.NewRequest("GET", "/inbox", nil))
	mustContain(t, rec.Body.String(), "<html", `<body data-tab="inbox">`)
	// With htmx it is the fragment plus the badges.
	rec = e.do(htmx(httptest.NewRequest("GET", "/inbox", nil)))
	body = rec.Body.String()
	if strings.Contains(body, "<html") {
		t.Error("htmx inbox returned the whole page")
	}
	mustContain(t, body, `id="inbox"`, "Fresh Album", `id="inbox-count" class="count" hx-swap-oob="true">2<`)
}

func TestInboxEmpty(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	body := e.do(httptest.NewRequest("GET", "/", nil)).Body.String()
	mustContain(t, body, "Nothing new", `id="inbox-count" class="count" hidden>0<`)
}

func TestInboxAcceptAndDismiss(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	a := &store.InboxItem{Origin: "weekly", Artist: "Daft Punk", Title: "Homework", DeezerID: "555"}
	b := &store.InboxItem{Origin: "weekly", Artist: "X", Title: "Y", DeezerID: "556"}
	c := &store.InboxItem{Origin: "weekly", Artist: "X", Title: "Unmatched"}
	addInbox(t, e, a, b, c)

	rec := e.do(htmx(postForm("/inbox/"+strconv.FormatInt(a.ID, 10)+"/accept", nil)))
	if rec.Code != 200 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("HX-Trigger") != "queue-changed" {
		t.Errorf("HX-Trigger = %q", rec.Header().Get("HX-Trigger"))
	}
	mustContain(t, rec.Body.String(), `id="inbox-`+strconv.FormatInt(a.ID, 10)+`"`, "✓ Queued",
		`id="inbox-count" class="count" hx-swap-oob="true">2<`)
	jobs, _ := e.svc.Jobs(10)
	if len(jobs) != 1 || jobs[0].AlbumID != "555" || jobs[0].Title != "Homework" {
		t.Errorf("jobs = %+v", jobs)
	}

	rec = e.do(htmx(postForm("/inbox/"+strconv.FormatInt(b.ID, 10)+"/dismiss", nil)))
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "<article") {
		t.Errorf("dismiss = %d %q; want no card", rec.Code, body)
	}
	mustContain(t, body, `hx-swap-oob="true">1<`)

	// Accepting an unmatched item keeps the card and says why.
	rec = e.do(htmx(postForm("/inbox/"+strconv.FormatInt(c.ID, 10)+"/accept", nil)))
	mustContain(t, rec.Body.String(), "No Deezer match for this album.")
	if rec.Header().Get("HX-Trigger") != "" {
		t.Error("refused accept triggered a queue refresh")
	}

	if rec := e.do(htmx(postForm("/inbox/abc/accept", nil))); rec.Code != 400 {
		t.Errorf("bad id = %d", rec.Code)
	}
	if rec := e.do(htmx(postForm("/inbox/999/dismiss", nil))); rec.Code != 200 || strings.Contains(rec.Body.String(), "<article") {
		t.Errorf("unknown id = %d %q", rec.Code, rec.Body.String())
	}
}

func TestInboxCrossOriginAndAuth(t *testing.T) {
	e := newTestEnv(t, "s3cret", testAlbums)
	a := &store.InboxItem{Origin: "weekly", Artist: "A", Title: "B", DeezerID: "1"}
	addInbox(t, e, a)

	if rec := e.do(httptest.NewRequest("GET", "/inbox", nil)); rec.Code != 303 && rec.Code != 302 {
		t.Errorf("inbox without session = %d, want a redirect to login", rec.Code)
	}
	req := postForm("/inbox/"+strconv.FormatInt(a.ID, 10)+"/accept", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := e.do(req); rec.Code != 403 {
		t.Errorf("cross-site accept = %d, want 403", rec.Code)
	}
	if it, _ := e.store.GetInbox(a.ID); it.State != store.InboxNew {
		t.Errorf("item changed: %+v", it)
	}
}

func TestMaliciousInboxItemIsEscaped(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	addInbox(t, e, &store.InboxItem{
		Origin:   `friend:<img src=x onerror=alert(1)>`,
		Artist:   `<script>alert("a")</script>`,
		Title:    `"><script>alert("t")</script>`,
		CoverURL: `javascript:alert(1)`,
	})
	body := e.do(httptest.NewRequest("GET", "/", nil)).Body.String()
	for _, bad := range []string{"<script>alert", "<img src=x", `src="javascript:`} {
		if strings.Contains(body, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	mustContain(t, body, "&lt;script&gt;", "#ZgotmplZ")
}

func TestOriginName(t *testing.T) {
	for in, want := range map[string]string{"fresh": "New release", "weekly": "Weekly pick", "friend:contre95": "via contre95", "x": "x"} {
		if got := originName(in); got != want {
			t.Errorf("originName(%q) = %q, want %q", in, got, want)
		}
	}
}
