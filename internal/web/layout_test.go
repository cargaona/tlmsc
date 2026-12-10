package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tlmsc/internal/crate"
	"tlmsc/internal/health"
	"tlmsc/internal/store"
)

// addJob creates a job and moves it to status.
func addJob(t *testing.T, e *testEnv, title, status, reason string) int64 {
	t.Helper()
	j := &store.Job{Source: "deezer", AlbumID: "1", Artist: "Artist", Title: title}
	if err := e.store.Create(j); err != nil {
		t.Fatal(err)
	}
	if status != store.StatusQueued {
		if err := e.store.Update(j.ID, status, 50, reason); err != nil {
			t.Fatal(err)
		}
	}
	return j.ID
}

// section returns the part of body from the section with the given id up
// to the next section, or "" if it is missing.
func section(body, id string) string {
	i := strings.Index(body, `id="`+id+`"`)
	if i < 0 {
		return ""
	}
	rest := body[i:]
	if j := strings.Index(rest[1:], `<section`); j >= 0 {
		return rest[:j+1]
	}
	return rest
}

func TestQueueSections(t *testing.T) {
	e := newTestEnv(t, "", nil)
	for i := 0; i < 23; i++ {
		addJob(t, e, "Done "+strconv.Itoa(i), store.StatusDone, "")
	}
	addJob(t, e, "Canceled One", store.StatusCanceled, "")
	addJob(t, e, "Broken One", store.StatusFailed, "Download failed: rip said no")
	addJob(t, e, "Importing One", store.StatusImporting, "")
	addJob(t, e, "Queued One", store.StatusQueued, "")

	body := e.do(htmx(httptest.NewRequest("GET", "/queue", nil))).Body.String()
	active := section(body, "queue-active")
	failed := section(body, "queue-failed")
	recent := section(body, "queue-recent")
	mustContain(t, active, "Importing One", "Queued One", `hx-trigger="every 3s"`, `hx-get="/queue/active?ids=27,26"`)
	mustContain(t, failed, "Broken One", "Retry import")
	mustContain(t, recent, "Canceled One", "Done 22")
	for name, s := range map[string]string{"active": active, "failed": failed, "recent": recent} {
		if s == "" {
			t.Fatalf("no %s section", name)
		}
	}
	if strings.Contains(active, "Broken One") || strings.Contains(recent, "Broken One") || strings.Contains(failed, "Queued One") {
		t.Error("a job is in the wrong section")
	}
	// Recent shows the 20 newest finished jobs.
	if n := strings.Count(recent, `class="job `); n != recentLimit {
		t.Errorf("%d recent rows, want %d", n, recentLimit)
	}
	if strings.Contains(recent, ">Done 2<") || !strings.Contains(recent, ">Done 4<") {
		t.Error("Recent is not the newest 20")
	}
	// Only the Active section polls; the whole queue waits for queue-changed.
	if n := strings.Count(body, "every 3s"); n != 1 {
		t.Errorf("%d polls, want 1 (the Active section)", n)
	}
	head := body[:strings.Index(body, ">")]
	if strings.Contains(head, "every") || !strings.Contains(head, "queue-changed from:body") {
		t.Errorf("queue element = %s", head)
	}
	mustContain(t, body, `id="queue-count" class="count" hx-swap-oob="true">2<`, "Clear finished")
}

func TestQueueActivePoll(t *testing.T) {
	e := newTestEnv(t, "", nil)
	a := addJob(t, e, "A", store.StatusDownloading, "")
	b := addJob(t, e, "B", store.StatusQueued, "")
	ids := strconv.FormatInt(b, 10) + "," + strconv.FormatInt(a, 10)

	// Same active set: just the section, no full refresh.
	rec := e.do(htmx(httptest.NewRequest("GET", "/queue/active?ids="+ids, nil)))
	body := rec.Body.String()
	if rec.Header().Get("HX-Trigger") != "" {
		t.Errorf("HX-Trigger %q with nothing changed", rec.Header().Get("HX-Trigger"))
	}
	mustContain(t, body, `id="queue-active"`, "every 3s", `id="queue-count" class="count" hx-swap-oob="true">2<`)
	if strings.Contains(body, `id="queue"`) {
		t.Error("the poll answered with the whole queue")
	}

	// A job finished: the whole queue refreshes, so it moves to Recent.
	e.store.Update(a, store.StatusDone, 100, "")
	rec = e.do(htmx(httptest.NewRequest("GET", "/queue/active?ids="+ids, nil)))
	if rec.Header().Get("HX-Trigger") != "queue-changed" {
		t.Errorf("HX-Trigger = %q after a job finished", rec.Header().Get("HX-Trigger"))
	}

	// Nothing active: the section stops polling.
	e.store.Update(b, store.StatusDone, 100, "")
	body = e.do(htmx(httptest.NewRequest("GET", "/queue/active?ids=", nil))).Body.String()
	if strings.Contains(body, "every") {
		t.Error("the Active section polls with nothing active")
	}
}

func TestFailedReasonIsOneLineWithDetails(t *testing.T) {
	e := newTestEnv(t, "", nil)
	long := "Downloaded, but the import failed: beet import exited with status 1. Traceback (most recent call last):\n" +
		"  File \"importer.py\", line 412\nImportAbortError: <no match> for /data/staging/X"
	addJob(t, e, "Long", store.StatusFailed, long)
	addJob(t, e, "Short", store.StatusFailed, "Download failed: rip said no")

	body := e.do(htmx(httptest.NewRequest("GET", "/queue", nil))).Body.String()
	mustContain(t, body,
		`class="job-reason">Downloaded, but the import failed: beet import exited with status 1.<`,
		`<details class="job-details"><summary>details</summary><pre>Downloaded, but the import failed`,
		"ImportAbortError: &lt;no match&gt; for /data/staging/X</pre>",
		`class="job-reason">Download failed: rip said no<`)
	if n := strings.Count(body, "<details"); n != 1 {
		t.Errorf("%d details, want 1 (the long reason only)", n)
	}
}

func TestShortReason(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Download failed: rip said no", "Download failed: rip said no"},
		{"Not downloaded: Deezer ARL expired. Fix it and request the album again.", "Not downloaded: Deezer ARL expired."},
		{"  first line\nsecond line", "first line"},
		{"Version 1.2.3 failed", "Version 1.2.3 failed"},
		{strings.Repeat("x", 200), strings.Repeat("x", shortReasonLen-1) + "…"},
		{"", ""},
	}
	for _, c := range cases {
		if got := shortReason(c.in); got != c.want {
			t.Errorf("shortReason(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if moreReason("Download failed: rip said no") {
		t.Error("a short one-sentence reason offers details")
	}
	if !moreReason("One. Two.") || !moreReason(strings.Repeat("y", detailsMin+1)) {
		t.Error("a reason with more to read offers no details")
	}
}

func TestClearFinished(t *testing.T) {
	e := newTestEnv(t, "", nil)
	addJob(t, e, "Old Done", store.StatusDone, "")
	addJob(t, e, "Old Failed", store.StatusFailed, "rip said no")
	addJob(t, e, "Still Queued", store.StatusQueued, "")
	time.Sleep(5 * time.Millisecond)

	rec := e.do(htmx(postForm("/queue/clear", nil)))
	body := rec.Body.String()
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != clearedCookie || !cookies[0].HttpOnly || cookies[0].Value == "" {
		t.Fatalf("cookies = %+v", cookies)
	}
	cleared := cookies[0]
	mustContain(t, body, "Still Queued", "2 finished jobs hidden", `hx-post="/queue/show-all"`)
	for _, s := range []string{"Old Done", "Old Failed"} {
		if strings.Contains(body, s) {
			t.Errorf("%s still shown after Clear finished", s)
		}
	}
	if jobs, _ := e.store.List(10); len(jobs) != 3 {
		t.Errorf("Clear finished deleted jobs: %d left", len(jobs))
	}

	// A job that finishes later shows; the cleared ones stay hidden, also
	// on the full page.
	time.Sleep(5 * time.Millisecond)
	addJob(t, e, "New Failure", store.StatusFailed, "rip said no again")
	req := httptest.NewRequest("GET", "/queue", nil)
	req.AddCookie(cleared)
	body = e.do(req).Body.String()
	mustContain(t, body, "<html", `<body data-tab="queue">`, "New Failure", "Still Queued", "2 finished jobs hidden")
	if strings.Contains(body, "Old Done") {
		t.Error("cleared job back on the page")
	}

	// Show all brings them back and drops the cookie.
	req = htmx(postForm("/queue/show-all", nil))
	req.AddCookie(cleared)
	rec = e.do(req)
	mustContain(t, rec.Body.String(), "Old Done", "Old Failed", "New Failure")
	if c := rec.Result().Cookies(); len(c) != 1 || c[0].MaxAge >= 0 {
		t.Errorf("show-all cookies = %+v", c)
	}

	// Both are same-origin only.
	for _, p := range []string{"/queue/clear", "/queue/show-all"} {
		req := postForm(p, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		if rec := e.do(req); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site POST %s = %d", p, rec.Code)
		}
	}
}

func TestViewsHaveTheirOwnURLs(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	for path, tab := range map[string]string{"/": "search", "/search?q=daft": "search", "/inbox": "inbox", "/queue": "queue"} {
		body := e.do(httptest.NewRequest("GET", path, nil)).Body.String()
		mustContain(t, body, `<body data-tab="`+tab+`">`, `href="/inbox" data-tab="inbox"`, `href="/queue" data-tab="queue"`,
			`data-tab="`+tab+`" aria-current="page"`, `class="view view-search"`, `class="view view-inbox"`, `class="view view-queue"`)
		if n := strings.Count(body, `aria-current="page"`); n != 1 {
			t.Errorf("%s: %d current nav links", path, n)
		}
	}
	// The Search link returns to the search shown.
	mustContain(t, e.do(httptest.NewRequest("GET", "/search?q=daft+punk", nil)).Body.String(),
		`href="/search?q=daft%20punk" data-tab="search"`)
	// htmx gets fragments, and so does a restore only on a miss.
	if body := e.do(htmx(httptest.NewRequest("GET", "/queue", nil))).Body.String(); strings.Contains(body, "<html") {
		t.Error("htmx /queue returned the page")
	}
	req := htmx(httptest.NewRequest("GET", "/queue", nil))
	req.Header.Set("HX-History-Restore-Request", "true")
	if body := e.do(req).Body.String(); !strings.Contains(body, "<html") {
		t.Error("history restore of /queue got a fragment")
	}
}

// switchCheck is a source check whose status the test sets.
type switchCheck struct {
	mu     sync.Mutex
	status string
	runs   int
}

func (c *switchCheck) check(source string) health.Check {
	return health.Check{Source: source, Run: func(context.Context) health.Result {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.runs++
		return health.Result{Status: c.status, Message: source + " is " + c.status}
	}}
}

func TestSourcesRefresh(t *testing.T) {
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dz := &switchCheck{status: health.StatusDown}
	svc := crate.NewService(st, crate.Deps{Sources: []string{"deezer"}, Health: health.NewChecker(dz.check("deezer"))}, false)
	const token = "tok"
	ws := NewServer(svc, token, false)
	h := ws.Handler(http.NotFoundHandler())
	do := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	value, _ := ws.newSession()
	session := &http.Cookie{Name: sessionCookie, Value: value}

	// Needs a session and the same origin, and runs nothing otherwise.
	if rec := do(htmx(postForm("/sources/refresh", nil))); rec.Code != http.StatusUnauthorized {
		t.Errorf("refresh without a session = %d", rec.Code)
	}
	req := htmx(postForm("/sources/refresh", nil))
	req.AddCookie(session)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := do(req); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site refresh = %d", rec.Code)
	}
	if dz.runs != 0 {
		t.Fatalf("checks ran %d times for refused requests", dz.runs)
	}

	// Not checked yet: no banner. Re-check finds deezer down and answers
	// with the banner and its button.
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(session)
	if body := do(req).Body.String(); strings.Contains(body, "source-banner") {
		t.Error("banner before any check")
	}
	req = htmx(postForm("/sources/refresh", nil))
	req.AddCookie(session)
	rec := do(req)
	if rec.Code != 200 || dz.runs != 1 {
		t.Fatalf("refresh = %d, %d runs", rec.Code, dz.runs)
	}
	mustContain(t, rec.Body.String(), `id="source-banner"`, `class="source-problem down"`, "deezer is down",
		`hx-post="/sources/refresh"`, `hx-target="#source-banner"`, "banner-dismiss")
	if strings.Contains(rec.Body.String(), "<html") {
		t.Error("refresh returned the whole page")
	}
}

func TestSourcesRefreshClearsBanner(t *testing.T) {
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dz := &switchCheck{status: health.StatusOK}
	svc := crate.NewService(st, crate.Deps{Sources: []string{"deezer"}, Health: health.NewChecker(dz.check("deezer"))}, false)
	h := NewServer(svc, "", false).Handler(http.NotFoundHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, htmx(postForm("/sources/refresh", nil)))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "" || dz.runs != 1 {
		t.Errorf("refresh with all ok = %d %q, %d runs; want an empty answer that removes the banner", rec.Code, rec.Body.String(), dz.runs)
	}
}

func TestCacheHeaders(t *testing.T) {
	e := newTestEnv(t, "", nil)

	// Pages are never cached and link versioned assets.
	rec := e.do(httptest.NewRequest("GET", "/", nil))
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("page Cache-Control = %q", cc)
	}
	body := rec.Body.String()
	for _, name := range []string{"app.css", "app.js", "htmx.min.js"} {
		v := assetVersions[name]
		if len(v) != 12 {
			t.Fatalf("%s version %q", name, v)
		}
		mustContain(t, body, `"/static/`+name+`?v=`+v+`"`)
	}
	// The current version is cached for good; anything else revalidates
	// against the content hash.
	v := assetVersions["app.css"]
	rec = e.do(httptest.NewRequest("GET", "/static/app.css?v="+v, nil))
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("versioned css: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	for _, path := range []string{"/static/app.css", "/static/app.css?v=old"} {
		rec = e.do(httptest.NewRequest("GET", path, nil))
		if rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("ETag") != `"`+v+`"` {
			t.Errorf("%s: Cache-Control %q, ETag %q", path, rec.Header().Get("Cache-Control"), rec.Header().Get("ETag"))
		}
	}
	req := httptest.NewRequest("GET", "/static/app.css", nil)
	req.Header.Set("If-None-Match", `"`+v+`"`)
	if rec := e.do(req); rec.Code != http.StatusNotModified {
		t.Errorf("revalidation = %d, want 304", rec.Code)
	}

	// The service worker is revalidated, caches nothing and clears old
	// caches.
	rec = e.do(httptest.NewRequest("GET", "/sw.js", nil))
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("sw.js Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	sw := rec.Body.String()
	for _, bad := range []string{"caches.open", `addEventListener("fetch"`, "cache.put", "cache.add"} {
		if strings.Contains(sw, bad) {
			t.Errorf("sw.js caches: has %q", bad)
		}
	}
	mustContain(t, sw, "caches.delete")
}
