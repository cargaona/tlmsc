// Package crate is the tool layer: the handful of operations that Telegram,
// the JSON API and (later) MCP and the web UI all call. Each one is a plain
// method on Service; transports only translate.
package crate

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	"tlmsc/internal/beets"
	"tlmsc/internal/cover"
	"tlmsc/internal/download"
	"tlmsc/internal/health"
	"tlmsc/internal/match"
	"tlmsc/internal/slskd"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// maxResults caps the candidates one search returns.
const maxResults = 50

// lookupWorkers bounds the concurrent cover/library lookups per search.
const lookupWorkers = 8

// noAudioReason is why a download that left no music files failed.
const noAudioReason = "rip produced no audio files"

// audioChecks and audioCheckDelay bound how long a finished download's
// folder is looked for and checked for audio (5 checks over ~10 s), in case
// the disk is slow to show what rip wrote. Variables so tests can shorten
// them.
var (
	audioChecks     = 5
	audioCheckDelay = 2500 * time.Millisecond
)

// importFailedPrefix starts the reason of a job whose album downloaded but
// did not make it into the library.
const importFailedPrefix = "Downloaded, but the import failed: "

// keptNotePrefix starts the note of a done job whose staging folder was
// kept because the library could not be seen to hold the album.
const keptNotePrefix = "Imported to library, but its staging folder was kept: "

// folderClockSlack allows for filesystem timestamps lagging the wall clock
// when looking for the folder a download just made.
const folderClockSlack = 2 * time.Second

// maxReasonLen keeps a failure reason short enough for a chat message.
const maxReasonLen = 500

// Candidate is one album a search found.
type Candidate struct {
	Source     string `json:"source"`
	AlbumID    string `json:"album_id"`
	Artist     string `json:"artist"`
	Title      string `json:"title"`
	Year       int    `json:"year,omitempty"`
	TrackCount int    `json:"track_count,omitempty"`
	CoverURL   string `json:"cover_url,omitempty"`
	InLibrary  bool   `json:"in_library"`
	// EditionMatch is set with InLibrary when the library holds the album
	// only under another edition's name, "Perfecth (24 bits)" for
	// "Perfecth".
	EditionMatch bool `json:"edition_match"`
}

// SearchResult is a search's candidates plus anything the user should know
// about sources that could not be searched (a dead login, say).
type SearchResult struct {
	Candidates []Candidate `json:"candidates"`
	Warnings   []string    `json:"warnings"`
}

// Deps are the outside world the service drives. Each is a function so
// tests can swap in fakes; main wires the real rip, Deezer, beets and
// Navidrome. A nil Lookup, Folder, HasAudio, Import, MatchAlbum or Rescan is a
// no-op that reports success.
type Deps struct {
	// Sources are the backends searched, in order.
	Sources []string
	// Search runs one source's album search.
	Search func(query, source string) ([]streamrip.Album, error)
	// Lookup fills in cover, year and track count for an album.
	Lookup func(albumID, source, artist, title string) cover.Info
	// Download fetches a job's album into staging; its error is user-facing.
	Download func(job *streamrip.DownloadJob, callback download.DownloadCallback) error
	// Folder finds the staging folder rip downloaded an album into, or ""
	// if there is none. With no folder named for the album, it may fall
	// back to the newest folder modified at or after since.
	Folder func(artist, title string, since time.Time) string
	// HasAudio reports whether a folder holds music files.
	HasAudio func(dir string) bool
	// Import moves an album folder into the library; its error is
	// user-facing.
	Import func(dir string) error
	// Cleanup removes an imported album's staging folder once the library
	// is seen to hold what the import that started at since brought in; its
	// error says why the folder was kept. nil keeps every folder.
	Cleanup func(dir string, since time.Time) error
	// MatchAlbum asks the library whether it already holds an album, and
	// whether under the same name or another edition's.
	MatchAlbum func(artist, album string) (match.Kind, error)
	// Rescan asks the library server to pick up new files.
	Rescan func() error
	// Soulseek, when set, is tried before Download for Deezer albums: it
	// fetches the album into a staging folder and returns that folder. Its
	// errors are only logged; the job then falls back to Download.
	Soulseek func(album slskd.Album, progress func(percent int)) (string, error)
	// Health is the source-health checker; nil means no checks, and no job
	// fails fast.
	Health *health.Checker
}

// Service owns the job store and the single download worker.
type Service struct {
	store *store.Store
	deps  Deps
	debug bool

	// wake nudges the worker when a job is queued; buffered so Request
	// never blocks.
	wake chan struct{}

	// importMu keeps a retried import from running beets alongside the
	// worker's.
	importMu sync.Mutex

	// alerts sends push notifications; see notify.go.
	alerts alerts

	mu        sync.Mutex
	seen      map[string]Candidate
	listeners []func(store.Job)
}

// NewService builds the tool layer on top of a store.
func NewService(st *store.Store, deps Deps, debug bool) *Service {
	if deps.Lookup == nil {
		deps.Lookup = func(string, string, string, string) cover.Info { return cover.Info{} }
	}
	if deps.Folder == nil {
		deps.Folder = func(string, string, time.Time) string { return "." }
	}
	if deps.HasAudio == nil {
		deps.HasAudio = func(string) bool { return true }
	}
	if deps.Import == nil {
		deps.Import = func(string) error { return nil }
	}
	if deps.MatchAlbum == nil {
		deps.MatchAlbum = func(string, string) (match.Kind, error) { return match.None, nil }
	}
	if deps.Rescan == nil {
		deps.Rescan = func() error { return nil }
	}
	return &Service{
		store: st,
		deps:  deps,
		debug: debug,
		wake:  make(chan struct{}, 1),
		seen:  make(map[string]Candidate),
	}
}

// Subscribe registers fn to be called with a job's new state every time the
// worker or Cancel changes it (not on Request, whose caller has the job
// already). fn runs on the goroutine making the change, usually the worker,
// and must not block for long.
func (s *Service) Subscribe(fn func(store.Job)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

func (s *Service) notify(j store.Job) {
	s.mu.Lock()
	listeners := append([]func(store.Job){}, s.listeners...)
	s.mu.Unlock()
	for _, fn := range listeners {
		fn(j)
	}
}

func seenKey(source, albumID string) string {
	return source + "/" + albumID
}

// Search looks the query up on every configured source and returns up to
// maxResults candidates, each with its cover and whether the library
// already has it.
func (s *Service) Search(query string) SearchResult {
	result := SearchResult{Candidates: []Candidate{}, Warnings: []string{}}

	for _, source := range s.deps.Sources {
		if len(result.Candidates) >= maxResults {
			break
		}
		albums, err := s.deps.Search(query, source)
		if err != nil {
			if s.debug {
				fmt.Printf("[crate] Search failed for %s: %v\n", source, err)
			}
			// A dead provider login is the admin's to fix: say so plainly
			// instead of letting it pass for an empty result.
			if streamrip.AuthFailure(err.Error()) {
				result.Warnings = append(result.Warnings, streamrip.AuthFailureMessage(source))
			}
			continue
		}
		for _, a := range albums {
			if len(result.Candidates) >= maxResults {
				break
			}
			result.Candidates = append(result.Candidates, Candidate{
				Source:     source,
				AlbumID:    a.ID,
				Artist:     a.Artist,
				Title:      a.Title,
				Year:       a.Year,
				TrackCount: a.TrackCount,
				CoverURL:   a.CoverURL,
			})
		}
	}

	s.enrich(result.Candidates)

	s.mu.Lock()
	// Single user: a crude bound is enough to keep the cache from growing
	// forever.
	if len(s.seen) > 1000 {
		s.seen = make(map[string]Candidate)
	}
	for _, c := range result.Candidates {
		s.seen[seenKey(c.Source, c.AlbumID)] = c
	}
	s.mu.Unlock()

	return result
}

// enrich fills in cover, year, track count, InLibrary and EditionMatch, a
// few at a time.
func (s *Service) enrich(cands []Candidate) {
	sem := make(chan struct{}, lookupWorkers)
	var wg sync.WaitGroup
	for i := range cands {
		wg.Add(1)
		sem <- struct{}{}
		go func(c *Candidate) {
			defer wg.Done()
			defer func() { <-sem }()

			info := s.deps.Lookup(c.AlbumID, c.Source, c.Artist, c.Title)
			if c.CoverURL == "" {
				c.CoverURL = info.CoverURL
			}
			if c.Year == 0 {
				c.Year = info.Year
			}
			if c.TrackCount == 0 {
				c.TrackCount = info.TrackCount
			}
			c.setLibrary(s.libraryMatch(c.Artist, c.Title))
		}(&cands[i])
	}
	wg.Wait()
}

// setLibrary records how the library holds the candidate.
func (c *Candidate) setLibrary(kind match.Kind) {
	c.InLibrary = kind.Found()
	c.EditionMatch = kind == match.Edition
}

// libraryMatch is LibraryMatch for places where an error just means "no".
func (s *Service) libraryMatch(artist, album string) match.Kind {
	kind, err := s.deps.MatchAlbum(artist, album)
	if err != nil {
		fmt.Printf("[navidrome] library check failed for %s - %s: %v\n", artist, album, err)
		return match.None
	}
	return kind
}

// LibraryHas reports whether the library already holds the album, in any
// edition.
func (s *Service) LibraryHas(artist, album string) (bool, error) {
	kind, err := s.LibraryMatch(artist, album)
	return kind.Found(), err
}

// LibraryMatch reports whether the library already holds the album:
// match.Exact under the same name, match.Edition under another edition's
// ("Perfecth (24 bits)" for "Perfecth"), match.None if not at all.
func (s *Service) LibraryMatch(artist, album string) (match.Kind, error) {
	kind, err := s.deps.MatchAlbum(artist, album)
	if err != nil {
		return match.None, fmt.Errorf("library check failed: %w", err)
	}
	return kind, nil
}

var albumIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

var knownSources = map[string]bool{"deezer": true, "qobuz": true, "tidal": true, "soundcloud": true}

// CheckRequest validates a request's arguments without touching anything.
// The album id is passed to rip as an argument, so it may not look like a
// flag.
func CheckRequest(source, albumID string) error {
	if !knownSources[source] {
		return fmt.Errorf("unknown source %q", source)
	}
	if len(albumID) > 128 || !albumIDPattern.MatchString(albumID) {
		return fmt.Errorf("invalid album id %q", albumID)
	}
	return nil
}

// Request queues an album for download and import. Asking again for an
// album that is still queued or in progress returns that job.
func (s *Service) Request(source, albumID string) (*store.Job, error) {
	if err := CheckRequest(source, albumID); err != nil {
		return nil, err
	}

	if existing, err := s.store.FindActive(source, albumID); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}

	s.mu.Lock()
	c, ok := s.seen[seenKey(source, albumID)]
	s.mu.Unlock()
	if !ok {
		info := s.deps.Lookup(albumID, source, "", "")
		c = Candidate{Artist: info.Artist, Title: info.Title, Year: info.Year, CoverURL: info.CoverURL}
	}

	job := &store.Job{
		Source:   source,
		AlbumID:  albumID,
		Artist:   c.Artist,
		Title:    c.Title,
		Year:     c.Year,
		CoverURL: c.CoverURL,
	}
	if err := s.store.Create(job); err != nil {
		return nil, err
	}
	fmt.Printf("[crate] Job %d queued: %s %s (%s - %s)\n", job.ID, source, albumID, job.Artist, job.Title)

	// No notify here: the caller already has the job, and Telegram calls
	// this while holding the lock its listener takes.
	s.signal()
	return job, nil
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Jobs returns up to limit recent jobs, newest first.
func (s *Service) Jobs(limit int) ([]store.Job, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	return s.store.List(limit)
}

// Job returns one job, or nil if there is no such job.
func (s *Service) Job(id int64) (*store.Job, error) {
	return s.store.Get(id)
}

// Cancel cancels a job that is still queued and returns the job as it now
// stands: nil if it does not exist, unchanged if it had already started.
func (s *Service) Cancel(id int64) (*store.Job, error) {
	canceled, err := s.store.Cancel(id)
	if err != nil {
		return nil, err
	}
	job, err := s.store.Get(id)
	if err != nil {
		return nil, err
	}
	if canceled && job != nil {
		fmt.Printf("[crate] Job %d canceled\n", id)
		s.notify(*job)
	}
	return job, nil
}

// Rescan asks the library server to rescan. A failure is only logged:
// Navidrome may refuse non-admin users, and its file watcher usually picks
// the files up anyway.
func (s *Service) Rescan() {
	if err := s.deps.Rescan(); err != nil {
		fmt.Printf("[navidrome] startScan failed (ignored): %v\n", err)
	}
}

// Run resumes interrupted jobs and then works the queue, one job at a time,
// until ctx is canceled. A job in progress is finished before it returns.
func (s *Service) Run(ctx context.Context) error {
	n, err := s.store.RequeueInterrupted()
	if err != nil {
		return err
	}
	if n > 0 {
		fmt.Printf("[crate] Requeued %d interrupted job(s)\n", n)
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		job, err := s.store.NextQueued()
		if err != nil {
			fmt.Printf("[crate] Failed to read queue: %v\n", err)
		}
		if job != nil {
			s.process(job)
			continue
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.wake:
		}
	}
}

// setStatus records and announces a job's new state.
func (s *Service) setStatus(job *store.Job, status string, percent int, reason string) {
	if r := []rune(reason); len(r) > maxReasonLen {
		reason = string(r[:maxReasonLen]) + "…"
	}
	job.Status, job.Percent, job.Reason = status, percent, reason
	if err := s.store.Update(job.ID, status, percent, reason); err != nil {
		fmt.Printf("[crate] %v\n", err)
	}
	if updated, err := s.store.Get(job.ID); err == nil && updated != nil {
		job.UpdatedAt = updated.UpdatedAt
	}
	s.notify(*job)
}

// process downloads, imports and announces one job.
func (s *Service) process(job *store.Job) {
	// Claim it atomically, so a Cancel that lands between NextQueued and
	// here wins instead of being overwritten.
	started, err := s.store.Start(job.ID)
	if err != nil {
		fmt.Printf("[crate] %v\n", err)
		return
	}
	if !started {
		return
	}
	if s.failFast(job) {
		return
	}
	fmt.Printf("[crate] Job %d: downloading %s %s\n", job.ID, job.Source, job.AlbumID)
	s.setStatus(job, store.StatusDownloading, 0, "")

	if folder := s.soulseek(job); folder != "" {
		s.setFolder(job, folder)
		s.importJob(job)
		return
	}

	dj := &streamrip.DownloadJob{
		ID: strconv.FormatInt(job.ID, 10),
		Album: streamrip.Album{
			ID:     job.AlbumID,
			Title:  job.Title,
			Artist: job.Artist,
			Year:   job.Year,
			Source: job.Source,
		},
		Source: job.Source,
	}

	since := time.Now().Add(-folderClockSlack)
	if err := s.download(job, dj); err != nil {
		fmt.Printf("[crate] Job %d: download failed: %v\n", job.ID, err)
		s.setStatus(job, store.StatusFailed, job.Percent, "Download failed: "+err.Error())
		return
	}

	// rip has exited by now. It exits 0 even when every track was refused,
	// leaving a folder with only the cover. That is a failed download:
	// beets has nothing to do.
	folder := s.findAudio(job, since)
	if folder == "" {
		reason := noAudioReason
		if dj.Output != "" {
			reason += ". rip said: " + dj.Output
		}
		fmt.Printf("[crate] Job %d: %s\n", job.ID, reason)
		s.setStatus(job, store.StatusFailed, job.Percent, reason)
		return
	}
	s.setFolder(job, folder)
	s.importJob(job)
}

// setFolder records the staging folder a job's album landed in, and with
// it the source that served it.
func (s *Service) setFolder(job *store.Job, folder string) {
	job.Folder = folder
	job.ServedBy = store.ServedBy(job.Source, folder)
	if err := s.store.SetFolder(job.ID, folder); err != nil {
		fmt.Printf("[crate] %v\n", err)
	}
}

// soulseek tries to get a Deezer job's album from Soulseek and returns its
// staging folder, or "" if the job should go to rip instead: slskd is off,
// the track count is unknown, or slskd found, fetched or landed nothing.
func (s *Service) soulseek(job *store.Job) string {
	if s.deps.Soulseek == nil || job.Source != "deezer" {
		return ""
	}
	// A job requeued after slskd had landed it: the files are in staging.
	if store.ServedBy(job.Source, job.Folder) == "slskd" && s.deps.HasAudio(job.Folder) {
		fmt.Printf("[slskd] Job %d: reusing %s\n", job.ID, job.Folder)
		return job.Folder
	}

	tracks := s.trackCount(job)
	if tracks <= 0 {
		fmt.Printf("[slskd] Job %d: track count unknown, using deezer\n", job.ID)
		return ""
	}
	album := slskd.Album{Artist: job.Artist, Title: job.Title, Year: job.Year, Tracks: tracks}
	lastPercent := 0
	folder, err := s.deps.Soulseek(album, func(pct int) {
		pct = min(max(pct, 0), 99)
		if pct == lastPercent {
			return
		}
		lastPercent = pct
		s.setStatus(job, store.StatusDownloading, pct, "")
	})
	if err == nil && (folder == "" || !s.deps.HasAudio(folder)) {
		err = fmt.Errorf("no audio files in %q", folder)
	}
	if err != nil {
		fmt.Printf("[slskd] Job %d: %v; falling back to deezer\n", job.ID, err)
		if lastPercent != 0 {
			s.setStatus(job, store.StatusDownloading, 0, "")
		}
		return ""
	}
	fmt.Printf("[slskd] Job %d: served by slskd\n", job.ID)
	return folder
}

// trackCount is how many tracks a job's album has, from the search that
// found it or else from Deezer; 0 if unknown.
func (s *Service) trackCount(job *store.Job) int {
	s.mu.Lock()
	c, ok := s.seen[seenKey(job.Source, job.AlbumID)]
	s.mu.Unlock()
	if ok && c.TrackCount > 0 {
		return c.TrackCount
	}
	return s.deps.Lookup(job.AlbumID, job.Source, job.Artist, job.Title).TrackCount
}

// findAudio returns the staging folder of a job whose download finished,
// or "" if no folder with audio shows up after audioChecks looks.
func (s *Service) findAudio(job *store.Job, since time.Time) string {
	for i := 0; i < audioChecks; i++ {
		if i > 0 {
			time.Sleep(audioCheckDelay)
		}
		if folder := s.deps.Folder(job.Artist, job.Title, since); folder != "" && s.deps.HasAudio(folder) {
			return folder
		}
		if s.debug {
			fmt.Printf("[crate] Job %d: no audio in staging yet (check %d of %d)\n", job.ID, i+1, audioChecks)
		}
	}
	return ""
}

// download runs one rip download for a job, reporting its progress.
func (s *Service) download(job *store.Job, dj *streamrip.DownloadJob) error {
	lastPercent := 0
	return s.deps.Download(dj, func(_ *streamrip.DownloadJob, p streamrip.Progress) {
		if p.Status == "completed" || p.Status == "failed" {
			return
		}
		pct := min(max(p.Percent, 0), 99)
		if pct == lastPercent {
			return
		}
		lastPercent = pct
		s.setStatus(job, store.StatusDownloading, pct, "")
	})
}

// importJob imports a downloaded job's folder and records the outcome. The
// folder must have music in it: an empty one fails without calling beets.
func (s *Service) importJob(job *store.Job) {
	s.importMu.Lock()
	defer s.importMu.Unlock()

	s.setStatus(job, store.StatusImporting, 100, "")
	if job.Folder == "" || !s.deps.HasAudio(job.Folder) {
		fmt.Printf("[import] Job %d: %s\n", job.ID, beets.NoAudioMessage)
		s.setStatus(job, store.StatusFailed, 100, importFailedPrefix+beets.NoAudioMessage)
		return
	}
	since := time.Now()
	if err := s.deps.Import(job.Folder); err != nil {
		// The folder stays, so Retry import has something to import.
		fmt.Printf("[import] Job %d: import failed: %v\n", job.ID, err)
		s.setStatus(job, store.StatusFailed, 100, importFailedPrefix+err.Error())
		return
	}

	fmt.Printf("[crate] Job %d: imported\n", job.ID)
	note := ""
	if s.deps.Cleanup != nil {
		if err := s.deps.Cleanup(job.Folder, since); err != nil {
			fmt.Printf("[import] Job %d: kept %s in staging: %v\n", job.ID, job.Folder, err)
			note = keptNotePrefix + err.Error()
		}
	}
	s.setStatus(job, store.StatusDone, 100, note)
	s.Rescan()
}

// RetryImport runs the import again for a failed job whose album is still
// in staging, whether the download or the import was what failed: a job
// with no stored folder (its audio check failed) gets its folder looked up
// again and saved. It returns the job as it now stands: nil if there is no such
// job, importing if the retry started (it runs in the background), and
// otherwise unchanged, or failed with a reason saying why it cannot be
// retried.
func (s *Service) RetryImport(id int64) (*store.Job, error) {
	job, err := s.store.Get(id)
	if err != nil || job == nil {
		return job, err
	}
	if job.Status != store.StatusFailed {
		return job, nil
	}

	folder := job.Folder
	if folder == "" {
		// Jobs from before folders were recorded, or whose folder was not
		// found after the download: look again, but only at folders named
		// for the album or touched since the job was created.
		folder = s.deps.Folder(job.Artist, job.Title, job.CreatedAt)
	}
	if folder == "" || !dirExists(folder) {
		s.setStatus(job, store.StatusFailed, job.Percent,
			"Can't retry the import: the downloaded files are no longer in staging. Request the album again.")
		return job, nil
	}
	if !s.deps.HasAudio(folder) {
		s.setStatus(job, store.StatusFailed, job.Percent,
			"Can't retry the import: the album folder in staging has no audio files. Request the album again.")
		return job, nil
	}

	started, err := s.store.StartImport(id)
	if err != nil {
		return nil, err
	}
	if !started {
		return s.store.Get(id)
	}
	if folder != job.Folder {
		if err := s.store.SetFolder(id, folder); err != nil {
			fmt.Printf("[crate] %v\n", err)
		}
	}
	job.Folder = folder
	job.Status, job.Percent, job.Reason = store.StatusImporting, 100, ""
	fmt.Printf("[crate] Job %d: retrying import of %s\n", id, folder)
	// The worker goroutine owns job from here on; the caller gets a copy.
	snapshot := *job
	go s.importJob(job)
	return &snapshot, nil
}

func dirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}
