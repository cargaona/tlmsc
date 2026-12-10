package crate

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"tlmsc/internal/download"
	"tlmsc/internal/health"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// fixed is a check that always reports status.
func fixed(source, status string) health.Check {
	return health.Check{Source: source, Run: func(context.Context) health.Result {
		msg := source + " is fine"
		if source == health.SourceDeezer && status == health.StatusDown {
			msg = "Deezer ARL expired or invalid"
		}
		return health.Result{Status: status, Message: msg}
	}}
}

func TestFailFast(t *testing.T) {
	cases := []struct {
		name   string
		checks []health.Check
		want   string
	}{
		{"deezer down, no slskd", []health.Check{fixed("deezer", health.StatusDown)}, store.StatusFailed},
		{"deezer down, slskd down", []health.Check{fixed("deezer", health.StatusDown), fixed("slskd", health.StatusDown)}, store.StatusFailed},
		{"deezer down, slskd up", []health.Check{fixed("deezer", health.StatusDown), fixed("slskd", health.StatusOK)}, store.StatusDone},
		{"deezer degraded", []health.Check{fixed("deezer", health.StatusDegraded)}, store.StatusDone},
		{"deezer ok", []health.Check{fixed("deezer", health.StatusOK)}, store.StatusDone},
		{"navidrome down only", []health.Check{fixed("deezer", health.StatusOK), fixed("navidrome", health.StatusDown)}, store.StatusDone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checker := health.NewChecker(tc.checks...)
			checker.CheckNow(context.Background())
			var downloads atomic.Int32
			s, _ := newTestService(t, Deps{
				Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
					downloads.Add(1)
					return okDownload(job, cb)
				},
				Health: checker,
			})
			runService(t, s)

			job, err := s.Request("deezer", "42")
			if err != nil {
				t.Fatalf("Request: %v", err)
			}
			got := waitStatus(t, s, job.ID, tc.want)
			if tc.want == store.StatusFailed {
				if downloads.Load() != 0 {
					t.Error("rip ran for a job that should have failed fast")
				}
				if !strings.Contains(got.Reason, "Deezer ARL expired or invalid") {
					t.Errorf("reason = %q", got.Reason)
				}
			} else if downloads.Load() != 1 {
				t.Errorf("downloads = %d, want 1", downloads.Load())
			}
		})
	}
}

func TestNotCheckedYetDoesNotFailFast(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Download: okDownload,
		Health:   health.NewChecker(fixed("deezer", health.StatusDown)),
	})
	runService(t, s)
	job, err := s.Request("deezer", "42")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	waitStatus(t, s, job.ID, store.StatusDone)
}

func TestSourceStatusAndProblems(t *testing.T) {
	s, _ := newTestService(t, Deps{})
	if got := s.SourceStatus(); got == nil || len(got) != 0 {
		t.Errorf("no checker: SourceStatus = %#v, want empty", got)
	}
	if got := s.CheckSources(context.Background()); len(got) != 0 {
		t.Errorf("no checker: CheckSources = %#v", got)
	}

	checker := health.NewChecker(fixed("deezer", health.StatusDegraded), fixed("navidrome", health.StatusOK))
	s, _ = newTestService(t, Deps{Health: checker})
	if got := s.CheckSources(context.Background()); len(got) != 2 {
		t.Fatalf("CheckSources = %+v", got)
	}
	if got := s.SourceStatus(); len(got) != 2 {
		t.Errorf("SourceStatus = %+v", got)
	}
	if got := s.SourceProblems(); len(got) != 1 || got[0].Source != "deezer" {
		t.Errorf("SourceProblems = %+v", got)
	}
}
