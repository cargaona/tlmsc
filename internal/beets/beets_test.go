package beets

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Beets' own messages, as `beet import -q` prints them at its default INFO
// level (beets/importer/stages.py, beets/importer/tasks.py and
// beets/ui/commands/import_/session.py).
const (
	outEmpty = "No files imported from /data/staging/Queens Of The Stone Age - Perfecth (2026) [FLAC] [16B-44100kHz]\n"
	// Incremental mode logs the per-path line at DEBUG only; the summary is
	// INFO.
	outIncremental      = "No files imported from /data/staging/Album\nSkipped 1 paths.\n"
	outIncrementalDebug = "Skipping previously-imported path: /data/staging/Album\nNo files imported from /data/staging/Album\n"
	outDuplicate        = "\x1b[33mThis album is already in the library!\x1b[0m\nSkipping.\n"
	outOK               = "/data/staging/Album (12 items)\nTagging:\n    Artist - Album\n"
)

func TestExplain(t *testing.T) {
	cases := []struct {
		name, output string
		err          error
		want         string
	}{
		{"success", outOK, nil, ""},
		{"nothing imported", outEmpty, nil, "beets imported nothing. beets said: No files imported from"},
		{"incremental", outIncremental, nil, incrementalSkip + ". beets said: "},
		{"incremental debug", outIncrementalDebug, nil, incrementalSkip},
		{"duplicate", outDuplicate, nil, duplicateSkip + ". beets said: This album is already in the library! | Skipping."},
		{"exit error", "Traceback ...\nsqlite3.OperationalError: database is locked\n", errors.New("exit status 1"),
			"beets import failed (exit status 1). beets said: Traceback ... | sqlite3.OperationalError: database is locked"},
	}
	for _, c := range cases {
		got := Explain(c.output, c.err)
		if c.want == "" {
			if got != "" {
				t.Errorf("%s: Explain = %q, want success", c.name, got)
			}
			continue
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: Explain = %q, want prefix %q", c.name, got, c.want)
		}
		if strings.Contains(got, "\x1b") {
			t.Errorf("%s: escapes left in %q", c.name, got)
		}
	}
}

func TestExplainIsShort(t *testing.T) {
	long := strings.Repeat("a very long line of beets chatter that goes on and on\n", 200) + "No files imported from /x\n"
	got := Explain(long, nil)
	if n := len([]rune(got)); n > maxSummaryLength+1 {
		t.Errorf("reason is %d runes, want at most %d", n, maxSummaryLength+1)
	}
	if !strings.HasSuffix(got, "No files imported from /x") {
		t.Errorf("reason lost the end of the output: %q", got)
	}
}

// fakeBeet puts a `beet` on PATH that prints output and records that it ran.
func fakeBeet(t *testing.T, output string) (ranMarker string) {
	t.Helper()
	bin := t.TempDir()
	marker := filepath.Join(bin, "ran")
	script := "#!/bin/sh\ntouch '" + marker + "'\ncat <<'OUT'\n" + output + "OUT\n"
	if err := os.WriteFile(filepath.Join(bin, "beet"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

func mkAlbum(t *testing.T, root, name string, files ...string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(dir, f)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestImportDirEmptyFolderSkipsBeets(t *testing.T) {
	marker := fakeBeet(t, outOK)
	dir := mkAlbum(t, t.TempDir(), "A - B (2020) [FLAC] [16B-44100kHz]", "cover.jpg")

	err := NewImporter(filepath.Dir(dir), false).ImportDir(dir)
	if err == nil || err.Error() != NoAudioMessage {
		t.Errorf("ImportDir = %v, want %q", err, NoAudioMessage)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("beets ran on a folder without music")
	}
}

func TestImportDirExplainsSkips(t *testing.T) {
	for name, c := range map[string]struct{ output, want string }{
		"duplicate":   {outDuplicate, duplicateSkip},
		"incremental": {outIncremental, incrementalSkip},
	} {
		t.Run(name, func(t *testing.T) {
			marker := fakeBeet(t, c.output)
			dir := mkAlbum(t, t.TempDir(), "A - B", "01. A - x.flac")
			err := NewImporter(filepath.Dir(dir), false).ImportDir(dir)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("ImportDir = %v, want %q", err, c.want)
			}
			if _, statErr := os.Stat(marker); statErr != nil {
				t.Error("beets did not run")
			}
			if !HasMusicFiles(dir) {
				t.Error("a skipped album was removed from staging")
			}
		})
	}
}

func TestImportDirSucceeds(t *testing.T) {
	fakeBeet(t, outOK)
	dir := mkAlbum(t, t.TempDir(), "A - B", "cover.jpg", "Disc 1/01. A - x.flac")
	if err := NewImporter(filepath.Dir(dir), false).ImportDir(dir); err != nil {
		t.Fatalf("ImportDir = %v", err)
	}
	// The fake beet does not move files, so the folder must stay.
	if !HasMusicFiles(dir) {
		t.Error("folder with music was removed")
	}
}

func TestAlbumDir(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	setTime := func(dir string, at time.Time) {
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}

	qotsa := mkAlbum(t, root, "Queens Of The Stone Age - Perfecth (2026) [FLAC] [16B-44100kHz]")
	setTime(qotsa, old)
	deluxe := mkAlbum(t, root, "AC_DC - Back In Black (Deluxe) (1980) [FLAC] [24B-96000kHz]")
	setTime(deluxe, old)
	live := mkAlbum(t, root, "Queens Of The Stone Age - Perfecth Live (2027) [FLAC] [16B-44100kHz]")
	setTime(live, old.Add(time.Minute))
	newest := mkAlbum(t, root, "Someone Else - Other (2024) [MP3] [Unknown B-Unknown kHz]")

	since := time.Now().Add(-time.Minute)
	cases := []struct {
		name, artist, title, want string
	}{
		{"exact, though older than the newest", "Queens Of The Stone Age", "Perfecth", qotsa},
		{"case and punctuation", "AC/DC", "back in black (deluxe)", deluxe},
		{"other title prefix is not a match", "Queens Of The Stone Age", "Perfect", newest},
		{"no match falls back to newest since", "Nobody", "Nothing", newest},
		{"no metadata falls back to newest since", "", "", newest},
	}
	for _, c := range cases {
		if got := albumDir(root, c.artist, c.title, since); got != c.want {
			t.Errorf("%s: albumDir = %q, want %q", c.name, got, c.want)
		}
	}

	setTime(newest, old)
	if got := albumDir(root, "Nobody", "Nothing", since); got != "" {
		t.Errorf("no folder since the download, got %q", got)
	}
	if got := albumDir(filepath.Join(root, "missing"), "A", "B", since); got != "" {
		t.Errorf("missing staging, got %q", got)
	}
}

// streamrip's folder names carry "[FLAC] [16B-44.1kHz]", which filepath.Glob
// reads as character classes: audio under them must still be found,
// including in "Disc N" folders.
func TestHasMusicFiles(t *testing.T) {
	root := t.TempDir()
	const rated = "Rihanna - Rated R (Deluxe Edition) (2009) [FLAC] [16B-44.1kHz]"
	cases := []struct {
		name  string
		files []string
		want  bool
	}{
		{"top level", []string{"cover.jpg", "01. Rihanna - Mad House.flac"}, true},
		{"disc folders", []string{"cover.jpg", "Disc 1/01. Rihanna - Mad House.flac", "Disc 2/01. Rihanna - Hard.flac"}, true},
		{"upper-case extension", []string{"Disc 1/01. X.FLAC"}, true},
		{"three folders down", []string{"a/b/c/01. X.mp3"}, true},
		{"too deep", []string{"a/b/c/d/01. X.mp3"}, false},
		{"cover only", []string{"cover.jpg", "Disc 1/cover.jpg"}, false},
		{"empty", nil, false},
	}
	for i, c := range cases {
		dir := mkAlbum(t, filepath.Join(root, string(rune('a'+i))), rated, c.files...)
		if got := HasMusicFiles(dir); got != c.want {
			t.Errorf("%s: HasMusicFiles = %v, want %v", c.name, got, c.want)
		}
	}
	if HasMusicFiles(filepath.Join(root, "missing")) {
		t.Error("a missing folder has music")
	}
}

// CleanupDir must never remove a bracketed folder that still has music.
func TestCleanupDirKeepsMusic(t *testing.T) {
	dir := mkAlbum(t, t.TempDir(), "A - B (2020) [FLAC] [16B-44.1kHz]", "Disc 1/01. A - x.flac")
	if CleanupDir(dir) {
		t.Fatal("CleanupDir removed a folder with music")
	}
	if _, err := os.Stat(filepath.Join(dir, "Disc 1", "01. A - x.flac")); err != nil {
		t.Fatalf("music gone: %v", err)
	}
}
