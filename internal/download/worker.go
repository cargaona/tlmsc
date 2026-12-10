package download

import (
	"fmt"
	"strings"

	"tlmsc/internal/streamrip"
)

// DownloadCallback receives progress for a job while it downloads.
type DownloadCallback func(job *streamrip.DownloadJob, progress streamrip.Progress)

// Worker runs one download at a time through rip, falling back to the other
// source once if the first one fails and that source is configured.
// Queueing lives in the crate package, which keeps jobs in SQLite.
type Worker struct {
	client *streamrip.Client
	// qobuz is whether Qobuz credentials are configured; without them a
	// Deezer failure is final instead of a second rip run that can only
	// fail (or, worse, hide the first error).
	qobuz bool
	debug bool
}

// NewWorker builds a Worker. qobuzConfigured enables the Qobuz fallback.
func NewWorker(client *streamrip.Client, qobuzConfigured, debug bool) *Worker {
	return &Worker{
		client: client,
		qobuz:  qobuzConfigured,
		debug:  debug,
	}
}

// fallback returns the source to retry a failed job on, or "" if there is
// none: Qobuz only when it is configured, Deezer (the default) always.
func (w *Worker) fallback(source string) string {
	switch {
	case source == "qobuz":
		return "deezer"
	case w.qobuz:
		return "qobuz"
	default:
		return ""
	}
}

// Download runs a job to the end, reporting progress through callback, and
// returns nil once rip has finished. On failure the error message is meant
// for the user: the dead-login explanations if there were any, else rip's
// last error. Every callback has returned by the time Download does.
func (w *Worker) Download(job *streamrip.DownloadJob, callback DownloadCallback) error {
	var reasons []string
	var lastErr error

	for {
		err := w.download(job, callback)
		if err == nil {
			return nil
		}
		lastErr = err

		if w.debug {
			fmt.Printf("[worker] Source %s failed: %v\n", job.Source, err)
		}
		if streamrip.AuthFailure(err.Error()) {
			reasons = append(reasons, streamrip.AuthFailureMessage(job.Source))
		}

		next := w.fallback(job.Source)
		if job.Retries >= 1 || next == "" {
			break
		}
		job.Retries++
		job.Source = next
		if w.debug {
			fmt.Printf("[worker] Retrying with fallback source: %s\n", job.Source)
		}
	}

	if len(reasons) > 0 {
		return fmt.Errorf("%s", strings.Join(reasons, "\n"))
	}
	return lastErr
}

// download performs one attempt and waits for its progress to be delivered.
func (w *Worker) download(job *streamrip.DownloadJob, callback DownloadCallback) error {
	callback(job, streamrip.Progress{Status: "starting"})

	progressCh := make(chan streamrip.Progress, 10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for progress := range progressCh {
			callback(job, progress)
		}
	}()

	// Execute download: rip id <source> album <albumID>
	output, err := w.client.Download(job.Album.ID, job.Source, progressCh)
	close(progressCh)
	<-done
	job.Output = output
	return err
}
