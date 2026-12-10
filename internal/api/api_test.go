package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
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

// newTestServer builds the API over a temp store and fake rip, Deezer and
// Navidrome. The worker is not started, so requested jobs stay queued.
func newTestServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	svc := crate.NewService(st, crate.Deps{
		Sources: []string{"deezer"},
		Search: func(q, source string) ([]streamrip.Album, error) {
			return []streamrip.Album{{ID: "302127", Artist: "Daft Punk", Title: "Discovery"}}, nil
		},
		Lookup: func(id, source, artist, title string) cover.Info {
			return cover.Info{CoverURL: "http://cover/" + id, Artist: "Daft Punk", Title: "Discovery", Year: 2001, TrackCount: 14}
		},
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			t.Error("download ran in an API test")
			return nil
		},
		MatchAlbum: func(artist, album string) (match.Kind, error) {
			return match.Titles(album, "Discovery"), nil
		},
	}, false)

	srv := httptest.NewServer(NewServer(svc, token).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, srv *httptest.Server, method, path, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	// The mux's own 405 is plain text; everything of ours is JSON.
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 405 && ct != "application/json" {
		t.Errorf("%s %s: Content-Type %q", method, path, ct)
	}
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestBearerToken(t *testing.T) {
	srv := newTestServer(t, "s3cret")

	if code, _ := do(t, srv, "GET", "/healthz", "", ""); code != 200 {
		t.Errorf("healthz without token = %d, want 200", code)
	}
	for _, tok := range []string{"", "wrong", "s3cret-and-more"} {
		if code, _ := do(t, srv, "GET", "/api/jobs", tok, ""); code != 401 {
			t.Errorf("token %q: %d, want 401", tok, code)
		}
	}
	// Wrong scheme with the right secret.
	req, _ := http.NewRequest("GET", srv.URL+"/api/jobs", nil)
	req.Header.Set("Authorization", "Basic s3cret")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Errorf("Basic scheme accepted: %d", resp.StatusCode)
	}
	if code, _ := do(t, srv, "GET", "/api/jobs", "s3cret", ""); code != 200 {
		t.Errorf("right token = %d, want 200", code)
	}
}

func TestNoTokenMeansOpen(t *testing.T) {
	srv := newTestServer(t, "")
	if code, _ := do(t, srv, "GET", "/api/jobs", "", ""); code != 200 {
		t.Errorf("open API = %d, want 200", code)
	}
}

func TestSearch(t *testing.T) {
	srv := newTestServer(t, "")
	if code, _ := do(t, srv, "GET", "/api/search", "", ""); code != 400 {
		t.Errorf("empty q = %d, want 400", code)
	}

	code, body := do(t, srv, "GET", "/api/search?q=discovery", "", "")
	if code != 200 {
		t.Fatalf("search = %d", code)
	}
	cands := body["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("candidates = %v", cands)
	}
	c := cands[0].(map[string]any)
	if c["album_id"] != "302127" || c["cover_url"] != "http://cover/302127" || c["in_library"] != true || c["track_count"] != float64(14) {
		t.Errorf("candidate = %v", c)
	}
}

func TestRequestJobsCancel(t *testing.T) {
	srv := newTestServer(t, "")

	for _, bad := range []string{`nope`, `{"source":"spotify","album_id":"1"}`, `{"source":"deezer","album_id":"-x"}`} {
		if code, _ := do(t, srv, "POST", "/api/requests", "", bad); code != 400 {
			t.Errorf("body %s = %d, want 400", bad, code)
		}
	}

	code, job := do(t, srv, "POST", "/api/requests", "", `{"source":"deezer","album_id":"302127"}`)
	if code != 202 || job["status"] != "queued" || job["title"] != "Discovery" {
		t.Fatalf("request = %d %v", code, job)
	}
	id := int(job["id"].(float64))

	code, body := do(t, srv, "GET", "/api/jobs", "", "")
	jobs := body["jobs"].([]any)
	if code != 200 || len(jobs) != 1 || int(jobs[0].(map[string]any)["id"].(float64)) != id {
		t.Fatalf("jobs = %d %v", code, body)
	}

	path := "/api/jobs/" + strconv.Itoa(id) + "/cancel"
	if code, body := do(t, srv, "POST", path, "", ""); code != 200 || body["status"] != "canceled" {
		t.Errorf("cancel = %d %v", code, body)
	}
	// Canceling again is harmless; a missing job is 404, a bad id 400.
	if code, _ := do(t, srv, "POST", path, "", ""); code != 200 {
		t.Errorf("second cancel = %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/jobs/9999/cancel", "", ""); code != 404 {
		t.Errorf("missing job = %d, want 404", code)
	}
	if code, _ := do(t, srv, "POST", "/api/jobs/abc/cancel", "", ""); code != 400 {
		t.Errorf("bad id = %d, want 400", code)
	}
	if code, _ := do(t, srv, "GET", "/api/jobs/1/cancel", "", ""); code != 405 {
		t.Errorf("GET cancel = %d, want 405", code)
	}
}

func TestLibraryHas(t *testing.T) {
	srv := newTestServer(t, "")
	if code, _ := do(t, srv, "GET", "/api/library/has?artist=Daft+Punk", "", ""); code != 400 {
		t.Errorf("missing album = %d, want 400", code)
	}
	code, body := do(t, srv, "GET", "/api/library/has?artist=Daft+Punk&album=Discovery", "", "")
	if code != 200 || body["in_library"] != true || body["edition_match"] != false {
		t.Errorf("has = %d %v", code, body)
	}
	code, body = do(t, srv, "GET", "/api/library/has?artist=Daft+Punk&album=Discovery+(24+bits)", "", "")
	if code != 200 || body["in_library"] != true || body["edition_match"] != true {
		t.Errorf("edition = %d %v", code, body)
	}
	code, body = do(t, srv, "GET", "/api/library/has?artist=Daft+Punk&album=Homework", "", "")
	if code != 200 || body["in_library"] != false || body["edition_match"] != false {
		t.Errorf("has = %d %v", code, body)
	}
}

func TestRetryImport(t *testing.T) {
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	folder := t.TempDir()
	svc := crate.NewService(st, crate.Deps{
		Folder: func(string, string, time.Time) string { return "" },
	}, false)
	srv := httptest.NewServer(NewServer(svc, "").Handler())
	t.Cleanup(srv.Close)

	failed := &store.Job{Source: "deezer", AlbumID: "1", Artist: "A", Title: "T"}
	st.Create(failed)
	st.Update(failed.ID, store.StatusFailed, 100, "Downloaded, but the import failed: beets imported nothing")
	st.SetFolder(failed.ID, folder)
	gone := &store.Job{Source: "deezer", AlbumID: "2", Artist: "A", Title: "U"}
	st.Create(gone)
	st.Update(gone.ID, store.StatusFailed, 100, "Downloaded, but the import failed: beets imported nothing")
	queued := &store.Job{Source: "deezer", AlbumID: "3"}
	st.Create(queued)

	path := func(id int64) string { return "/api/jobs/" + strconv.FormatInt(id, 10) + "/retry-import" }
	if code, body := do(t, srv, "POST", path(failed.ID), "", ""); code != 202 || body["status"] != "importing" {
		t.Errorf("retry = %d %v", code, body)
	}
	if code, body := do(t, srv, "POST", path(gone.ID), "", ""); code != 409 || !strings.Contains(body["error"].(string), "no longer in staging") {
		t.Errorf("retry without folder = %d %v", code, body)
	}
	if code, body := do(t, srv, "POST", path(queued.ID), "", ""); code != 409 || !strings.Contains(body["error"].(string), "only failed") {
		t.Errorf("retry of queued = %d %v", code, body)
	}
	if code, _ := do(t, srv, "POST", path(9999), "", ""); code != 404 {
		t.Errorf("missing job = %d, want 404", code)
	}
	if code, _ := do(t, srv, "POST", "/api/jobs/x/retry-import", "", ""); code != 400 {
		t.Errorf("bad id = %d, want 400", code)
	}

	// The retry runs in the background and finishes.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j, _ := st.Get(failed.ID); j.Status == store.StatusDone {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("retried import never finished")
}
