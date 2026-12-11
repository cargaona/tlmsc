package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// defaultSlskdTimeout bounds one Soulseek transfer before Deezer takes over.
const defaultSlskdTimeout = 20 * time.Minute

// defaultSlskdSearchWait bounds one Soulseek search; a search still running
// then is stopped and its responses read as they are.
const defaultSlskdSearchWait = 60 * time.Second

type Config struct {
	// TelegramToken is optional: without it the bot does not run, and the
	// service is the JSON API alone.
	TelegramToken string
	AllowedIDs    string
	StagingPath   string
	BeetsDir      string
	Sources       []string
	DebugMode     bool
	// QobuzConfigured is true when QOBUZ_EMAIL and QOBUZ_PASSWORD are both
	// set (the entrypoint only writes Qobuz credentials then). Without it a
	// failed download never falls back to Qobuz.
	QobuzConfigured bool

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

	// Soulseek through slskd is tried before Deezer; it is off unless URL,
	// API key and downloads path are all set. SlskdDownloadsPath is slskd's
	// downloads directory as this process sees it, SlskdTimeout bounds
	// one album's transfer and SlskdSearchWait one search.
	SlskdURL           string
	SlskdAPIKey        string
	SlskdDownloadsPath string
	SlskdTimeout       time.Duration
	SlskdSearchWait    time.Duration

	// ListenBrainz feeds the inbox; it is off when ListenBrainzUser is
	// empty. The token is optional (everything read is public) and secret.
	ListenBrainzUser   string
	ListenBrainzToken  string
	ListenBrainzFollow []string
	// ListenBrainzAutoPerDay caps fresh releases requested without asking,
	// per rolling 24 hours; 0 turns that off.
	ListenBrainzAutoPerDay int

	// Web Push is on only when all three VAPID settings are set. Keys are
	// base64url raw P-256 (see `bot -gen-vapid`); the subject is a
	// mailto: or https: URL push services can reach the operator at.
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	VAPIDSubject    string

	// DeezerARL is the arl cookie rip logs in to Deezer with (the
	// entrypoint writes it into streamrip's config); the source-health
	// check reads it too. Secret: never log it.
	DeezerARL string

	// Ask chats with a model through Meridian (an Anthropic-Messages
	// compatible proxy); it is off unless URL and API key are both set.
	MeridianURL    string
	MeridianAPIKey string
	AskModel       string
	AskMaxTokens   int
}

// defaultAskMaxTokens bounds one Ask reply.
const defaultAskMaxTokens = 1024

// AskEnabled reports whether Meridian is configured for Ask.
func (c *Config) AskEnabled() bool {
	return c.MeridianURL != "" && c.MeridianAPIKey != ""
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

		QobuzConfigured: getEnv("QOBUZ_EMAIL", "") != "" && getEnv("QOBUZ_PASSWORD", "") != "",

		DBPath:     getEnv("CRATE_DB_PATH", "/data/crate/crate.db"),
		Addr:       getEnv("CRATE_ADDR", ":8080"),
		CrateToken: getEnv("CRATE_TOKEN", ""),

		NavidromeURL:      getEnv("NAVIDROME_URL", ""),
		NavidromeUser:     getEnv("NAVIDROME_USER", ""),
		NavidromePassword: getEnv("NAVIDROME_PASSWORD", ""),

		SlskdURL:           getEnv("SLSKD_URL", ""),
		SlskdAPIKey:        getEnv("SLSKD_API_KEY", ""),
		SlskdDownloadsPath: getEnv("SLSKD_DOWNLOADS_PATH", ""),
		SlskdTimeout:       duration("SLSKD_TIMEOUT", defaultSlskdTimeout),
		SlskdSearchWait:    duration("SLSKD_SEARCH_WAIT", defaultSlskdSearchWait),

		ListenBrainzUser:       strings.TrimSpace(getEnv("LISTENBRAINZ_USER", "")),
		ListenBrainzToken:      getEnv("LISTENBRAINZ_TOKEN", ""),
		ListenBrainzFollow:     sources(getEnv("LISTENBRAINZ_FOLLOW", "contre95")),
		ListenBrainzAutoPerDay: nonNegativeInt(getEnv("LISTENBRAINZ_AUTO_PER_DAY", "5"), 5),

		VAPIDPublicKey:  strings.TrimSpace(getEnv("VAPID_PUBLIC_KEY", "")),
		VAPIDPrivateKey: strings.TrimSpace(getEnv("VAPID_PRIVATE_KEY", "")),
		VAPIDSubject:    strings.TrimSpace(getEnv("VAPID_SUBJECT", "")),
		DeezerARL:       getEnv("DEEZER_ARL", ""),

		MeridianURL:    strings.TrimSpace(getEnv("MERIDIAN_URL", "")),
		MeridianAPIKey: strings.TrimSpace(getEnv("MERIDIAN_API_KEY", "")),
		AskModel:       strings.TrimSpace(getEnv("ASK_MODEL", "claude-haiku-4-5")),
		AskMaxTokens:   nonNegativeInt(getEnv("ASK_MAX_TOKENS", ""), defaultAskMaxTokens),
	}
	if cfg.AskModel == "" {
		cfg.AskModel = "claude-haiku-4-5"
	}
	if cfg.AskMaxTokens == 0 {
		cfg.AskMaxTokens = defaultAskMaxTokens
	}

	return cfg
}

func getEnv(key, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultValue
}

// duration reads a Go duration ("20m", "1h30m"), falling back to def when
// the variable is unset or not a positive duration.
func duration(key string, def time.Duration) time.Duration {
	raw := getEnv(key, "")
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		fmt.Printf("[config] %s=%q is not a positive duration, using %s\n", key, raw, def)
		return def
	}
	return d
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

// nonNegativeInt parses raw, falling back to def when it is not a
// non-negative integer.
func nonNegativeInt(raw string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return def
	}
	return n
}
