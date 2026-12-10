package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// TestMigration3OnV2 builds a database as schema version 2 left it, with a
// job in it, and checks that opening it adds the inbox and keeps the job.
func TestMigration3OnV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "crate.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE schema_version (version INTEGER NOT NULL)`,
		migrations[0],
		migrations[1],
		`INSERT INTO schema_version (version) VALUES (2)`,
		`INSERT INTO jobs (source, album_id, artist, title, status, created_at, updated_at)
			VALUES ('deezer', '42', 'A', 'B', 'done', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	s, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore on v2: %v", err)
	}
	defer s.Close()
	if v, _ := s.Version(); v < 3 {
		t.Fatalf("version = %d, want at least 3", v)
	}
	if j, _ := s.Get(1); j == nil || j.AlbumID != "42" {
		t.Fatalf("v2 job lost: %+v", j)
	}
	if ok, err := s.AddInbox(&InboxItem{Origin: "fresh", Artist: "A", Title: "C"}); !ok || err != nil {
		t.Fatalf("AddInbox after migration = %v, %v", ok, err)
	}
}

func TestInboxDedupe(t *testing.T) {
	s, _ := openTemp(t)
	a := &InboxItem{Origin: "fresh", Artist: "AC/DC", Title: "Back in Black", DeezerID: "9", MBID: "m1", CoverURL: "https://c/1", ReleaseDate: "2025-01-02"}
	if ok, err := s.AddInbox(a); !ok || err != nil || a.ID == 0 || a.State != InboxNew {
		t.Fatalf("AddInbox = %v, %v, %+v", ok, err, a)
	}
	// Same album, different punctuation, case and origin: not added.
	b := &InboxItem{Origin: "weekly", Artist: "ac dc", Title: "BACK IN BLACK!"}
	if ok, err := s.AddInbox(b); ok || err != nil {
		t.Fatalf("duplicate AddInbox = %v, %v; want false", ok, err)
	}
	if has, _ := s.HasInbox("Ac-Dc", "back in black"); !has {
		t.Error("HasInbox = false for a normalized match")
	}
	// No Deezer match is stored as NULL and reads back empty.
	c := &InboxItem{Origin: "friend:contre95", Artist: "X", Title: "Y"}
	s.AddInbox(c)
	var null bool
	s.db.QueryRow(`SELECT deezer_id IS NULL FROM inbox WHERE id = ?`, c.ID).Scan(&null)
	if !null {
		t.Error("empty DeezerID not stored as NULL")
	}

	got, err := s.GetInbox(a.ID)
	if err != nil || got == nil || got.DeezerID != "9" || got.MBID != "m1" || got.CoverURL != "https://c/1" ||
		got.ReleaseDate != "2025-01-02" || got.CreatedAt.IsZero() || got.RequestedAt != nil {
		t.Fatalf("GetInbox = %+v, %v", got, err)
	}
	if missing, err := s.GetInbox(999); missing != nil || err != nil {
		t.Errorf("GetInbox(999) = %v, %v", missing, err)
	}

	list, _ := s.ListInbox(InboxNew, 10)
	if len(list) != 2 || list[0].ID != c.ID {
		t.Fatalf("ListInbox(new) = %+v, want 2 newest first", list)
	}
	if n, _ := s.CountInbox(InboxNew); n != 2 {
		t.Errorf("CountInbox(new) = %d", n)
	}
}

func TestInboxTransitions(t *testing.T) {
	s, _ := openTemp(t)
	a := &InboxItem{Origin: "fresh", Artist: "A", Title: "1"}
	b := &InboxItem{Origin: "fresh", Artist: "A", Title: "2"}
	c := &InboxItem{Origin: "fresh", Artist: "A", Title: "3"}
	for _, it := range []*InboxItem{a, b, c} {
		s.AddInbox(it)
	}

	if ok, _ := s.MarkInboxRequested(a.ID, InboxAuto, 7); !ok {
		t.Fatal("MarkInboxRequested(auto) = false")
	}
	if ok, _ := s.MarkInboxRequested(a.ID, InboxAccepted, 8); ok {
		t.Error("re-marked an auto item")
	}
	got, _ := s.GetInbox(a.ID)
	if got.State != InboxAuto || got.JobID != 7 || got.RequestedAt == nil {
		t.Errorf("auto item = %+v", got)
	}

	if ok, _ := s.DismissInbox(b.ID); !ok {
		t.Fatal("DismissInbox = false")
	}
	if ok, _ := s.MarkInboxRequested(b.ID, InboxAccepted, 9); ok {
		t.Error("accepted a dismissed item")
	}
	if ok, _ := s.DismissInbox(a.ID); ok {
		t.Error("dismissed an auto item")
	}

	if n, _ := s.CountAutoSince(time.Now().Add(-24 * time.Hour)); n != 1 {
		t.Errorf("CountAutoSince(24h) = %d, want 1", n)
	}
	if n, _ := s.CountAutoSince(time.Now().Add(time.Hour)); n != 0 {
		t.Errorf("CountAutoSince(future) = %d, want 0", n)
	}
	all, _ := s.ListInbox("", 10)
	if len(all) != 3 {
		t.Errorf("ListInbox(all) = %d items", len(all))
	}
}

func TestHasJob(t *testing.T) {
	s, _ := openTemp(t)
	j := &Job{Source: "deezer", AlbumID: "5"}
	s.Create(j)
	if has, _ := s.HasJob("deezer", "5"); !has {
		t.Error("HasJob = false for a queued job")
	}
	s.Cancel(j.ID)
	if has, _ := s.HasJob("deezer", "5"); has {
		t.Error("HasJob = true for a canceled job")
	}
	if has, _ := s.HasJob("deezer", "6"); has {
		t.Error("HasJob = true for an unknown album")
	}
}
