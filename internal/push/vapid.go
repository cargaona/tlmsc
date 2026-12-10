// Package push sends Web Push notifications (RFC 8030) to the browsers that
// subscribed: payloads are encrypted per RFC 8291 (aes128gcm) and requests
// are signed with a VAPID JWT per RFC 8292. Standard library only.
package push

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// jwtLifetime is how long a VAPID token is valid; RFC 8292 caps it at 24h.
const jwtLifetime = 12 * time.Hour

// Keys is the server's VAPID key pair (P-256).
type Keys struct {
	// Public is the uncompressed public point, base64url: the
	// applicationServerKey browsers subscribe with.
	Public string
	signer *ecdsa.PrivateKey
	public []byte
}

// decodeB64 accepts base64url or standard base64, padded or not, since key
// tools disagree on the flavour.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

func encodeB64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseKeys reads a VAPID pair as web-push tools print it: the raw 32-byte
// private scalar and the 65-byte uncompressed public point, both base64url.
// The public key must belong to the private one.
func ParseKeys(publicKey, privateKey string) (*Keys, error) {
	rawPriv, err := decodeB64(privateKey)
	if err != nil {
		return nil, fmt.Errorf("VAPID private key is not base64url: %w", err)
	}
	signer, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), rawPriv)
	if err != nil {
		return nil, fmt.Errorf("VAPID private key is not a raw P-256 key: %w", err)
	}
	rawPub, err := decodeB64(publicKey)
	if err != nil {
		return nil, fmt.Errorf("VAPID public key is not base64url: %w", err)
	}
	derived, err := signer.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("failed to derive VAPID public key: %w", err)
	}
	if string(derived) != string(rawPub) {
		return nil, fmt.Errorf("VAPID public key does not match the private key")
	}
	return &Keys{Public: encodeB64(derived), signer: signer, public: derived}, nil
}

// GenerateKeys makes a fresh VAPID pair and returns it base64url-encoded,
// ready for VAPID_PUBLIC_KEY and VAPID_PRIVATE_KEY.
func GenerateKeys() (publicKey, privateKey string, err error) {
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate VAPID key: %w", err)
	}
	return encodeB64(k.PublicKey().Bytes()), encodeB64(k.Bytes()), nil
}

// audience is the origin of a push endpoint, the JWT's "aud".
func audience(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("bad push endpoint")
	}
	return u.Scheme + "://" + u.Host, nil
}

// token signs a VAPID JWT (ES256) for an audience.
func (k *Keys) token(aud, subject string, now time.Time) (string, error) {
	header := encodeB64([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{
		"aud": aud,
		"exp": now.Add(jwtLifetime).Unix(),
		"sub": subject,
	})
	if err != nil {
		return "", fmt.Errorf("failed to encode VAPID claims: %w", err)
	}
	signingInput := header + "." + encodeB64(claims)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, k.signer, digest[:])
	if err != nil {
		return "", fmt.Errorf("failed to sign VAPID token: %w", err)
	}
	// JWS wants r and s as fixed 32-byte big-endian halves, not ASN.1.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + encodeB64(sig), nil
}

// authorization is the RFC 8292 Authorization header for an endpoint.
func (k *Keys) authorization(endpoint, subject string, now time.Time) (string, error) {
	aud, err := audience(endpoint)
	if err != nil {
		return "", err
	}
	t, err := k.token(aud, subject, now)
	if err != nil {
		return "", err
	}
	return "vapid t=" + t + ", k=" + k.Public, nil
}

// CheckSubject validates VAPID_SUBJECT: a mailto: or https: URL.
func CheckSubject(subject string) error {
	if strings.HasPrefix(subject, "mailto:") && len(subject) > len("mailto:") {
		return nil
	}
	if u, err := url.Parse(subject); err == nil && u.Scheme == "https" && u.Host != "" {
		return nil
	}
	return fmt.Errorf("VAPID_SUBJECT must be a mailto: or https: URL")
}
