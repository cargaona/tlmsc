package slskd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "secret-key"

// fakeSlskd is an httptest slskd: one search with canned responses, and
// downloads whose state is decided by the test. A download that succeeds
// writes its file under downloads/<remote folder name>, like slskd does.
type fakeSlskd struct {
	t         *testing.T
	downloads string
	responses []Response
	// state returns a transfer's state on the nth poll of it (from 1).
	state func(filename string, poll int) string
	// refuse makes enqueues for these users fail.
	refuse map[string]bool

	mu         sync.Mutex
	searchText string
	enqueued   map[string][]queueRequest
	polls      map[string]int
	canceled   []string
}

func newFake(t *testing.T, responses []Response) (*fakeSlskd, *Client) {
	t.Helper()
	f := &fakeSlskd{
		t:         t,
		downloads: t.TempDir(),
		responses: responses,
		state:     func(string, int) string { return "Completed, Succeeded" },
		enqueued:  map[string][]queueRequest{},
		polls:     map[string]int{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL+"/", testKey, f.downloads, t.TempDir(), time.Second, false)
	c.searchWait = 200 * time.Millisecond
	c.pollInterval = 5 * time.Millisecond
	return f, c
}

func (f *fakeSlskd) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-API-Key") != testKey {
		http.Error(w, "no key", http.StatusUnauthorized)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/api/v0/searches":
		var body struct {
			SearchText string `json:"searchText"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		f.searchText = body.SearchText
		json.NewEncoder(w).Encode(map[string]any{"id": "s-1", "state": "InProgress", "isComplete": false})
	case r.Method == http.MethodGet && path == "/api/v0/searches/s-1":
		json.NewEncoder(w).Encode(map[string]any{"id": "s-1", "state": "Completed, TimedOut", "isComplete": true})
	case r.Method == http.MethodGet && path == "/api/v0/searches/s-1/responses":
		json.NewEncoder(w).Encode(f.responses)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v0/transfers/downloads/"):
		user := strings.TrimPrefix(path, "/api/v0/transfers/downloads/")
		if f.refuse[user] {
			http.Error(w, "User appears to be offline", http.StatusInternalServerError)
			return
		}
		var reqs []queueRequest
		json.NewDecoder(r.Body).Decode(&reqs)
		f.enqueued[user] = reqs
		var enq []map[string]any
		for _, q := range reqs {
			enq = append(enq, map[string]any{"id": "id-" + remoteBase(q.Filename), "username": user, "filename": q.Filename, "state": "Requested", "size": q.Size})
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"enqueued": enq, "failed": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v0/transfers/downloads/"):
		user := strings.TrimPrefix(path, "/api/v0/transfers/downloads/")
		reqs, ok := f.enqueued[user]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var files []map[string]any
		for _, q := range reqs {
			f.polls[q.Filename]++
			state := f.state(q.Filename, f.polls[q.Filename])
			got := int64(0)
			if strings.Contains(state, "Succeeded") {
				got = q.Size
				f.writeDownloaded(q.Filename)
			}
			files = append(files, map[string]any{"id": "id-" + remoteBase(q.Filename), "username": user, "filename": q.Filename,
				"state": state, "size": q.Size, "bytesTransferred": got})
		}
		json.NewEncoder(w).Encode(map[string]any{"username": user, "directories": []any{
			map[string]any{"directory": remoteDir(reqs[0].Filename), "fileCount": len(files), "files": files},
		}})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/v0/transfers/downloads/"):
		f.canceled = append(f.canceled, path+"?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusNoContent)
	default:
		f.t.Errorf("unexpected %s %s", r.Method, path)
		http.NotFound(w, r)
	}
}

func (f *fakeSlskd) writeDownloaded(remote string) {
	dir := filepath.Join(f.downloads, remoteBase(remoteDir(remote)))
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, remoteBase(remote)), []byte("audio"), 0o644)
}

var album = Album{Artist: "Boards of Canada", Title: "Geogaddi", Year: 2002, Tracks: 3}

func TestFetchDownloadsBestFolderIntoStaging(t *testing.T) {
	f, c := newFake(t, []Response{
		{Username: "mp3user", Files: folder(`@@x\mp3\Geogaddi`, "mp3", 3, bitrate(320)), HasFreeUploadSlot: true},
		{Username: "flac user", Files: append(folder(`@@y\Music\BoC - Geogaddi [FLAC]`, "flac", 3, nil), File{Filename: `@@y\Music\BoC - Geogaddi [FLAC]\folder.jpg`})},
	})
	// Each file needs two polls: the album is only done once all succeed.
	f.state = func(_ string, poll int) string {
		if poll < 2 {
			return "InProgress"
		}
		return "Completed, Succeeded"
	}
	var percents []int
	dir, err := c.Fetch(album, func(p int) { percents = append(percents, p) })
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if want := filepath.Join(c.stagingPath, "Boards of Canada - Geogaddi (2002) [slskd]"); dir != want {
		t.Errorf("dir = %q, want %q", dir, want)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 || entries[0].Name() != "01 - Track.flac" {
		t.Errorf("staging folder holds %v", entries)
	}
	if _, err := os.Stat(filepath.Join(f.downloads, "BoC - Geogaddi [FLAC]")); !os.IsNotExist(err) {
		t.Errorf("downloads folder left behind: %v", err)
	}
	if f.searchText != "Boards of Canada Geogaddi" {
		t.Errorf("searchText = %q", f.searchText)
	}
	if reqs := f.enqueued["flac user"]; len(reqs) != 3 || reqs[0].Size != 1000 {
		t.Errorf("enqueued %+v", f.enqueued)
	}
	if _, ok := f.enqueued["mp3user"]; ok {
		t.Error("enqueued the MP3 folder over the FLAC one")
	}
	if len(percents) == 0 || percents[len(percents)-1] > 99 {
		t.Errorf("progress = %v", percents)
	}
}

func TestFetchNoCandidate(t *testing.T) {
	f, c := newFake(t, []Response{
		{Username: "u", Files: folder(`u\Geogaddi`, "flac", 23, nil)},
		{Username: "v", Files: folder(`v\Geogaddi`, "mp3", 3, bitrate(128))},
	})
	_, err := c.Fetch(album, nil)
	if err == nil || !strings.Contains(err.Error(), "no folder with exactly 3") {
		t.Fatalf("err = %v", err)
	}
	if len(f.enqueued) != 0 {
		t.Errorf("enqueued %v", f.enqueued)
	}
}

func TestFetchTriesNextFolderWhenEnqueueRefused(t *testing.T) {
	f, c := newFake(t, []Response{
		{Username: "offline", Files: folder(`o\Geogaddi`, "flac", 3, nil), HasFreeUploadSlot: true},
		{Username: "online", Files: folder(`n\Geogaddi`, "flac", 3, nil)},
	})
	f.refuse = map[string]bool{"offline": true}
	if _, err := c.Fetch(album, nil); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if _, ok := f.enqueued["online"]; !ok {
		t.Errorf("enqueued %v", f.enqueued)
	}
}

func TestFetchTimesOutAndCancels(t *testing.T) {
	f, c := newFake(t, []Response{{Username: "slow", Files: folder(`s\Geogaddi`, "flac", 3, nil)}})
	f.state = func(string, int) string { return "Queued, Remotely" }
	c.timeout = 50 * time.Millisecond

	_, err := c.Fetch(album, nil)
	if err == nil || !strings.Contains(err.Error(), "unfinished after 50ms") {
		t.Fatalf("err = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.canceled) != 3 || !strings.HasSuffix(f.canceled[0], "?remove=true") {
		t.Errorf("canceled %v", f.canceled)
	}
	entries, _ := os.ReadDir(c.stagingPath)
	if len(entries) != 0 {
		t.Errorf("staging has %v", entries)
	}
}

func TestFetchFailedTransfer(t *testing.T) {
	f, c := newFake(t, []Response{{Username: "u", Files: folder(`u\Geogaddi`, "flac", 3, nil)}})
	f.state = func(name string, _ int) string {
		if strings.HasSuffix(name, "02 - Track.flac") {
			return "Completed, Rejected"
		}
		return "InProgress"
	}
	_, err := c.Fetch(album, nil)
	if err == nil || !strings.Contains(err.Error(), "02 - Track.flac: Completed, Rejected") {
		t.Fatalf("err = %v", err)
	}
	if len(f.canceled) == 0 {
		t.Error("nothing canceled")
	}
}

func TestEnabled(t *testing.T) {
	if NewClient("http://slskd", "k", "", "/s", time.Minute, false).Enabled() {
		t.Error("enabled without a downloads path")
	}
	if !NewClient("http://slskd", "k", "/d", "/s", time.Minute, false).Enabled() {
		t.Error("disabled with everything set")
	}
}
