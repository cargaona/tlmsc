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
	"unicode"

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

// ImportDir imports one album folder and removes it once beets has moved
// its files out. A folder without music fails before beets runs. Any import
// that moved nothing fails with a plain reason followed by the end of
// beets' output.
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

	if !CleanupDir(dir) {
		fmt.Printf("[import] %s: beets finished but music files are still in staging\n", filepath.Base(dir))
	}
	return nil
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
func folderKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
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
	found := false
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
			found = true
			return errFound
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

// CleanupDir removes an album directory if beets has moved all music files
// out of it, and reports whether it did.
func CleanupDir(dir string) bool {
	if HasMusicFiles(dir) {
		return false
	}
	return os.RemoveAll(dir) == nil
}
