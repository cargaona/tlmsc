package listenbrainz

import (
	"sort"
	"strings"

	"tlmsc/internal/match"
)

// Album is tracks or listens rolled up to the album they come from.
type Album struct {
	Artist   string
	Title    string
	MBID     string
	CoverURL string
	// Count is how many tracks (or listens) fell into the album.
	Count int
}

// rollup groups items into albums: by release MBID when there is one, else
// by normalized artist and album name. An item with an MBID and an item
// without one that share artist and name land in the same album.
type rollup struct {
	albums []*Album
	byKey  map[string]*Album
}

func newRollup() *rollup {
	return &rollup{byKey: map[string]*Album{}}
}

func (r *rollup) add(artist, title, mbid, cover string) {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(artist) == "" {
		return
	}
	nameKey := "name:" + match.NormalizeTitle(artist) + "\x00" + match.NormalizeTitle(title)
	mbidKey := ""
	if mbid != "" {
		mbidKey = "mbid:" + strings.ToLower(mbid)
	}

	a := r.byKey[nameKey]
	if mbidKey != "" && r.byKey[mbidKey] != nil {
		a = r.byKey[mbidKey]
	}
	if a == nil {
		a = &Album{Artist: artist, Title: title}
		r.albums = append(r.albums, a)
	}
	a.Count++
	if a.MBID == "" {
		a.MBID = mbid
	}
	if a.CoverURL == "" {
		a.CoverURL = cover
	}
	r.byKey[nameKey] = a
	if mbidKey != "" {
		r.byKey[mbidKey] = a
	}
}

// result returns the albums with at least min items, most items first and
// otherwise in the order they were first seen.
func (r *rollup) result(min int) []Album {
	out := []Album{}
	for _, a := range r.albums {
		if a.Count >= min {
			out = append(out, *a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

// AlbumsFromTracks rolls playlist tracks up to their albums. Tracks with no
// album name are dropped.
func AlbumsFromTracks(tracks []Track) []Album {
	r := newRollup()
	for _, t := range tracks {
		r.add(t.Artist, t.Album, t.ReleaseMBID, t.CoverURL)
	}
	return r.result(1)
}

// AlbumsFromListens rolls listens up to their albums and keeps those with
// at least minListens listens.
func AlbumsFromListens(listens []Listen, minListens int) []Album {
	r := newRollup()
	for _, l := range listens {
		r.add(l.Artist, l.Album, l.ReleaseMBID, l.CoverURL)
	}
	return r.result(minListens)
}
