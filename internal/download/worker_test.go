package download

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tlmsc/internal/streamrip"
)

// fakeRip puts a failing `rip` first on PATH that logs each run's source.
func fakeRip(t *testing.T) (runsLog string) {
	t.Helper()
	bin := t.TempDir()
	runsLog = filepath.Join(bin, "runs")
	script := "#!/bin/sh\necho \"$2\" >> '" + runsLog + "'\necho \"ERROR Track 1 failed on $2\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "rip"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return runsLog
}

func runs(t *testing.T, log string) []string {
	t.Helper()
	b, _ := os.ReadFile(log)
	return strings.Fields(string(b))
}

func TestNoQobuzFallbackUnlessConfigured(t *testing.T) {
	cases := []struct {
		name   string
		qobuz  bool
		source string
		want   []string
	}{
		{"deezer, qobuz not configured", false, "deezer", []string{"deezer"}},
		{"deezer, qobuz configured", true, "deezer", []string{"deezer", "qobuz"}},
		{"qobuz falls back to deezer", true, "qobuz", []string{"qobuz", "deezer"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			log := fakeRip(t)
			w := NewWorker(streamrip.NewClient(false), c.qobuz, false)
			job := &streamrip.DownloadJob{Album: streamrip.Album{ID: "1"}, Source: c.source}
			err := w.Download(job, func(*streamrip.DownloadJob, streamrip.Progress) {})
			if err == nil {
				t.Fatal("Download succeeded")
			}
			if got := runs(t, log); strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("rip runs = %q, want %q", got, c.want)
			}
			// With no fallback the first error is the one reported.
			if !c.qobuz && !strings.Contains(err.Error(), "on deezer") {
				t.Errorf("err = %v, want deezer's", err)
			}
		})
	}
}
