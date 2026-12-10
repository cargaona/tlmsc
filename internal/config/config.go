package config

import (
	"os"
	"strings"
)

type Config struct {
	// TelegramToken is optional: without it the bot does not run, and the
	// service is the JSON API alone.
	TelegramToken string
	AllowedIDs    string
	StagingPath   string
	BeetsDir      string
	Sources       []string
	DebugMode     bool

	// DBPath is the SQLite file holding the job queue and history.
	DBPath string
	// Addr is where the HTTP API listens.
	Addr string
	// CrateToken, when set, is the bearer token /api/* requires.
	CrateToken string

	// Navidrome is used for the in-library check and the post-import
	// rescan; it is off unless URL, user and password are all set.
	NavidromeURL      string
	NavidromeUser     string
	NavidromePassword string

	// Web Push is on only when all three VAPID settings are set. Keys are
	// base64url raw P-256 (see `bot -gen-vapid`); the subject is a
	// mailto: or https: URL push services can reach the operator at.
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	VAPIDSubject    string
}

// PushEnabled reports whether every VAPID setting is present.
func (c *Config) PushEnabled() bool {
	return c.VAPIDPublicKey != "" && c.VAPIDPrivateKey != "" && c.VAPIDSubject != ""
}

func LoadFromEnv() *Config {
	cfg := &Config{
		TelegramToken: getEnv("TELEGRAM_BOT_TOKEN", ""),
		AllowedIDs:    getEnv("TELEGRAM_ALLOWED_IDS", ""),
		StagingPath:   getEnv("STAGING_PATH", "/data/staging"),
		BeetsDir:      getEnv("BEETSDIR", "/config/beets"),
		Sources:       sources(getEnv("MUSIC_SOURCES", "deezer")),
		DebugMode:     getEnv("DEBUG", "false") == "true",

		DBPath:     getEnv("CRATE_DB_PATH", "/data/crate/crate.db"),
		Addr:       getEnv("CRATE_ADDR", ":8080"),
		CrateToken: getEnv("CRATE_TOKEN", ""),

		NavidromeURL:      getEnv("NAVIDROME_URL", ""),
		NavidromeUser:     getEnv("NAVIDROME_USER", ""),
		NavidromePassword: getEnv("NAVIDROME_PASSWORD", ""),

		VAPIDPublicKey:  strings.TrimSpace(getEnv("VAPID_PUBLIC_KEY", "")),
		VAPIDPrivateKey: strings.TrimSpace(getEnv("VAPID_PRIVATE_KEY", "")),
		VAPIDSubject:    strings.TrimSpace(getEnv("VAPID_SUBJECT", "")),
	}

	return cfg
}

func getEnv(key, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultValue
}

// sources parses the comma-separated search backends.
//
// This used to be a hardcoded []string{"qobuz", "deezer"} in the search handler
// while Config.Sources sat here unread — two lists, one of them a decoy, and the
// decoy was the one that looked authoritative. Qobuz was searched on every query
// with empty credentials, so it aborted at streamrip's interactive prompt every
// time and the only trace was a skipped source in the log.
//
// Default is deezer alone: adding a backend should be a deliberate act, because
// every one of them is searched on every query.
func sources(raw string) []string {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
