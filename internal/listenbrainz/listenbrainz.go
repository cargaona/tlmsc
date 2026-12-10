// Package listenbrainz reads the parts of the ListenBrainz API the Crate
// inbox needs: a user's fresh releases, the playlists made for them, and
// listens. Everything here is public data; a token is only sent when one is
// configured. Names and titles coming back are untrusted.
package listenbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the public ListenBrainz API.
const DefaultBaseURL = "https://api.listenbrainz.org"

// maxBodyBytes bounds a response; a full playlist is well under this.
const maxBodyBytes = 16 << 20

// listensPerPage is the API's MAX_ITEMS_PER_GET.
const listensPerPage = 1000

// maxListenPages bounds how far back Listens pages for one call.
const maxListenPages = 10

// playlistsPerCall is how many created-for playlists are scanned for the
// latest Weekly Exploration.
const playlistsPerCall = 50

// JSPF extension keys and URI prefixes ListenBrainz uses.
const (
	playlistExtension = "https://musicbrainz.org/doc/jspf#playlist"
	trackExtension    = "https://musicbrainz.org/doc/jspf#track"
	playlistPrefix    = "https://listenbrainz.org/playlist/"
	releasePrefix     = "https://musicbrainz.org/release/"
)

// weeklyExploration is the title prefix (and troi patch slug) of the
// playlist ListenBrainz makes every week.
const (
	weeklyExplorationTitle = "Weekly Exploration"
	weeklyExplorationPatch = "weekly-exploration"
)

var mbidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Client calls the ListenBrainz API.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// NewClient builds a client for baseURL (DefaultBaseURL when empty). The
// token is optional.
func NewClient(baseURL, token string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// get fetches path (already escaped) with query, and decodes the JSON
// answer into out. A 204 leaves out untouched.
func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fmt.Errorf("failed to build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "crate/1.0")
	if c.token != "" {
		req.Header.Set("Authorization", "Token "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GET %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(out); err != nil {
		return fmt.Errorf("GET %s: bad JSON: %w", path, err)
	}
	return nil
}

// CoverURL is the Cover Art Archive thumbnail for a release, or "" when
// either id is unknown.
func CoverURL(caaReleaseMBID string, caaID int64) string {
	if caaID == 0 || !mbidPattern.MatchString(caaReleaseMBID) {
		return ""
	}
	return "https://coverartarchive.org/release/" + caaReleaseMBID + "/" + strconv.FormatInt(caaID, 10) + "-250.jpg"
}

// Release is one entry of a user's fresh releases.
type Release struct {
	ArtistCreditName        string   `json:"artist_credit_name"`
	ArtistMBIDs             []string `json:"artist_mbids"`
	CAAID                   int64    `json:"caa_id"`
	CAAReleaseMBID          string   `json:"caa_release_mbid"`
	Confidence              float64  `json:"confidence"`
	ReleaseDate             string   `json:"release_date"`
	ReleaseGroupMBID        string   `json:"release_group_mbid"`
	ReleaseGroupPrimaryType string   `json:"release_group_primary_type"`
	ReleaseMBID             string   `json:"release_mbid"`
	ReleaseName             string   `json:"release_name"`
}

// FreshReleases returns the user's fresh releases (releases by artists they
// listen to) from the last days days, not counting announced future ones.
//
// GET /1/user/{user}/fresh_releases?days=N&future=false answers
// {"payload": {"releases": [...], "user_id": ...}}, or 204 when it has
// nothing.
func (c *Client) FreshReleases(ctx context.Context, user string, days int) ([]Release, error) {
	q := url.Values{}
	q.Set("days", strconv.Itoa(days))
	q.Set("future", "false")
	var out struct {
		Payload struct {
			Releases []Release `json:"releases"`
		} `json:"payload"`
	}
	if err := c.get(ctx, "/1/user/"+url.PathEscape(user)+"/fresh_releases", q, &out); err != nil {
		return nil, fmt.Errorf("fresh releases for %s: %w", user, err)
	}
	return out.Payload.Releases, nil
}

// Track is one playlist track, as JSPF has it.
type Track struct {
	Title       string
	Artist      string
	Album       string
	ReleaseMBID string
	CoverURL    string
}

// Playlist is a playlist and its tracks.
type Playlist struct {
	Title  string
	MBID   string
	Date   time.Time
	Tracks []Track
}

type jspfTrack struct {
	Title     string                     `json:"title"`
	Creator   string                     `json:"creator"`
	Album     string                     `json:"album"`
	Extension map[string]json.RawMessage `json:"extension"`
}

type jspfPlaylist struct {
	Title      string                     `json:"title"`
	Identifier string                     `json:"identifier"`
	Date       string                     `json:"date"`
	Extension  map[string]json.RawMessage `json:"extension"`
	Track      []jspfTrack                `json:"track"`
}

type jspfDoc struct {
	Playlist jspfPlaylist `json:"playlist"`
}

// sourcePatch is the troi patch that made a playlist, if it says.
func (p *jspfPlaylist) sourcePatch() string {
	var ext struct {
		AdditionalMetadata struct {
			AlgorithmMetadata struct {
				SourcePatch string `json:"source_patch"`
			} `json:"algorithm_metadata"`
		} `json:"additional_metadata"`
	}
	if raw, ok := p.Extension[playlistExtension]; ok {
		json.Unmarshal(raw, &ext)
	}
	return ext.AdditionalMetadata.AlgorithmMetadata.SourcePatch
}

func (p *jspfPlaylist) isWeeklyExploration() bool {
	return strings.HasPrefix(p.Title, weeklyExplorationTitle) || p.sourcePatch() == weeklyExplorationPatch
}

func (t *jspfTrack) toTrack() Track {
	out := Track{Title: t.Title, Artist: t.Creator, Album: t.Album}
	var ext struct {
		ReleaseIdentifier  string `json:"release_identifier"`
		AdditionalMetadata struct {
			CAAID          int64  `json:"caa_id"`
			CAAReleaseMBID string `json:"caa_release_mbid"`
		} `json:"additional_metadata"`
	}
	if raw, ok := t.Extension[trackExtension]; ok {
		json.Unmarshal(raw, &ext)
	}
	if id := strings.TrimPrefix(ext.ReleaseIdentifier, releasePrefix); mbidPattern.MatchString(id) {
		out.ReleaseMBID = id
	}
	out.CoverURL = CoverURL(ext.AdditionalMetadata.CAAReleaseMBID, ext.AdditionalMetadata.CAAID)
	return out
}

// WeeklyExploration returns the user's most recent Weekly Exploration
// playlist, or nil if ListenBrainz has not made one.
//
// GET /1/user/{user}/playlists/createdfor lists the playlists (JSPF without
// tracks, {"playlists": [{"playlist": {...}}], ...}); GET /1/playlist/{mbid}
// returns the chosen one with its tracks ({"playlist": {...}}).
func (c *Client) WeeklyExploration(ctx context.Context, user string) (*Playlist, error) {
	q := url.Values{}
	q.Set("count", strconv.Itoa(playlistsPerCall))
	var list struct {
		Playlists []jspfDoc `json:"playlists"`
	}
	if err := c.get(ctx, "/1/user/"+url.PathEscape(user)+"/playlists/createdfor", q, &list); err != nil {
		return nil, fmt.Errorf("playlists created for %s: %w", user, err)
	}

	var candidates []jspfPlaylist
	for _, d := range list.Playlists {
		if d.Playlist.isWeeklyExploration() {
			candidates = append(candidates, d.Playlist)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	// Newest first: dates are RFC 3339 in UTC, so they sort as strings,
	// but parse them to be safe.
	sort.SliceStable(candidates, func(i, j int) bool {
		return parseTime(candidates[i].Date).After(parseTime(candidates[j].Date))
	})
	latest := candidates[0]
	mbid := strings.TrimPrefix(latest.Identifier, playlistPrefix)
	if !mbidPattern.MatchString(mbid) {
		return nil, fmt.Errorf("weekly exploration for %s: bad playlist identifier %q", user, latest.Identifier)
	}

	var doc jspfDoc
	if err := c.get(ctx, "/1/playlist/"+mbid, nil, &doc); err != nil {
		return nil, fmt.Errorf("playlist %s: %w", mbid, err)
	}
	pl := &Playlist{Title: doc.Playlist.Title, MBID: mbid, Date: parseTime(doc.Playlist.Date)}
	for i := range doc.Playlist.Track {
		pl.Tracks = append(pl.Tracks, doc.Playlist.Track[i].toTrack())
	}
	return pl, nil
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// Listen is one listen, reduced to what the inbox needs.
type Listen struct {
	ListenedAt  time.Time
	Artist      string
	Track       string
	Album       string
	ReleaseMBID string
	CoverURL    string
}

type apiListen struct {
	ListenedAt    int64 `json:"listened_at"`
	TrackMetadata struct {
		ArtistName     string `json:"artist_name"`
		TrackName      string `json:"track_name"`
		ReleaseName    string `json:"release_name"`
		AdditionalInfo struct {
			ReleaseMBID string `json:"release_mbid"`
		} `json:"additional_info"`
		MBIDMapping *struct {
			ReleaseMBID    string `json:"release_mbid"`
			CAAID          int64  `json:"caa_id"`
			CAAReleaseMBID string `json:"caa_release_mbid"`
		} `json:"mbid_mapping"`
	} `json:"track_metadata"`
}

func (l *apiListen) toListen() Listen {
	tm := l.TrackMetadata
	out := Listen{
		ListenedAt: time.Unix(l.ListenedAt, 0).UTC(),
		Artist:     tm.ArtistName,
		Track:      tm.TrackName,
		Album:      tm.ReleaseName,
	}
	// The server's mapping beats what the scrobbler claimed.
	mbid := tm.AdditionalInfo.ReleaseMBID
	if m := tm.MBIDMapping; m != nil {
		if m.ReleaseMBID != "" {
			mbid = m.ReleaseMBID
		}
		out.CoverURL = CoverURL(m.CAAReleaseMBID, m.CAAID)
	}
	if mbidPattern.MatchString(mbid) {
		out.ReleaseMBID = mbid
	}
	return out
}

// Listens returns the user's listens after since, newest first.
//
// GET /1/user/{user}/listens returns listens in descending order of
// listened_at ({"payload": {"count", "listens": [...], "user_id"}}). It
// takes min_ts or max_ts but not both, so this pages back from now with
// max_ts until it passes since, at most maxListenPages pages.
func (c *Client) Listens(ctx context.Context, user string, since time.Time) ([]Listen, error) {
	var out []Listen
	maxTS := int64(0)
	for page := 0; page < maxListenPages; page++ {
		q := url.Values{}
		q.Set("count", strconv.Itoa(listensPerPage))
		// The first page is the newest listens. min_ts is not used: with it
		// alone the server may answer the listens just after since rather
		// than the newest ones, so paging back with max_ts is the
		// unambiguous way to cover the window.
		if maxTS > 0 {
			q.Set("max_ts", strconv.FormatInt(maxTS, 10))
		}
		var resp struct {
			Payload struct {
				Listens []apiListen `json:"listens"`
			} `json:"payload"`
		}
		if err := c.get(ctx, "/1/user/"+url.PathEscape(user)+"/listens", q, &resp); err != nil {
			return nil, fmt.Errorf("listens for %s: %w", user, err)
		}
		listens := resp.Payload.Listens
		if len(listens) == 0 {
			break
		}
		done := false
		for i := range listens {
			if listens[i].ListenedAt <= since.Unix() {
				done = true
				break
			}
			out = append(out, listens[i].toListen())
		}
		oldest := listens[len(listens)-1].ListenedAt
		if done || len(listens) < listensPerPage || (maxTS > 0 && oldest >= maxTS) {
			break
		}
		maxTS = oldest
	}
	return out, nil
}
