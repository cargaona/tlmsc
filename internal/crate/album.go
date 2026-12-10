package crate

import "fmt"

// Album looks one album up by id and returns it as a search would, so a
// pasted album link can go straight to its card. It is remembered like a
// search result, so a Request for it keeps the artist, title and cover.
func (s *Service) Album(source, albumID string) (Candidate, error) {
	if err := CheckRequest(source, albumID); err != nil {
		return Candidate{}, err
	}
	info := s.deps.Lookup(albumID, source, "", "")
	if info.Title == "" {
		return Candidate{}, fmt.Errorf("album %s not found on %s", albumID, source)
	}
	c := Candidate{
		Source:     source,
		AlbumID:    albumID,
		Artist:     info.Artist,
		Title:      info.Title,
		Year:       info.Year,
		TrackCount: info.TrackCount,
		CoverURL:   info.CoverURL,
	}
	c.setLibrary(s.libraryMatch(info.Artist, info.Title))

	s.mu.Lock()
	s.seen[seenKey(source, albumID)] = c
	s.mu.Unlock()
	return c, nil
}
