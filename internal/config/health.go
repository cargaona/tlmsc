package config

// Health is what the source-health checks need beyond the Navidrome
// settings. It lives apart from the rest so that the Soulseek settings,
// which the slskd download source reads too, stay in one obvious place.
type Health struct {
	// DeezerARL is the arl cookie rip logs in to Deezer with (the
	// entrypoint writes it into streamrip's config). Secret: never log it.
	DeezerARL string
	// SlskdURL and SlskdAPIKey reach slskd's API; the check is off unless
	// both are set. The key is secret.
	SlskdURL    string
	SlskdAPIKey string
}

// loadHealth reads the health checks' settings from the environment.
func loadHealth() Health {
	return Health{
		DeezerARL:   getEnv("DEEZER_ARL", ""),
		SlskdURL:    getEnv("SLSKD_URL", ""),
		SlskdAPIKey: getEnv("SLSKD_API_KEY", ""),
	}
}
