package config

import "testing"

func TestHealthFromEnv(t *testing.T) {
	t.Setenv("DEEZER_ARL", "arl")
	t.Setenv("SLSKD_URL", "http://slskd:5030")
	t.Setenv("SLSKD_API_KEY", "key")
	h := LoadFromEnv().Health
	if h.DeezerARL != "arl" || h.SlskdURL != "http://slskd:5030" || h.SlskdAPIKey != "key" {
		t.Errorf("Health = %+v", h)
	}
}
