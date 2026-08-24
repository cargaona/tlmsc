package config

import "testing"

func TestSources(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"deezer", 1},
		{"deezer,qobuz", 2},
		{" deezer , qobuz ", 2},
		// A trailing comma is what a hand-edited env var looks like; it must not
		// produce an empty source name that streamrip would then be asked to search.
		{"deezer,", 1},
		{"", 0},
	}
	for _, c := range cases {
		if got := sources(c.raw); len(got) != c.want {
			t.Errorf("sources(%q) = %v, want %d entries", c.raw, got, c.want)
		}
	}
	if got := sources(" deezer , qobuz ")[0]; got != "deezer" {
		t.Errorf("whitespace not trimmed: %q", got)
	}
}
