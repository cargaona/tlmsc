package beets

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tlmsc/internal/match"
	"tlmsc/internal/streamrip"
)

// User-facing explanations of an import that moved nothing.
const (
	// NoAudioMessage is the reason when the album folder holds no music
	// (rip makes the folder and fetches the cover before any track).
	NoAudioMessage   = "the album folder in staging has no audio files"
	incrementalSkip  = "beets skipped it: already imported before (incremental)"
	duplicateSkip    = "beets skipped it: already in the library"
	nothingImported  = "beets imported nothing"
	outputTailLines  = 6
	outputTailChars  = 300
	maxSummaryLength = 500
)

// skippedPaths is beets' INFO summary when incremental mode skipped folders
// ("Skipped 1 paths."); the per-path "Skipping previously-imported path"
// line is only printed at DEBUG (-v).
var skippedPaths = regexp.MustCompile(`Skipped \d+ paths?\.`)

// Importer runs `beet import` on albums in the staging directory.
type Importer struct {
	stagingPath string
	debug       bool
}

// NewImporter builds an Importer for the given staging directory.
func NewImporter(stagingPath string, debug bool) *Importer {
	return &Importer{stagingPath: stagingPath, debug: debug}
}

// ImportDir imports one album folder. A folder without music fails before
// beets runs. Any import that moved nothing fails with a plain reason
// followed by the end of beets' output. The folder stays in staging either
// way: beets copies, and CleanImported removes it once the library is seen
// to hold the album.
func (i *Importer) ImportDir(dir string) error {
	if !HasMusicFiles(dir) {
		fmt.Printf("[import] %s: %s\n", filepath.Base(dir), NoAudioMessage)
		return errors.New(NoAudioMessage)
	}

	// -q with asis fallback so weak matches are imported with original tags
	cmd := exec.Command("beet", "import", "-q", "--quiet-fallback=asis", dir)
	output, err := cmd.CombinedOutput()
	if i.debug {
		fmt.Printf("[import] beet import output for %s: %s\n", dir, string(output))
	}

	if reason := Explain(string(output), err); reason != "" {
		fmt.Printf("[import] %s: %s\n", filepath.Base(dir), reason)
		return errors.New(reason)
	}
	return nil
}

// CleanImported removes an album folder from staging once the library holds
// what ImportDir just imported from it, and otherwise keeps it and says why.
// since is when that import started.
//
// beets copies into the library (import.copy) and records no source path,
// and an asis import tags the album from the files, which may not spell the
// artist or title the way the job does. So the album is not looked up by
// name: beets is asked, read-only, how many items it added to the library
// since the import started, and there must be at least as many as the
// folder has audio files. Imports run one at a time, so those items are this
// album's. Only a folder directly inside staging is ever removed.
func (i *Importer) CleanImported(dir string, since time.Time) error {
	staging, err := filepath.Abs(i.stagingPath)
	if err != nil {
		return fmt.Errorf("staging path: %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil || filepath.Dir(abs) != staging {
		return fmt.Errorf("%s is not an album folder in staging", dir)
	}

	want := countMusicFiles(abs)
	got, err := ItemsAddedSince(since)
	if err != nil {
		return fmt.Errorf("could not check the library: %w", err)
	}
	if got < want {
		return fmt.Errorf("the library shows %d tracks added since the import started, the folder has %d", got, want)
	}
	if err := os.RemoveAll(abs); err != nil {
		return fmt.Errorf("could not remove it: %w", err)
	}
	if i.debug {
		fmt.Printf("[import] %s: %d tracks in the library, staging folder removed\n", filepath.Base(abs), got)
	}
	return nil
}

// addedQueryFormat is beets' date query format to the second. beets reads
// it in local time, as Format writes it.
const addedQueryFormat = "2006-01-02T15:04:05"

// ItemsAddedSince counts the library items beets added at or after t, to
// the second, with the read-only `beet ls -f '$id' added:<t>..`.
func ItemsAddedSince(t time.Time) (int, error) {
	cmd := exec.Command("beet", "ls", "-f", "$id", "added:"+t.Local().Format(addedQueryFormat)+"..")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if tail := streamrip.OutputTail(stderr.String(), outputTailLines, outputTailChars); tail != "" {
			return 0, fmt.Errorf("beet ls failed (%v): %s", err, tail)
		}
		return 0, fmt.Errorf("beet ls failed: %w", err)
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n, nil
}

// Explain turns beet import's output and exit error into a user-facing
// reason, or "" when the import went through. The messages matched are
// beets' own: "This album is already in the library!" (duplicate, skipped
// in quiet mode), "Skipping previously-imported path" / "Skipped N paths."
// (incremental) and "No files imported from <dir>".
func Explain(output string, runErr error) string {
	var reason string
	switch {
	case strings.Contains(output, "previously-imported") || skippedPaths.MatchString(output):
		reason = incrementalSkip
	case strings.Contains(output, "is already in the library!"):
		reason = duplicateSkip
	case runErr != nil:
		reason = fmt.Sprintf("beets import failed (%v)", runErr)
	case strings.Contains(output, "No files imported"):
		reason = nothingImported
	default:
		return ""
	}
	if tail := streamrip.OutputTail(output, outputTailLines, outputTailChars); tail != "" {
		reason += ". beets said: " + tail
	}
	if r := []rune(reason); len(r) > maxSummaryLength {
		reason = string(r[:maxSummaryLength]) + "…"
	}
	return reason
}

// AlbumDir returns the staging folder streamrip made for an album. Its
// default folder_format is "{albumartist} - {title} ({year}) [...]", so a
// folder whose name, minus the trailing "(year) [..]" groups, equals
// "artist - title" (ignoring case, spaces and punctuation) is the one. With
// no such folder it falls back to the newest folder modified at or after
// since, and returns "" if there is none.
func (i *Importer) AlbumDir(artist, title string, since time.Time) string {
	return albumDir(i.stagingPath, artist, title, since)
}

func albumDir(stagingPath, artist, title string, since time.Time) string {
	entries, err := os.ReadDir(stagingPath)
	if err != nil {
		return ""
	}

	want := ""
	if strings.TrimSpace(artist) != "" && strings.TrimSpace(title) != "" {
		want = folderKey(artist + " - " + title)
	}

	var match, newest string
	var matchTime, newestTime time.Time
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		mod := info.ModTime()
		path := filepath.Join(stagingPath, e.Name())
		if want != "" && folderKey(trimFolderSuffix(e.Name())) == want && (match == "" || mod.After(matchTime)) {
			match, matchTime = path, mod
		}
		if !mod.Before(since) && (newest == "" || mod.After(newestTime)) {
			newest, newestTime = path, mod
		}
	}
	if match != "" {
		return match
	}
	return newest
}

// folderSuffix matches the " (2026) [FLAC] [16B-44100kHz]" streamrip
// appends after "{albumartist} - {title}".
var folderSuffix = regexp.MustCompile(`\s*\([^()]*\)(\s*\[[^\]]*\])*\s*$`)

func trimFolderSuffix(name string) string {
	return folderSuffix.ReplaceAllString(name, "")
}

// folderKey reduces a name to lower-case letters and digits, so the
// characters streamrip strips or replaces in folder names do not matter.
// It is match.Fold, which keeps diacritics, as this always did.
func folderKey(s string) string {
	return match.Fold(s)
}

var musicExts = map[string]bool{".flac": true, ".mp3": true, ".ogg": true, ".m4a": true, ".wav": true, ".opus": true}

// maxMusicDepth is how many folders below the album folder HasMusicFiles
// looks: "Disc N" folders need one; the rest is slack.
const maxMusicDepth = 3

// HasMusicFiles reports whether dir holds audio files, at the top level or
// up to maxMusicDepth folders down ("Disc 1/", "Disc 2/"). It walks the
// tree rather than globbing: streamrip names folders "... [FLAC]
// [16B-44.1kHz]", and filepath.Glob reads those brackets as character
// classes, so a glob under such a folder never matches anything.
func HasMusicFiles(dir string) bool {
	return walkMusicFiles(dir, true) > 0
}

// countMusicFiles is how many audio files HasMusicFiles would find in dir.
func countMusicFiles(dir string) int {
	return walkMusicFiles(dir, false)
}

// walkMusicFiles counts the audio files in dir down to maxMusicDepth,
// stopping at the first one if first is set.
func walkMusicFiles(dir string, first bool) int {
	found := 0
	errFound := errors.New("found")
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != dir && depth(dir, path) > maxMusicDepth {
				return fs.SkipDir
			}
			return nil
		}
		if musicExts[strings.ToLower(filepath.Ext(path))] {
			found++
			if first {
				return errFound
			}
		}
		return nil
	})
	return found
}

// depth is how many folders below root path is.
func depth(root, path string) int {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return 0
	}
	return strings.Count(rel, string(filepath.Separator)) + 1
}
