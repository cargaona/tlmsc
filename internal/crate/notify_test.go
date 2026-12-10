package crate

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"tlmsc/internal/cover"
	"tlmsc/internal/download"
	"tlmsc/internal/push"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// recorder collects notifications.
type recorder struct {
	mu   sync.Mutex
	msgs []push.Message
}

func (r *recorder) notify(m push.Message) {
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
}

func (r *recorder) all() []push.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]push.Message{}, r.msgs...)
}

func waitMessages(t *testing.T, r *recorder, n int) []push.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if msgs := r.all(); len(msgs) >= n {
			return msgs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got %d notifications, want %d: %+v", len(r.all()), n, r.all())
	return nil
}

func TestNotifiesImportedAndFailed(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Lookup: func(id, source, artist, title string) cover.Info {
			return cover.Info{Artist: "Daft Punk", Title: "Discovery " + id, CoverURL: "https://cdn.example/" + id + ".jpg"}
		},
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			if job.Album.ID == "2" {
				return errors.New(strings.Repeat("rip exploded ", 50))
			}
			return okDownload(job, cb)
		},
	})
	rec := &recorder{}
	s.SetNotifier(rec.notify)
	runService(t, s)

	ok, err := s.Request("deezer", "1")
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, ok.ID, store.StatusDone)
	bad, err := s.Request("deezer", "2")
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, bad.ID, store.StatusFailed)

	msgs := waitMessages(t, rec, 2)
	time.Sleep(50 * time.Millisecond)
	if msgs = rec.all(); len(msgs) != 2 {
		t.Fatalf("%d notifications, want 2 (done, failed): %+v", len(msgs), msgs)
	}
	done, failed := msgs[0], msgs[1]
	if done.Title != "Daft Punk – Discovery 1" || done.Body != "in your library" ||
		done.Icon != "https://cdn.example/1.jpg" || done.URL != "/" {
		t.Errorf("done = %+v", done)
	}
	if failed.Title != "Failed: Daft Punk – Discovery 2" || !strings.HasPrefix(failed.Body, "Download failed: rip exploded") ||
		len([]rune(failed.Body)) > maxNotifyReason+1 || !strings.HasSuffix(failed.Body, "…") {
		t.Errorf("failed = %+v", failed)
	}
}

func TestJobAlertOncePerTransition(t *testing.T) {
	s, _ := newTestService(t, Deps{})
	rec := &recorder{}
	s.SetNotifier(rec.notify)

	j := store.Job{ID: 7, AlbumID: "x", Status: store.StatusFailed, Reason: "nope"}
	s.notify(j)
	s.notify(j)
	j.Status = store.StatusImporting
	s.notify(j)
	j.Status = store.StatusFailed
	s.notify(j)
	j.Status = store.StatusCanceled
	s.notify(j)

	msgs := rec.all()
	if len(msgs) != 2 || msgs[0].Title != "Failed: Album x" {
		t.Fatalf("msgs = %+v", msgs)
	}
}

func TestNotifySourceDownDedupes(t *testing.T) {
	s, _ := newTestService(t, Deps{})
	// Without a notifier it is a no-op.
	s.NotifySourceDown("deezer", "ARL expired")

	rec := &recorder{}
	s.SetNotifier(rec.notify)
	s.NotifySourceDown("deezer", "ARL expired")
	s.NotifySourceDown("deezer", "ARL expired again")
	s.NotifySourceDown("qobuz", "bad login")
	s.NotifySourceUp("deezer")
	s.NotifySourceDown("deezer", "down once more")

	msgs := rec.all()
	if len(msgs) != 3 {
		t.Fatalf("%d notifications: %+v", len(msgs), msgs)
	}
	if msgs[0].Title != "Deezer is not working" || msgs[0].Body != "ARL expired" || msgs[0].Tag != "source-deezer" {
		t.Errorf("first = %+v", msgs[0])
	}
	if msgs[1].Title != "Qobuz is not working" || msgs[2].Body != "down once more" {
		t.Errorf("msgs = %+v", msgs)
	}
}
