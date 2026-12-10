package crate

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"tlmsc/internal/push"
	"tlmsc/internal/store"
)

// maxNotifyReason keeps a failure reason short enough for a lock-screen
// notification.
const maxNotifyReason = 180

// maxTrackedJobs bounds the last-status map behind job notifications.
const maxTrackedJobs = 1000

// alerts turns job changes and source health into notifications, each sent
// once per transition.
type alerts struct {
	mu     sync.Mutex
	notify func(push.Message)
	// jobs is the last status seen per job, so a repeated update with the
	// same status does not notify twice.
	jobs map[int64]string
	// down holds the sources currently reported down.
	down map[string]bool
}

// SetNotifier sends notifications through fn (push.Service.Notify, in
// main): an album imported, a job failed, and NotifySourceDown. fn must not
// block. Call it before Run, once.
func (s *Service) SetNotifier(fn func(push.Message)) {
	s.alerts.mu.Lock()
	first := s.alerts.notify == nil
	s.alerts.notify = fn
	s.alerts.jobs = map[int64]string{}
	s.alerts.down = map[string]bool{}
	s.alerts.mu.Unlock()
	if first {
		s.Subscribe(s.jobAlert)
	}
}

// jobAlert notifies when a job reaches done or failed.
func (s *Service) jobAlert(j store.Job) {
	s.alerts.mu.Lock()
	notify := s.alerts.notify
	last, seen := s.alerts.jobs[j.ID]
	if len(s.alerts.jobs) >= maxTrackedJobs && !seen {
		s.alerts.jobs = map[int64]string{}
	}
	s.alerts.jobs[j.ID] = j.Status
	s.alerts.mu.Unlock()

	if notify == nil || (seen && last == j.Status) {
		return
	}
	switch j.Status {
	case store.StatusDone:
		notify(push.Message{
			Title: albumName(j),
			Body:  "in your library",
			Icon:  j.CoverURL,
			URL:   "/",
			Tag:   "job-" + strconv.FormatInt(j.ID, 10),
		})
	case store.StatusFailed:
		notify(push.Message{
			Title: "Failed: " + albumName(j),
			Body:  truncate(j.Reason, maxNotifyReason),
			Icon:  j.CoverURL,
			URL:   "/",
			Tag:   "job-" + strconv.FormatInt(j.ID, 10),
		})
	}
}

// NotifySourceDown tells the user a source stopped working (a dead login,
// say). It notifies once per outage: again only after NotifySourceUp.
func (s *Service) NotifySourceDown(source, reason string) {
	s.alerts.mu.Lock()
	notify := s.alerts.notify
	already := s.alerts.down[source]
	if notify != nil {
		s.alerts.down[source] = true
	}
	s.alerts.mu.Unlock()
	if notify == nil || already {
		return
	}
	fmt.Printf("[crate] Source %s is down: %s\n", source, truncate(reason, maxNotifyReason))
	notify(push.Message{
		Title:   sourceTitle(source) + " is not working",
		Body:    truncate(reason, maxNotifyReason),
		URL:     "/",
		Tag:     "source-" + source,
		Urgency: "high",
	})
}

// NotifySourceUp marks a source healthy again, so its next outage
// notifies. It sends nothing itself.
func (s *Service) NotifySourceUp(source string) {
	s.alerts.mu.Lock()
	if s.alerts.down != nil {
		delete(s.alerts.down, source)
	}
	s.alerts.mu.Unlock()
}

// albumName is "artist – title", or what is known of it.
func albumName(j store.Job) string {
	switch {
	case j.Artist != "" && j.Title != "":
		return j.Artist + " – " + j.Title
	case j.Title != "":
		return j.Title
	}
	return "Album " + j.AlbumID
}

func sourceTitle(source string) string {
	if source == "" {
		return "A source"
	}
	return strings.ToUpper(source[:1]) + source[1:]
}

// truncate cuts s to n runes, marking the cut.
func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
