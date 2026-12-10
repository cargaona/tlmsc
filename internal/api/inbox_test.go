package api

import (
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"tlmsc/internal/crate"
	"tlmsc/internal/store"
)

// newInboxServer builds the API over a temp store holding three inbox
// items: matched, unmatched, and one already auto-requested.
func newInboxServer(t *testing.T, token string) (*httptest.Server, []*store.InboxItem) {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	items := []*store.InboxItem{
		{Origin: "fresh", Artist: "A", Title: "Matched", DeezerID: "77", ReleaseDate: "2026-12-01"},
		{Origin: "friend:contre95", Artist: "B", Title: "Unmatched"},
		{Origin: "fresh", Artist: "C", Title: "Auto", DeezerID: "78"},
	}
	for _, it := range items {
		st.AddInbox(it)
	}
	st.MarkInboxRequested(items[2].ID, store.InboxAuto, 5)

	svc := crate.NewService(st, crate.Deps{Sources: []string{"deezer"}}, false)
	srv := httptest.NewServer(NewServer(svc, token).Handler())
	t.Cleanup(srv.Close)
	return srv, items
}

func TestInboxAPI(t *testing.T) {
	srv, items := newInboxServer(t, "tok")
	path := func(id int64, action string) string {
		return "/api/inbox/" + strconv.FormatInt(id, 10) + "/" + action
	}

	if code, _ := do(t, srv, "GET", "/api/inbox", "", ""); code != 401 {
		t.Errorf("inbox without token = %d", code)
	}
	if code, _ := do(t, srv, "POST", path(items[0].ID, "accept"), "", ""); code != 401 {
		t.Errorf("accept without token = %d", code)
	}

	code, out := do(t, srv, "GET", "/api/inbox", "tok", "")
	if code != 200 || len(out["items"].([]any)) != 2 || out["new"].(float64) != 2 {
		t.Fatalf("GET /api/inbox = %d %v", code, out)
	}
	first := out["items"].([]any)[1].(map[string]any)
	if first["origin"] != "fresh" || first["deezer_id"] != "77" || first["release_date"] != "2026-12-01" || first["state"] != "new" {
		t.Errorf("item JSON = %v", first)
	}
	if code, out := do(t, srv, "GET", "/api/inbox?state=all", "tok", ""); code != 200 || len(out["items"].([]any)) != 3 {
		t.Errorf("state=all = %d %v", code, out)
	}
	if code, _ := do(t, srv, "GET", "/api/inbox?state=bogus", "tok", ""); code != 400 {
		t.Errorf("state=bogus = %d", code)
	}

	code, out = do(t, srv, "POST", path(items[0].ID, "accept"), "tok", "")
	if code != 202 {
		t.Fatalf("accept = %d %v", code, out)
	}
	item, job := out["item"].(map[string]any), out["job"].(map[string]any)
	if item["state"] != "accepted" || job["album_id"] != "77" || job["status"] != "queued" || item["job_id"] != job["id"] {
		t.Errorf("accept = %v", out)
	}
	if code, out := do(t, srv, "POST", path(items[0].ID, "accept"), "tok", ""); code != 409 || out["error"] == "" {
		t.Errorf("second accept = %d %v", code, out)
	}
	if code, out := do(t, srv, "POST", path(items[1].ID, "accept"), "tok", ""); code != 409 || out["item"] == nil {
		t.Errorf("accept unmatched = %d %v", code, out)
	}

	if code, out := do(t, srv, "POST", path(items[1].ID, "dismiss"), "tok", ""); code != 200 || out["item"].(map[string]any)["state"] != "dismissed" {
		t.Errorf("dismiss = %d %v", code, out)
	}
	if code, _ := do(t, srv, "POST", path(items[2].ID, "dismiss"), "tok", ""); code != 409 {
		t.Errorf("dismiss auto item = %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/inbox/999/accept", "tok", ""); code != 404 {
		t.Errorf("accept unknown = %d", code)
	}
	if code, _ := do(t, srv, "POST", "/api/inbox/x/dismiss", "tok", ""); code != 400 {
		t.Errorf("dismiss bad id = %d", code)
	}
	if code, out := do(t, srv, "GET", "/api/inbox", "tok", ""); code != 200 || out["new"].(float64) != 0 {
		t.Errorf("after: %d %v", code, out)
	}
}
