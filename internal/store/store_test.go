package store

import (
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "crate.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestSchemaVersion(t *testing.T) {
	s, path := openTemp(t)
	v, err := s.Version()
	if err != nil || v != len(migrations) {
		t.Fatalf("Version() = %d, %v; want %d", v, err, len(migrations))
	}
	s.Close()

	// Reopening must not re-run migrations (CREATE TABLE would fail).
	s2, err := NewStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if v, _ := s2.Version(); v != len(migrations) {
		t.Fatalf("version after reopen = %d", v)
	}
}

func TestCreateGetList(t *testing.T) {
	s, _ := openTemp(t)

	a := &Job{Source: "deezer", AlbumID: "1", Artist: "A", Title: "One", Year: 1999, CoverURL: "http://c/1"}
	b := &Job{Source: "deezer", AlbumID: "2", Artist: "B", Title: "Two"}
	for _, j := range []*Job{a, b} {
		if err := s.Create(j); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	if a.ID == 0 || b.ID <= a.ID || a.Status != StatusQueued {
		t.Fatalf("bad ids/status: %+v %+v", a, b)
	}

	got, err := s.Get(a.ID)
	if err != nil || got == nil {
		t.Fatalf("Get: %v %v", got, err)
	}
	if got.Artist != "A" || got.Year != 1999 || got.CoverURL != "http://c/1" || got.CreatedAt.IsZero() {
		t.Errorf("Get returned %+v", got)
	}

	if missing, err := s.Get(999); missing != nil || err != nil {
		t.Errorf("Get(999) = %v, %v; want nil, nil", missing, err)
	}

	list, err := s.List(10)
	if err != nil || len(list) != 2 || list[0].ID != b.ID {
		t.Fatalf("List = %+v, %v; want newest first", list, err)
	}
}

func TestQueueOrderAndCancel(t *testing.T) {
	s, _ := openTemp(t)
	a := &Job{Source: "deezer", AlbumID: "1"}
	b := &Job{Source: "deezer", AlbumID: "2"}
	s.Create(a)
	s.Create(b)

	next, _ := s.NextQueued()
	if next == nil || next.ID != a.ID {
		t.Fatalf("NextQueued = %+v, want job %d", next, a.ID)
	}

	if ok, err := s.Cancel(a.ID); !ok || err != nil {
		t.Fatalf("Cancel queued = %v, %v", ok, err)
	}
	next, _ = s.NextQueued()
	if next == nil || next.ID != b.ID {
		t.Fatalf("canceled job still picked: %+v", next)
	}

	// Only queued jobs can be canceled.
	s.Update(b.ID, StatusDownloading, 40, "")
	if ok, _ := s.Cancel(b.ID); ok {
		t.Error("canceled a downloading job")
	}
	if next, _ := s.NextQueued(); next != nil {
		t.Errorf("NextQueued = %+v, want none", next)
	}
}

func TestFindActive(t *testing.T) {
	s, _ := openTemp(t)
	a := &Job{Source: "deezer", AlbumID: "7"}
	s.Create(a)
	if j, _ := s.FindActive("deezer", "7"); j == nil || j.ID != a.ID {
		t.Fatalf("FindActive = %+v", j)
	}
	s.Update(a.ID, StatusDone, 100, "")
	if j, _ := s.FindActive("deezer", "7"); j != nil {
		t.Fatalf("finished job reported active: %+v", j)
	}
}

func TestRequeueInterrupted(t *testing.T) {
	s, _ := openTemp(t)
	jobs := map[string]*Job{}
	for _, st := range []string{StatusQueued, StatusDownloading, StatusImporting, StatusDone, StatusFailed, StatusCanceled} {
		j := &Job{Source: "deezer", AlbumID: st}
		s.Create(j)
		if st != StatusQueued {
			s.Update(j.ID, st, 50, "")
		}
		jobs[st] = j
	}

	n, err := s.RequeueInterrupted()
	if err != nil || n != 2 {
		t.Fatalf("RequeueInterrupted = %d, %v; want 2", n, err)
	}
	for st, j := range jobs {
		got, _ := s.Get(j.ID)
		want := st
		if st == StatusDownloading || st == StatusImporting {
			want = StatusQueued
		}
		if got.Status != want {
			t.Errorf("%s job now %s, want %s", st, got.Status, want)
		}
	}
}
