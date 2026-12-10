package crate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tlmsc/internal/download"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// A download that leaves no audio is a failed download: beets never runs,
// and rip's warnings are in the reason.
func TestNoAudioFailsDownloadWithoutImport(t *testing.T) {
	imports := 0
	s, _ := newTestService(t, Deps{
		Download: func(job *streamrip.DownloadJob, cb download.DownloadCallback) error {
			cb(job, streamrip.Progress{Status: "downloading", Percent: 100})
			job.Output = "WARNING Track 1 not available for stream on deezer"
			return nil
		},
		Folder:   func(string, string, time.Time) string { return "/staging/A - T (2026) [FLAC]" },
		HasAudio: func(string) bool { return false },
		Import:   func(string) error { imports++; return nil },
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusFailed)
	want := noAudioReason + ". rip said: WARNING Track 1 not available for stream on deezer"
	if j.Reason != want {
		t.Errorf("reason = %q, want %q", j.Reason, want)
	}
	if j.Percent == 100 {
		t.Error("a failed download reads as fully downloaded (and would offer Retry import)")
	}
	if imports != 0 {
		t.Errorf("beets ran %d times on a folder without audio", imports)
	}
}

func TestNoFolderFailsDownload(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Download: okDownload,
		Folder:   func(string, string, time.Time) string { return "" },
		Import: func(string) error {
			t.Error("import ran with no folder")
			return nil
		},
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)
	if j := waitStatus(t, s, job.ID, store.StatusFailed); j.Reason != noAudioReason {
		t.Errorf("reason = %q", j.Reason)
	}
}

// The job imports the folder found for its own artist and title, and keeps
// it for a retry.
func TestImportUsesJobFolder(t *testing.T) {
	var mu sync.Mutex
	var asked [2]string
	var imported string
	s, st := newTestService(t, Deps{
		Sources: []string{"deezer"},
		Search: func(q, source string) ([]streamrip.Album, error) {
			return []streamrip.Album{{ID: "7", Artist: "Queens Of The Stone Age", Title: "Perfecth"}}, nil
		},
		Download: okDownload,
		Folder: func(artist, title string, _ time.Time) string {
			mu.Lock()
			asked = [2]string{artist, title}
			mu.Unlock()
			return "/staging/QOTSA"
		},
		Import: func(dir string) error {
			mu.Lock()
			imported = dir
			mu.Unlock()
			return errors.New("beets skipped it: already in the library")
		},
	})
	s.Search("qotsa")
	job, _ := s.Request("deezer", "7")
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusFailed)
	mu.Lock()
	defer mu.Unlock()
	if asked != [2]string{"Queens Of The Stone Age", "Perfecth"} || imported != "/staging/QOTSA" {
		t.Errorf("asked %q, imported %q", asked, imported)
	}
	if j.Reason != "Downloaded, but the import failed: beets skipped it: already in the library" {
		t.Errorf("reason = %q", j.Reason)
	}
	if strings.Contains(j.Reason, "/import") {
		t.Error("reason still points at /import")
	}
	if got, _ := st.Get(job.ID); got.Folder != "/staging/QOTSA" {
		t.Errorf("folder not recorded: %q", got.Folder)
	}
}

// failedImport leaves a job failed after downloading into folder.
func failedImport(t *testing.T, st *store.Store, folder string) *store.Job {
	t.Helper()
	j := &store.Job{Source: "deezer", AlbumID: "1", Artist: "A", Title: "T"}
	if err := st.Create(j); err != nil {
		t.Fatal(err)
	}
	st.Update(j.ID, store.StatusFailed, 100, "Downloaded, but the import failed: beets import failed (exit status 1)")
	st.SetFolder(j.ID, folder)
	return j
}

func TestRetryImport(t *testing.T) {
	folder := t.TempDir()
	var mu sync.Mutex
	var imported []string
	s, st := newTestService(t, Deps{
		Import: func(dir string) error {
			mu.Lock()
			imported = append(imported, dir)
			mu.Unlock()
			return nil
		},
	})
	job := failedImport(t, st, folder)

	got, err := s.RetryImport(job.ID)
	if err != nil || got == nil || got.Status != store.StatusImporting {
		t.Fatalf("RetryImport = %+v, %v", got, err)
	}
	done := waitStatus(t, s, job.ID, store.StatusDone)
	if done.Reason != "" {
		t.Errorf("reason = %q", done.Reason)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(imported) != 1 || imported[0] != folder {
		t.Errorf("imported %q, want [%q]", imported, folder)
	}

	// Only failed jobs retry.
	if again, err := s.RetryImport(job.ID); err != nil || again.Status != store.StatusDone {
		t.Errorf("retry of a done job = %+v, %v", again, err)
	}
	if missing, err := s.RetryImport(999); missing != nil || err != nil {
		t.Errorf("retry of a missing job = %+v, %v", missing, err)
	}
}

func TestRetryImportFailsAgainWithReason(t *testing.T) {
	s, st := newTestService(t, Deps{
		HasAudio: func(string) bool { return false },
		Import: func(string) error {
			t.Error("beets ran on an empty folder")
			return nil
		},
	})
	job := failedImport(t, st, t.TempDir())
	if got, _ := s.RetryImport(job.ID); got.Status != store.StatusImporting {
		t.Fatalf("RetryImport = %+v", got)
	}
	// Wait for the background import to finish (status goes importing, then
	// failed again).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j, _ := s.Job(job.ID); j.Status == store.StatusFailed && strings.Contains(j.Reason, "no audio files") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	j, _ := s.Job(job.ID)
	t.Fatalf("job = %+v", j)
}

func TestRetryImportFolderGone(t *testing.T) {
	var mu sync.Mutex
	var imported []string
	s, st := newTestService(t, Deps{
		Folder: func(string, string, time.Time) string { return "" },
		Import: func(dir string) error {
			mu.Lock()
			imported = append(imported, dir)
			mu.Unlock()
			return nil
		},
	})
	gone := filepath.Join(t.TempDir(), "gone")
	job := failedImport(t, st, gone)

	got, err := s.RetryImport(job.ID)
	if err != nil || got.Status != store.StatusFailed || !strings.Contains(got.Reason, "no longer in staging") {
		t.Errorf("RetryImport = %+v, %v", got, err)
	}
	mu.Lock()
	if len(imported) != 0 {
		t.Errorf("imported %q without a folder", imported)
	}
	mu.Unlock()

	// A job with no recorded folder looks it up again.
	os.MkdirAll(gone, 0o755)
	st.SetFolder(job.ID, "")
	s.deps.Folder = func(string, string, time.Time) string { return gone }
	if got, _ := s.RetryImport(job.ID); got.Status != store.StatusImporting || got.Folder != gone {
		t.Errorf("RetryImport with looked-up folder = %+v", got)
	}
	waitStatus(t, s, job.ID, store.StatusDone)
	mu.Lock()
	defer mu.Unlock()
	if len(imported) != 1 || imported[0] != gone {
		t.Errorf("imported %q, want [%q]", imported, gone)
	}
}
