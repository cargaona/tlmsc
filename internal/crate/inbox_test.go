package crate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tlmsc/internal/listenbrainz"
	"tlmsc/internal/match"
	"tlmsc/internal/store"
	"tlmsc/internal/streamrip"
)

func TestBestMatch(t *testing.T) {
	albums := []streamrip.Album{
		{ID: "1", Artist: "Other", Title: "Rumours"},
		{ID: "2", Artist: "Fleetwood Mac", Title: "Rumours (Super Deluxe)"},
		{ID: "3", Artist: "Fleetwood Mac", Title: "Rumours"},
		{ID: "4", Artist: "Fleetwood Mac", Title: "Tusk"},
	}
	cases := []struct {
		artist, title, want string
	}{
		{"Fleetwood Mac", "Rumours", "3"},              // exact beats the edition
		{"fleetwood mac", "RUMOURS!", "3"},             // normalized
		{"Fleetwood Mac", "Rumours [Remastered]", "3"}, // edition dropped on our side
		{"Fleetwood Mac & Friends", "Tusk", "4"},       // first credited artist
		{"Fleetwood Mac feat. X", "Tusk", "4"},         // featured artist dropped
		{"Fleetwood Mac", "Rumours - 2004 Remaster", "3"},
		{"Fleetwood Mac", "(Live) Tusk", "4"}, // leading brackets, as before
		{"Fleetwood Mac", "Mirage", ""},       // no title match
		{"Nobody", "Rumours", ""},             // no artist match
	}
	for _, c := range cases {
		got, ok := BestMatch(c.artist, c.title, albums)
		if c.want == "" {
			if ok {
				t.Errorf("%s - %s matched %+v, want none", c.artist, c.title, got)
			}
			continue
		}
		if !ok || got.ID != c.want {
			t.Errorf("%s - %s = %+v, %v; want %s", c.artist, c.title, got, ok, c.want)
		}
	}
	// Only the edition exists: still a match.
	if got, ok := BestMatch("Fleetwood Mac", "Rumours", albums[1:2]); !ok || got.ID != "2" {
		t.Errorf("edition-only = %+v, %v", got, ok)
	}
}

func TestInboxQuery(t *testing.T) {
	if q := inboxQuery("--exec", "rm\n-rf\x00"); strings.HasPrefix(q, "-") || strings.ContainsAny(q, "\n\x00") {
		t.Errorf("inboxQuery = %q", q)
	}
	if q := inboxQuery(strings.Repeat("a", 300), "b"); len([]rune(q)) != maxInboxQuery {
		t.Errorf("long query has %d runes", len([]rune(q)))
	}
}

// deezerCatalog fakes rip search: each album answers queries containing
// its title, and searches are counted.
type deezerCatalog struct {
	albums   []streamrip.Album
	searches atomic.Int32
}

func (d *deezerCatalog) search(q, source string) ([]streamrip.Album, error) {
	d.searches.Add(1)
	if source != "deezer" {
		return nil, fmt.Errorf("searched %s", source)
	}
	var out []streamrip.Album
	for _, a := range d.albums {
		if strings.Contains(strings.ToLower(q), strings.ToLower(a.Title)) {
			out = append(out, a)
		}
	}
	return out, nil
}

func staticFeed(origin string, auto bool, items ...Discovery) Feed {
	return Feed{Origin: origin, Auto: auto, Fetch: func(context.Context) ([]Discovery, error) { return items, nil }}
}

func TestRefreshFilesSuggestions(t *testing.T) {
	cat := &deezerCatalog{albums: []streamrip.Album{
		{ID: "10", Artist: "A", Title: "One", CoverURL: "https://deezer/10.jpg"},
		{ID: "11", Artist: "A", Title: "Two"},
		{ID: "12", Artist: "A", Title: "Three"},
		{ID: "13", Artist: "A", Title: "Four"},
		{ID: "14", Artist: "B", Title: "Owned"},
		{ID: "15", Artist: "B", Title: "Requested"},
		{ID: "16", Artist: "C", Title: "Weekly"},
	}}
	s, st := newTestService(t, Deps{
		Sources: []string{"deezer"},
		Search:  cat.search,
		MatchAlbum: func(artist, album string) (match.Kind, error) {
			return match.Titles(album, "Owned"), nil
		},
	})
	st.Create(&store.Job{Source: "deezer", AlbumID: "15"})

	r := NewInboxRunner(s, InboxOptions{
		AutoPerDay: 2,
		SearchGap:  -1,
		Feeds: []Feed{
			staticFeed("fresh", true,
				Discovery{Artist: "A", Title: "One", ReleaseDate: "2026-12-01", MBID: "m1", CoverURL: "https://caa/1.jpg"},
				Discovery{Artist: "A", Title: "Two", CoverURL: "https://caa/2.jpg"},
				Discovery{Artist: "A", Title: "Three"},
				Discovery{Artist: "A", Title: "Four"},
				Discovery{Artist: "B", Title: "Owned"},
				Discovery{Artist: "B", Title: "Requested"},
				Discovery{Artist: "Z", Title: "Nowhere", CoverURL: "https://caa/z.jpg"},
			),
			staticFeed("weekly", false,
				Discovery{Artist: "C", Title: "Weekly"},
				Discovery{Artist: "a", Title: "one"}, // already in from fresh
			),
		},
	})
	if !r.Refresh(context.Background()) {
		t.Fatal("Refresh = false")
	}

	all, _ := s.Inbox("all")
	byTitle := map[string]store.InboxItem{}
	for _, it := range all {
		byTitle[it.Title] = it
	}
	if len(all) != 6 {
		t.Fatalf("%d items, want 6 (owned and requested skipped, duplicate dropped): %+v", len(all), all)
	}
	for _, title := range []string{"Owned", "Requested"} {
		if _, ok := byTitle[title]; ok {
			t.Errorf("%s should have been skipped", title)
		}
	}

	// Fresh items in feed order: the first two are auto, the rest new.
	for title, want := range map[string]string{"One": store.InboxAuto, "Two": store.InboxAuto, "Three": store.InboxNew,
		"Four": store.InboxNew, "Nowhere": store.InboxNew, "Weekly": store.InboxNew} {
		if got := byTitle[title].State; got != want {
			t.Errorf("%s is %s, want %s", title, got, want)
		}
	}
	one := byTitle["One"]
	if one.Origin != "fresh" || one.DeezerID != "10" || one.JobID == 0 || one.MBID != "m1" ||
		one.ReleaseDate != "2026-12-01" || one.CoverURL != "https://deezer/10.jpg" {
		t.Errorf("One = %+v", one)
	}
	if byTitle["Two"].CoverURL != "https://caa/2.jpg" {
		t.Errorf("Two kept no cover: %+v", byTitle["Two"])
	}
	if nw := byTitle["Nowhere"]; nw.DeezerID != "" || nw.CoverURL != "https://caa/z.jpg" {
		t.Errorf("unmatched = %+v", nw)
	}
	if byTitle["Weekly"].Origin != "weekly" {
		t.Errorf("Weekly origin = %q", byTitle["Weekly"].Origin)
	}

	// Auto requests are real jobs, with the matched names.
	job, _ := s.Job(one.JobID)
	if job == nil || job.Source != "deezer" || job.AlbumID != "10" || job.Title != "One" || job.Status != store.StatusQueued {
		t.Errorf("auto job = %+v", job)
	}

	// A second run searches nothing it has seen: inbox items are known,
	// and owned/requested were remembered as skipped.
	before := cat.searches.Load()
	r.Refresh(context.Background())
	if n := cat.searches.Load() - before; n != 0 {
		t.Errorf("second refresh searched %d times, want 0", n)
	}
	if n, _ := s.InboxNewCount(); n != 4 {
		t.Errorf("InboxNewCount = %d, want 4", n)
	}
}

func TestAutoCapIsRolling(t *testing.T) {
	cat := &deezerCatalog{albums: []streamrip.Album{{ID: "1", Artist: "A", Title: "New"}}}
	s, st := newTestService(t, Deps{Sources: []string{"deezer"}, Search: cat.search})

	// One auto request already today.
	old := &store.InboxItem{Origin: "fresh", Artist: "A", Title: "Earlier"}
	st.AddInbox(old)
	st.MarkInboxRequested(old.ID, store.InboxAuto, 99)

	feed := staticFeed("fresh", true, Discovery{Artist: "A", Title: "New"})
	r := NewInboxRunner(s, InboxOptions{AutoPerDay: 1, SearchGap: -1, Feeds: []Feed{feed}})
	r.Refresh(context.Background())
	items, _ := s.Inbox(store.InboxNew)
	if len(items) != 1 || items[0].Title != "New" {
		t.Fatalf("capped item = %+v, want New left as new", items)
	}

	// A day later the earlier request has rolled out of the window, but
	// New is already filed; a new suggestion gets the slot.
	cat.albums = append(cat.albums, streamrip.Album{ID: "2", Artist: "A", Title: "Later"})
	r.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	r.opts.Feeds = []Feed{staticFeed("fresh", true, Discovery{Artist: "A", Title: "Later"})}
	r.Refresh(context.Background())
	auto, _ := s.Inbox(store.InboxAuto)
	if len(auto) != 2 || auto[0].Title != "Later" {
		t.Errorf("auto after the window = %+v", auto)
	}

	// AutoPerDay 0 turns auto off.
	cat.albums = append(cat.albums, streamrip.Album{ID: "3", Artist: "A", Title: "Off"})
	r0 := NewInboxRunner(s, InboxOptions{AutoPerDay: 0, SearchGap: -1,
		Feeds: []Feed{staticFeed("fresh", true, Discovery{Artist: "A", Title: "Off"})}})
	r0.Refresh(context.Background())
	if items, _ := s.Inbox(store.InboxNew); len(items) != 2 {
		t.Errorf("with auto off, new = %+v", items)
	}
}

func TestRefreshDoesNotOverlap(t *testing.T) {
	s, _ := newTestService(t, Deps{Sources: []string{"deezer"}, Search: (&deezerCatalog{}).search})
	started, release := make(chan struct{}), make(chan struct{})
	feed := Feed{Origin: "fresh", Fetch: func(context.Context) ([]Discovery, error) {
		close(started)
		<-release
		return nil, nil
	}}
	r := NewInboxRunner(s, InboxOptions{SearchGap: -1, Feeds: []Feed{feed}})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r.Refresh(context.Background())
	}()
	<-started
	if r.Refresh(context.Background()) {
		t.Error("second Refresh ran while the first was running")
	}
	close(release)
	wg.Wait()
}

func TestRunStopsOnCancel(t *testing.T) {
	s, _ := newTestService(t, Deps{Sources: []string{"deezer"}, Search: (&deezerCatalog{}).search})
	var runs atomic.Int32
	feed := Feed{Origin: "fresh", Fetch: func(context.Context) ([]Discovery, error) {
		runs.Add(1)
		return nil, nil
	}}
	r := NewInboxRunner(s, InboxOptions{FirstDelay: time.Millisecond, Interval: 5 * time.Millisecond, SearchGap: -1, Feeds: []Feed{feed}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for runs.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if runs.Load() < 2 {
		t.Errorf("ran %d times, want at least 2", runs.Load())
	}
}

func TestSearchGapSpacesSearches(t *testing.T) {
	cat := &deezerCatalog{}
	s, _ := newTestService(t, Deps{Sources: []string{"deezer"}, Search: cat.search})
	r := NewInboxRunner(s, InboxOptions{SearchGap: 30 * time.Millisecond, Feeds: []Feed{staticFeed("weekly", false,
		Discovery{Artist: "A", Title: "1"}, Discovery{Artist: "A", Title: "2"}, Discovery{Artist: "A", Title: "3"})}})
	start := time.Now()
	r.Refresh(context.Background())
	if d := time.Since(start); d < 60*time.Millisecond {
		t.Errorf("3 searches took %v, want at least 2 gaps", d)
	}
	if cat.searches.Load() != 3 {
		t.Errorf("%d searches", cat.searches.Load())
	}
}

func TestInboxAcceptDismiss(t *testing.T) {
	s, st := newTestService(t, Deps{Sources: []string{"deezer"}})
	a := &store.InboxItem{Origin: "weekly", Artist: "A", Title: "Matched", DeezerID: "77", CoverURL: "https://c/77"}
	b := &store.InboxItem{Origin: "weekly", Artist: "A", Title: "Unmatched"}
	c := &store.InboxItem{Origin: "friend:contre95", Artist: "A", Title: "Meh", DeezerID: "78"}
	for _, it := range []*store.InboxItem{a, b, c} {
		st.AddInbox(it)
	}

	res, err := s.InboxAccept(a.ID)
	if err != nil || res == nil || res.Refused != "" || res.Job == nil {
		t.Fatalf("InboxAccept = %+v, %v", res, err)
	}
	if res.Item.State != store.InboxAccepted || res.Item.JobID != res.Job.ID {
		t.Errorf("accepted item = %+v", res.Item)
	}
	if res.Job.AlbumID != "77" || res.Job.Title != "Matched" || res.Job.CoverURL != "https://c/77" {
		t.Errorf("job = %+v; want the item's names without a Deezer lookup", res.Job)
	}
	if again, _ := s.InboxAccept(a.ID); again.Refused == "" || again.Job != nil {
		t.Errorf("second accept = %+v", again)
	}

	if res, _ := s.InboxAccept(b.ID); res.Refused == "" || res.Item.State != store.InboxNew {
		t.Errorf("accept without Deezer match = %+v", res)
	}

	if res, err := s.InboxDismiss(c.ID); err != nil || res.Refused != "" || res.Item.State != store.InboxDismissed {
		t.Errorf("dismiss = %+v, %v", res, err)
	}
	if res, _ := s.InboxDismiss(c.ID); res.Refused == "" {
		t.Errorf("second dismiss = %+v", res)
	}
	if res, err := s.InboxAccept(999); res != nil || err != nil {
		t.Errorf("accept unknown = %+v, %v", res, err)
	}
	if res, err := s.InboxDismiss(999); res != nil || err != nil {
		t.Errorf("dismiss unknown = %+v, %v", res, err)
	}

	if _, err := s.Inbox("bogus"); err == nil {
		t.Error("Inbox(bogus) accepted")
	}
	if items, _ := s.Inbox(""); len(items) != 1 || items[0].ID != b.ID {
		t.Errorf("Inbox(default new) = %+v", items)
	}
}

// TestListenBrainzFeeds runs the real feeds against a fake ListenBrainz.
func TestListenBrainzFeeds(t *testing.T) {
	now := time.Now().UTC()
	day := func(d int) string { return now.AddDate(0, 0, d).Format("2006-01-02") }
	ts := now.Unix()
	listen := func(i int, album string) string {
		return fmt.Sprintf(`{"listened_at": %d, "track_metadata": {"artist_name": "Friendly", "track_name": "t%d", "release_name": %q, "additional_info": {}}}`,
			ts-int64(i)*60, i, album)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /1/user/charlie/fresh_releases", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"payload": {"user_id": "charlie", "releases": [
			{"artist_credit_name": "Fresh", "release_name": "Album", "release_date": %q, "release_group_primary_type": "Album",
			 "release_mbid": "a2225115-891b-4f6b-a795-f2b7a68d0bcb", "caa_id": 1, "caa_release_mbid": "a2225115-891b-4f6b-a795-f2b7a68d0bcb", "confidence": 5},
			{"artist_credit_name": "Fresh", "release_name": "Single", "release_date": %q, "release_group_primary_type": "Single"},
			{"artist_credit_name": "Fresh", "release_name": "Old", "release_date": %q, "release_group_primary_type": "Album"},
			{"artist_credit_name": "Fresh", "release_name": "Future", "release_date": %q, "release_group_primary_type": "EP"}
		]}}`, day(-3), day(-1), day(-20), day(5))
	})
	mux.HandleFunc("GET /1/user/charlie/playlists/createdfor", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"playlists": [], "playlist_count": 0, "offset": 0, "count": 50}`)
	})
	mux.HandleFunc("GET /1/user/contre95/listens", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"payload": {"count": 4, "user_id": "contre95", "listens": [%s, %s, %s, %s]}}`,
			listen(0, "Loved"), listen(1, "Loved"), listen(2, "Loved"), listen(3, "Once"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	feeds := ListenBrainzFeeds(listenbrainz.NewClient(srv.URL, ""), "charlie", []string{"contre95", " ", "Charlie"})
	if len(feeds) != 3 || feeds[0].Origin != "fresh" || !feeds[0].Auto || feeds[1].Origin != "weekly" || feeds[2].Origin != "friend:contre95" {
		t.Fatalf("feeds = %+v", feeds)
	}

	fresh, err := feeds[0].Fetch(context.Background())
	if err != nil || len(fresh) != 1 || fresh[0].Title != "Album" || fresh[0].ReleaseDate != day(-3) ||
		fresh[0].MBID == "" || !strings.HasPrefix(fresh[0].CoverURL, "https://coverartarchive.org/") {
		t.Errorf("fresh = %+v, %v; want only the recent album", fresh, err)
	}
	weekly, err := feeds[1].Fetch(context.Background())
	if err != nil || len(weekly) != 0 {
		t.Errorf("weekly with no playlist = %+v, %v", weekly, err)
	}
	friend, err := feeds[2].Fetch(context.Background())
	if err != nil || len(friend) != 1 || friend[0].Title != "Loved" || friend[0].Artist != "Friendly" {
		t.Errorf("friend = %+v, %v", friend, err)
	}
}
