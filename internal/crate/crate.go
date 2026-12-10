// Package crate is the tool layer: the handful of operations that Telegram,
// the JSON API and (later) MCP and the web UI all call. Each one is a plain
// method on Service; transports only translate.
package crate

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"sync"

	"tlmsc/internal/cover"
	"tlmsc/internal/download"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// maxResults caps the candidates one search returns.
const maxResults = 50

// lookupWorkers bounds the concurrent cover/library lookups per search.
const lookupWorkers = 8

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
}

// SearchResult is a search's candidates plus anything the user should know
// about sources that could not be searched (a dead login, say).
type SearchResult struct {
	Candidates []Candidate `json:"candidates"`
	Warnings   []string    `json:"warnings"`
}

// Deps are the outside world the service drives. Each is a function so
// tests can swap in fakes; main wires the real rip, Deezer, beets and
// Navidrome. A nil Lookup, Import, HasAlbum or Rescan is a no-op.
type Deps struct {
	// Sources are the backends searched, in order.
	Sources []string
	// Search runs one source's album search.
	Search func(query, source string) ([]streamrip.Album, error)
	// Lookup fills in cover, year and track count for an album.
	Lookup func(albumID, source, artist, title string) cover.Info
	// Download fetches a job's album into staging; its error is user-facing.
	Download func(job *streamrip.DownloadJob, callback download.DownloadCallback) error
	// Import moves the just-downloaded album into the library. It reports
	// false when staging had nothing to import.
	Import func() (bool, error)
	// HasAlbum asks the library whether it already holds an album.
	HasAlbum func(artist, album string) (bool, error)
	// Rescan asks the library server to pick up new files.
	Rescan func() error
}

// Service owns the job store and the single download worker.
type Service struct {
	store *store.Store
	deps  Deps
	debug bool

	// wake nudges the worker when a job is queued; buffered so Request
	// never blocks.
	wake chan struct{}

	mu        sync.Mutex
	seen      map[string]Candidate
	listeners []func(store.Job)
}

// NewService builds the tool layer on top of a store.
func NewService(st *store.Store, deps Deps, debug bool) *Service {
	if deps.Lookup == nil {
		deps.Lookup = func(string, string, string, string) cover.Info { return cover.Info{} }
	}
	if deps.Import == nil {
		deps.Import = func() (bool, error) { return false, nil }
	}
	if deps.HasAlbum == nil {
		deps.HasAlbum = func(string, string) (bool, error) { return false, nil }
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

// enrich fills in cover, year, track count and InLibrary, a few at a time.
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
			c.InLibrary = s.libraryHas(c.Artist, c.Title)
		}(&cands[i])
	}
	wg.Wait()
}

// libraryHas is LibraryHas for places where an error just means "no".
func (s *Service) libraryHas(artist, album string) bool {
	has, err := s.deps.HasAlbum(artist, album)
	if err != nil {
		fmt.Printf("[navidrome] library check failed for %s - %s: %v\n", artist, album, err)
		return false
	}
	return has
}

// LibraryHas reports whether the library already holds the album.
func (s *Service) LibraryHas(artist, album string) (bool, error) {
	has, err := s.deps.HasAlbum(artist, album)
	if err != nil {
		return false, fmt.Errorf("library check failed: %w", err)
	}
	return has, nil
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
	fmt.Printf("[crate] Job %d: downloading %s %s\n", job.ID, job.Source, job.AlbumID)
	s.setStatus(job, store.StatusDownloading, 0, "")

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

	lastPercent := 0
	err = s.deps.Download(dj, func(_ *streamrip.DownloadJob, p streamrip.Progress) {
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
	if err != nil {
		fmt.Printf("[crate] Job %d: download failed: %v\n", job.ID, err)
		s.setStatus(job, store.StatusFailed, job.Percent, "Download failed: "+err.Error())
		return
	}

	s.setStatus(job, store.StatusImporting, 100, "")
	imported, err := s.deps.Import()
	if err != nil {
		fmt.Printf("[crate] Job %d: import failed: %v\n", job.ID, err)
		s.setStatus(job, store.StatusFailed, 100, "Downloaded, but the import failed (use /import to retry): "+err.Error())
		return
	}
	if !imported {
		s.setStatus(job, store.StatusDone, 100, "Downloaded; nothing new in staging to import")
		return
	}

	fmt.Printf("[crate] Job %d: imported\n", job.ID)
	s.setStatus(job, store.StatusDone, 100, "")
	s.Rescan()
}
