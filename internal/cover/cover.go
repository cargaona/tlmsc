package cover

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

var httpClient = &http.Client{Timeout: 5 * time.Second}

// deezerAlbum represents the relevant fields from Deezer's album API
type deezerAlbum struct {
	CoverBig    string `json:"cover_big"`
	Title       string `json:"title"`
	NbTracks    int    `json:"nb_tracks"`
	ReleaseDate string `json:"release_date"`
	Artist      struct {
		Name string `json:"name"`
	} `json:"artist"`
}

// Info is what Deezer knows about an album. Zero fields are unknown.
type Info struct {
	CoverURL   string
	Artist     string
	Title      string
	Year       int
	TrackCount int
}

// deezerSearchResponse represents the Deezer search API response
type deezerSearchResponse struct {
	Data []deezerAlbum `json:"data"`
}

// FetchCoverURL returns a cover art URL for the given album.
// For deezer source, it uses the album ID directly.
// For other sources, it falls back to searching Deezer by artist + title.
// Returns empty string if no cover is found.
func FetchCoverURL(albumID string, source string, artist string, title string) string {
	return Lookup(albumID, source, artist, title).CoverURL
}

// Lookup returns what Deezer knows about an album. For deezer albums it reads
// the album itself (cover, artist, title, year, track count); otherwise, or if
// that has no cover, it falls back to a cover found by artist + title.
// Failures yield zero fields.
func Lookup(albumID string, source string, artist string, title string) Info {
	var info Info
	if source == "deezer" {
		info = fetchDeezerAlbum(albumID)
	}
	if info.CoverURL == "" {
		info.CoverURL = searchDeezerCover(artist, title)
	}
	return info
}

// fetchDeezerAlbum fetches an album directly from Deezer's album API
func fetchDeezerAlbum(albumID string) Info {
	resp, err := httpClient.Get(fmt.Sprintf("https://api.deezer.com/album/%s", url.PathEscape(albumID)))
	if err != nil {
		return Info{}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Info{}
	}

	var album deezerAlbum
	if err := json.NewDecoder(resp.Body).Decode(&album); err != nil {
		return Info{}
	}

	info := Info{
		CoverURL:   album.CoverBig,
		Artist:     album.Artist.Name,
		Title:      album.Title,
		TrackCount: album.NbTracks,
	}
	if len(album.ReleaseDate) >= 4 {
		info.Year, _ = strconv.Atoi(album.ReleaseDate[:4])
	}
	return info
}

// searchDeezerCover searches Deezer for an album and returns the first cover
func searchDeezerCover(artist string, title string) string {
	query := url.QueryEscape(fmt.Sprintf("%s %s", artist, title))
	resp, err := httpClient.Get(fmt.Sprintf("https://api.deezer.com/search/album?q=%s&limit=1", query))
	if err != nil {
		return ""
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return ""
	}

	var result deezerSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return ""
	}

	if len(result.Data) > 0 && result.Data[0].CoverBig != "" {
		return result.Data[0].CoverBig
	}

	return ""
}
