package navidrome

import (
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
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
