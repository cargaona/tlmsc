package config

import (
	"os"
	"testing"
	"time"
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

func TestSlskdTimeout(t *testing.T) {
	cases := map[string]time.Duration{"": 20 * time.Minute, "5m": 5 * time.Minute, "90s": 90 * time.Second, "soon": 20 * time.Minute, "-1m": 20 * time.Minute}
	for raw, want := range cases {
		t.Setenv("SLSKD_TIMEOUT", raw)
		if got := LoadFromEnv().SlskdTimeout; got != want {
			t.Errorf("SLSKD_TIMEOUT=%q: got %s, want %s", raw, got, want)
		}
	}
}
