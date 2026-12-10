package crate

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tlmsc/internal/cover"
	"tlmsc/internal/download"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

func newTestService(t *testing.T, deps Deps) (*Service, *store.Store) {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return NewService(st, deps, false), st
}

// runService starts the worker and stops it when the test ends.
func runService(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
}

func waitStatus(t *testing.T, s *Service, id int64, want string) *store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, _ := s.Job(id)
		if j != nil && j.Status == want {
			return j
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := s.Job(id)
	t.Fatalf("job %d never reached %s; now %+v", id, want, j)
	return nil
}

func okDownload(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
	cb(job, streamrip.Progress{Status: "starting"})
	cb(job, streamrip.Progress{Status: "downloading", Percent: 50})
	cb(job, streamrip.Progress{Status: "completed", Percent: 100})
	return nil
}

func TestSearchEnrichesCandidates(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Sources: []string{"deezer", "qobuz"},
		Search: func(q, source string) ([]streamrip.Album, error) {
			if source == "qobuz" {
				return nil, errors.New("AuthenticationError: bad login")
			}
			return []streamrip.Album{{ID: "1", Artist: "Fleetwood Mac", Title: "Rumours"}, {ID: "2", Artist: "X", Title: "Y"},
				{ID: "3", Artist: "Fleetwood Mac", Title: "Rumours (Super Deluxe)"}}, nil
		},
		Lookup: func(id, source, artist, title string) cover.Info {
			return cover.Info{CoverURL: "http://cover/" + id, Year: 1977, TrackCount: 11}
		},
		MatchAlbum: func(artist, album string) (match.Kind, error) {
			return match.Titles(album, "Rumours"), nil
		},
	})

	res := s.Search("rumours")
	if len(res.Candidates) != 3 {
		t.Fatalf("got %d candidates", len(res.Candidates))
	}
	c := res.Candidates[0]
	if c.Source != "deezer" || c.CoverURL != "http://cover/1" || c.Year != 1977 || c.TrackCount != 11 || !c.InLibrary || c.EditionMatch {
		t.Errorf("candidate = %+v", c)
	}
	if res.Candidates[1].InLibrary || res.Candidates[1].EditionMatch {
		t.Error("second candidate marked in library")
	}
	if c := res.Candidates[2]; !c.InLibrary || !c.EditionMatch {
		t.Errorf("edition candidate = %+v, want in library as another edition", c)
	}
	if len(res.Warnings) != 1 {
		t.Errorf("warnings = %v, want the qobuz login warning", res.Warnings)
	}
}

func TestRequestDownloadImportRescan(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	rescans := 0
	rescanned := make(chan struct{})
	s, _ := newTestService(t, Deps{
		Sources: []string{"deezer"},
		Search: func(q, source string) ([]streamrip.Album, error) {
			return []streamrip.Album{{ID: "42", Artist: "A", Title: "T"}}, nil
		},
		Download: okDownload,
		Import:   func(string) error { return nil },
		Rescan: func() error {
			mu.Lock()
			rescans++
			mu.Unlock()
			close(rescanned)
			return nil
		},
	})
	s.Subscribe(func(j store.Job) {
		mu.Lock()
		seen = append(seen, j.Status)
		mu.Unlock()
	})

	s.Search("t")
	job, err := s.Request("deezer", "42")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if job.Artist != "A" || job.Title != "T" {
		t.Errorf("metadata not carried from search: %+v", job)
	}

	// A second request for the same album while it is queued is the same job.
	again, _ := s.Request("deezer", "42")
	if again.ID != job.ID {
		t.Errorf("duplicate request made job %d, want %d", again.ID, job.ID)
	}

	runService(t, s)
	done := waitStatus(t, s, job.ID, store.StatusDone)
	if done.Percent != 100 || done.Reason != "" {
		t.Errorf("done job = %+v", done)
	}
	// The rescan comes after the done status is stored and announced.
	select {
	case <-rescanned:
	case <-time.After(5 * time.Second):
		t.Fatal("no rescan after import")
	}

	mu.Lock()
	defer mu.Unlock()
	if rescans != 1 {
		t.Errorf("rescans = %d, want 1", rescans)
	}
	want := []string{"downloading", "downloading", "importing", "done"}
	if len(seen) != len(want) {
		t.Fatalf("statuses = %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("statuses = %v, want %v", seen, want)
		}
	}
}

// Navidrome refuses startScan to non-admin users; that must not fail the job.
func TestRescanFailureDoesNotFailJob(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Download: okDownload,
		Import:   func(string) error { return nil },
		Rescan:   func() error { return errors.New("subsonic error 50: User not authorized") },
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)
	j := waitStatus(t, s, job.ID, store.StatusDone)
	if j.Reason != "" {
		t.Errorf("reason = %q", j.Reason)
	}
}

func TestDownloadAndImportFailures(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			if job.Album.ID == "bad" {
				return errors.New("Deezer login expired")
			}
			return nil
		},
		Import: func(string) error { return errors.New("beets exploded") },
	})
	bad, _ := s.Request("deezer", "bad")
	good, _ := s.Request("deezer", "good")
	runService(t, s)

	j := waitStatus(t, s, bad.ID, store.StatusFailed)
	if j.Reason != "Download failed: Deezer login expired" {
		t.Errorf("reason = %q", j.Reason)
	}
	j = waitStatus(t, s, good.ID, store.StatusFailed)
	if j.Percent != 100 {
		t.Errorf("import failure percent = %d", j.Percent)
	}
	if j.Reason != "Downloaded, but the import failed: beets exploded" {
		t.Errorf("import failure reason = %q", j.Reason)
	}
}

func TestCancelOnlyQueued(t *testing.T) {
	release := make(chan struct{})
	s, _ := newTestService(t, Deps{
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			<-release
			return nil
		},
	})
	first, _ := s.Request("deezer", "1")
	second, _ := s.Request("deezer", "2")
	runService(t, s)
	waitStatus(t, s, first.ID, store.StatusDownloading)

	if j, _ := s.Cancel(first.ID); j == nil || j.Status != store.StatusDownloading {
		t.Errorf("Cancel(downloading) = %+v", j)
	}
	if j, _ := s.Cancel(second.ID); j == nil || j.Status != store.StatusCanceled {
		t.Errorf("Cancel(queued) = %+v", j)
	}
	if j, _ := s.Cancel(999); j != nil {
		t.Errorf("Cancel(missing) = %+v", j)
	}

	close(release)
	waitStatus(t, s, first.ID, store.StatusDone)
	if j, _ := s.Job(second.ID); j.Status != store.StatusCanceled {
		t.Errorf("canceled job ran: %+v", j)
	}
}

func TestResumeOnStartup(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	s, st := newTestService(t, Deps{
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			mu.Lock()
			ran = append(ran, job.Album.ID)
			mu.Unlock()
			return nil
		},
	})
	// Leave behind what a killed process would: one mid-download, one queued.
	mid := &store.Job{Source: "deezer", AlbumID: "mid"}
	st.Create(mid)
	st.Update(mid.ID, store.StatusDownloading, 30, "")
	queued := &store.Job{Source: "deezer", AlbumID: "queued"}
	st.Create(queued)

	runService(t, s)
	waitStatus(t, s, mid.ID, store.StatusDone)
	waitStatus(t, s, queued.ID, store.StatusDone)
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 2 || ran[0] != "mid" {
		t.Errorf("ran = %v", ran)
	}
}

func TestCheckRequest(t *testing.T) {
	for _, tc := range []struct {
		source, id string
		ok         bool
	}{
		{"deezer", "123", true},
		{"qobuz", "0060254728711", true},
		{"qobuz", "ab_12-c.d", true},
		{"spotify", "1", false},
		{"deezer", "", false},
		{"deezer", "--help", false},
		{"deezer", "1 2", false},
	} {
		if err := CheckRequest(tc.source, tc.id); (err == nil) != tc.ok {
			t.Errorf("CheckRequest(%q, %q) = %v", tc.source, tc.id, err)
		}
	}
}
