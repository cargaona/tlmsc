package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

func TestPushSubscriptions(t *testing.T) {
	s, _ := openTemp(t)

	a := &PushSubscription{Endpoint: "https://push.example/a", P256dh: "pa", Auth: "aa"}
	b := &PushSubscription{Endpoint: "https://push.example/b", P256dh: "pb", Auth: "ab"}
	for _, sub := range []*PushSubscription{a, b} {
		if err := s.SavePushSubscription(sub); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}
	// Saving the same endpoint again updates its keys instead of adding one.
	if err := s.SavePushSubscription(&PushSubscription{Endpoint: a.Endpoint, P256dh: "pa2", Auth: "aa2"}); err != nil {
		t.Fatalf("Save again: %v", err)
	}

	subs, err := s.PushSubscriptions()
	if err != nil {
		t.Fatalf("PushSubscriptions: %v", err)
	}
	if len(subs) != 2 || subs[0].Endpoint != a.Endpoint || subs[0].P256dh != "pa2" || subs[0].Auth != "aa2" || subs[1].Endpoint != b.Endpoint || subs[0].CreatedAt.IsZero() {
		t.Fatalf("subs = %+v", subs)
	}

	if ok, err := s.DeletePushSubscription(a.Endpoint); !ok || err != nil {
		t.Fatalf("Delete = %v, %v", ok, err)
	}
	if ok, err := s.DeletePushSubscription(a.Endpoint); ok || err != nil {
		t.Fatalf("second Delete = %v, %v", ok, err)
	}
	if subs, _ := s.PushSubscriptions(); len(subs) != 1 || subs[0].Endpoint != b.Endpoint {
		t.Fatalf("after delete: %+v", subs)
	}
}

// legacyDB builds a database as the old migrate left it: migrations 1..n
// applied and a single schema_version row holding n.
func legacyDB(t *testing.T, n int, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "crate.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range append(append([]string{}, migrations[:2]...), extra,
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`) {
		if q == "" {
			continue
		}
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO schema_version (version) VALUES (?)`, n); err != nil {
		t.Fatal(err)
	}
	return path
}

func versions(t *testing.T, s *Store) []int {
	t.Helper()
	rows, err := s.db.Query(`SELECT version FROM schema_version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var vs []int
	for rows.Next() {
		var v int
		rows.Scan(&v)
		vs = append(vs, v)
	}
	sort.Ints(vs)
	return vs
}

// TestMigrateAroundReservedVersion covers migration 4 landing before or
// after the reserved migration 3 (TLM-19).
func TestMigrateAroundReservedVersion(t *testing.T) {
	if migrations[2] != "" {
		t.Skip("migration 3 has landed; the reserved-slot case no longer applies")
	}

	// A database from develop before this change: version 2, one row.
	path := legacyDB(t, 2, "")
	s, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore on a v2 database: %v", err)
	}
	if got := versions(t, s); !slices.Equal(got, []int{1, 2, 4}) {
		t.Fatalf("versions = %v, want [1 2 4]", got)
	}
	if err := s.SavePushSubscription(&PushSubscription{Endpoint: "https://e/x", P256dh: "p", Auth: "a"}); err != nil {
		t.Fatalf("push table missing: %v", err)
	}
	s.Close()

	// Migration 3 lands later: it still runs on the database that skipped
	// it, and nothing else runs twice.
	saved := migrations[2]
	migrations[2] = `CREATE TABLE inbox_probe (id INTEGER PRIMARY KEY);`
	defer func() { migrations[2] = saved }()
	s, err = NewStore(path)
	if err != nil {
		t.Fatalf("NewStore once 3 lands: %v", err)
	}
	if got := versions(t, s); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Fatalf("versions = %v, want [1 2 3 4]", got)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_probe (id) VALUES (1)`); err != nil {
		t.Fatalf("migration 3 did not run: %v", err)
	}
	s.Close()

	// Migration 3 landed first, under the old single-row migrate: only 4
	// runs, and 3 is not applied again.
	path = legacyDB(t, 3, migrations[2])
	s, err = NewStore(path)
	if err != nil {
		t.Fatalf("NewStore on a v3 database: %v", err)
	}
	defer s.Close()
	if got := versions(t, s); !slices.Equal(got, []int{1, 2, 3, 4}) {
		t.Fatalf("versions = %v, want [1 2 3 4]", got)
	}
	if v, _ := s.Version(); v != 4 {
		t.Fatalf("Version = %d", v)
	}
}
