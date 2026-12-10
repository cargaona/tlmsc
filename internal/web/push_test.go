package web

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tlmsc/internal/push"
)

// withPush turns push on for a test env and returns the VAPID public key.
func withPush(t *testing.T, e *testEnv) string {
	t.Helper()
	pub, priv, err := push.GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	p, err := push.NewService(e.store, pub, priv, "mailto:crate@example.com", false)
	if err != nil {
		t.Fatalf("push.NewService: %v", err)
	}
	e.web.WithPush(p)
	return pub
}

func subscriptionJSON(t *testing.T, endpoint string) string {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	b, _ := json.Marshal(map[string]any{
		"endpoint":       endpoint,
		"expirationTime": nil,
		"keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(auth),
		},
	})
	return string(b)
}

func jsonReq(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func TestNoPushWithoutVAPID(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	body := e.do(httptest.NewRequest("GET", "/", nil)).Body.String()
	if strings.Contains(body, "push-toggle") || strings.Contains(body, "push.js") {
		t.Error("page offers notifications with push off")
	}
	rec := e.do(jsonReq("POST", "/api/push/subscribe", subscriptionJSON(t, "https://push.example/a")))
	if rec.Code != 404 {
		t.Errorf("subscribe with push off = %d, want 404", rec.Code)
	}
}

func TestPushToggleAndServiceWorker(t *testing.T) {
	e := newTestEnv(t, "", testAlbums)
	key := withPush(t, e)

	rec := e.do(httptest.NewRequest("GET", "/", nil))
	mustContain(t, rec.Body.String(), `id="push-toggle"`, `data-key="`+key+`"`, `src="/static/push.js?v=`, `id="push-hint"`)

	// The inbox page carries the toggle too.
	rec = e.do(httptest.NewRequest("GET", "/inbox", nil))
	mustContain(t, rec.Body.String(), `id="push-toggle"`)

	rec = e.do(httptest.NewRequest("GET", "/sw.js", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		rec.Header().Get("Service-Worker-Allowed") != "/" || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("sw.js = %d %v", rec.Code, rec.Header())
	}
	mustContain(t, rec.Body.String(), "showNotification", "notificationclick")

	rec = e.do(httptest.NewRequest("GET", "/static/push.js", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pushManager.subscribe") {
		t.Errorf("push.js = %d", rec.Code)
	}
}

func TestPushSubscribeAPI(t *testing.T) {
	const token = "s3cret-token"
	e := newTestEnv(t, token, testAlbums)
	withPush(t, e)
	sub := subscriptionJSON(t, "https://push.example/endpoint-1")

	// No session, no token: 401, not a login redirect.
	if rec := e.do(jsonReq("POST", "/api/push/subscribe", sub)); rec.Code != 401 {
		t.Fatalf("anonymous subscribe = %d", rec.Code)
	}

	cookie := login(t, e, token).Result().Cookies()[0]
	authed := func(req *http.Request) *http.Request {
		req.AddCookie(cookie)
		return req
	}

	// Cross-site posts are refused before anything is stored.
	req := authed(jsonReq("POST", "/api/push/subscribe", sub))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := e.do(req); rec.Code != 403 {
		t.Errorf("cross-site subscribe = %d", rec.Code)
	}

	for name, body := range map[string]string{
		"not JSON":   "nope",
		"http":       subscriptionJSON(t, "http://push.example/x"),
		"short auth": `{"endpoint":"https://push.example/x","keys":{"p256dh":"AAAA","auth":"AAAA"}}`,
	} {
		if rec := e.do(authed(jsonReq("POST", "/api/push/subscribe", body))); rec.Code != 400 {
			t.Errorf("%s: %d, want 400", name, rec.Code)
		}
	}

	if rec := e.do(authed(jsonReq("POST", "/api/push/subscribe", sub))); rec.Code != 204 {
		t.Fatalf("subscribe = %d: %s", rec.Code, rec.Body.String())
	}
	// The bearer token works as well as the session.
	req = jsonReq("POST", "/api/push/subscribe", subscriptionJSON(t, "https://push.example/endpoint-2"))
	req.Header.Set("Authorization", "Bearer "+token)
	if rec := e.do(req); rec.Code != 204 {
		t.Fatalf("bearer subscribe = %d", rec.Code)
	}
	subs, _ := e.store.PushSubscriptions()
	if len(subs) != 2 || subs[0].Endpoint != "https://push.example/endpoint-1" {
		t.Fatalf("stored %+v", subs)
	}

	if rec := e.do(authed(jsonReq("DELETE", "/api/push/subscribe", `{"endpoint":"https://push.example/endpoint-1"}`))); rec.Code != 204 {
		t.Fatalf("DELETE = %d", rec.Code)
	}
	if rec := e.do(authed(jsonReq("POST", "/api/push/unsubscribe", `{"endpoint":"https://push.example/endpoint-2"}`))); rec.Code != 204 {
		t.Fatalf("unsubscribe = %d", rec.Code)
	}
	// Unknown endpoints are fine; a missing one is not.
	if rec := e.do(authed(jsonReq("POST", "/api/push/unsubscribe", `{"endpoint":"https://push.example/none"}`))); rec.Code != 204 {
		t.Errorf("unknown unsubscribe = %d", rec.Code)
	}
	if rec := e.do(authed(jsonReq("POST", "/api/push/unsubscribe", `{}`))); rec.Code != 400 {
		t.Errorf("empty unsubscribe = %d", rec.Code)
	}
	if subs, _ := e.store.PushSubscriptions(); len(subs) != 0 {
		t.Fatalf("left %+v", subs)
	}
}
