package streamrip

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRip puts a `rip` shell script with the given body first on PATH and
// returns the directory it lives in.
func fakeRip(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body
	if err := os.WriteFile(filepath.Join(dir, "rip"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// drain collects every progress event Download sends.
func drain(ch <-chan Progress, out *[]Progress, done chan<- struct{}) {
	for p := range ch {
		*out = append(*out, p)
	}
	close(done)
}

func runDownload(t *testing.T) (string, error, []Progress) {
	t.Helper()
	ch := make(chan Progress, 10)
	var events []Progress
	done := make(chan struct{})
	go drain(ch, &events, done)
	output, err := NewClient(false).Download("1", "deezer", ch)
	close(ch)
	<-done
	return output, err, events
}

// rip redrawing its progress bar with \r and never a \n makes one "line"
// far past bufio.Scanner's default 64 KiB. Download must still wait for rip
// to exit (the marker is written just before it does) and parse the redraws.
func TestDownloadWaitsForRipPastLongProgressLine(t *testing.T) {
	dir := fakeRip(t, `
i=0
while [ $i -lt 2000 ]; do
  printf '\rTrack 1 %s 50%%' "$(printf '%0.sx' 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30)" >&2
  i=$((i+1))
done
sleep 0.3
echo "WARNING  Connection pool is full, discarding connectionpool.py:333"
echo "connection: e-cdns-proxy-1.dzcdn.net. Connection pool size: 10"
touch "$(dirname "$0")/exited"
exit 0
`)
	output, err, events := runDownload(t)
	if err != nil {
		t.Fatalf("Download = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "exited")); statErr != nil {
		t.Fatal("Download returned before rip exited")
	}
	if output != "" {
		t.Errorf("output = %q, want the connection-pool noise dropped", output)
	}
	var sawPercent, sawCompleted bool
	for _, e := range events {
		if e.Status == "downloading" && e.Percent == 50 {
			sawPercent = true
		}
		if e.Status == "completed" {
			sawCompleted = true
		}
	}
	if !sawPercent || !sawCompleted {
		t.Errorf("progress events = %d, saw 50%%: %v, completed: %v", len(events), sawPercent, sawCompleted)
	}
}

// A line past even the larger buffer stops progress parsing, but Download
// keeps draining stderr and still waits for rip.
func TestDownloadWaitsForRipPastScannerLimit(t *testing.T) {
	dir := fakeRip(t, `
head -c 2000000 /dev/zero | tr '\0' 'x' >&2
sleep 0.3
echo "ERROR Track 3 not available for stream on deezer"
touch "$(dirname "$0")/exited"
exit 0
`)
	output, err, _ := runDownload(t)
	if err != nil {
		t.Fatalf("Download = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "exited")); statErr != nil {
		t.Fatal("Download returned before rip exited")
	}
	if !strings.Contains(output, "Track 3 not available") {
		t.Errorf("output = %q", output)
	}
}

func TestDownloadReportsExitError(t *testing.T) {
	fakeRip(t, `echo "ERROR something broke"; exit 3`)
	output, err, events := runDownload(t)
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(output, "something broke") {
		t.Errorf("output = %q", output)
	}
	for _, e := range events {
		if e.Status == "completed" {
			t.Error("a failed rip sent completed")
		}
	}
}

func TestScanLinesOrReturns(t *testing.T) {
	data := []byte("a\rb\nc\r\nd")
	var got []string
	for len(data) > 0 {
		adv, tok, _ := scanLinesOrReturns(data, true)
		got = append(got, string(tok))
		data = data[adv:]
	}
	if want := []string{"a", "b", "c", "", "d"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("tokens = %q, want %q", got, want)
	}
}
