package config

import (
	"os"
	"testing"
)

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

func TestLoadFromEnvDefaults(t *testing.T) {
	for _, k := range []string{"TELEGRAM_BOT_TOKEN", "CRATE_DB_PATH", "CRATE_ADDR", "CRATE_TOKEN", "NAVIDROME_URL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	cfg := LoadFromEnv()
	if cfg.TelegramToken != "" || cfg.DBPath != "/data/crate/crate.db" || cfg.Addr != ":8080" || cfg.CrateToken != "" || cfg.NavidromeURL != "" {
		t.Errorf("defaults = %+v", cfg)
	}
}

func TestQobuzConfigured(t *testing.T) {
	for _, c := range []struct {
		email, password string
		want            bool
	}{
		{"", "", false},
		{"a@b.c", "", false},
		{"", "secret", false},
		{"a@b.c", "secret", true},
	} {
		t.Setenv("QOBUZ_EMAIL", c.email)
		t.Setenv("QOBUZ_PASSWORD", c.password)
		if got := LoadFromEnv().QobuzConfigured; got != c.want {
			t.Errorf("email %q password %q: QobuzConfigured = %v, want %v", c.email, c.password, got, c.want)
		}
	}
}
