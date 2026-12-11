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

func TestSlskdSearchWait(t *testing.T) {
	cases := map[string]time.Duration{"": time.Minute, "90s": 90 * time.Second, "2m": 2 * time.Minute, "soon": time.Minute, "0s": time.Minute}
	for raw, want := range cases {
		t.Setenv("SLSKD_SEARCH_WAIT", raw)
		if got := LoadFromEnv().SlskdSearchWait; got != want {
			t.Errorf("SLSKD_SEARCH_WAIT=%q: got %s, want %s", raw, got, want)
		}
	}
}

func TestListenBrainzConfig(t *testing.T) {
	for _, k := range []string{"LISTENBRAINZ_USER", "LISTENBRAINZ_TOKEN", "LISTENBRAINZ_FOLLOW", "LISTENBRAINZ_AUTO_PER_DAY"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	cfg := LoadFromEnv()
	if cfg.ListenBrainzUser != "" || cfg.ListenBrainzToken != "" || cfg.ListenBrainzAutoPerDay != 5 ||
		len(cfg.ListenBrainzFollow) != 1 || cfg.ListenBrainzFollow[0] != "contre95" {
		t.Errorf("defaults = %+v", cfg)
	}

	t.Setenv("LISTENBRAINZ_USER", " charlie ")
	t.Setenv("LISTENBRAINZ_FOLLOW", "contre95, someone ,")
	t.Setenv("LISTENBRAINZ_AUTO_PER_DAY", "0")
	cfg = LoadFromEnv()
	if cfg.ListenBrainzUser != "charlie" || len(cfg.ListenBrainzFollow) != 2 || cfg.ListenBrainzAutoPerDay != 0 {
		t.Errorf("set = %+v", cfg)
	}

	for raw, want := range map[string]int{"3": 3, "-1": 5, "lots": 5} {
		t.Setenv("LISTENBRAINZ_AUTO_PER_DAY", raw)
		if got := LoadFromEnv().ListenBrainzAutoPerDay; got != want {
			t.Errorf("LISTENBRAINZ_AUTO_PER_DAY=%q gives %d, want %d", raw, got, want)
		}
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
