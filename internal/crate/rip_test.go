package crate

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tlmsc/internal/beets"
	"tlmsc/internal/download"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

func TestMain(m *testing.M) {
	audioCheckDelay = 10 * time.Millisecond
	os.Exit(m.Run())
}

// ratedR is the folder streamrip's default folder_format makes; its
// brackets are glob metacharacters.
const ratedR = "Rihanna - Rated R (Deluxe Edition) (2009) [FLAC] [16B-44.1kHz]"

// writeScript puts an executable shell script named name in bin.
func writeScript(t *testing.T, bin, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The production regression (TLM-23): rip redraws progress with \r on
// stderr, writes a two-disc album into a bracketed folder after a pause, and
// exits 0. The job must wait for rip, find the audio in "Disc N/" and import
// it, all through the real worker, importer and folder lookup.
func TestRipDownloadImportsEndToEnd(t *testing.T) {
	staging := t.TempDir()
	bin := t.TempDir()
	exited := filepath.Join(bin, "rip-exited")
	beetLog := filepath.Join(bin, "beet-args")
	album := filepath.Join(staging, ratedR)
	writeScript(t, bin, "rip", `
i=0
while [ $i -lt 3000 ]; do printf '\rTrack 1 ................................ 42%%' >&2; i=$((i+1)); done
mkdir -p '`+album+`/Disc 1' '`+album+`/Disc 2'
touch '`+album+`/cover.jpg'
sleep 0.5
echo "WARNING  Connection pool is full, discarding connectionpool.py:333"
touch '`+album+`/Disc 1/01. Rihanna - Mad House.flac' '`+album+`/Disc 2/01. Rihanna - Hard.flac'
touch '`+exited+`'
exit 0
`)
	writeScript(t, bin, "beet", `echo "$@" > '`+beetLog+`'
echo "`+album+` (2 items)"
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	importer := beets.NewImporter(staging, false)
	worker := download.NewWorker(streamrip.NewClient(false), false, false)
	s, st := newTestService(t, Deps{
		Download: worker.Download,
		Folder: func(artist, title string, since time.Time) string {
			if _, err := os.Stat(exited); err != nil {
				t.Error("looked for the folder while rip was still running")
			}
			return importer.AlbumDir(artist, title, since)
		},
		HasAudio: beets.HasMusicFiles,
		Import:   importer.ImportDir,
	})
	job := &store.Job{Source: "deezer", AlbumID: "302127", Artist: "Rihanna", Title: "Rated R (Deluxe Edition)"}
	if err := st.Create(job); err != nil {
		t.Fatal(err)
	}
	runService(t, s)

	deadline := time.Now().Add(10 * time.Second)
	var j *store.Job
	for time.Now().Before(deadline) {
		if j, _ = s.Job(job.ID); j.Status == store.StatusDone || j.Status == store.StatusFailed {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if j.Status != store.StatusDone {
		t.Fatalf("job = %+v", j)
	}
	if j.Folder != album {
		t.Errorf("folder = %q, want %q", j.Folder, album)
	}
	args, err := os.ReadFile(beetLog)
	if err != nil || !strings.Contains(string(args), album) {
		t.Errorf("beet args = %q, %v", args, err)
	}
}

// Jobs that failed with "no audio" before TLM-23 have no folder stored and
// never reached 100%. Retry import finds their folder (named for the album,
// or touched since the job was created), saves it and imports it.
func TestRetryImportOfNoAudioJob(t *testing.T) {
	staging := t.TempDir()
	album := filepath.Join(staging, ratedR)
	os.MkdirAll(filepath.Join(album, "Disc 2"), 0o755)
	os.WriteFile(filepath.Join(album, "Disc 2", "01. Rihanna - Hard.flac"), []byte("x"), 0o644)

	importer := beets.NewImporter(staging, false)
	var asked time.Time
	imported := make(chan string, 1)
	s, st := newTestService(t, Deps{
		Folder: func(artist, title string, since time.Time) string {
			asked = since
			return importer.AlbumDir(artist, title, since)
		},
		HasAudio: beets.HasMusicFiles,
		Import:   func(dir string) error { imported <- dir; return nil },
	})
	job := &store.Job{Source: "deezer", AlbumID: "302127", Artist: "Rihanna", Title: "Rated R (Deluxe Edition)"}
	st.Create(job)
	st.Update(job.ID, store.StatusFailed, 37, "rip produced no audio files: the Deezer account may not allow this quality (free account?)")
	created, _ := st.Get(job.ID)

	got, err := s.RetryImport(job.ID)
	if err != nil || got.Status != store.StatusImporting || got.Folder != album {
		t.Fatalf("RetryImport = %+v, %v", got, err)
	}
	if !asked.Equal(created.CreatedAt) {
		t.Errorf("folder looked up since %v, want the job's creation %v", asked, created.CreatedAt)
	}
	select {
	case dir := <-imported:
		if dir != album {
			t.Errorf("imported %q", dir)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("import never ran")
	}
	done := waitStatus(t, s, job.ID, store.StatusDone)
	if done.Folder != album {
		t.Errorf("folder not saved: %q", done.Folder)
	}

	// No folder at all: a plain reason, and nothing imported.
	other := &store.Job{Source: "deezer", AlbumID: "9", Artist: "Nobody", Title: "Nothing"}
	st.Create(other)
	st.Update(other.ID, store.StatusFailed, 0, noAudioReason)
	os.Chtimes(album, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	got, err = s.RetryImport(other.ID)
	if err != nil || got.Status != store.StatusFailed || !strings.Contains(got.Reason, "no longer in staging") {
		t.Errorf("RetryImport with no folder = %+v, %v", got, err)
	}
}

// A folder that only shows its audio on a later look (a slow disk) still
// imports.
func TestAudioCheckRetries(t *testing.T) {
	var looks atomic.Int32
	var imported atomic.Bool
	s, _ := newTestService(t, Deps{
		Download: okDownload,
		Folder:   func(string, string, time.Time) string { return "/staging/A - T" },
		HasAudio: func(string) bool { return looks.Add(1) >= 3 },
		Import:   func(string) error { imported.Store(true); return nil },
	})
	job, _ := s.Request("deezer", "1")
	runService(t, s)
	waitStatus(t, s, job.ID, store.StatusDone)
	if !imported.Load() {
		t.Error("never imported")
	}
}

func TestNoAudioReasonHasNoGuess(t *testing.T) {
	if strings.Contains(noAudioReason, "free account") || strings.Contains(noAudioReason, "?") {
		t.Errorf("noAudioReason guesses: %q", noAudioReason)
	}
}
