package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tlmsc/internal/store"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64(s)
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// TestEncryptRFC8291Vector checks the encryption against RFC 8291
// Appendix A, with its fixed sender key and salt.
func TestEncryptRFC8291Vector(t *testing.T) {
	const (
		plaintext  = "When I grow up, I want to be a watermelon"
		asPrivate  = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
		asPublic   = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
		uaPublic   = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
		salt       = "DGv6ra1nlYgDCS1FRnbzlw"
		authSecret = "BTBZMqHH6r4Tts7J_aSIgg"
		want       = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	)
	asKey, err := ecdh.P256().NewPrivateKey(mustB64(t, asPrivate))
	if err != nil {
		t.Fatal(err)
	}
	if got := encodeB64(asKey.PublicKey().Bytes()); got != asPublic {
		t.Fatalf("sender public key = %s", got)
	}
	got, err := encryptWith([]byte(plaintext), mustB64(t, uaPublic), mustB64(t, authSecret), asKey, mustB64(t, salt))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if encodeB64(got) != want {
		t.Fatalf("ciphertext =\n%s\nwant\n%s", encodeB64(got), want)
	}
}

// decrypt is the receiving side of RFC 8291, for the fake push service.
func decrypt(t *testing.T, body []byte, ua *ecdh.PrivateKey, authSecret []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatalf("body too short")
	}
	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != recordSize || idLen != 65 {
		t.Fatalf("rs %d, idlen %d", rs, idLen)
	}
	asPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idLen])
	if err != nil {
		t.Fatal(err)
	}
	shared, err := ua.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	info := "WebPush: info\x00" + string(ua.PublicKey().Bytes()) + string(asPub.Bytes())
	ikm, _ := hkdf.Key(sha256.New, shared, authSecret, info, 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if plain[len(plain)-1] != 2 {
		t.Fatalf("missing last-record delimiter")
	}
	return plain[:len(plain)-1]
}

// verifyVAPID checks an Authorization header against the public key and
// returns the JWT claims.
func verifyVAPID(t *testing.T, header, publicKey string) map[string]any {
	t.Helper()
	rest, ok := strings.CutPrefix(header, "vapid t=")
	if !ok {
		t.Fatalf("Authorization = %q", header)
	}
	jwt, k, ok := strings.Cut(rest, ", k=")
	if !ok || k != publicKey {
		t.Fatalf("k = %q, want %q", k, publicKey)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT has %d parts", len(parts))
	}
	var head map[string]string
	if err := json.Unmarshal(mustB64(t, parts[0]), &head); err != nil || head["alg"] != "ES256" || head["typ"] != "JWT" {
		t.Fatalf("JWT header %v, %v", head, err)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), mustB64(t, k))
	if err != nil {
		t.Fatal(err)
	}
	sig := mustB64(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Fatal("JWT signature does not verify with the VAPID public key")
	}
	var claims map[string]any
	if err := json.Unmarshal(mustB64(t, parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestVAPIDTokenVerifies(t *testing.T) {
	pub, priv, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys(pub, priv)
	if err != nil {
		t.Fatalf("ParseKeys: %v", err)
	}
	now := time.Unix(1_700_000_000, 0)
	h, err := keys.authorization("https://push.example.net:8443/wpush/v2/abc?x=1", "mailto:me@example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	claims := verifyVAPID(t, h, pub)
	if claims["aud"] != "https://push.example.net:8443" || claims["sub"] != "mailto:me@example.com" {
		t.Errorf("claims = %v", claims)
	}
	if exp := int64(claims["exp"].(float64)); exp != now.Add(jwtLifetime).Unix() || exp-now.Unix() > 24*3600 {
		t.Errorf("exp = %d", exp)
	}
}

func TestParseKeys(t *testing.T) {
	pub, priv, _ := GenerateKeys()
	other, _, _ := GenerateKeys()
	if _, err := ParseKeys(other, priv); err == nil {
		t.Error("mismatched public key accepted")
	}
	if _, err := ParseKeys(pub, "not base64!"); err == nil {
		t.Error("garbage private key accepted")
	}
	// Padded and standard-alphabet spellings are tolerated.
	raw := mustB64(t, priv)
	std := strings.NewReplacer("-", "+", "_", "/").Replace(encodeB64(raw)) + "="
	if k, err := ParseKeys(pub+"=", std); err != nil || k.Public != pub {
		t.Errorf("ParseKeys(padded) = %v, %v", k, err)
	}
}

func TestCheckSubject(t *testing.T) {
	for s, ok := range map[string]bool{
		"mailto:me@example.com":     true,
		"https://crate.example.com": true,
		"mailto:":                   false,
		"http://crate.example.com":  false,
		"me@example.com":            false,
		"":                          false,
	} {
		if err := CheckSubject(s); (err == nil) != ok {
			t.Errorf("CheckSubject(%q) = %v", s, err)
		}
	}
}

// browser is a fake subscriber: its keys, and a subscription for an
// endpoint.
type browser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return &browser{key: key, auth: auth}
}

func (b *browser) subscription(endpoint string) Subscription {
	var sub Subscription
	sub.Endpoint = endpoint
	sub.Keys.P256dh = encodeB64(b.key.PublicKey().Bytes())
	sub.Keys.Auth = encodeB64(b.auth)
	return sub
}

func newTestService(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "crate.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	pub, priv, _ := GenerateKeys()
	svc, err := NewService(st, pub, priv, "mailto:crate@example.com", false)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, st, pub
}

type received struct {
	path    string
	headers http.Header
	body    []byte
}

func TestBroadcastDeliversAndDropsGone(t *testing.T) {
	svc, st, pub := newTestService(t)

	var mu sync.Mutex
	var got []received
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, received{path: r.URL.Path, headers: r.Header.Clone(), body: body})
		mu.Unlock()
		if r.URL.Path == "/gone" {
			w.WriteHeader(http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	svc.client = srv.Client()

	live, gone := newBrowser(t), newBrowser(t)
	if err := svc.Subscribe(live.subscription(srv.URL + "/live")); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if err := svc.Subscribe(gone.subscription(srv.URL + "/gone")); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	msg := Message{Title: "Daft Punk – Discovery", Body: "in your library", Icon: "https://cdn.example/c.jpg", URL: "/", Tag: "job-1", Urgency: "high"}
	if n := svc.Broadcast(context.Background(), msg); n != 1 {
		t.Fatalf("Broadcast sent %d, want 1", n)
	}
	if len(got) != 2 {
		t.Fatalf("push service got %d requests", len(got))
	}

	for _, r := range got {
		h := r.headers
		if h.Get("Content-Encoding") != "aes128gcm" || h.Get("TTL") != "86400" || h.Get("Urgency") != "high" ||
			h.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("%s headers: %v", r.path, h)
		}
		claims := verifyVAPID(t, h.Get("Authorization"), pub)
		if claims["aud"] != srv.URL {
			t.Errorf("aud = %v, want %s", claims["aud"], srv.URL)
		}
		if len(r.body) > 4096 {
			t.Errorf("body is %d bytes", len(r.body))
		}
	}

	live0 := got[0]
	if live0.path != "/live" {
		live0 = got[1]
	}
	var decoded Message
	if err := json.Unmarshal(decrypt(t, live0.body, live.key, live.auth), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Title != msg.Title || decoded.Body != msg.Body || decoded.Icon != msg.Icon || decoded.URL != "/" || decoded.Tag != "job-1" {
		t.Errorf("decrypted %+v", decoded)
	}

	subs, _ := st.PushSubscriptions()
	if len(subs) != 1 || !strings.HasSuffix(subs[0].Endpoint, "/live") {
		t.Fatalf("after 410, subscriptions = %+v", subs)
	}
}

func TestBroadcastKeepsSubscriptionOnServerError(t *testing.T) {
	svc, st, _ := newTestService(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Urgency") != "normal" {
			t.Errorf("Urgency = %q", r.Header.Get("Urgency"))
		}
		http.Error(w, "busy", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	svc.client = srv.Client()

	if err := svc.Subscribe(newBrowser(t).subscription(srv.URL + "/x")); err != nil {
		t.Fatal(err)
	}
	if n := svc.Broadcast(context.Background(), Message{Title: "t"}); n != 0 {
		t.Fatalf("sent %d", n)
	}
	if subs, _ := st.PushSubscriptions(); len(subs) != 1 {
		t.Fatalf("a 429 deleted the subscription")
	}
}

func TestCheckSubscription(t *testing.T) {
	b := newBrowser(t)
	good := b.subscription("https://push.example/x")
	if err := CheckSubscription(good); err != nil {
		t.Fatalf("good: %v", err)
	}
	bad := []func(*Subscription){
		func(s *Subscription) { s.Endpoint = "http://push.example/x" },
		func(s *Subscription) { s.Endpoint = "" },
		func(s *Subscription) { s.Endpoint = "https://" + strings.Repeat("a", maxEndpointLen) },
		func(s *Subscription) { s.Keys.P256dh = "AAAA" },
		func(s *Subscription) { s.Keys.Auth = encodeB64(make([]byte, 8)) },
	}
	for i, mutate := range bad {
		s := good
		mutate(&s)
		if err := CheckSubscription(s); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestEndpointLabelHidesPath(t *testing.T) {
	l := endpointLabel("https://web.push.apple.com/QGuDsecretTokenHere")
	if strings.Contains(l, "secret") || !strings.HasPrefix(l, "web.push.apple.com#") {
		t.Errorf("label = %q", l)
	}
}

func TestPayloadLimit(t *testing.T) {
	b := newBrowser(t)
	if _, err := encrypt(bytes.Repeat([]byte("x"), MaxPayload), b.key.PublicKey().Bytes(), b.auth); err != nil {
		t.Errorf("max payload: %v", err)
	}
	if _, err := encrypt(bytes.Repeat([]byte("x"), MaxPayload+1), b.key.PublicKey().Bytes(), b.auth); err == nil {
		t.Error("oversized payload accepted")
	}
}

func TestEncodeMessageShortensBody(t *testing.T) {
	p, err := encodeMessage(Message{Title: "t", Body: strings.Repeat("é", 5000)})
	if err != nil || len(p) > MaxPayload {
		t.Fatalf("len %d, %v", len(p), err)
	}
	if _, err := encodeMessage(Message{Title: strings.Repeat("x", 5000)}); err == nil {
		t.Error("oversized title accepted")
	}
}
