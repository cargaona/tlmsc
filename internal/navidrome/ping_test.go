package navidrome

import (
	"strings"
	"sync/atomic"
	"testing"
)

func TestPing(t *testing.T) {
	srv, _ := fakeNavidrome(t, "secret", map[string]string{"ping": `{"subsonic-response":{"status":"ok","version":"1.16.1"}}`})
	rejected, err := NewClient(srv.URL, "crate", "secret").Ping()
	if rejected || err != nil {
		t.Fatalf("Ping = %v, %v", rejected, err)
	}
}

func TestPingRejectedLoginPauses(t *testing.T) {
	srv, calls := fakeNavidrome(t, "secret", map[string]string{
		"ping": `{"subsonic-response":{"status":"failed","error":{"code":40,"message":"Wrong username or password"}}}`,
	})
	c := NewClient(srv.URL, "crate", "secret")
	if rejected, err := c.Ping(); !rejected || err == nil {
		t.Fatalf("Ping = %v, %v; want rejected", rejected, err)
	}
	// Paused: reported as rejected without another call.
	if rejected, _ := c.Ping(); !rejected {
		t.Error("second Ping not rejected")
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
}

func TestPingUnreachableHidesURL(t *testing.T) {
	srv, _ := fakeNavidrome(t, "secret", nil)
	url := srv.URL
	srv.Close()
	rejected, err := NewClient(url, "crate", "secret").Ping()
	if rejected || err == nil {
		t.Fatalf("Ping = %v, %v; want an error", rejected, err)
	}
	if strings.Contains(err.Error(), "t=") || strings.Contains(err.Error(), "/rest/") {
		t.Errorf("error leaks the request URL: %v", err)
	}
}
