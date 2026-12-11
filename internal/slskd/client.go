// Package slskd fetches albums from Soulseek through an slskd server's REST
// API (/api/v0, authenticated with the X-API-Key header). It searches,
// picks the best folder holding the whole album, downloads it and moves the
// files into staging for beets.
package slskd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// FolderTag ends the name of every staging folder slskd filled, which is
// how a job's folder tells that Soulseek served it.
const FolderTag = "[slskd]"

const (
	// DefaultSearchWait is how long a search may run before it is stopped
	// and its responses taken as they are. slskd only serves a search's
	// responses once it has completed, and busy searches take 30 s or more.
	DefaultSearchWait = 60 * time.Second
	// searchIdle is the searchTimeout slskd is asked for. Soulseek.NET
	// counts it from the last response, not from the start, so it ends a
	// search that has gone quiet; the search wait bounds the total.
	searchIdle = 12 * time.Second
	// minSearchIdle is the least searchTimeout worth sending.
	minSearchIdle = time.Second
	// defaultStopWait is how long a stopped search is polled for slskd to
	// finish it and store its responses.
	defaultStopWait = 10 * time.Second
	// defaultPollInterval spaces the search and transfer polls.
	defaultPollInterval = 2 * time.Second
	// maxEnqueueTries is how many ranked folders are tried when a user
	// refuses the enqueue (offline, say).
	maxEnqueueTries = 3
	// maxErrorBody caps how much of an error response ends up in a log.
	maxErrorBody = 300
)

// File is one file in a search response.
type File struct {
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	Extension string `json:"extension"`
	BitRate   *int   `json:"bitRate"`
	BitDepth  *int   `json:"bitDepth"`
	IsLocked  bool   `json:"isLocked"`
}

// Response is one user's answer to a search.
type Response struct {
	Username          string `json:"username"`
	Files             []File `json:"files"`
	HasFreeUploadSlot bool   `json:"hasFreeUploadSlot"`
	UploadSpeed       int    `json:"uploadSpeed"`
	QueueLength       int64  `json:"queueLength"`
}

type search struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	IsComplete bool   `json:"isComplete"`
}

type transfer struct {
	ID               string  `json:"id"`
	Username         string  `json:"username"`
	Filename         string  `json:"filename"`
	State            string  `json:"state"`
	Size             int64   `json:"size"`
	BytesTransferred int64   `json:"bytesTransferred"`
	NextAttemptAt    *string `json:"nextAttemptAt"`
	Exception        string  `json:"exception"`
}

type queueRequest struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

type enqueueResponse struct {
	Enqueued []transfer        `json:"enqueued"`
	Failed   []json.RawMessage `json:"failed"`
}

type userTransfers struct {
	Directories []struct {
		Files []transfer `json:"files"`
	} `json:"directories"`
}

// Album is what a fetch looks for: Deezer's artist, title, year and track
// count.
type Album struct {
	Artist string
	Title  string
	Year   int
	Tracks int
}

// Client talks to one slskd server.
type Client struct {
	baseURL       string
	apiKey        string
	downloadsPath string
	stagingPath   string
	timeout       time.Duration
	debug         bool
	http          *http.Client

	searchWait   time.Duration
	stopWait     time.Duration
	pollInterval time.Duration
}

// NewClient builds a client. downloadsPath is slskd's downloads directory
// as this process sees it; stagingPath is where albums are handed to beets;
// timeout bounds a whole transfer; searchWait bounds a search, and is
// DefaultSearchWait when not positive. Without a URL, key or downloads path
// the client is disabled.
func NewClient(baseURL, apiKey, downloadsPath, stagingPath string, timeout, searchWait time.Duration, debug bool) *Client {
	if searchWait <= 0 {
		searchWait = DefaultSearchWait
	}
	return &Client{
		baseURL:       strings.TrimRight(baseURL, "/"),
		apiKey:        apiKey,
		downloadsPath: downloadsPath,
		stagingPath:   stagingPath,
		timeout:       timeout,
		debug:         debug,
		http:          &http.Client{Timeout: 30 * time.Second},
		searchWait:    searchWait,
		stopWait:      defaultStopWait,
		pollInterval:  defaultPollInterval,
	}
}

// Enabled reports whether the client has what it needs to run.
func (c *Client) Enabled() bool {
	return c.baseURL != "" && c.apiKey != "" && c.downloadsPath != ""
}

// Fetch searches Soulseek for an album, downloads the best folder holding
// exactly its tracks and moves the files into a staging folder named
// "Artist - Title (Year) [slskd]", whose path it returns. progress gets the
// download's percentage. Any error means the album should come from
// elsewhere: no acceptable folder, a refused enqueue, a failed transfer or
// one still unfinished after the timeout.
func (c *Client) Fetch(album Album, progress func(percent int)) (string, error) {
	if album.Tracks <= 0 {
		return "", errors.New("track count unknown")
	}
	text := SearchText(album.Artist, album.Title)
	if text == "" {
		return "", errors.New("nothing to search for")
	}

	responses, err := c.search(text)
	if err != nil {
		return "", err
	}

	cands := Rank(responses, album.Tracks)
	if len(cands) == 0 {
		return "", fmt.Errorf("no folder with exactly %d acceptable tracks among %d responses to %q", album.Tracks, len(responses), text)
	}

	var cand Candidate
	var ids map[string]string
	for i := 0; i < len(cands) && i < maxEnqueueTries; i++ {
		ids, err = c.enqueue(cands[i])
		if err == nil {
			cand = cands[i]
			break
		}
		fmt.Printf("[slskd] Enqueue from %s failed: %v\n", cands[i].Username, err)
	}
	if err != nil {
		return "", err
	}
	fmt.Printf("[slskd] Downloading %d files from %s: %s\n", len(cand.Files), cand.Username, cand.Directory)

	src, err := c.waitTransfers(cand, ids, progress)
	if err != nil {
		return "", err
	}
	return c.land(src, cand, album)
}

// SearchText is the query for an album: artist and title, with anything
// but letters, digits and spaces dropped (a leading "-" excludes a word on
// Soulseek).
func SearchText(artist, title string) string {
	var b strings.Builder
	for _, r := range artist + " " + title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// FolderName is the staging folder name for an album slskd served.
func FolderName(album Album) string {
	name := album.Artist + " - " + album.Title
	if album.Year > 0 {
		name += fmt.Sprintf(" (%d)", album.Year)
	}
	name = strings.NewReplacer("/", "_", `\`, "_", "\x00", "_").Replace(name)
	return strings.TrimLeft(name, ".") + " " + FolderTag
}

// search runs a network search and returns its responses. slskd keeps a
// running search's responses in memory and only serves them once it has
// completed, so the search is waited for; one still running after
// searchWait is stopped, and its responses read once slskd has finished it.
func (c *Client) search(text string) ([]Response, error) {
	start := time.Now()
	id, err := c.startSearch(text)
	if err != nil {
		return nil, err
	}
	state, done := c.waitSearch(id, c.searchWait)
	stopped := false
	if !done {
		stopped = true
		if err := c.stopSearch(id); err != nil {
			fmt.Printf("[slskd] Search %s still running after %s, stop failed: %v\n", id, c.searchWait, err)
		}
		state, done = c.waitSearch(id, c.stopWait)
	}
	responses, err := c.responses(id)
	if err != nil {
		return nil, err
	}

	note := ""
	switch {
	case stopped && done:
		note = ", stopped at the deadline"
	case stopped:
		note = ", stopped at the deadline but not finished"
	}
	fmt.Printf("[slskd] Search for %q took %.0fs and returned %d responses (%s%s)\n",
		text, time.Since(start).Seconds(), len(responses), state, note)
	return responses, nil
}

// startSearch starts a network search and returns its id. searchTimeout is
// in milliseconds, as Soulseek.NET's SearchOptions takes it.
func (c *Client) startSearch(text string) (string, error) {
	var s search
	idle := max(min(searchIdle, c.searchWait), minSearchIdle)
	body := map[string]any{"searchText": text, "searchTimeout": idle.Milliseconds()}
	if _, err := c.do(http.MethodPost, "/api/v0/searches", body, &s); err != nil {
		return "", fmt.Errorf("failed to start search: %w", err)
	}
	if s.ID == "" {
		return "", errors.New("failed to start search: no search id in the response")
	}
	if c.debug {
		fmt.Printf("[slskd] Search %s started: %q\n", s.ID, text)
	}
	return s.ID, nil
}

// waitSearch polls a search until it completes or wait has passed, and
// returns its last known state and whether it completed.
func (c *Client) waitSearch(id string, wait time.Duration) (string, bool) {
	deadline := time.Now().Add(wait)
	state := "unknown"
	for {
		var s search
		if _, err := c.do(http.MethodGet, "/api/v0/searches/"+url.PathEscape(id), nil, &s); err == nil {
			if s.State != "" {
				state = s.State
			}
			if s.IsComplete || strings.Contains(s.State, "Completed") {
				return state, true
			}
		} else if c.debug {
			fmt.Printf("[slskd] Search %s poll failed: %v\n", id, err)
		}
		if !time.Now().Before(deadline) {
			return state, false
		}
		time.Sleep(min(c.pollInterval, max(time.Until(deadline), 0)))
	}
}

// stopSearch asks slskd to stop a running search (PUT /api/v0/searches/{id});
// slskd then completes it as "Completed, Cancelled" and stores the
// responses gathered so far.
func (c *Client) stopSearch(id string) error {
	if _, err := c.do(http.MethodPut, "/api/v0/searches/"+url.PathEscape(id), nil, nil); err != nil {
		return fmt.Errorf("failed to stop search: %w", err)
	}
	return nil
}

func (c *Client) responses(id string) ([]Response, error) {
	var rs []Response
	if _, err := c.do(http.MethodGet, "/api/v0/searches/"+url.PathEscape(id)+"/responses", nil, &rs); err != nil {
		return nil, fmt.Errorf("failed to read search responses: %w", err)
	}
	return rs, nil
}

// enqueue asks slskd to download a folder's files and returns the transfer
// id of each remote filename it reported.
func (c *Client) enqueue(cand Candidate) (map[string]string, error) {
	reqs := make([]queueRequest, len(cand.Files))
	for i, f := range cand.Files {
		reqs[i] = queueRequest{Filename: f.Filename, Size: f.Size}
	}
	var resp enqueueResponse
	if _, err := c.do(http.MethodPost, "/api/v0/transfers/downloads/"+url.PathEscape(cand.Username), reqs, &resp); err != nil {
		return nil, err
	}
	if len(resp.Failed) > 0 {
		return nil, fmt.Errorf("%d of %d files were not enqueued", len(resp.Failed), len(reqs))
	}
	ids := map[string]string{}
	for _, t := range resp.Enqueued {
		ids[t.Filename] = t.ID
	}
	return ids, nil
}

// waitTransfers polls a folder's transfers until all have succeeded and
// their files are in the downloads directory, whose folder it returns. A
// failed file, or the timeout, cancels the rest and fails.
func (c *Client) waitTransfers(cand Candidate, ids map[string]string, progress func(int)) (string, error) {
	deadline := time.Now().Add(c.timeout)
	lastPercent := -1
	var current map[string]transfer
	for {
		ts, err := c.userTransfers(cand.Username)
		if err != nil {
			if c.debug {
				fmt.Printf("[slskd] Transfer poll failed: %v\n", err)
			}
		} else {
			current = match(cand, ids, ts)
			done, failed := 0, ""
			var size, got int64
			for _, f := range cand.Files {
				t, ok := current[f.Filename]
				size += f.Size
				if !ok {
					continue
				}
				got += min(t.BytesTransferred, f.Size)
				switch {
				case succeeded(t):
					done++
				case finalFailure(t):
					failed = fmt.Sprintf("%s: %s %s", remoteBase(f.Filename), t.State, t.Exception)
				}
			}
			if failed != "" {
				c.cancel(cand.Username, current)
				return "", fmt.Errorf("transfer failed: %s", strings.TrimSpace(failed))
			}
			if done == len(cand.Files) {
				if dir := c.locate(cand); dir != "" {
					return dir, nil
				}
			}
			if size > 0 && progress != nil {
				if pct := int(got * 100 / size); pct != lastPercent {
					lastPercent = pct
					progress(min(pct, 99))
				}
			}
		}

		if !time.Now().Before(deadline) {
			c.cancel(cand.Username, current)
			return "", fmt.Errorf("transfer from %s unfinished after %s", cand.Username, c.timeout)
		}
		time.Sleep(min(c.pollInterval, max(time.Until(deadline), 0)))
	}
}

func (c *Client) userTransfers(username string) ([]transfer, error) {
	var ut userTransfers
	status, err := c.do(http.MethodGet, "/api/v0/transfers/downloads/"+url.PathEscape(username), nil, &ut)
	if status == http.StatusNotFound {
		// slskd answers 404 while it has no transfers for the user.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []transfer
	for _, d := range ut.Directories {
		out = append(out, d.Files...)
	}
	return out, nil
}

// match picks the transfer of each of the folder's files: the one enqueued
// for it when its id is known, else the last one listed for its filename.
func match(cand Candidate, ids map[string]string, ts []transfer) map[string]transfer {
	want := map[string]bool{}
	for _, f := range cand.Files {
		want[f.Filename] = true
	}
	out := map[string]transfer{}
	for _, t := range ts {
		if !want[t.Filename] {
			continue
		}
		if id, ok := ids[t.Filename]; ok && id != "" && t.ID != id {
			continue
		}
		out[t.Filename] = t
	}
	return out
}

// slskd reports states as flags joined by commas, e.g. "Completed, Succeeded"
// or "Queued, Remotely".
func succeeded(t transfer) bool {
	return strings.Contains(t.State, "Succeeded")
}

// finalFailure is a completed transfer that did not succeed and that slskd
// will not retry.
func finalFailure(t transfer) bool {
	return strings.Contains(t.State, "Completed") && !succeeded(t) && t.NextAttemptAt == nil
}

// cancel asks slskd to drop the transfers that have not succeeded. Best
// effort: errors are only logged.
func (c *Client) cancel(username string, ts map[string]transfer) {
	for _, t := range ts {
		if succeeded(t) || t.ID == "" {
			continue
		}
		path := "/api/v0/transfers/downloads/" + url.PathEscape(username) + "/" + url.PathEscape(t.ID) + "?remove=true"
		if _, err := c.do(http.MethodDelete, path, nil, nil); err != nil && c.debug {
			fmt.Printf("[slskd] Cancel of %s failed: %v\n", t.ID, err)
		}
	}
}

// locate finds the downloads folder holding every file of a candidate.
// slskd's default destination is a folder named after the remote one
// (transfers.download.destination.subdirectory "${SOURCE_DIRECTORY}"), with
// the remote file names kept; failing that, any folder one level down that
// holds them all will do.
func (c *Client) locate(cand Candidate) string {
	name := strings.ReplaceAll(remoteBase(cand.Directory), "\x00", "_")
	if dir := filepath.Join(c.downloadsPath, name); name != "" && holdsAll(dir, cand.Files) {
		return dir
	}
	entries, err := os.ReadDir(c.downloadsPath)
	if err != nil {
		return ""
	}
	var best string
	var bestTime time.Time
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(c.downloadsPath, e.Name())
		info, err := e.Info()
		if err != nil || !holdsAll(dir, cand.Files) {
			continue
		}
		if best == "" || info.ModTime().After(bestTime) {
			best, bestTime = dir, info.ModTime()
		}
	}
	return best
}

func holdsAll(dir string, files []File) bool {
	for _, f := range files {
		if info, err := os.Stat(filepath.Join(dir, localName(f.Filename))); err != nil || info.IsDir() {
			return false
		}
	}
	return true
}

func localName(remote string) string {
	return strings.ReplaceAll(remoteBase(remote), "\x00", "_")
}

// land moves a candidate's files from the downloads folder into the
// album's staging folder and removes the downloads folder if that left it
// empty.
func (c *Client) land(src string, cand Candidate, album Album) (string, error) {
	dest := filepath.Join(c.stagingPath, FolderName(album))
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", fmt.Errorf("failed to create staging folder: %w", err)
	}
	for _, f := range cand.Files {
		name := localName(f.Filename)
		if err := moveFile(filepath.Join(src, name), filepath.Join(dest, name)); err != nil {
			return "", fmt.Errorf("failed to move %s into staging: %w", name, err)
		}
	}
	os.Remove(src)
	fmt.Printf("[slskd] Album landed in %s\n", dest)
	return dest, nil
}

// moveFile renames a file, copying it when source and destination are on
// different filesystems.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

// do sends one API request with body as JSON and decodes a 2xx answer into
// out (when given). It returns the HTTP status, 0 if there was none.
func (c *Client) do(method, path string, body, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("failed to encode request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.baseURL+path, reader)
	if err != nil {
		return 0, fmt.Errorf("failed to build request: %w", err)
	}
	req.Header.Set("X-API-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("%s %s: failed to read response: %w", method, req.URL.Path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > maxErrorBody {
			msg = msg[:maxErrorBody] + "…"
		}
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %s", method, req.URL.Path, resp.StatusCode, msg)
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: failed to decode response: %w", method, req.URL.Path, err)
		}
	}
	return resp.StatusCode, nil
}
