package crate

import (
	"testing"

	"tlmsc/internal/cover"
	"tlmsc/internal/match"
)

func TestAlbumByID(t *testing.T) {
	s, _ := newTestService(t, Deps{
		Sources: []string{"deezer"},
		Lookup: func(id, source, artist, title string) cover.Info {
			if id != "302127" {
				return cover.Info{}
			}
			return cover.Info{CoverURL: "http://cover/1", Artist: "Daft Punk", Title: "Discovery", Year: 2001, TrackCount: 14}
		},
		MatchAlbum: func(artist, album string) (match.Kind, error) { return match.Titles(album, "Discovery"), nil },
	})

	c, err := s.Album("deezer", "302127")
	if err != nil {
		t.Fatalf("Album: %v", err)
	}
	if c.Title != "Discovery" || c.Year != 2001 || c.TrackCount != 14 || !c.InLibrary || c.Source != "deezer" {
		t.Errorf("Album = %+v", c)
	}
	job, err := s.Request("deezer", "302127")
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if job.Artist != "Daft Punk" || job.CoverURL != "http://cover/1" {
		t.Errorf("job did not keep the looked-up album: %+v", job)
	}

	if _, err := s.Album("deezer", "999"); err == nil {
		t.Error("unknown album: want an error")
	}
	if _, err := s.Album("deezer", "-rf"); err == nil {
		t.Error("flag-like id: want an error")
	}
}
