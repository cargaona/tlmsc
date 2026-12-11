package crate

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"tlmsc/internal/beets"
	"tlmsc/internal/store"
)

// fakeBeets puts a `beet` on PATH: `beet import` prints importOut and exits
// with importCode, `beet ls` prints one line per library item for lsItems
// items and leaves a marker. It returns the marker's path.
func fakeBeets(t *testing.T, importOut string, importCode, lsItems int) (lsRan string) {
	t.Helper()
	bin := t.TempDir()
	lsRan = filepath.Join(bin, "ls-ran")
	writeScript(t, bin, "beet", `case "$1" in
import)
  cat <<'OUT'
`+importOut+`OUT
  exit `+strconv.Itoa(importCode)+`
  ;;
ls)
  touch '`+lsRan+`'
  i=0; while [ $i -lt `+strconv.Itoa(lsItems)+` ]; do i=$((i+1)); echo $i; done
  ;;
esac
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return lsRan
}

// cleanupService wires the real importer over a staging folder holding a
// two-disc album, and queues a job for it.
func cleanupService(t *testing.T) (*Service, *store.Store, *store.Job, string) {
	t.Helper()
	staging := t.TempDir()
	album := filepath.Join(staging, ratedR)
	for _, f := range []string{"cover.jpg", "Disc 1/01. Rihanna - Mad House.flac", "Disc 2/01. Rihanna - Hard.flac"} {
		p := filepath.Join(album, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	importer := beets.NewImporter(staging, false)
	s, st := newTestService(t, Deps{
		Download: okDownload,
		Folder:   func(string, string, time.Time) string { return album },
		HasAudio: beets.HasMusicFiles,
		Import:   importer.ImportDir,
		Cleanup:  importer.CleanImported,
	})
	job := &store.Job{Source: "deezer", AlbumID: "302127", Artist: "Rihanna", Title: "Rated R (Deluxe Edition)"}
	if err := st.Create(job); err != nil {
		t.Fatal(err)
	}
	return s, st, job, album
}

const importOK = "/data/staging/Album (2 items)\nTagging:\n    Rihanna - Rated R\n"

// beets copies, so the album is still in staging after the import: once
// the library shows its tracks, the folder goes and the job is plainly done.
func TestImportRemovesVerifiedFolder(t *testing.T) {
	fakeBeets(t, importOK, 0, 2)
	s, _, job, album := cleanupService(t)
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusDone)
	if j.Reason != "" {
		t.Errorf("reason = %q, want none", j.Reason)
	}
	if _, err := os.Stat(album); !os.IsNotExist(err) {
		t.Errorf("staging folder still there: %v", err)
	}
}

// A library that does not show the album keeps the folder, and the job
// says why.
func TestImportKeepsUnverifiedFolder(t *testing.T) {
	fakeBeets(t, importOK, 0, 1)
	s, _, job, album := cleanupService(t)
	runService(t, s)

	j := waitStatus(t, s, job.ID, store.StatusDone)
	want := keptNotePrefix + "the library shows 1 tracks added since the import started, the folder has 2"
	if j.Reason != want {
		t.Errorf("reason = %q, want %q", j.Reason, want)
	}
	if !beets.HasMusicFiles(album) {
		t.Error("unverified album removed from staging")
	}
}

// Failed, duplicate and incremental-skip imports keep the folder without
// asking the library, so Retry import still has it.
func TestFailedImportKeepsFolder(t *testing.T) {
	cases := []struct {
		name, out string
		code      int
	}{
		{"error", "sqlite3.OperationalError: database is locked\n", 1},
		{"duplicate", "This album is already in the library!\nSkipping.\n", 0},
		{"incremental", "No files imported from /data/staging/Album\nSkipped 1 paths.\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lsRan := fakeBeets(t, c.out, c.code, 2)
			s, _, job, album := cleanupService(t)
			runService(t, s)

			j := waitStatus(t, s, job.ID, store.StatusFailed)
			if !strings.HasPrefix(j.Reason, importFailedPrefix) {
				t.Errorf("reason = %q", j.Reason)
			}
			if !beets.HasMusicFiles(album) {
				t.Fatal("failed import removed the staging folder")
			}
			if _, err := os.Stat(lsRan); err == nil {
				t.Error("the library was checked after a failed import")
			}

			// Retry import, now that beets takes it, imports and cleans up.
			fakeBeets(t, importOK, 0, 2)
			if got, err := s.RetryImport(job.ID); err != nil || got.Status != store.StatusImporting {
				t.Fatalf("RetryImport = %+v, %v", got, err)
			}
			waitStatus(t, s, job.ID, store.StatusDone)
			if _, err := os.Stat(album); !os.IsNotExist(err) {
				t.Errorf("staging folder still there after the retry: %v", err)
			}
		})
	}
}
