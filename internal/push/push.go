package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"tlmsc/internal/store"
)

// defaultTTL is how long a push service keeps a message for an offline
// device: a day, after which "album imported" is old news.
const defaultTTL = 24 * time.Hour

// sendTimeout bounds one delivery to one push service.
const sendTimeout = 30 * time.Second

// maxEndpointLen bounds a subscription endpoint; real ones are a few
// hundred bytes.
const maxEndpointLen = 2048

// Message is one notification as the service worker shows it.
type Message struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	// Icon is an image URL, the album cover when known.
	Icon string `json:"icon,omitempty"`
	// URL is opened when the notification is clicked.
	URL string `json:"url,omitempty"`
	// Tag makes a newer notification replace an older one with the same tag.
	Tag string `json:"tag,omitempty"`
	// Urgency is the RFC 8030 Urgency header: very-low, low, normal or
	// high. Empty means normal. Not part of the payload.
	Urgency string `json:"-"`
}

// Subscription is what PushSubscription.toJSON() gives in the browser.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// Service stores subscriptions and delivers messages to them.
type Service struct {
	store   *store.Store
	keys    *Keys
	subject string
	debug   bool
	// client and now are swappable in tests.
	client *http.Client
	now    func() time.Time
}

// NewService builds the sender from the VAPID configuration.
func NewService(st *store.Store, publicKey, privateKey, subject string, debug bool) (*Service, error) {
	keys, err := ParseKeys(publicKey, privateKey)
	if err != nil {
		return nil, err
	}
	if err := CheckSubject(subject); err != nil {
		return nil, err
	}
	return &Service{
		store:   st,
		keys:    keys,
		subject: subject,
		debug:   debug,
		client:  &http.Client{Timeout: sendTimeout},
		now:     time.Now,
	}, nil
}

// PublicKey is the VAPID public key, base64url, for PushManager.subscribe.
func (p *Service) PublicKey() string {
	return p.keys.Public
}

// endpointLabel names an endpoint in logs without leaking it: the endpoint
// is a bearer capability, so only its host and a short hash are shown.
func endpointLabel(endpoint string) string {
	host := "?"
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		host = u.Host
	}
	sum := sha256.Sum256([]byte(endpoint))
	return host + "#" + hex.EncodeToString(sum[:4])
}

// CheckSubscription validates a browser subscription before it is stored:
// an https endpoint and keys that decode to a P-256 point and a 16-byte
// secret.
func CheckSubscription(sub Subscription) error {
	if len(sub.Endpoint) > maxEndpointLen {
		return fmt.Errorf("endpoint too long")
	}
	u, err := url.Parse(sub.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("endpoint must be an https URL")
	}
	pub, err := decodeB64(sub.Keys.P256dh)
	if err != nil || len(pub) != 65 || pub[0] != 4 {
		return fmt.Errorf("keys.p256dh must be an uncompressed P-256 point")
	}
	auth, err := decodeB64(sub.Keys.Auth)
	if err != nil || len(auth) != 16 {
		return fmt.Errorf("keys.auth must be 16 bytes")
	}
	return nil
}

// Subscribe stores a browser's subscription.
func (p *Service) Subscribe(sub Subscription) error {
	if err := CheckSubscription(sub); err != nil {
		return err
	}
	if err := p.store.SavePushSubscription(&store.PushSubscription{
		Endpoint: sub.Endpoint, P256dh: sub.Keys.P256dh, Auth: sub.Keys.Auth,
	}); err != nil {
		return err
	}
	// The page re-sends its subscription on every load, so this is debug.
	if p.debug {
		fmt.Printf("[push] Subscribed %s\n", endpointLabel(sub.Endpoint))
	}
	return nil
}

// Unsubscribe forgets a subscription; an unknown endpoint is not an error.
func (p *Service) Unsubscribe(endpoint string) error {
	removed, err := p.store.DeletePushSubscription(endpoint)
	if err != nil {
		return err
	}
	if removed {
		fmt.Printf("[push] Unsubscribed %s\n", endpointLabel(endpoint))
	}
	return nil
}

// Notify delivers a message to every subscription in the background, so a
// slow push service never holds up the caller (the download worker).
func (p *Service) Notify(m Message) {
	go p.Broadcast(context.Background(), m)
}

// Broadcast delivers a message to every subscription and returns how many
// took it. Subscriptions the push service says are gone are deleted.
func (p *Service) Broadcast(ctx context.Context, m Message) int {
	subs, err := p.store.PushSubscriptions()
	if err != nil {
		fmt.Printf("[push] %v\n", err)
		return 0
	}
	payload, err := encodeMessage(m)
	if err != nil {
		fmt.Printf("[push] %v\n", err)
		return 0
	}

	sent := 0
	for _, sub := range subs {
		gone, err := p.send(ctx, sub, payload, m.Urgency)
		switch {
		case gone:
			fmt.Printf("[push] %s is gone, deleting it\n", endpointLabel(sub.Endpoint))
			if _, err := p.store.DeletePushSubscription(sub.Endpoint); err != nil {
				fmt.Printf("[push] %v\n", err)
			}
		case err != nil:
			fmt.Printf("[push] Delivery to %s failed: %v\n", endpointLabel(sub.Endpoint), err)
		default:
			sent++
		}
	}
	if p.debug {
		fmt.Printf("[push] %q sent to %d of %d subscription(s)\n", m.Title, sent, len(subs))
	}
	return sent
}

// encodeMessage renders the payload, shortening the body until it fits in
// one push message.
func encodeMessage(m Message) ([]byte, error) {
	for {
		payload, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("failed to encode message: %w", err)
		}
		if len(payload) <= MaxPayload {
			return payload, nil
		}
		body := []rune(m.Body)
		if len(body) == 0 {
			return nil, fmt.Errorf("message of %d bytes is too big to push", len(payload))
		}
		m.Body = string(body[:len(body)/2]) + "…"
	}
}

// send delivers one encrypted payload. gone reports a 404 or 410: the
// subscription has expired or been revoked and should be dropped.
func (p *Service) send(ctx context.Context, sub store.PushSubscription, payload []byte, urgency string) (gone bool, err error) {
	uaPublic, err := decodeB64(sub.P256dh)
	if err != nil {
		return false, fmt.Errorf("bad p256dh: %w", err)
	}
	authSecret, err := decodeB64(sub.Auth)
	if err != nil {
		return false, fmt.Errorf("bad auth secret: %w", err)
	}
	body, err := encrypt(payload, uaPublic, authSecret)
	if err != nil {
		return false, err
	}
	authz, err := p.keys.authorization(sub.Endpoint, p.subject, p.now())
	if err != nil {
		return false, err
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("bad push request: %w", err)
	}
	if urgency == "" {
		urgency = "normal"
	}
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(defaultTTL/time.Second)))
	req.Header.Set("Urgency", urgency)

	resp, err := p.client.Do(req)
	if err != nil {
		// The error text carries the URL; keep it out of the log.
		return false, fmt.Errorf("request failed: %w", stripURL(err))
	}
	defer resp.Body.Close()
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return true, nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return false, nil
	}
	return false, fmt.Errorf("push service answered %d: %s", resp.StatusCode, bytes.TrimSpace(detail))
}

// stripURL drops the URL from a *url.Error, which would print the
// endpoint in full.
func stripURL(err error) error {
	if ue, ok := err.(*url.Error); ok {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
