package web

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tlmsc/internal/cover"
	"tlmsc/internal/crate"
	"tlmsc/internal/download"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

type testEnv struct {
	web     *Server
	handler http.Handler
	store   *store.Store
	svc     *crate.Service
}

// newTestEnv builds the UI over a temp store and fake rip, Deezer and
// Navidrome, with a stub standing in for the API. The worker is not
// started, so requested jobs stay queued.
func newTestEnv(t *testing.T, token string, albums []streamrip.Album) *testEnv {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	svc := crate.NewService(st, crate.Deps{
		Sources: []string{"deezer"},
		Search: func(q, source string) ([]streamrip.Album, error) {
			return albums, nil
		},
		Lookup: func(id, source, artist, title string) cover.Info {
			if id == "302127" {
				return cover.Info{CoverURL: "https://cdn.example/302127.jpg", Artist: "Daft Punk", Title: "Discovery", Year: 2001, TrackCount: 14}
			}
			return cover.Info{}
		},
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			t.Error("download ran in a web test")
			return nil
		},
		MatchAlbum: func(artist, album string) (match.Kind, error) {
			return match.Titles(album, "Discovery"), nil
		},
	}, false)

	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Fallback", "api")
		w.WriteHeader(http.StatusOK)
	})
	ws := NewServer(svc, token, false)
	return &testEnv{web: ws, handler: ws.Handler(api), store: st, svc: svc}
}

var testAlbums = []streamrip.Album{
	{ID: "302127", Artist: "Daft Punk", Title: "Discovery", Year: 2001, TrackCount: 14, CoverURL: "https://cdn.example/302127.jpg"},
	{ID: "555", Artist: "Daft Punk", Title: "Homework", Year: 1997, TrackCount: 16, CoverURL: "https://cdn.example/555.jpg"},
}

func (e *testEnv) do(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func postForm(path string, form url.Values) *http.Request {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func htmx(req *http.Request) *http.Request {
	req.Header.Set("HX-Request", "true")
	return req
}

func mustContain(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("body lacks %q", w)
		}
	}
}

// An album the library holds under another edition's name says so.
func TestSearchRendersEditionMatch(t *testing.T) {
	e := newTestEnv(t, "", []streamrip.Album{{ID: "777", Artist: "Daft Punk", Title: "Discovery (24 bits)"}})
	body := e.do(htmx(httptest.NewRequest("GET", "/search?q=daft+punk", nil))).Body.String()
	mustContain(t, body, "✓ In library (another edition)")
	if strings.Contains(body, `name="album_id" value="777"`) {
		t.Error("an album already in the library has a Get button")
	}
}

func TestSearchRendersCards(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)

	rec := e.do(htmx(httptest.NewRequest("GET", "/search?q=daft+punk", nil)))
	if rec.Code != 200 {
		t.Fatalf("search = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<html") {
		t.Error("htmx search returned a whole page, want the fragment")
	}
	if n := strings.Count(body, `<article class="card">`); n != 2 {
		t.Errorf("%d cards, want 2", n)
	}
	mustContain(t, body,
		`src="https://cdn.example/302127.jpg"`, "Discovery", "Homework", "Daft Punk",
		"2001", "14 tracks", "1997", "16 tracks", `class="badge">Deezer<`,
		"✓ In library", `name="album_id" value="555"`, `hx-post="/get"`)
	if strings.Contains(body, `name="album_id" value="302127"`) {
		t.Error("an album already in the library has a Get button")
	}

	if strings.Contains(body, "another edition") {
		t.Error("an exact match is labelled as another edition")
	}

	// A reload of the pushed URL gets the whole page with the results.
	rec = e.do(httptest.NewRequest("GET", "/search?q=daft+punk", nil))
	mustContain(t, rec.Body.String(), "<!doctype html>", "Homework", `value="daft punk"`)
}

func TestDeezerLinkGoesToAlbum(t *testing.T) {
	e := newTestEnv(t, "", nil)
	for _, q := range []string{
		"https://www.deezer.com/album/302127",
		"https://www.deezer.com/en/album/302127?utm=x",
		"deezer.com/album/302127",
	} {
		rec := e.do(htmx(httptest.NewRequest("GET", "/search?q="+url.QueryEscape(q), nil)))
		body := rec.Body.String()
		if n := strings.Count(body, `<article class="card">`); n != 1 {
			t.Errorf("%s: %d cards, want 1", q, n)
		}
		mustContain(t, body, "Discovery", "14 tracks")
	}

	rec := e.do(htmx(httptest.NewRequest("GET", "/search?q="+url.QueryEscape("https://www.deezer.com/album/999"), nil)))
	mustContain(t, rec.Body.String(), "Couldn&#39;t find that Deezer album.")

	for _, q := range []string{"https://evil.com/album/1", "deezer.com/artist/27", "album/1"} {
		if _, ok := deezerAlbumID(q); ok {
			t.Errorf("%q taken for a Deezer album link", q)
		}
	}
}

func TestGetEnqueues(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	e.svc.Search("daft punk")

	rec := e.do(htmx(postForm("/get", url.Values{"source": {"deezer"}, "album_id": {"555"}})))
	if rec.Code != 200 {
		t.Fatalf("get = %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), `class="pill queued">Queued<`)
	if got := rec.Header().Get("HX-Trigger"); got != "queue-changed" {
		t.Errorf("HX-Trigger = %q", got)
	}
	jobs, _ := e.store.List(10)
	if len(jobs) != 1 || jobs[0].AlbumID != "555" || jobs[0].Title != "Homework" || jobs[0].Status != store.StatusQueued {
		t.Fatalf("jobs = %+v", jobs)
	}

	// The queue shows it, and a new search shows the card as queued.
	rec = e.do(htmx(httptest.NewRequest("GET", "/queue", nil)))
	mustContain(t, rec.Body.String(), "Homework", "every 3s", `hx-post="/jobs/1/cancel"`)
	rec = e.do(htmx(httptest.NewRequest("GET", "/search?q=daft", nil)))
	if strings.Contains(rec.Body.String(), `name="album_id" value="555"`) {
		t.Error("queued album still has a Get button")
	}

	// A bad id is refused without queueing anything.
	rec = e.do(htmx(postForm("/get", url.Values{"source": {"deezer"}, "album_id": {"--config"}})))
	mustContain(t, rec.Body.String(), "Can&#39;t get that album.")
	if jobs, _ := e.store.List(10); len(jobs) != 1 {
		t.Errorf("%d jobs after a bad request, want 1", len(jobs))
	}
}

func TestQueueRendersEachStatus(t *testing.T) {
	e := newTestEnv(t, "", nil)

	rec := e.do(htmx(httptest.NewRequest("GET", "/queue", nil)))
	body := rec.Body.String()
	mustContain(t, body, "Nothing downloading")
	if strings.Contains(body, "every 3s") {
		t.Error("an empty queue polls")
	}

	add := func(title, status string, percent int, reason string) {
		j := &store.Job{Source: "deezer", AlbumID: "1", Artist: "Artist", Title: title, CoverURL: "https://cdn.example/" + title + ".jpg"}
		if err := e.store.Create(j); err != nil {
			t.Fatal(err)
		}
		if status != store.StatusQueued {
			if err := e.store.Update(j.ID, status, percent, reason); err != nil {
				t.Fatal(err)
			}
		}
	}
	add("Done Album", store.StatusDone, 100, "")
	add("Failed Album", store.StatusFailed, 10, "Download failed: rip said no")
	add("Canceled Album", store.StatusCanceled, 0, "")
	add("Importing Album", store.StatusImporting, 100, "")
	add("Downloading Album", store.StatusDownloading, 42, "")
	add("Queued Album", store.StatusQueued, 0, "")

	rec = e.do(htmx(httptest.NewRequest("GET", "/queue", nil)))
	body = rec.Body.String()
	mustContain(t, body,
		"every 3s",
		`src="https://cdn.example/Done%20Album.jpg"`,
		`class="status-pill done">✓ Done<`,
		`class="status-pill failed">Failed<`, `class="job-reason">Download failed: rip said no<`,
		`class="status-pill canceled">Canceled<`,
		`class="status-pill importing">Importing<`,
		`style="width: 42%"`, `class="status-pill downloading">Downloading 42%<`,
		`class="status-pill queued">Queued<`,
		`hx-post="/jobs/6/cancel"`,
		`id="queue-count" class="count" hx-swap-oob="true">3<`)
	if n := strings.Count(body, "/cancel"); n != 1 {
		t.Errorf("%d Cancel buttons, want 1 (queued only)", n)
	}
	// Any failed job offers Retry import: a failed download may have left
	// its files in staging (TLM-23).
	if n := strings.Count(body, "/retry-import"); n != 1 {
		t.Errorf("%d Retry import buttons, want 1 (the failed job)", n)
	}

	// Cancel answers with the refreshed queue.
	rec = e.do(htmx(httptest.NewRequest("POST", "/jobs/6/cancel", nil)))
	if strings.Contains(rec.Body.String(), "/cancel") {
		t.Error("canceled job still offers Cancel")
	}
	if j, _ := e.store.Get(6); j.Status != store.StatusCanceled {
		t.Errorf("job 6 is %s", j.Status)
	}

	// Once nothing is active, polling stops.
	for _, id := range []int64{4, 5} {
		e.store.Update(id, store.StatusDone, 100, "")
	}
	rec = e.do(htmx(httptest.NewRequest("GET", "/queue", nil)))
	if strings.Contains(rec.Body.String(), "every 3s") {
		t.Error("queue polls with nothing active")
	}
}

func TestRetryImportButton(t *testing.T) {
	e := newTestEnv(t, "", nil)
	j := &store.Job{Source: "deezer", AlbumID: "1", Artist: "Artist", Title: "Album"}
	e.store.Create(j)
	e.store.Update(j.ID, store.StatusFailed, 100, "Downloaded, but the import failed: beets imported nothing")
	e.store.SetFolder(j.ID, t.TempDir())

	body := e.do(htmx(httptest.NewRequest("GET", "/queue", nil))).Body.String()
	mustContain(t, body, `hx-post="/jobs/1/retry-import"`, "Retry import")
	if strings.Contains(body, "/import to retry") {
		t.Error("the UI still says to use /import")
	}

	body = e.do(htmx(httptest.NewRequest("POST", "/jobs/1/retry-import", nil))).Body.String()
	if strings.Contains(body, "Retry import") {
		t.Error("a job being retried still offers Retry import")
	}
	if got, _ := e.store.Get(j.ID); got.Status == store.StatusFailed {
		t.Errorf("job still failed: %+v", got)
	}
}

func login(t *testing.T, e *testEnv, token string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(postForm("/login", url.Values{"token": {token}, "next": {"/search?q=x"}}))
}

func TestLoginSetsCookie(t *testing.T) {
	e := newTestEnv(t, "s3cret-token", nil)

	rec := login(t, e, "wrong")
	if rec.Code != 401 || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("wrong token: %d, cookies %v", rec.Code, rec.Result().Cookies())
	}

	rec = login(t, e, "s3cret-token")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/search?q=x" {
		t.Fatalf("login = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v", cookies)
	}
	c := cookies[0]
	if c.Name != sessionCookie || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("cookie attributes: %+v", c)
	}
	if c.MaxAge != 180*24*60*60 {
		t.Errorf("MaxAge = %d, want 180 days", c.MaxAge)
	}
	if strings.Contains(c.Value, "s3cret") {
		t.Error("cookie carries the token")
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(c)
	if rec := e.do(req); rec.Code != 200 {
		t.Errorf("/ with the cookie = %d", rec.Code)
	}

	// The cookie does not open the API.
	req = httptest.NewRequest("GET", "/api/jobs", nil)
	req.AddCookie(c)
	if rec := e.do(req); rec.Code != 401 {
		t.Errorf("/api with only the cookie = %d, want 401", rec.Code)
	}

	// An open redirect is refused.
	rec = e.do(postForm("/login", url.Values{"token": {"s3cret-token"}, "next": {"//evil.example/"}}))
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("next //evil.example/ redirected to %q", loc)
	}
}

func TestBadCookieRedirectsToLogin(t *testing.T) {
	e := newTestEnv(t, "s3cret-token", nil)

	good := login(t, e, "s3cret-token").Result().Cookies()[0]
	exp, _, _ := strings.Cut(good.Value, ".")
	bad := []string{"", "garbage", "s3cret-token", exp + ".00", "1." + strings.Repeat("ab", 32)}

	for _, v := range bad {
		req := httptest.NewRequest("GET", "/?q=x", nil)
		if v != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: v})
		}
		rec := e.do(req)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?next=%2F%3Fq%3Dx" {
			t.Errorf("cookie %q: %d to %q", v, rec.Code, rec.Header().Get("Location"))
		}
	}

	// A session from another token does not work.
	other := newTestEnv(t, "other-token", nil)
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(good)
	if rec := other.do(req); rec.Code != http.StatusSeeOther {
		t.Errorf("cookie for another token: %d", rec.Code)
	}

	// An expired session does not work.
	e.web.now = func() time.Time { return time.Now().Add(181 * 24 * time.Hour) }
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(good)
	if rec := e.do(req); rec.Code != http.StatusSeeOther {
		t.Errorf("expired cookie: %d", rec.Code)
	}
	e.web.now = time.Now

	// htmx requests are told to move the whole page.
	rec := e.do(htmx(httptest.NewRequest("GET", "/queue", nil)))
	if rec.Code != 401 || rec.Header().Get("HX-Redirect") != "/login" {
		t.Errorf("htmx without session: %d, HX-Redirect %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	rec = e.do(htmx(postForm("/get", url.Values{"source": {"deezer"}, "album_id": {"555"}})))
	if rec.Code != 401 {
		t.Errorf("POST /get without session: %d", rec.Code)
	}
	if jobs, _ := e.store.List(10); len(jobs) != 0 {
		t.Errorf("unauthenticated Get queued %d jobs", len(jobs))
	}

	// The login page, assets, manifest and icons stay open.
	for _, p := range []string{"/login", "/static/app.css", "/static/htmx.min.js", "/manifest.webmanifest", "/icons/180.png", "/apple-touch-icon.png"} {
		if rec := e.do(httptest.NewRequest("GET", p, nil)); rec.Code != 200 {
			t.Errorf("%s without session = %d", p, rec.Code)
		}
	}
}

func TestOpenWithoutToken(t *testing.T) {
	e := newTestEnv(t, "", nil)
	rec := e.do(httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 {
		t.Fatalf("/ = %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Find an album", `rel="manifest"`, `rel="apple-touch-icon"`,
		`name="apple-mobile-web-app-capable" content="yes"`, "viewport-fit=cover")
	if strings.Contains(rec.Body.String(), "Sign out") {
		t.Error("open UI offers Sign out")
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
	// Other paths reach the API untouched.
	if rec := e.do(httptest.NewRequest("GET", "/healthz", nil)); rec.Header().Get("X-Fallback") != "api" {
		t.Error("/healthz did not reach the API")
	}
}

func TestCrossOriginPostRejected(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	form := url.Values{"source": {"deezer"}, "album_id": {"555"}}

	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"cross-site fetch", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"same-site other origin", map[string]string{"Sec-Fetch-Site": "same-site"}, 403},
		{"foreign Origin", map[string]string{"Origin": "https://evil.example"}, 403},
		{"same origin", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://example.com"}, 200},
	}
	for _, c := range cases {
		req := htmx(postForm("/get", form))
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		if rec := e.do(req); rec.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, rec.Code, c.want)
		}
	}
	if jobs, _ := e.store.List(10); len(jobs) != 1 {
		t.Errorf("%d jobs, want only the same-origin one", len(jobs))
	}

	// Login and cancel are protected too.
	for _, p := range []string{"/login", "/jobs/1/cancel", "/logout"} {
		req := httptest.NewRequest("POST", p, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		if rec := e.do(req); rec.Code != 403 {
			t.Errorf("cross-site POST %s = %d", p, rec.Code)
		}
	}
}

func TestMaliciousAlbumIsEscaped(t *testing.T) {
	evil := streamrip.Album{
		ID:       "666",
		Artist:   `"><img src=x onerror=alert(1)>`,
		Title:    `<script>alert("pwned")</script>`,
		CoverURL: `javascript:alert(1)`,
	}
	e := newTestEnv(t, "", []streamrip.Album{evil})
	e.svc.Search("evil")
	e.do(htmx(postForm("/get", url.Values{"source": {"deezer"}, "album_id": {"666"}})))

	for _, path := range []string{"/search?q=evil", "/?q=" + url.QueryEscape(`<script>x</script>`)} {
		body := e.do(httptest.NewRequest("GET", path, nil)).Body.String()
		for _, bad := range []string{"<script>alert", "<script>x", "<img src=x", `src="javascript:`} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: unescaped %q in the page", path, bad)
			}
		}
	}
	body := e.do(htmx(httptest.NewRequest("GET", "/search?q=evil", nil))).Body.String()
	mustContain(t, body, "&lt;script&gt;alert(&#34;pwned&#34;)&lt;/script&gt;", "#ZgotmplZ")
	body = e.do(htmx(httptest.NewRequest("GET", "/queue", nil))).Body.String()
	mustContain(t, body, "&lt;script&gt;")
	if strings.Contains(body, "<script>") || strings.Contains(body, "javascript:") {
		t.Error("queue renders the title or cover unescaped")
	}
}

func TestIconsAndManifest(t *testing.T) {
	e := newTestEnv(t, "", nil)
	for name, size := range iconSizes {
		rec := e.do(httptest.NewRequest("GET", "/icons/"+name, nil))
		img, err := png.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
			t.Errorf("%s is %v", name, b)
		}
	}
	if rec := e.do(httptest.NewRequest("GET", "/icons/999.png", nil)); rec.Code != 404 {
		t.Errorf("unknown icon = %d", rec.Code)
	}

	rec := e.do(httptest.NewRequest("GET", "/manifest.webmanifest", nil))
	var m struct {
		Name    string `json:"name"`
		Display string `json:"display"`
		Icons   []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if m.Name != "Crate" || m.Display != "standalone" || len(m.Icons) != 3 {
		t.Errorf("manifest = %+v", m)
	}
}
