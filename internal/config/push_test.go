package config

import "testing"

func TestPushEnabledNeedsAllThree(t *testing.T) {
	t.Setenv("VAPID_PUBLIC_KEY", " pub ")
	t.Setenv("VAPID_PRIVATE_KEY", "priv")
	t.Setenv("VAPID_SUBJECT", "")
	cfg := LoadFromEnv()
	if cfg.PushEnabled() {
		t.Error("enabled without a subject")
	}
	if cfg.VAPIDPublicKey != "pub" {
		t.Errorf("public key not trimmed: %q", cfg.VAPIDPublicKey)
	}
	t.Setenv("VAPID_SUBJECT", "mailto:me@example.com")
	if !LoadFromEnv().PushEnabled() {
		t.Error("disabled with all three set")
	}
}
