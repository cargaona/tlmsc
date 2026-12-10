package crate

import (
	"context"
	"fmt"

	"tlmsc/internal/health"
	"tlmsc/internal/store"
)

// SourceStatus returns the last health check of every configured source:
// Deezer, slskd and Navidrome. It is empty before the first round, or with
// no checker.
func (s *Service) SourceStatus() []health.Result {
	if s.deps.Health == nil {
		return []health.Result{}
	}
	return s.deps.Health.Results()
}

// CheckSources checks every source now and returns the results; a round
// that ran moments ago is reused.
func (s *Service) CheckSources(ctx context.Context) []health.Result {
	if s.deps.Health == nil {
		return []health.Result{}
	}
	return s.deps.Health.CheckNow(ctx)
}

// SourceProblems returns the sources that are down or degraded, for a
// banner.
func (s *Service) SourceProblems() []health.Result {
	out := []health.Result{}
	for _, r := range s.SourceStatus() {
		if !r.OK() {
			out = append(out, r)
		}
	}
	return out
}

// unusable returns why a job for source cannot download at all, or "" if
// it may. That is when the source's last check says down and Soulseek,
// tried before it, is not configured or down too. A degraded source, or one
// not checked yet, is still tried.
func (s *Service) unusable(source string) string {
	h := s.deps.Health
	if h == nil {
		return ""
	}
	r, ok := h.Result(source)
	if !ok || r.Status != health.StatusDown {
		return ""
	}
	if h.Configured(health.SourceSlskd) {
		if alt, ok := h.Result(health.SourceSlskd); !ok || alt.Status != health.StatusDown {
			return ""
		}
	}
	return r.Message
}

// failFast fails a job that has just started when its only usable source is
// down, instead of running rip for nothing. It reports whether it did.
func (s *Service) failFast(job *store.Job) bool {
	reason := s.unusable(job.Source)
	if reason == "" {
		return false
	}
	reason = "Not downloaded: " + reason + ". Fix it and request the album again."
	fmt.Printf("[crate] Job %d: %s\n", job.ID, reason)
	s.setStatus(job, store.StatusFailed, 0, reason)
	return true
}
