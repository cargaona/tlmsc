package mcpserver

import (
	"context"
	"path/filepath"
	"testing"

	"tlmsc/internal/crate"
	"tlmsc/internal/health"
	"tlmsc/internal/store"
)

func TestSourceStatus(t *testing.T) {
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	checker := health.NewChecker(health.Check{Source: "deezer", Run: func(context.Context) health.Result {
		return health.Result{Status: health.StatusDegraded, Message: "Deezer account is Deezer Free: no lossless"}
	}})
	cs := connect(t, crate.NewService(st, crate.Deps{Sources: []string{"deezer"}, Health: checker}, false))

	var out SourceStatusOutput
	call(t, cs, "source_status", map[string]any{}, &out)
	if len(out.Sources) != 0 {
		t.Errorf("before any check: %+v", out)
	}
	call(t, cs, "source_status", map[string]any{"refresh": true}, &out)
	if len(out.Sources) != 1 {
		t.Fatalf("after refresh: %+v", out)
	}
	s := out.Sources[0]
	if s.Source != "deezer" || s.Status != "degraded" || s.Message != "Deezer account is Deezer Free: no lossless" || s.CheckedAt == "" {
		t.Errorf("source = %+v", s)
	}
}
