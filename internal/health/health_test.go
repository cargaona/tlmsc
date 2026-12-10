package health

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testARL = "secret-arl-0123456789abcdef"

const premiumUser = `{"error":[],"results":{"OFFER_NAME":"Deezer Premium","checkForm":"tok","USER":{"USER_ID":12345,"BLOG_NAME":"x",
	"OPTIONS":{"web_lossless":true,"mobile_lossless":true,"web_hq":true,"mobile_hq":true,"license_token":"lt"}}}}`

const freeUser = `{"error":[],"results":{"OFFER_NAME":"Deezer Free","USER":{"USER_ID":"12345",
	"OPTIONS":{"web_lossless":false,"mobile_lossless":false,"web_hq":false,"mobile_hq":false,"license_token":"lt"}}}}`

const loggedOut = `{"error":[],"results":{"USER":{"USER_ID":0,"OPTIONS":{}},"checkForm":"tok"}}`

// fakeDeezer answers getUserData with body, checking the request looks like
// deezer-py's, and points DeezerGatewayURL at itself.
func fakeDeezer(t *testing.T, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPost || r.URL.Path != "/ajax/gw-light.php" ||
			q.Get("method") != "deezer.getUserData" || q.Get("input") != "3" || q.Get("api_version") != "1.0" || !q.Has("api_token") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if c, err := r.Cookie("arl"); err != nil || c.Value != testARL {
			t.Errorf("arl cookie = %v, %v", c, err)
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	old := DeezerGatewayURL
	DeezerGatewayURL = srv.URL + "/ajax/gw-light.php"
	t.Cleanup(func() { DeezerGatewayURL = old })
}

func TestDeezerCheck(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		quality int
		want    string
		message string
	}{
		{"premium", 200, premiumUser, 2, StatusOK, "Deezer logged in (Deezer Premium)"},
		{"free wants flac", 200, freeUser, 2, StatusDegraded, "Deezer account is Deezer Free: no lossless"},
		{"free wants 320", 200, freeUser, 1, StatusDegraded, "Deezer account is Deezer Free: no 320 kbps"},
		{"free wants 128", 200, freeUser, 0, StatusOK, "Deezer logged in (Deezer Free)"},
		{"logged out", 200, loggedOut, 2, StatusDown, "Deezer ARL expired or invalid"},
		{"empty results", 200, `{"error":[],"results":{}}`, 2, StatusDown, "Deezer ARL expired or invalid"},
		{"gateway error", 200, `{"error":{"GATEWAY_ERROR":"oops"},"results":{}}`, 2, StatusDegraded, "Couldn't check the Deezer login"},
		{"http error", 502, `bad gateway`, 2, StatusDegraded, "Couldn't check the Deezer login"},
		{"not json", 200, `<html>`, 2, StatusDegraded, "Couldn't check the Deezer login"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeDeezer(t, tc.status, tc.body)
			r := DeezerCheck(testARL, tc.quality, nil).Run(context.Background())
			if r.Status != tc.want || r.Message != tc.message {
				t.Errorf("got %s %q, want %s %q (details %q)", r.Status, r.Message, tc.want, tc.message, r.Details)
			}
			if strings.Contains(r.Message+r.Details, testARL) {
				t.Error("result leaks the ARL")
			}
			if tc.message != "Couldn't check the Deezer login" && !strings.Contains(r.Details, "Expiry unknown") {
				t.Errorf("details %q do not say the expiry is unknown", r.Details)
			}
		})
	}
}

func TestDeezerCheckUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	old := DeezerGatewayURL
	DeezerGatewayURL = srv.URL
	t.Cleanup(func() { DeezerGatewayURL = old })
	srv.Close()

	r := DeezerCheck(testARL, 2, nil).Run(context.Background())
	// A network blip is not a dead login: degraded, so jobs still run.
	if r.Status != StatusDegraded || strings.Contains(r.Details, testARL) {
		t.Errorf("got %+v", r)
	}
}

func fakeSlskd(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v0/application" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("X-API-Key") != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSlskdCheck(t *testing.T) {
	cases := []struct {
		name, key string
		status    int
		body      string
		want      string
	}{
		// The shape of slskd 0.26's GET /api/v0/application (State, trimmed).
		{"logged in", "key", 200, `{"version":{"current":"0.26.2"},"server":{"address":"vps.slsknet.org:2271","state":"Connected, LoggedIn","isConnected":true,"isLoggedIn":true,"isTransitioning":false},"user":{"username":"crate"}}`, StatusOK},
		{"connected, not logged in", "key", 200, `{"server":{"state":"Connected","isConnected":true,"isLoggedIn":false}}`, StatusDown},
		{"disconnected", "key", 200, `{"server":{"state":"Disconnected","isConnected":false,"isLoggedIn":false}}`, StatusDown},
		// The old /api/v0/server body has no "server": not taken for ok.
		{"server-state shape", "key", 200, `{"state":"Connected, LoggedIn","isConnected":true,"isLoggedIn":true}`, StatusDown},
		{"bad key", "wrong", 200, `{}`, StatusDown},
		{"server error", "key", 500, ``, StatusDown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url := fakeSlskd(t, tc.status, tc.body)
			r := SlskdCheck(url+"/", tc.key, nil).Run(context.Background())
			if r.Status != tc.want {
				t.Errorf("got %+v, want %s", r, tc.want)
			}
			if strings.Contains(r.Message+r.Details, tc.key) && tc.key != "key" {
				t.Error("result leaks the API key")
			}
		})
	}
}

func TestNavidromeCheck(t *testing.T) {
	r := NavidromeCheck("crate", func() (bool, error) { return false, nil }).Run(context.Background())
	if r.Status != StatusOK {
		t.Errorf("ok ping: %+v", r)
	}
	r = NavidromeCheck("crate", func() (bool, error) { return true, errors.New("subsonic error 40") }).Run(context.Background())
	if r.Status != StatusDown || r.Message != "Navidrome login for crate failed" {
		t.Errorf("rejected: %+v", r)
	}
	r = NavidromeCheck("crate", func() (bool, error) { return false, errors.New("connection refused") }).Run(context.Background())
	if r.Status != StatusDown || r.Message != "Navidrome is unreachable" {
		t.Errorf("unreachable: %+v", r)
	}
}

// scripted is a check whose next result the test sets.
type scripted struct {
	mu     sync.Mutex
	status string
	runs   int
}

func (s *scripted) check(source string) Check {
	return Check{Source: source, Run: func(context.Context) Result {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.runs++
		return Result{Status: s.status, Message: source + " is " + s.status}
	}}
}

func (s *scripted) set(status string) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

func TestTransitions(t *testing.T) {
	dz := &scripted{status: StatusOK}
	c := NewChecker(dz.check(SourceDeezer))
	clock := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }

	var events []string
	c.Notify(func(source, reason string) { events = append(events, "down "+source+": "+reason) },
		func(source string) { events = append(events, "up "+source) })

	step := func(status string) {
		dz.set(status)
		clock = clock.Add(time.Minute)
		c.CheckNow(context.Background())
	}
	step(StatusOK)       // first ok: nothing to announce
	step(StatusDown)     // down
	step(StatusDown)     // still down: once per outage
	step(StatusDegraded) // changed: announce again
	step(StatusOK)       // up
	step(StatusOK)
	step(StatusDegraded)

	want := []string{
		"down deezer: deezer is down",
		"down deezer: deezer is degraded",
		"up deezer",
		"down deezer: deezer is degraded",
	}
	if strings.Join(events, "|") != strings.Join(want, "|") {
		t.Errorf("events = %q, want %q", events, want)
	}

	r, ok := c.Result(SourceDeezer)
	if !ok || r.Source != SourceDeezer || !r.CheckedAt.Equal(clock) {
		t.Errorf("Result = %+v, %v", r, ok)
	}
}

func TestFirstCheckDownNotifies(t *testing.T) {
	dz := &scripted{status: StatusDown}
	c := NewChecker(dz.check(SourceDeezer))
	var downs int
	c.Notify(func(string, string) { downs++ }, nil)
	c.CheckNow(context.Background())
	if downs != 1 {
		t.Errorf("downs = %d, want 1", downs)
	}
}

func TestCheckNowReusesRecentRound(t *testing.T) {
	dz := &scripted{status: StatusOK}
	c := NewChecker(dz.check(SourceDeezer))
	clock := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return clock }

	c.CheckNow(context.Background())
	clock = clock.Add(minRecheck / 2)
	c.CheckNow(context.Background())
	if dz.runs != 1 {
		t.Errorf("runs = %d, want 1 (second call too soon)", dz.runs)
	}
	clock = clock.Add(minRecheck)
	c.CheckNow(context.Background())
	if dz.runs != 2 {
		t.Errorf("runs = %d, want 2", dz.runs)
	}
}

func TestResultsInCheckOrder(t *testing.T) {
	a, b := &scripted{status: StatusOK}, &scripted{status: StatusDown}
	c := NewChecker(a.check(SourceDeezer), b.check(SourceSlskd))
	if got := c.Results(); len(got) != 0 {
		t.Fatalf("Results before any check = %+v", got)
	}
	got := c.CheckNow(context.Background())
	if len(got) != 2 || got[0].Source != SourceDeezer || got[1].Source != SourceSlskd || got[1].Status != StatusDown {
		t.Errorf("Results = %+v", got)
	}
	if !c.Configured(SourceSlskd) || c.Configured(SourceNavidrome) {
		t.Error("Configured is wrong")
	}
}

func TestRunChecksAfterDelayAndPeriodically(t *testing.T) {
	dz := &scripted{status: StatusOK}
	c := NewChecker(dz.check(SourceDeezer))
	c.firstDelay = 10 * time.Millisecond
	c.interval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		dz.mu.Lock()
		runs := dz.runs
		dz.mu.Unlock()
		if runs >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d runs", runs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}

// While a source is not ok the checker re-checks on the short retry
// interval; once everything is ok it goes back to the long one.
func TestRunRetriesSoonerWhileDown(t *testing.T) {
	dz := &scripted{status: StatusDown}
	c := NewChecker(dz.check(SourceDeezer))
	c.firstDelay = time.Millisecond
	c.interval = time.Hour
	c.retry = 5 * time.Millisecond

	runs := func() int {
		dz.mu.Lock()
		defer dz.mu.Unlock()
		return dz.runs
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	deadline := time.Now().Add(2 * time.Second)
	for runs() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d runs while down", runs())
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Back up: the next round is ok, and after it the wait is the hour.
	dz.mu.Lock()
	dz.status = StatusOK
	dz.mu.Unlock()
	for {
		if r, ok := c.Result(SourceDeezer); ok && r.OK() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never saw the source ok")
		}
		time.Sleep(2 * time.Millisecond)
	}
	settled := runs()
	time.Sleep(50 * time.Millisecond)
	if n := runs(); n != settled {
		t.Errorf("%d more runs after recovery, want none within the hour", n-settled)
	}
	if got := c.next(); got != time.Hour {
		t.Errorf("next = %v with all ok, want the hour", got)
	}
}
