package navidrome

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	apiVersion = "1.16.1"
	clientName = "crate"
)

// Client talks to Navidrome's Subsonic API. A client built without a URL,
// user or password is disabled: HasAlbum reports false and StartScan does
// nothing, and no request is ever sent.
type Client struct {
	baseURL  string
	user     string
	password string
	http     *http.Client
}

// NewClient builds a Subsonic client for the Navidrome at baseURL.
func NewClient(baseURL, user, password string) *Client {
	return &Client{
		baseURL:  strings.TrimRight(baseURL, "/"),
		user:     user,
		password: password,
		http:     &http.Client{Timeout: 10 * time.Second},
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

// call makes one Subsonic request with token auth and decodes the envelope.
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

// HasAlbum reports whether the library holds an album by artist with this
// title, ignoring case and punctuation. A disabled client reports false.
func (c *Client) HasAlbum(artist, album string) (bool, error) {
	if !c.Enabled() {
		return false, nil
	}
	wantArtist, wantAlbum := normalize(artist), normalize(album)
	if wantAlbum == "" {
		return false, nil
	}

	resp, err := c.call("search3", url.Values{
		"query":       {album},
		"albumCount":  {"50"},
		"artistCount": {"0"},
		"songCount":   {"0"},
	})
	if err != nil {
		return false, err
	}

	for _, a := range resp.Response.SearchResult3.Album {
		if normalize(a.Name) == wantAlbum && normalize(a.Artist) == wantArtist {
			return true, nil
		}
	}
	return false, nil
}

// StartScan asks Navidrome to rescan its library. A disabled client does
// nothing.
func (c *Client) StartScan() error {
	if !c.Enabled() {
		return nil
	}
	_, err := c.call("startScan", nil)
	return err
}

// normalize lowercases s and keeps only letters and digits, so "AC/DC" and
// "ac dc" compare equal.
func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
