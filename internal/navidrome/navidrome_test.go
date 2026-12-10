package navidrome

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tlmsc/internal/match"
)

const okSearch = `{"subsonic-response":{"status":"ok","version":"1.16.1","searchResult3":{"album":[
	{"id":"a1","name":"Rumours (Remastered)","artist":"Fleetwood Mac"},
	{"id":"a2","name":"Rumours","artist":"Fleetwood Mac"},
	{"id":"a3","name":"Back In Black","artist":"AC/DC"}
]}}}`

// fakeNavidrome checks the auth parameters on every request and answers
// each endpoint with the given body.
func fakeNavidrome(t *testing.T, password string, bodies map[string]string) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		q := r.URL.Query()
		sum := md5.Sum([]byte(password + q.Get("s")))
		if q.Get("s") == "" || q.Get("t") != hex.EncodeToString(sum[:]) {
			t.Errorf("bad token auth: t=%q s=%q", q.Get("t"), q.Get("s"))
		}
		if q.Get("p") != "" {
			t.Error("plain password sent")
		}
		if q.Get("u") != "crate" || q.Get("v") != "1.16.1" || q.Get("c") != "crate" || q.Get("f") != "json" {
			t.Errorf("bad common params: %v", q)
		}
		endpoint := strings.TrimPrefix(r.URL.Path, "/rest/")
		body, ok := bodies[endpoint]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestHasAlbum(t *testing.T) {
	srv, _ := fakeNavidrome(t, "secret", map[string]string{"search3": okSearch})
	c := NewClient(srv.URL+"/", "crate", "secret")

	cases := []struct {
		artist, album string
		want          bool
	}{
		{"Fleetwood Mac", "Rumours", true},
		{"fleetwood mac", "RUMOURS", true},
		{"Fleetwood Mac", "Rumours!", true},
		{"ac dc", "back in black", true},
		{"ACDC", "Back-In-Black", true},
		{"Fleetwood Mac", "Tusk", false},
		{"Someone Else", "Rumours", false},
	}
	for _, tc := range cases {
		got, err := c.HasAlbum(tc.artist, tc.album)
		if err != nil {
			t.Fatalf("HasAlbum(%q, %q): %v", tc.artist, tc.album, err)
		}
		if got != tc.want {
			t.Errorf("HasAlbum(%q, %q) = %v, want %v", tc.artist, tc.album, got, tc.want)
		}
	}
}

// Navidrome names the album "Perfecth (24 bits)" while beets and Deezer say
// "Perfecth": that is the album in another edition.
func TestMatchAlbumEdition(t *testing.T) {
	const qotsa = `{"subsonic-response":{"status":"ok","version":"1.16.1","searchResult3":{"album":[
	{"id":"q1","name":"Perfecth (24 bits)","artist":"Queens of the Stone Age"},
	{"id":"q2","name":"Songs For The Deaf","artist":"Queens of the Stone Age"},
	{"id":"q3","name":"Villains of the Wild","artist":"Queens of the Stone Age"},
	{"id":"q4","name":"Rated R (Deluxe Edition)","artist":"Queens of the Stone Age"},
	{"id":"q5","name":"Rated R","artist":"Queens of the Stone Age"}
]}}}`
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Get("query"))
		w.Write([]byte(qotsa))
	}))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, "crate", "secret")

	cases := []struct {
		artist, album string
		want          match.Kind
	}{
		{"Queens Of The Stone Age", "Perfecth", match.Edition},
		{"Queens Of The Stone Age", "Songs for the Deaf", match.Exact},
		{"Queens Of The Stone Age", "Rated R", match.Exact}, // the plain album beats the edition
		{"Queens Of The Stone Age", "Villains", match.None},
		{"Queens Of The Stone Age feat. Someone", "Perfecth", match.Edition},
		{"Someone Else", "Perfecth", match.None},
	}
	for _, tc := range cases {
		got, err := c.MatchAlbum(tc.artist, tc.album)
		if err != nil {
			t.Fatalf("MatchAlbum(%q, %q): %v", tc.artist, tc.album, err)
		}
		if got != tc.want {
			t.Errorf("MatchAlbum(%q, %q) = %s, want %s", tc.artist, tc.album, got, tc.want)
		}
	}
	if ok, err := c.HasAlbum("Queens Of The Stone Age", "Perfecth"); !ok || err != nil {
		t.Errorf("HasAlbum(Perfecth) = %v, %v; want true", ok, err)
	}
	// The featured credit shares the artist's cached lookup.
	if want := []string{"Queens Of The Stone Age", "Someone Else"}; !slices.Equal(queries, want) {
		t.Errorf("queries = %q, want %q", queries, want)
	}
}

func TestSubsonicErrorIsReturned(t *testing.T) {
	failed := `{"subsonic-response":{"status":"failed","version":"1.16.1","error":{"code":50,"message":"User not authorized"}}}`
	srv, _ := fakeNavidrome(t, "secret", map[string]string{"search3": failed, "startScan": failed})
	c := NewClient(srv.URL, "crate", "secret")

	if _, err := c.HasAlbum("a", "b"); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("HasAlbum err = %v", err)
	}
	if err := c.StartScan(); err == nil || !strings.Contains(err.Error(), "50") {
		t.Errorf("StartScan err = %v", err)
	}
}

func TestStartScan(t *testing.T) {
	srv, calls := fakeNavidrome(t, "secret", map[string]string{
		"startScan": `{"subsonic-response":{"status":"ok","version":"1.16.1","scanStatus":{"scanning":true}}}`,
	})
	c := NewClient(srv.URL, "crate", "secret")
	if err := c.StartScan(); err != nil {
		t.Fatalf("StartScan: %v", err)
	}
	if *calls != 1 {
		t.Errorf("calls = %d", *calls)
	}
}

func TestHTTPErrorIsReturned(t *testing.T) {
	srv, _ := fakeNavidrome(t, "secret", map[string]string{})
	c := NewClient(srv.URL, "crate", "secret")
	if err := c.StartScan(); err == nil {
		t.Error("StartScan on a 404 returned nil")
	}
}

func TestDisabledClientSendsNothing(t *testing.T) {
	srv, calls := fakeNavidrome(t, "", map[string]string{"search3": okSearch, "startScan": okSearch})

	for name, c := range map[string]*Client{
		"no url":      NewClient("", "crate", "secret"),
		"no user":     NewClient(srv.URL, "", "secret"),
		"no password": NewClient(srv.URL, "crate", ""),
	} {
		if c.Enabled() {
			t.Errorf("%s: Enabled() = true", name)
		}
		if ok, err := c.HasAlbum("Fleetwood Mac", "Rumours"); ok || err != nil {
			t.Errorf("%s: HasAlbum = %v, %v; want false, nil", name, ok, err)
		}
		if err := c.StartScan(); err != nil {
			t.Errorf("%s: StartScan = %v", name, err)
		}
	}
	if *calls != 0 {
		t.Errorf("disabled clients sent %d requests", *calls)
	}
}

// One search makes one search3 per artist, not one per album.
func TestHasAlbumBatchesByArtist(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Get("query"))
		w.Write([]byte(okSearch))
	}))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, "crate", "secret")
	clock := time.Now()
	c.now = func() time.Time { return clock }

	for _, album := range []string{"Rumours", "Tusk", "Mirage", "Rumours"} {
		c.HasAlbum("Fleetwood Mac", album)
	}
	c.HasAlbum("fleetwood mac!", "Tango in the Night")
	c.HasAlbum("AC/DC", "Back In Black")
	if want := []string{"Fleetwood Mac", "AC/DC"}; !slices.Equal(queries, want) {
		t.Errorf("queries = %q, want %q", queries, want)
	}

	// The cache expires.
	clock = clock.Add(artistCacheTTL + time.Second)
	if ok, _ := c.HasAlbum("Fleetwood Mac", "Rumours"); !ok {
		t.Error("Rumours not found after refetch")
	}
	if len(queries) != 3 {
		t.Errorf("queries after expiry = %q", queries)
	}
}

// A rejected login stops all calls for a while, so Navidrome's limiter is
// not tripped by the rest of a search.
func TestAuthErrorPausesCalls(t *testing.T) {
	for _, body := range []string{
		`{"subsonic-response":{"status":"failed","version":"1.16.1","error":{"code":40,"message":"Wrong username or password"}}}`,
		`{"subsonic-response":{"status":"failed","version":"1.16.1","error":{"code":0,"message":"Too many failed login attempts"}}}`,
	} {
		srv, calls := fakeNavidrome(t, "secret", map[string]string{"search3": body, "startScan": body})
		c := NewClient(srv.URL, "crate", "secret")
		clock := time.Now()
		c.now = func() time.Time { return clock }

		if _, err := c.HasAlbum("A", "B"); err == nil {
			t.Fatal("auth error not returned")
		}
		for i := range 35 {
			if ok, err := c.HasAlbum(fmt.Sprint("Artist ", i), "B"); ok || err != nil {
				t.Fatalf("paused HasAlbum = %v, %v; want false, nil", ok, err)
			}
		}
		if err := c.StartScan(); err == nil {
			t.Error("paused StartScan returned nil")
		}
		if *calls != 1 {
			t.Errorf("%d calls while paused, want 1", *calls)
		}

		clock = clock.Add(authPause + time.Second)
		c.HasAlbum("A", "B")
		if *calls != 2 {
			t.Errorf("calls after the pause = %d, want 2", *calls)
		}
	}
}

// Other Subsonic errors do not pause the client.
func TestOtherErrorsDoNotPause(t *testing.T) {
	failed := `{"subsonic-response":{"status":"failed","version":"1.16.1","error":{"code":50,"message":"User not authorized"}}}`
	srv, calls := fakeNavidrome(t, "secret", map[string]string{"search3": failed})
	c := NewClient(srv.URL, "crate", "secret")
	c.HasAlbum("A", "B")
	c.HasAlbum("C", "D")
	if *calls != 2 {
		t.Errorf("calls = %d, want 2", *calls)
	}
}
