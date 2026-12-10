package beets

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Importer runs `beet import` on albums in the staging directory.
type Importer struct {
	stagingPath string
	debug       bool
}

func NewImporter(stagingPath string, debug bool) *Importer {
	return &Importer{stagingPath: stagingPath, debug: debug}
}

// ImportLatest imports the most recently modified album folder in staging
// (the one just downloaded) and removes it once beets has moved its files
// out. It reports false, with no error, when staging holds nothing to import.
func (i *Importer) ImportLatest() (bool, error) {
	albumDir := latestDir(i.stagingPath)
	if albumDir == "" {
		return false, nil
	}

	// -q with asis fallback so weak matches are imported with original tags
	cmd := exec.Command("beet", "import", "-q", "--quiet-fallback=asis", albumDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		if i.debug {
			fmt.Printf("[import] Import failed for %s: %v\nOutput: %s\n", albumDir, err, string(output))
		}
		return false, fmt.Errorf("beets import failed: %w", err)
	}

	if i.debug {
		fmt.Printf("[import] beet import output: %s\n", string(output))
	}

	if strings.Contains(string(output), "No files imported") {
		return false, fmt.Errorf("beets imported nothing from %s", filepath.Base(albumDir))
	}

	CleanupDir(albumDir)
	return true, nil
}

// latestDir returns the most recently modified directory in staging.
func latestDir(stagingPath string) string {
	entries, err := os.ReadDir(stagingPath)
	if err != nil {
		return ""
	}

	var latest string
	var latestTime time.Time
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(latestTime) {
			latestTime = info.ModTime()
			latest = filepath.Join(stagingPath, e.Name())
		}
	}
	return latest
}

var musicExts = []string{"*.flac", "*.mp3", "*.ogg", "*.m4a", "*.wav", "*.opus"}

// HasMusicFiles reports whether dir still holds audio files, at the top level
// or one folder down.
func HasMusicFiles(dir string) bool {
	for _, ext := range musicExts {
		if matches, _ := filepath.Glob(filepath.Join(dir, "**", ext)); len(matches) > 0 {
			return true
		}
		if matches, _ := filepath.Glob(filepath.Join(dir, ext)); len(matches) > 0 {
			return true
		}
	}
	return false
}

// CleanupDir removes an album directory if beets has moved all music files
// out of it, and reports whether it did.
func CleanupDir(dir string) bool {
	if HasMusicFiles(dir) {
		return false
	}
	return os.RemoveAll(dir) == nil
}
