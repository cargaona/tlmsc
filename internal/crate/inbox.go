package crate

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"

	"tlmsc/internal/match"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

// inboxSource is where inbox albums are matched and downloaded from.
const inboxSource = "deezer"

// inboxListLimit caps how many items Inbox returns.
const inboxListLimit = 200

// maxInboxQuery caps the search query built from a suggestion, in runes.
const maxInboxQuery = 200

// Inbox states a caller may ask for; "all" lists every state.
var inboxStates = map[string]bool{
	store.InboxNew: true, store.InboxAccepted: true, store.InboxDismissed: true, store.InboxAuto: true, "all": true,
}

// CheckInboxState validates an Inbox state filter.
func CheckInboxState(state string) error {
	if !inboxStates[state] {
		return fmt.Errorf("unknown inbox state %q: want new, accepted, dismissed, auto or all", state)
	}
	return nil
}

// Inbox returns the inbox items in state ("all" for every state), newest
// first.
func (s *Service) Inbox(state string) ([]store.InboxItem, error) {
	if state == "" {
		state = store.InboxNew
	}
	if err := CheckInboxState(state); err != nil {
		return nil, err
	}
	if state == "all" {
		state = ""
	}
	return s.store.ListInbox(state, inboxListLimit)
}

// InboxNewCount is how many inbox items wait for a decision.
func (s *Service) InboxNewCount() (int, error) {
	return s.store.CountInbox(store.InboxNew)
}

// InboxResult is an accept or dismiss: the item as it now stands, the job
// an accept created, and, when nothing changed, why.
type InboxResult struct {
	Item *store.InboxItem `json:"item"`
	Job  *store.Job       `json:"job,omitempty"`
	// Refused says why the item was left as it was; empty on success.
	Refused string `json:"refused,omitempty"`
}

// InboxAccept requests a new item's album through Request, marks the item
// accepted and links the job. It returns nil if there is no such item. An
// item that is not new, or has no Deezer match, is returned unchanged with
// Refused set.
func (s *Service) InboxAccept(id int64) (*InboxResult, error) {
	it, err := s.store.GetInbox(id)
	if err != nil || it == nil {
		return nil, err
	}
	if it.State != store.InboxNew {
		return &InboxResult{Item: it, Refused: "already " + it.State}, nil
	}
	if it.DeezerID == "" {
		return &InboxResult{Item: it, Refused: "no Deezer match for this album"}, nil
	}

	s.remember(Candidate{Source: inboxSource, AlbumID: it.DeezerID, Artist: it.Artist, Title: it.Title, CoverURL: it.CoverURL})
	job, err := s.Request(inboxSource, it.DeezerID)
	if err != nil {
		return nil, err
	}
	marked, err := s.store.MarkInboxRequested(id, store.InboxAccepted, job.ID)
	if err != nil {
		return nil, err
	}
	it, err = s.store.GetInbox(id)
	if err != nil {
		return nil, err
	}
	res := &InboxResult{Item: it, Job: job}
	if !marked {
		// Dismissed (or accepted) in the meantime; the job stands, since
		// Request reuses it if asked again.
		res.Refused = "already " + it.State
	}
	fmt.Printf("[inbox] Accepted %d: %s - %s (job %d)\n", id, it.Artist, it.Title, job.ID)
	return res, nil
}

// InboxDismiss hides a new item for good. It returns nil if there is no
// such item; one that is not new is returned unchanged with Refused set.
func (s *Service) InboxDismiss(id int64) (*InboxResult, error) {
	dismissed, err := s.store.DismissInbox(id)
	if err != nil {
		return nil, err
	}
	it, err := s.store.GetInbox(id)
	if err != nil || it == nil {
		return nil, err
	}
	if !dismissed {
		return &InboxResult{Item: it, Refused: "already " + it.State}, nil
	}
	return &InboxResult{Item: it}, nil
}

// remember caches a candidate like a search result, so Request keeps its
// artist, title and cover without asking Deezer again.
func (s *Service) remember(c Candidate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seen) > 1000 {
		s.seen = make(map[string]Candidate)
	}
	s.seen[seenKey(c.Source, c.AlbumID)] = c
}

// Discovery is one album a feed suggests. Its fields come from outside
// (ListenBrainz) and are untrusted.
type Discovery struct {
	Artist      string
	Title       string
	ReleaseDate string
	CoverURL    string
	MBID        string
}

// Feed is one source of suggestions.
type Feed struct {
	// Origin labels its items: "fresh", "weekly" or "friend:<user>".
	Origin string
	// Auto lets its matched items be requested without asking, within
	// InboxOptions.AutoPerDay.
	Auto bool
	// Fetch returns the current suggestions.
	Fetch func(ctx context.Context) ([]Discovery, error)
}

// InboxOptions configures the inbox scheduler. Zero durations take the
// defaults: first run after a minute, then every 6 hours, one Deezer search
// a second.
type InboxOptions struct {
	Feeds []Feed
	// AutoPerDay caps automatic requests per rolling 24 hours; 0 turns
	// them off.
	AutoPerDay int
	FirstDelay time.Duration
	Interval   time.Duration
	// SearchGap is the least time between two Deezer searches. Negative
	// means none (tests).
	SearchGap time.Duration
}

// InboxRunner fills the inbox from its feeds on a schedule.
type InboxRunner struct {
	svc  *Service
	opts InboxOptions
	now  func() time.Time

	// running keeps two refreshes from overlapping.
	running sync.Mutex
	// skipped holds albums found already in the library or already
	// requested, so they are not searched again every run.
	skipped    map[string]bool
	lastSearch time.Time
}

// NewInboxRunner builds the scheduler for svc's inbox.
func NewInboxRunner(svc *Service, opts InboxOptions) *InboxRunner {
	if opts.FirstDelay == 0 {
		opts.FirstDelay = time.Minute
	}
	if opts.Interval == 0 {
		opts.Interval = 6 * time.Hour
	}
	if opts.SearchGap == 0 {
		opts.SearchGap = time.Second
	}
	return &InboxRunner{svc: svc, opts: opts, now: time.Now, skipped: map[string]bool{}}
}

// Run refreshes the inbox after FirstDelay and then every Interval until
// ctx is canceled.
func (r *InboxRunner) Run(ctx context.Context) {
	timer := time.NewTimer(r.opts.FirstDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		r.Refresh(ctx)
		timer.Reset(r.opts.Interval)
	}
}

// inboxStats counts what one feed's refresh did.
type inboxStats struct {
	added, auto, skipped, unmatched int
}

// Refresh runs every feed once. It reports false, doing nothing, when a
// refresh is already running.
func (r *InboxRunner) Refresh(ctx context.Context) bool {
	if !r.running.TryLock() {
		fmt.Println("[inbox] Refresh already running, skipped")
		return false
	}
	defer r.running.Unlock()

	for _, feed := range r.opts.Feeds {
		if ctx.Err() != nil {
			return true
		}
		items, err := feed.Fetch(ctx)
		if err != nil {
			fmt.Printf("[inbox] %s: %v\n", feed.Origin, err)
			continue
		}
		var st inboxStats
		for _, d := range items {
			if ctx.Err() != nil {
				return true
			}
			r.consider(ctx, feed, d, &st)
		}
		fmt.Printf("[inbox] %s: %d suggestion(s), %d new, %d auto, %d unmatched, %d skipped\n",
			feed.Origin, len(items), st.added, st.auto, st.unmatched, st.skipped)
	}
	return true
}

// inboxKey is the in-memory key of a suggestion already skipped this run.
// The inbox table itself dedupes on store.NormalizeName, a stored key.
func inboxKey(artist, title string) string {
	return match.NormalizeArtist(artist) + "\x00" + match.NormalizeTitle(title)
}

// consider matches one suggestion to Deezer and files it: skipped when the
// library or a job already has it, otherwise into the inbox, and requested
// at once when its feed is Auto and the daily cap allows.
func (r *InboxRunner) consider(ctx context.Context, feed Feed, d Discovery, st *inboxStats) {
	d.Artist, d.Title = strings.TrimSpace(d.Artist), strings.TrimSpace(d.Title)
	if d.Artist == "" || d.Title == "" {
		return
	}
	key := inboxKey(d.Artist, d.Title)
	if r.skipped[key] {
		st.skipped++
		return
	}
	if has, err := r.svc.store.HasInbox(d.Artist, d.Title); err != nil {
		fmt.Printf("[inbox] %v\n", err)
		return
	} else if has {
		return
	}

	found, ok := r.search(ctx, d)
	if ctx.Err() != nil {
		return
	}
	artist, title := d.Artist, d.Title
	if ok {
		artist, title = found.Artist, found.Title
	}
	// Any edition in the library counts: the suggestion is not news.
	if r.svc.libraryMatch(artist, title).Found() {
		r.skipped[key] = true
		st.skipped++
		return
	}
	if ok {
		if has, err := r.svc.store.HasJob(inboxSource, found.ID); err != nil {
			fmt.Printf("[inbox] %v\n", err)
			return
		} else if has {
			r.skipped[key] = true
			st.skipped++
			return
		}
	}

	it := &store.InboxItem{
		Origin:      feed.Origin,
		Artist:      d.Artist,
		Title:       d.Title,
		ReleaseDate: d.ReleaseDate,
		CoverURL:    d.CoverURL,
		MBID:        d.MBID,
	}
	if ok {
		it.DeezerID = found.ID
		if found.CoverURL != "" {
			it.CoverURL = found.CoverURL
		}
	} else {
		st.unmatched++
	}
	added, err := r.svc.store.AddInbox(it)
	if err != nil {
		fmt.Printf("[inbox] %v\n", err)
		return
	}
	if !added {
		return
	}
	st.added++

	if feed.Auto && ok && r.autoAllowed() {
		r.svc.remember(Candidate{Source: inboxSource, AlbumID: found.ID, Artist: found.Artist, Title: found.Title,
			Year: found.Year, CoverURL: it.CoverURL})
		job, err := r.svc.Request(inboxSource, found.ID)
		if err != nil {
			fmt.Printf("[inbox] Auto request of %s - %s failed: %v\n", d.Artist, d.Title, err)
			return
		}
		if _, err := r.svc.store.MarkInboxRequested(it.ID, store.InboxAuto, job.ID); err != nil {
			fmt.Printf("[inbox] %v\n", err)
			return
		}
		st.added--
		st.auto++
		fmt.Printf("[inbox] Auto-requested %s - %s (job %d)\n", d.Artist, d.Title, job.ID)
	}
}

// autoAllowed reports whether another automatic request fits in the
// rolling 24-hour cap.
func (r *InboxRunner) autoAllowed() bool {
	if r.opts.AutoPerDay <= 0 {
		return false
	}
	n, err := r.svc.store.CountAutoSince(r.now().Add(-24 * time.Hour))
	if err != nil {
		fmt.Printf("[inbox] %v\n", err)
		return false
	}
	return n < r.opts.AutoPerDay
}

// search looks a suggestion up on Deezer, no sooner than SearchGap after
// the previous search, and returns the best match.
func (r *InboxRunner) search(ctx context.Context, d Discovery) (streamrip.Album, bool) {
	if wait := r.opts.SearchGap - r.now().Sub(r.lastSearch); r.opts.SearchGap > 0 && wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return streamrip.Album{}, false
		case <-t.C:
		}
	}
	defer func() { r.lastSearch = r.now() }()

	albums, err := r.svc.deps.Search(inboxQuery(d.Artist, d.Title), inboxSource)
	if err != nil {
		fmt.Printf("[inbox] Deezer search for %s - %s failed: %v\n", d.Artist, d.Title, err)
		return streamrip.Album{}, false
	}
	return BestMatch(d.Artist, d.Title, albums)
}

// inboxQuery builds the rip search argument from untrusted names: control
// characters dropped, no leading dash (rip would take it for a flag), and
// bounded in length.
func inboxQuery(artist, title string) string {
	q := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, artist+" "+title)
	q = strings.TrimLeft(strings.Join(strings.Fields(q), " "), "- ")
	if rs := []rune(q); len(rs) > maxInboxQuery {
		q = string(rs[:maxInboxQuery])
	}
	return q
}

// stripEdition drops bracketed parts, "(Deluxe Edition)" or "[Remastered]",
// from a title.
func stripEdition(title string) string {
	var b strings.Builder
	depth := 0
	for _, r := range title {
		switch r {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// BestMatch picks the search result that is the suggested album: the
// artist must match (match.ArtistsMatch), and an exact (normalized) title
// beats the plain album, which beats one that only matches once edition
// notes are dropped from both. Ties go to the earlier result. ok is false
// when nothing matches.
func BestMatch(artist, title string, albums []streamrip.Album) (streamrip.Album, bool) {
	best, bestScore := streamrip.Album{}, 0
	for _, a := range albums {
		if a.ID == "" || !match.ArtistsMatch(artist, a.Artist) {
			continue
		}
		if score := titleScore(title, a.Title); score > bestScore {
			best, bestScore = a, score
		}
	}
	return best, bestScore > 0
}

// titleScore ranks how well a search result's title fits the suggested
// one: 3 equal, 2 the result is the suggestion without its edition notes,
// 1 equal once they are dropped from both, 0 not the album. Bracketed
// parts mid-title (stripEdition) still count as edition notes here, as
// they always have for the inbox; match.StripQualifiers only drops
// trailing ones.
func titleScore(want, got string) int {
	switch match.Titles(want, got) {
	case match.Exact:
		return 3
	case match.Edition:
		if match.NormalizeTitle(got) == match.NormalizeTitle(match.StripQualifiers(want)) {
			return 2
		}
		return 1
	}
	bare := match.NormalizeTitle(stripEdition(want))
	switch {
	case bare == "":
		return 0
	case match.NormalizeTitle(got) == bare:
		return 2
	case match.NormalizeTitle(stripEdition(got)) == bare:
		return 1
	}
	return 0
}
