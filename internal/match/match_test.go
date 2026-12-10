package match

import "testing"

func TestTitles(t *testing.T) {
	cases := []struct {
		a, b string
		want Kind
	}{
		{"Perfecth", "Perfecth (24 bits)", Edition},
		{"Rated R", "Rated R (Deluxe Edition)", Edition},
		{"Rated R", "Rated R (Deluxe Edition) [Remastered]", Edition},
		{"Rated R - 2011 Remaster", "Rated R", Edition},
		{"Rated R (Deluxe)", "Rated R [Remastered]", Edition},
		{"Songs for the Deaf", "Songs For The Deaf", Exact},
		{"...Like Clockwork", "…Like Clockwork", Exact},
		{"Homogenic", "Homogénic", Exact},
		{"Perfecth (24 bits)", "Perfecth (24 bits)", Exact},
		{"Villains", "Villains of the Wild", None},
		{"Rumours", "Tusk", None},
		{"", "", None},
		{"Rumours", "", None},
		{"Songs - Live", "Songs", None},
	}
	for _, c := range cases {
		if got := Titles(c.a, c.b); got != c.want {
			t.Errorf("Titles(%q, %q) = %s, want %s", c.a, c.b, got, c.want)
		}
		if got := Titles(c.b, c.a); got != c.want {
			t.Errorf("Titles(%q, %q) = %s, want %s", c.b, c.a, got, c.want)
		}
	}
}

func TestStripQualifiers(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Perfecth (24 bits)", "Perfecth"},
		{"Rated R (Deluxe Edition) [Remastered]", "Rated R"},
		{"Rated R - Deluxe Edition", "Rated R"},
		{"Rated R - 2011 Remaster", "Rated R"},
		{"Rated R – Remastered (2011)", "Rated R"},
		{"(What's the Story) Morning Glory?", "(What's the Story) Morning Glory?"},
		{"Villains", "Villains"},
		{"Songs - Live", "Songs - Live"},
		{"[Untitled]", "[Untitled]"},
		{"  Rumours  ", "Rumours"},
	}
	for _, c := range cases {
		if got := StripQualifiers(c.in); got != c.want {
			t.Errorf("StripQualifiers(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalize(t *testing.T) {
	cases := []struct {
		fn       func(string) string
		name     string
		in, want string
	}{
		{NormalizeTitle, "title", "AC/DC", "acdc"},
		{NormalizeTitle, "title", "…Like Clockwork", "likeclockwork"},
		{NormalizeTitle, "title", "Sigur Rós", "sigurros"},
		{NormalizeTitle, "title", "Motörhead", "motorhead"},
		{NormalizeTitle, "title", "Straße", "strasse"},
		{NormalizeTitle, "title", "Björk", "bjork"},
		{NormalizeTitle, "title", "Björk", "bjork"}, // decomposed
		{NormalizeArtist, "artist", "Artist feat. X", "artist"},
		{NormalizeArtist, "artist", "Artist ft. X & Y", "artist"},
		{NormalizeArtist, "artist", "Artist Featuring X", "artist"},
		{NormalizeArtist, "artist", "Artist (feat. X)", "artist"},
		{NormalizeArtist, "artist", "Queens Of The Stone Age", "queensofthestoneage"},
		{Fold, "fold", "Björk!", "björk"},
	}
	for _, c := range cases {
		if got := c.fn(c.in); got != c.want {
			t.Errorf("%s(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestArtistsMatch(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"Queens Of The Stone Age", "Queens of the Stone Age", true},
		{"Artist feat. X", "Artist", true},
		{"Artist", "Artist ft. X", true},
		{"A & B", "A", true},
		{"A", "A, B", true},
		{"Fleetwood Mac & Friends", "Fleetwood Mac", true},
		{"Sigur Rós", "Sigur Ros", true},
		{"AC/DC", "ACDC", true},
		{"A & B", "B", false},
		{"Fleetwood Mac", "Other", false},
		{"", "", false},
		{"Artist", "", false},
	}
	for _, c := range cases {
		if got := ArtistsMatch(c.a, c.b); got != c.want {
			t.Errorf("ArtistsMatch(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestAlbum(t *testing.T) {
	cases := []struct {
		artistA, titleA, artistB, titleB string
		want                             Kind
	}{
		{"Queens Of The Stone Age", "Perfecth", "Queens of the Stone Age", "Perfecth (24 bits)", Edition},
		{"Queens Of The Stone Age", "Songs for the Deaf", "Queens of the Stone Age", "Songs For The Deaf", Exact},
		{"Someone Else", "Songs for the Deaf", "Queens of the Stone Age", "Songs For The Deaf", None},
		{"Queens of the Stone Age", "Villains", "Queens of the Stone Age", "Villains of the Wild", None},
	}
	for _, c := range cases {
		if got := Album(c.artistA, c.titleA, c.artistB, c.titleB); got != c.want {
			t.Errorf("Album(%q, %q, %q, %q) = %s, want %s", c.artistA, c.titleA, c.artistB, c.titleB, got, c.want)
		}
	}
	if !Exact.Found() || !Edition.Found() || None.Found() {
		t.Error("Found is wrong")
	}
}
