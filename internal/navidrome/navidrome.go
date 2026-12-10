package navidrome

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tlmsc/internal/match"
)

const (
	apiVersion = "1.16.1"
	clientName = "crate"
	// authPause is how long the client stops calling after a rejected
	// login: Navidrome locks the user out after a burst of failures.
	authPause = 10 * time.Minute
	// artistCacheTTL is how long one artist's albums are reused, so a
	// search with many results by the same artist makes one call.
	artistCacheTTL = time.Minute
	// artistAlbumCount bounds the albums fetched per artist.
	artistAlbumCount = 500
)

// Client talks to Navidrome's Subsonic API. A client built without a URL,
// user or password is disabled: HasAlbum reports false and StartScan does
// nothing, and no request is ever sent.
//
// MatchAlbum fetches an artist's albums once (one search3 per artist, reused
// for artistCacheTTL) and matches titles locally. After a rejected login it
// stops calling for authPause, logging once, and reports false meanwhile.
type Client struct {
	baseURL  string
	user     string
	password string
	http     *http.Client

	// mu serializes HasAlbum, so concurrent lookups of one artist share a
	// single call, and guards the fields below.
	mu          sync.Mutex
	pausedUntil time.Time
	artists     map[string]artistAlbums
	now         func() time.Time
}

// artistAlbums is one cached artist lookup.
type artistAlbums struct {
	albums  []subsonicAlbum
	fetched time.Time
}

// NewClient builds a Subsonic client for the Navidrome at baseURL.
func NewClient(baseURL, user, password string) *Client {
	return &Client{
		baseURL:  strings.TrimRight(baseURL, "/"),
		user:     user,
		password: password,
		http:     &http.Client{Timeout: 10 * time.Second},
		artists:  make(map[string]artistAlbums),
		now:      time.Now,
	}
}

// Enabled reports whether the client has everything it needs to make calls.
func (c *Client) Enabled() bool {
	return c.baseURL != "" && c.user != "" && c.password != ""
}

type subsonicError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type subsonicAlbum struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Artist string `json:"artist"`
}

type subsonicResponse struct {
	Response struct {
		Status        string         `json:"status"`
		Error         *subsonicError `json:"error"`
		SearchResult3 struct {
			Album []subsonicAlbum `json:"album"`
		} `json:"searchResult3"`
	} `json:"subsonic-response"`
}

// authErrorCodes are the Subsonic errors for a rejected login: 40 wrong
// username or password (Navidrome also uses it once its login limiter
// trips), 41 token auth unsupported, 42-44 other auth methods refused.
var authErrorCodes = map[int]bool{40: true, 41: true, 42: true, 43: true, 44: true}

// isAuthError reports whether a Subsonic error means the login was refused.
func isAuthError(e *subsonicError) bool {
	if authErrorCodes[e.Code] {
		return true
	}
	msg := strings.ToLower(e.Message)
	return strings.Contains(msg, "password") || strings.Contains(msg, "login attempts")
}

// paused reports whether calls are off after a rejected login. c.mu must be
// held.
func (c *Client) paused() bool {
	return c.now().Before(c.pausedUntil)
}

// call makes one Subsonic request with token auth and decodes the envelope.
// A rejected login pauses the client; c.mu must be held.
func (c *Client) call(endpoint string, params url.Values) (*subsonicResponse, error) {
	salt, err := newSalt()
	if err != nil {
		return nil, fmt.Errorf("failed to make salt: %w", err)
	}
	sum := md5.Sum([]byte(c.password + salt))

	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q.Set("u", c.user)
	q.Set("t", hex.EncodeToString(sum[:]))
	q.Set("s", salt)
	q.Set("v", apiVersion)
	q.Set("c", clientName)
	q.Set("f", "json")

	resp, err := c.http.Get(c.baseURL + "/rest/" + endpoint + "?" + q.Encode())
	if err != nil {
		return nil, fmt.Errorf("%s request failed: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned HTTP %d", endpoint, resp.StatusCode)
	}

	var out subsonicResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("failed to decode %s response: %w", endpoint, err)
	}
	if out.Response.Status != "ok" {
		if e := out.Response.Error; e != nil {
			if isAuthError(e) {
				c.pausedUntil = c.now().Add(authPause)
				fmt.Printf("[navidrome] login rejected (subsonic error %d: %s): library checks and rescans off for %s\n", e.Code, e.Message, authPause)
			}
			return nil, fmt.Errorf("%s failed: subsonic error %d: %s", endpoint, e.Code, e.Message)
		}
		return nil, fmt.Errorf("%s failed: status %q", endpoint, out.Response.Status)
	}
	return &out, nil
}

func newSalt() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HasAlbum reports whether the library holds the album in any edition; see
// MatchAlbum.
func (c *Client) HasAlbum(artist, album string) (bool, error) {
	kind, err := c.MatchAlbum(artist, album)
	return kind.Found(), err
}

// MatchAlbum reports how well the library holds an album by artist with
// this title: match.Exact when the names are equal once case, diacritics,
// punctuation and featured artists are folded, match.Edition when they are
// only equal with qualifiers like "(24 bits)" stripped from both titles,
// match.None otherwise. A disabled or paused client reports match.None
// without calling.
func (c *Client) MatchAlbum(artist, album string) (match.Kind, error) {
	if !c.Enabled() {
		return match.None, nil
	}
	wantArtist := match.NormalizeArtist(artist)
	if match.NormalizeTitle(album) == "" {
		return match.None, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused() {
		return match.None, nil
	}

	var albums []subsonicAlbum
	if wantArtist == "" {
		// No artist to batch on: look the title up on its own.
		resp, err := c.search(album)
		if err != nil {
			return match.None, err
		}
		albums = resp
	} else {
		cached, ok := c.artists[wantArtist]
		if !ok || c.now().Sub(cached.fetched) > artistCacheTTL {
			resp, err := c.search(match.StripFeaturing(artist))
			if err != nil {
				return match.None, err
			}
			if len(c.artists) > 1000 {
				c.artists = make(map[string]artistAlbums)
			}
			cached = artistAlbums{albums: resp, fetched: c.now()}
			c.artists[wantArtist] = cached
		}
		albums = cached.albums
	}

	best := match.None
	for _, a := range albums {
		switch match.Album(artist, album, a.Artist, a.Name) {
		case match.Exact:
			return match.Exact, nil
		case match.Edition:
			best = match.Edition
		}
	}
	return best, nil
}

// search runs one search3 for albums matching query (Navidrome matches album
// names and artists). c.mu must be held.
func (c *Client) search(query string) ([]subsonicAlbum, error) {
	resp, err := c.call("search3", url.Values{
		"query":       {query},
		"albumCount":  {strconv.Itoa(artistAlbumCount)},
		"artistCount": {"0"},
		"songCount":   {"0"},
	})
	if err != nil {
		return nil, err
	}
	return resp.Response.SearchResult3.Album, nil
}

// StartScan asks Navidrome to rescan its library. A disabled client does
// nothing; a paused one returns an error without calling.
func (c *Client) StartScan() error {
	if !c.Enabled() {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.paused() {
		return fmt.Errorf("startScan skipped: login was rejected, retrying after %s", c.pausedUntil.Format(time.Kitchen))
	}
	_, err := c.call("startScan", nil)
	if err == nil {
		// New albums may have arrived: drop cached artist lookups.
		c.artists = make(map[string]artistAlbums)
	}
	return err
}
