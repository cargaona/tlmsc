// Package match decides whether two artist and album names are the same
// album: case, diacritics and punctuation folded, featured artists dropped,
// and edition qualifiers like "(Deluxe Edition)" or "(24 bits)" tolerated.
// It is pure and has no dependencies beyond the standard library, so every
// adapter (the library check, the inbox, Deezer matching) shares one rule.
package match

import (
	"regexp"
	"strings"
	"unicode"
)

// Kind is how well two albums matched.
type Kind string

const (
	// None means the albums differ.
	None Kind = "none"
	// Edition means they match once edition qualifiers are dropped from
	// both titles: "Perfecth" and "Perfecth (24 bits)".
	Edition Kind = "edition"
	// Exact means the normalized names are equal.
	Exact Kind = "exact"
)

// Found reports whether k is a match of any kind.
func (k Kind) Found() bool {
	return k == Exact || k == Edition
}

// Fold lowercases s and keeps only letters and digits, so "AC/DC" and
// "ac dc" compare equal. It does not fold diacritics: it is the stable key
// stored in the inbox table and used for streamrip folder names, and must
// not change under existing data. Compare names with NormalizeTitle or
// NormalizeArtist instead.
func Fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeTitle folds case, diacritics and punctuation: "…Like Clockwork"
// and "...like clockwork" are equal, and so are "Björk" and "Bjork".
func NormalizeTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if f, ok := diacritics[r]; ok {
			b.WriteString(f)
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeArtist is NormalizeTitle with featured artists dropped, so
// "Artist feat. X" and "Artist" are equal.
func NormalizeArtist(s string) string {
	return NormalizeTitle(StripFeaturing(s))
}

// featuring matches a trailing " feat. X", " ft. X" or " featuring X",
// bracketed or not.
var featuring = regexp.MustCompile(`(?i)\s+[(\[]?\s*(?:feat\.?|ft\.|featuring)\s.*$`)

// StripFeaturing drops a trailing featured-artist credit: "Artist feat. X"
// and "Artist (ft. X)" become "Artist".
func StripFeaturing(s string) string {
	if out := strings.TrimSpace(featuring.ReplaceAllString(s, "")); out != "" {
		return out
	}
	return strings.TrimSpace(s)
}

// creditSeparators split an artist credit into its artists.
var creditSeparators = []string{" & ", ", ", " feat. ", " feat ", " ft. ", " featuring ", " with ", " x ", " and ", " + ", " / "}

// FirstArtist is the first artist of a credit, lowercased: "A & B", "A, B"
// and "A feat. B" all give "a".
func FirstArtist(s string) string {
	first := strings.ToLower(s)
	for _, sep := range creditSeparators {
		if i := strings.Index(first, sep); i > 0 {
			first = first[:i]
		}
	}
	return strings.TrimSpace(first)
}

// ArtistsMatch reports whether two artist credits name the same artist:
// equal once normalized, or one side's first credited artist is the other
// side ("A & B" matches "A").
func ArtistsMatch(a, b string) bool {
	na, nb := NormalizeArtist(a), NormalizeArtist(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	return NormalizeTitle(FirstArtist(a)) == nb || na == NormalizeTitle(FirstArtist(b))
}

// trailingBracket matches one trailing "(…)" or "[…]" qualifier.
var trailingBracket = regexp.MustCompile(`\s*(?:\([^()]*\)|\[[^\[\]]*\])\s*$`)

// trailingDash matches a trailing " - 2011 Remaster", " - Deluxe Edition"
// style suffix: a dash and words that name an edition.
var trailingDash = regexp.MustCompile(`(?i)\s+[-–—]\s+[^-–—]*\b(?:remaster\w*|deluxe|edition|expanded|anniversary|reissue|bonus|version|mono|stereo)\b[^-–—]*$`)

// StripQualifiers drops trailing edition qualifiers from a title, as many
// as there are: "Rated R (Deluxe Edition) [Remastered]" and
// "Rated R - 2011 Remaster" become "Rated R". A title that is nothing but
// qualifiers is returned as it is.
func StripQualifiers(title string) string {
	s := strings.TrimSpace(title)
	for {
		t := trailingDash.ReplaceAllString(trailingBracket.ReplaceAllString(s, ""), "")
		t = strings.TrimSpace(t)
		if t == s {
			break
		}
		s = t
	}
	if s == "" {
		return strings.TrimSpace(title)
	}
	return s
}

// Titles compares two album titles: Exact when they are equal once
// normalized, Edition when they are equal once qualifiers are stripped
// from both, None otherwise (and always None for an empty title).
func Titles(a, b string) Kind {
	na, nb := NormalizeTitle(a), NormalizeTitle(b)
	if na == "" || nb == "" {
		return None
	}
	if na == nb {
		return Exact
	}
	if NormalizeTitle(StripQualifiers(a)) == NormalizeTitle(StripQualifiers(b)) {
		return Edition
	}
	return None
}

// Album compares two albums: None unless the artists match, else how the
// titles match.
func Album(artistA, titleA, artistB, titleB string) Kind {
	if !ArtistsMatch(artistA, artistB) {
		return None
	}
	return Titles(titleA, titleB)
}

// diacritics maps lowercase accented Latin letters to their plain form.
var diacritics = func() map[rune]string {
	groups := map[string]string{
		"a":  "àáâãäåāăą",
		"c":  "çćĉċč",
		"d":  "ďđð",
		"e":  "èéêëēĕėęě",
		"g":  "ĝğġģ",
		"h":  "ĥħ",
		"i":  "ìíîïĩīĭį",
		"j":  "ĵ",
		"k":  "ķ",
		"l":  "ĺļľŀł",
		"n":  "ñńņň",
		"o":  "òóôõöøōŏő",
		"r":  "ŕŗř",
		"s":  "śŝşšș",
		"t":  "ţťŧț",
		"u":  "ùúûüũūŭůűų",
		"w":  "ŵ",
		"y":  "ýÿŷ",
		"z":  "źżž",
		"ss": "ß",
		"ae": "æ",
		"oe": "œ",
		"th": "þ",
	}
	m := make(map[rune]string)
	for plain, accented := range groups {
		for _, r := range accented {
			m[r] = plain
		}
	}
	return m
}()
