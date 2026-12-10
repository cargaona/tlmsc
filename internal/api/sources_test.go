package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"tlmsc/internal/crate"
	"tlmsc/internal/health"
	"tlmsc/internal/store"
)

func newSourcesServer(t *testing.T, checker *health.Checker) *httptest.Server {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	svc := crate.NewService(st, crate.Deps{Sources: []string{"deezer"}, Health: checker}, false)
	srv := httptest.NewServer(NewServer(svc, "tok").Handler())
	t.Cleanup(srv.Close)
	return srv
}

func TestSourcesAPI(t *testing.T) {
	var runs atomic.Int32
	checker := health.NewChecker(health.Check{Source: "deezer", Run: func(context.Context) health.Result {
		runs.Add(1)
		return health.Result{Status: health.StatusDown, Message: "Deezer ARL expired or invalid", Details: "Expiry unknown"}
	}})
	srv := newSourcesServer(t, checker)

	if code, _ := do(t, srv, "GET", "/api/sources", "", ""); code != 401 {
		t.Errorf("without token = %d, want 401", code)
	}

	code, out := do(t, srv, "GET", "/api/sources", "tok", "")
	if code != 200 {
		t.Fatalf("GET /api/sources = %d", code)
	}
	if got, ok := out["sources"].([]any); !ok || len(got) != 0 {
		t.Errorf("before any check: %v", out)
	}

	_, out = do(t, srv, "GET", "/api/sources?refresh=true", "tok", "")
	got, _ := out["sources"].([]any)
	if len(got) != 1 || runs.Load() != 1 {
		t.Fatalf("after refresh: %v (runs %d)", out, runs.Load())
	}
	r := got[0].(map[string]any)
	if r["source"] != "deezer" || r["status"] != "down" || r["message"] != "Deezer ARL expired or invalid" || r["checked_at"] == "" {
		t.Errorf("result = %v", r)
	}

	// Without refresh the last result comes back as it is.
	do(t, srv, "GET", "/api/sources", "tok", "")
	if runs.Load() != 1 {
		t.Errorf("plain GET ran a check")
	}
}

func TestSourcesAPIWithoutChecker(t *testing.T) {
	srv := newSourcesServer(t, nil)
	_, out := do(t, srv, "GET", "/api/sources?refresh=true", "tok", "")
	if got, ok := out["sources"].([]any); !ok || len(got) != 0 {
		t.Errorf("no checker: %v", out)
	}
}
