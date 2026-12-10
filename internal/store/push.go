package store

import (
	"fmt"
	"time"
)

// pushSubscriptionsMigration is migration 4: the browsers that asked for
// Web Push notifications.
const pushSubscriptionsMigration = `CREATE TABLE IF NOT EXISTS push_subscriptions (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		endpoint   TEXT    NOT NULL UNIQUE,
		p256dh     TEXT    NOT NULL,
		auth       TEXT    NOT NULL,
		created_at TEXT    NOT NULL
	);`

// PushSubscription is one browser's Web Push subscription: where to send
// and the keys to encrypt for it (base64url, as the browser gave them). The
// endpoint is a capability URL: never log it whole.
type PushSubscription struct {
	ID        int64
	Endpoint  string
	P256dh    string
	Auth      string
	CreatedAt time.Time
}

// SavePushSubscription stores a subscription, replacing the keys of one
// with the same endpoint.
func (s *Store) SavePushSubscription(sub *PushSubscription) error {
	t := now()
	_, err := s.db.Exec(`INSERT INTO push_subscriptions (endpoint, p256dh, auth, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET p256dh = excluded.p256dh, auth = excluded.auth`,
		sub.Endpoint, sub.P256dh, sub.Auth, formatTime(t))
	if err != nil {
		return fmt.Errorf("failed to save push subscription: %w", err)
	}
	return nil
}

// DeletePushSubscription removes the subscription with that endpoint and
// reports whether there was one.
func (s *Store) DeletePushSubscription(endpoint string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	if err != nil {
		return false, fmt.Errorf("failed to delete push subscription: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to delete push subscription: %w", err)
	}
	return n == 1, nil
}

// PushSubscriptions returns every stored subscription, oldest first.
func (s *Store) PushSubscriptions() ([]PushSubscription, error) {
	rows, err := s.db.Query(`SELECT id, endpoint, p256dh, auth, created_at FROM push_subscriptions ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("failed to list push subscriptions: %w", err)
	}
	defer rows.Close()

	subs := []PushSubscription{}
	for rows.Next() {
		var sub PushSubscription
		var created string
		if err := rows.Scan(&sub.ID, &sub.Endpoint, &sub.P256dh, &sub.Auth, &created); err != nil {
			return nil, fmt.Errorf("failed to scan push subscription: %w", err)
		}
		sub.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list push subscriptions: %w", err)
	}
	return subs, nil
}
