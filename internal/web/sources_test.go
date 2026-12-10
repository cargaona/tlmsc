package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tlmsc/internal/crate"
	"tlmsc/internal/health"
	"tlmsc/internal/store"
)

// bannerHandler serves the UI over a service whose checker reports the
// given deezer and navidrome statuses, already checked.
func bannerHandler(t *testing.T, deezer, navidrome string) http.Handler {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	check := func(source, status, msg string) health.Check {
		return health.Check{Source: source, Run: func(context.Context) health.Result {
			return health.Result{Status: status, Message: msg, Details: "Expiry unknown: Deezer does not expose it."}
		}}
	}
	checker := health.NewChecker(
		check("deezer", deezer, "Deezer account is <Free>: no lossless"),
		check("navidrome", navidrome, "Navidrome login for crate failed"),
	)
	checker.CheckNow(context.Background())
	svc := crate.NewService(st, crate.Deps{Sources: []string{"deezer"}, Health: checker}, false)
	return NewServer(svc, "", false).Handler(http.NotFoundHandler())
}

func TestSourceBanner(t *testing.T) {
	h := bannerHandler(t, health.StatusDegraded, health.StatusDown)
	for _, path := range []string{"/", "/inbox"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		body := rec.Body.String()
		mustContain(t, body,
			`class="source-banner" role="status"`,
			`class="source-problem degraded"`, "Deezer account is &lt;Free&gt;: no lossless",
			`class="source-problem down"`, "Navidrome login for crate failed",
			"Expiry unknown")
		// In the flow before the layout, not an overlay.
		if strings.Index(body, "source-banner") > strings.Index(body, `class="layout"`) {
			t.Errorf("%s: banner after the layout", path)
		}
	}
}

func TestNoBannerWhenAllOK(t *testing.T) {
	h := bannerHandler(t, health.StatusOK, health.StatusOK)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if strings.Contains(rec.Body.String(), "source-banner") {
		t.Error("banner shown with every source ok")
	}
}
