package listenbrainz

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The JSON below follows the shapes in the ListenBrainz docs and server
// code: fresh_releases from the frontend's freshReleasesUserData mock,
// createdfor from serialize_playlists, the playlist from
// Playlist.serialize_jspf (track identifier as a list), listens from the
// JSON documentation.

const freshJSON = `{
  "payload": {
    "releases": [
      {
        "artist_credit_name": "Red Hot Chili Peppers",
        "artist_mbids": ["8bfac288-ccc5-448d-9573-c33ea2aa5c30"],
        "caa_id": 33452361896,
        "confidence": 216,
        "release_date": "2022-10-14",
        "release_group_mbid": "8352fb0a-6150-42a2-94a8-8db876dffe76",
        "release_group_primary_type": "Album",
        "release_group_secondary_type": null,
        "release_mbid": "a2225115-891b-4f6b-a795-f2b7a68d0bcb",
        "release_name": "Return of the Dream Canteen",
        "caa_release_mbid": "a2225115-891b-4f6b-a795-f2b7a68d0bcb",
        "release_tags": null
      },
      {
        "artist_credit_name": "Green Day",
        "artist_mbids": ["084308bd-1654-436f-ba03-df6697104e19"],
        "caa_id": 33824585077,
        "confidence": 53,
        "release_date": "2022-10-14",
        "release_group_mbid": "6fda0e3f-84eb-4145-ac01-03900c800199",
        "release_group_primary_type": "Single",
        "release_group_secondary_type": null,
        "release_mbid": "6b3ff898-8886-4a7b-8144-8e5763780440",
        "release_name": "You Irritate Me (demo)",
        "caa_release_mbid": "6b3ff898-8886-4a7b-8144-8e5763780440"
      }
    ],
    "user_id": "charlie"
  }
}`

const createdForJSON = `{
  "playlists": [
    {"playlist": {
      "creator": "listenbrainz",
      "title": "Weekly Jams for charlie, week of 2026-12-07 Mon",
      "identifier": "https://listenbrainz.org/playlist/11111111-1111-1111-1111-111111111111",
      "date": "2026-12-07T05:00:00.000000+00:00",
      "extension": {"https://musicbrainz.org/doc/jspf#playlist": {
        "public": true, "creator": "listenbrainz", "created_for": "charlie",
        "additional_metadata": {"algorithm_metadata": {"source_patch": "weekly-jams"}}}},
      "track": []}},
    {"playlist": {
      "creator": "listenbrainz",
      "title": "Weekly Exploration for charlie, week of 2026-11-30 Mon",
      "identifier": "https://listenbrainz.org/playlist/22222222-2222-2222-2222-222222222222",
      "date": "2026-11-30T05:00:00.000000+00:00",
      "extension": {"https://musicbrainz.org/doc/jspf#playlist": {
        "public": true, "creator": "listenbrainz", "created_for": "charlie",
        "additional_metadata": {"algorithm_metadata": {"source_patch": "weekly-exploration"}}}},
      "track": []}},
    {"playlist": {
      "creator": "listenbrainz",
      "title": "Weekly Exploration for charlie, week of 2026-12-07 Mon",
      "identifier": "https://listenbrainz.org/playlist/33333333-3333-3333-3333-333333333333",
      "date": "2026-12-07T05:00:00.000000+00:00",
      "extension": {"https://musicbrainz.org/doc/jspf#playlist": {
        "public": true, "creator": "listenbrainz", "created_for": "charlie"}},
      "track": []}}
  ],
  "playlist_count": 3,
  "offset": 0,
  "count": 50
}`

const playlistJSON = `{
  "playlist": {
    "creator": "listenbrainz",
    "title": "Weekly Exploration for charlie, week of 2026-12-07 Mon",
    "identifier": "https://listenbrainz.org/playlist/33333333-3333-3333-3333-333333333333",
    "date": "2026-12-07T05:00:00.000000+00:00",
    "extension": {"https://musicbrainz.org/doc/jspf#playlist": {"public": true, "creator": "listenbrainz", "created_for": "charlie"}},
    "track": [
      {"identifier": ["https://musicbrainz.org/recording/aaaaaaaa-0000-0000-0000-000000000001"],
       "creator": "Khruangbin", "album": "Mordechai", "title": "Time (You and I)", "duration": 260000,
       "extension": {"https://musicbrainz.org/doc/jspf#track": {
         "added_by": "listenbrainz", "added_at": "2026-12-07T05:00:00+00:00",
         "artist_identifiers": ["https://musicbrainz.org/artist/bbbbbbbb-0000-0000-0000-000000000001"],
         "release_identifier": "https://musicbrainz.org/release/cccccccc-0000-0000-0000-000000000001",
         "additional_metadata": {"caa_id": 25484455430, "caa_release_mbid": "cccccccc-0000-0000-0000-000000000001"}}}},
      {"identifier": ["https://musicbrainz.org/recording/aaaaaaaa-0000-0000-0000-000000000002"],
       "creator": "Khruangbin", "album": "Mordechai", "title": "Pelota",
       "extension": {"https://musicbrainz.org/doc/jspf#track": {
         "added_by": "listenbrainz", "added_at": "2026-12-07T05:00:00+00:00",
         "release_identifier": "https://musicbrainz.org/release/cccccccc-0000-0000-0000-000000000001"}}},
      {"identifier": "https://musicbrainz.org/recording/aaaaaaaa-0000-0000-0000-000000000003",
       "creator": "Cymande", "album": "Cymande", "title": "Dove",
       "extension": {"https://musicbrainz.org/doc/jspf#track": {"added_by": "listenbrainz", "added_at": "2026-12-07T05:00:00+00:00"}}},
      {"identifier": ["https://musicbrainz.org/recording/aaaaaaaa-0000-0000-0000-000000000004"],
       "creator": "Nobody", "title": "No album",
       "extension": {"https://musicbrainz.org/doc/jspf#track": {"added_by": "listenbrainz", "added_at": "2026-12-07T05:00:00+00:00"}}}
    ]
  }
}`

// listenJSON is one listen as the JSON documentation shows it.
func listenJSON(ts int64, artist, track, album, mbid string) string {
	mapping := ""
	if mbid != "" {
		mapping = fmt.Sprintf(`, "mbid_mapping": {
          "recording_mbid": "dddddddd-0000-0000-0000-000000000001", "recording_name": %q,
          "release_mbid": %q, "release_group_mbid": "eeeeeeee-0000-0000-0000-000000000001",
          "artist_mbids": ["bbbbbbbb-0000-0000-0000-000000000002"],
          "artists": [{"artist_mbid": "bbbbbbbb-0000-0000-0000-000000000002", "artist_credit_name": %q, "join_phrase": ""}],
          "caa_id": 1234, "caa_release_mbid": %q}`, track, mbid, artist, mbid)
	}
	return fmt.Sprintf(`{
      "inserted_at": %d, "listened_at": %d,
      "recording_msid": "ffffffff-0000-0000-0000-000000000001", "user_name": "contre95",
      "track_metadata": {
        "artist_name": %q, "track_name": %q, "release_name": %q,
        "additional_info": {"submission_client": "navidrome", "duration_ms": 200000}%s
      }}`, ts, ts, artist, track, album, mapping)
}

type fakeLB struct {
	t        *testing.T
	auth     []string
	paths    []string
	listens  func(maxTS int64) []string
	fresh    string
	freshArg string
}

func (f *fakeLB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.paths = append(f.paths, r.URL.String())
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/1/user/charlie/fresh_releases":
		f.freshArg = r.URL.RawQuery
		if f.fresh == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmt.Fprint(w, f.fresh)
	case r.URL.Path == "/1/user/charlie/playlists/createdfor":
		fmt.Fprint(w, createdForJSON)
	case r.URL.Path == "/1/playlist/33333333-3333-3333-3333-333333333333":
		fmt.Fprint(w, playlistJSON)
	case r.URL.Path == "/1/user/contre95/listens":
		maxTS, _ := strconv.ParseInt(r.URL.Query().Get("max_ts"), 10, 64)
		items := f.listens(maxTS)
		fmt.Fprintf(w, `{"payload": {"count": %d, "user_id": "contre95", "listens": [%s]}}`, len(items), strings.Join(items, ","))
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code": 404, "error": "Cannot find user"}`)
	}
}

func TestFreshReleases(t *testing.T) {
	f := &fakeLB{t: t, fresh: freshJSON}
	srv := httptest.NewServer(f)
	defer srv.Close()

	got, err := NewClient(srv.URL, "tok").FreshReleases(context.Background(), "charlie", 14)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d releases, want 2", len(got))
	}
	r := got[0]
	if r.ArtistCreditName != "Red Hot Chili Peppers" || r.ReleaseName != "Return of the Dream Canteen" ||
		r.ReleaseDate != "2022-10-14" || r.ReleaseGroupPrimaryType != "Album" || r.CAAID != 33452361896 ||
		r.ReleaseMBID != "a2225115-891b-4f6b-a795-f2b7a68d0bcb" || r.ReleaseGroupMBID == "" {
		t.Errorf("release = %+v", r)
	}
	if !strings.Contains(f.freshArg, "days=14") || !strings.Contains(f.freshArg, "future=false") {
		t.Errorf("query = %q", f.freshArg)
	}
	if f.auth[0] != "Token tok" {
		t.Errorf("Authorization = %q, want Token tok", f.auth[0])
	}
	if want := "https://coverartarchive.org/release/a2225115-891b-4f6b-a795-f2b7a68d0bcb/33452361896-250.jpg"; CoverURL(r.CAAReleaseMBID, r.CAAID) != want {
		t.Errorf("CoverURL = %q", CoverURL(r.CAAReleaseMBID, r.CAAID))
	}
}

func TestNoTokenNoHeaderAnd204(t *testing.T) {
	f := &fakeLB{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()

	got, err := NewClient(srv.URL, "").FreshReleases(context.Background(), "charlie", 14)
	if err != nil || len(got) != 0 {
		t.Fatalf("204 = %v, %v; want none, nil", got, err)
	}
	if f.auth[0] != "" {
		t.Errorf("Authorization sent without a token: %q", f.auth[0])
	}
	if _, err := NewClient(srv.URL, "").FreshReleases(context.Background(), "nobody", 14); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("unknown user error = %v", err)
	}
}

func TestUserNameIsEscaped(t *testing.T) {
	f := &fakeLB{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()
	NewClient(srv.URL, "").FreshReleases(context.Background(), "../playlist/x?y", 14)
	if strings.Contains(f.paths[0], "/playlist/x?") {
		t.Errorf("user name not escaped: %s", f.paths[0])
	}
}

func TestWeeklyExploration(t *testing.T) {
	f := &fakeLB{t: t}
	srv := httptest.NewServer(f)
	defer srv.Close()

	pl, err := NewClient(srv.URL, "").WeeklyExploration(context.Background(), "charlie")
	if err != nil {
		t.Fatal(err)
	}
	if pl == nil || pl.MBID != "33333333-3333-3333-3333-333333333333" || len(pl.Tracks) != 4 {
		t.Fatalf("playlist = %+v; want the newest Weekly Exploration with 4 tracks", pl)
	}
	tr := pl.Tracks[0]
	if tr.Artist != "Khruangbin" || tr.Album != "Mordechai" || tr.ReleaseMBID != "cccccccc-0000-0000-0000-000000000001" ||
		!strings.HasSuffix(tr.CoverURL, "/25484455430-250.jpg") {
		t.Errorf("track = %+v", tr)
	}

	albums := AlbumsFromTracks(pl.Tracks)
	if len(albums) != 2 {
		t.Fatalf("albums = %+v; want Mordechai and Cymande (the album-less track dropped)", albums)
	}
	if albums[0].Title != "Mordechai" || albums[0].Count != 2 || albums[0].MBID == "" || albums[0].CoverURL == "" {
		t.Errorf("first album = %+v", albums[0])
	}
	if albums[1].Title != "Cymande" || albums[1].Count != 1 {
		t.Errorf("second album = %+v", albums[1])
	}
}

func TestListensPagesBackToSince(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC).Unix()
	since := time.Unix(now-7*24*3600, 0)
	// 2500 listens one minute apart, newest first: three pages of 1000,
	// the window (7 days = 10080 minutes) covers all of them.
	all := make([]int64, 2500)
	for i := range all {
		all[i] = now - int64(i)*60
	}
	f := &fakeLB{t: t, listens: func(maxTS int64) []string {
		var out []string
		for _, ts := range all {
			if maxTS > 0 && ts >= maxTS {
				continue
			}
			out = append(out, listenJSON(ts, "Artist", "Track", "Album", ""))
			if len(out) == listensPerPage {
				break
			}
		}
		return out
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	got, err := NewClient(srv.URL, "").Listens(context.Background(), "contre95", since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2500 {
		t.Errorf("%d listens, want 2500", len(got))
	}
	if len(f.paths) != 3 {
		t.Errorf("%d requests, want 3: %v", len(f.paths), f.paths)
	}

	// A narrower window stops at since without asking for more.
	f.paths = nil
	got, _ = NewClient(srv.URL, "").Listens(context.Background(), "contre95", time.Unix(now-10*60, 0))
	if len(got) != 10 || len(f.paths) != 1 {
		t.Errorf("10-minute window: %d listens in %d requests; want 10 in 1", len(got), len(f.paths))
	}
}

func TestAlbumsFromListens(t *testing.T) {
	const mbid = "cccccccc-0000-0000-0000-000000000009"
	now := time.Now().Unix()
	items := []string{
		listenJSON(now, "Stereolab", "Miss Modular", "Dots and Loops", mbid),
		listenJSON(now-1, "Stereolab", "Brakhage", "Dots and Loops", mbid),
		// No mapping, same names: same album.
		listenJSON(now-2, "stereolab", "Contronatura", "dots and loops!", ""),
		listenJSON(now-3, "Broadcast", "Tears in the Typing Pool", "Tender Buttons", ""),
		listenJSON(now-4, "Broadcast", "America's Boy", "Tender Buttons", ""),
		listenJSON(now-5, "Single", "Loose", "", ""),
		listenJSON(now-6, "Single", "Loose", "", ""),
		listenJSON(now-7, "Single", "Loose", "", ""),
	}
	f := &fakeLB{t: t, listens: func(maxTS int64) []string {
		if maxTS > 0 {
			return nil
		}
		return items
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	listens, err := NewClient(srv.URL, "").Listens(context.Background(), "contre95", time.Unix(now-3600, 0))
	if err != nil {
		t.Fatal(err)
	}
	if listens[0].ReleaseMBID != mbid || listens[0].CoverURL == "" || listens[2].ReleaseMBID != "" {
		t.Errorf("listens = %+v", listens[:3])
	}
	albums := AlbumsFromListens(listens, 3)
	if len(albums) != 1 || albums[0].Title != "Dots and Loops" || albums[0].Count != 3 || albums[0].MBID != mbid {
		t.Fatalf("albums = %+v; want only Dots and Loops with 3 listens", albums)
	}
	if two := AlbumsFromListens(listens, 2); len(two) != 2 {
		t.Errorf("min 2: %+v", two)
	}
}
