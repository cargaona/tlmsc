package crate

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tlmsc/internal/cover"
	"tlmsc/internal/download"
	"tlmsc/internal/slskd"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

func deezerLookup(tracks int) func(string, string, string, string) cover.Info {
	return func(string, string, string, string) cover.Info {
		return cover.Info{Artist: "A", Title: "T", Year: 2020, TrackCount: tracks}
	}
}

// Soulseek serves the album: rip never runs, beets imports slskd's folder,
// and the job says slskd served it.
func TestSoulseekServesJob(t *testing.T) {
	landed := filepath.Join(t.TempDir(), "A - T (2020) [slskd]")
	var mu sync.Mutex
	var asked slskd.Album
	var imported string
	s, st := newTestService(t, Deps{
		Lookup: deezerLookup(9),
		Soulseek: func(a slskd.Album, progress func(int)) (string, error) {
			mu.Lock()
			asked = a
			mu.Unlock()
			progress(40)
			return landed, nil
		},
		Download: func(*streamrip.DownloadJob, download.DownloadCallback) error {
			t.Error("rip ran although slskd served the album")
			return nil
		},
		Import: func(dir string) error {
			mu.Lock()
			imported = dir
			mu.Unlock()
			return nil
		},
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusDone)
	mu.Lock()
	defer mu.Unlock()
	if asked != (slskd.Album{Artist: "A", Title: "T", Year: 2020, Tracks: 9}) {
		t.Errorf("asked slskd for %+v", asked)
	}
	if imported != landed {
		t.Errorf("imported %q, want %q", imported, landed)
	}
	if j.ServedBy != "slskd" || j.Source != "deezer" {
		t.Errorf("served by %q, source %q", j.ServedBy, j.Source)
	}
	if got, _ := st.Get(job.ID); got.Folder != landed {
		t.Errorf("folder = %q", got.Folder)
	}
}

// slskd failing for any reason (here a stalled transfer) hands the job to
// rip, which serves it as before.
func TestSoulseekFailureFallsBackToDeezer(t *testing.T) {
	ripped := 0
	s, _ := newTestService(t, Deps{
		Lookup: deezerLookup(9),
		Soulseek: func(slskd.Album, func(int)) (string, error) {
			return "", errors.New("transfer from u unfinished after 20m0s")
		},
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			ripped++
			return okDownload(job, cb)
		},
		Folder: func(string, string, time.Time) string { return "/staging/A - T (2020) [FLAC]" },
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusDone)
	if ripped != 1 || j.ServedBy != "deezer" {
		t.Errorf("rip ran %d times, served by %q", ripped, j.ServedBy)
	}
}

// Without a track count there is nothing to match folders against, so
// slskd is not asked.
func TestSoulseekSkippedWithoutTrackCount(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Lookup: deezerLookup(0),
		Soulseek: func(slskd.Album, func(int)) (string, error) {
			t.Error("slskd asked without a track count")
			return "", errors.New("no")
		},
		Download: okDownload,
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)
	waitStatus(t, s, job.ID, store.StatusDone)
}

// End to end against a fake slskd whose search finds nothing: the job falls
// back to Deezer.
func TestSlskdNoCandidateFallsBackToDeezer(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v0/searches":
			w.Write([]byte(`{"id":"s1","state":"InProgress"}`))
		case "/api/v0/searches/s1":
			w.Write([]byte(`{"id":"s1","state":"Completed, TimedOut","isComplete":true}`))
		case "/api/v0/searches/s1/responses":
			w.Write([]byte(`[{"username":"u","files":[{"filename":"u\\T\\01.flac","size":1}]}]`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	staging := t.TempDir()
	client := slskd.NewClient(srv.URL, "k", t.TempDir(), staging, time.Second, time.Second, false)

	ripped := 0
	s, _ := newTestService(t, Deps{
		Lookup:   deezerLookup(9),
		Soulseek: client.Fetch,
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			ripped++
			return okDownload(job, cb)
		},
		Folder: func(string, string, time.Time) string { return "/staging/A - T (2020) [FLAC]" },
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusDone)
	if ripped != 1 || j.ServedBy != "deezer" {
		t.Errorf("rip ran %d times, served by %q", ripped, j.ServedBy)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 3 {
		t.Errorf("slskd calls: %v", calls)
	}
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Errorf("staging has %v", entries)
	}
}

// A job interrupted after slskd landed it imports the landed folder instead
// of searching again.
func TestSoulseekRequeuedJobReusesLandedFolder(t *testing.T) {
	landed := filepath.Join(t.TempDir(), "A - T (2020) [slskd]")
	s, st := newTestService(t, Deps{
		Lookup: deezerLookup(9),
		Soulseek: func(slskd.Album, func(int)) (string, error) {
			t.Error("searched again for an album already in staging")
			return "", errors.New("no")
		},
		Download: func(*streamrip.DownloadJob, download.DownloadCallback) error {
			t.Error("rip ran for an album already in staging")
			return nil
		},
	})
	job, _ := s.Request("deezer", "1")
	st.SetFolder(job.ID, landed)
	st.Update(job.ID, store.StatusImporting, 100, "")
	runService(t, s)

	if j := waitStatus(t, s, job.ID, store.StatusDone); j.ServedBy != "slskd" {
		t.Errorf("served by %q", j.ServedBy)
	}
}
