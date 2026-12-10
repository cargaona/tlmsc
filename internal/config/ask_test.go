package config

import "testing"

func TestAskConfig(t *testing.T) {
	t.Setenv("MERIDIAN_URL", "")
	t.Setenv("MERIDIAN_API_KEY", "k")
	t.Setenv("ASK_MODEL", "")
	t.Setenv("ASK_MAX_TOKENS", "")
	cfg := LoadFromEnv()
	if cfg.AskEnabled() {
		t.Error("enabled without a URL")
	}
	if cfg.AskModel != "claude-haiku-4-5" || cfg.AskMaxTokens != 1024 {
		t.Errorf("defaults: model %q, max tokens %d", cfg.AskModel, cfg.AskMaxTokens)
	}

	t.Setenv("MERIDIAN_URL", "http://meridian:3456")
	t.Setenv("MERIDIAN_API_KEY", "")
	if LoadFromEnv().AskEnabled() {
		t.Error("enabled without a key")
	}

	t.Setenv("MERIDIAN_API_KEY", " k ")
	t.Setenv("ASK_MODEL", "claude-sonnet-4-6")
	t.Setenv("ASK_MAX_TOKENS", "2048")
	cfg = LoadFromEnv()
	if !cfg.AskEnabled() || cfg.MeridianAPIKey != "k" || cfg.AskModel != "claude-sonnet-4-6" || cfg.AskMaxTokens != 2048 {
		t.Errorf("configured: %+v", cfg)
	}
	for _, bad := range []string{"0", "-5", "lots"} {
		t.Setenv("ASK_MAX_TOKENS", bad)
		if n := LoadFromEnv().AskMaxTokens; n != 1024 {
			t.Errorf("ASK_MAX_TOKENS=%q gave %d, want the default", bad, n)
		}
	}
}
