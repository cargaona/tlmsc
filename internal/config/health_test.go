package config

import "testing"

func TestDeezerARLFromEnv(t *testing.T) {
	t.Setenv("DEEZER_ARL", "arl")
	if got := LoadFromEnv().DeezerARL; got != "arl" {
		t.Errorf("DeezerARL = %q", got)
	}
}
