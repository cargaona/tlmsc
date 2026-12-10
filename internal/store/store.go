package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Job statuses. A job moves queued -> downloading -> importing -> done, and
// ends in failed or canceled when it does not get there.
const (
	StatusQueued      = "queued"
	StatusDownloading = "downloading"
	StatusImporting   = "importing"
	StatusDone        = "done"
	StatusFailed      = "failed"
	StatusCanceled    = "canceled"
)

// Job is one album request and how far it got.
type Job struct {
	ID       int64  `json:"id"`
	Source   string `json:"source"`
	AlbumID  string `json:"album_id"`
	Artist   string `json:"artist"`
	Title    string `json:"title"`
	Year     int    `json:"year"`
	CoverURL string `json:"cover_url"`
	Status   string `json:"status"`
	Percent  int    `json:"percent"`
	Reason   string `json:"reason"`
	// Folder is the staging folder rip downloaded the album into, kept so a
	// failed import can be retried. Internal: not part of the API.
	Folder string `json:"-"`
	// ServedBy is where the album actually came from, read off Folder (see
	// ServedBy); empty until the download has landed.
	ServedBy  string    `json:"served_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Active reports whether the job is still waiting or being worked on.
func (j *Job) Active() bool {
	return j.Status == StatusQueued || j.Status == StatusDownloading || j.Status == StatusImporting
}

// slskdFolderTag ends the staging folder of an album Soulseek served; it
// matches slskd.FolderTag.
const slskdFolderTag = "[slskd]"

// ServedBy is the source that served a job, from its staging folder:
// "slskd" for a folder slskd filled, else the job's source, and "" while
// there is no folder yet. Deriving it from the folder keeps it out of the
// schema.
func ServedBy(source, folder string) string {
	switch {
	case folder == "":
		return ""
	case strings.HasSuffix(filepath.Base(folder), slskdFolderTag):
		return "slskd"
	}
	return source
}

// migrations are applied in order; the index+1 of each is its schema version.
// Append only: never edit one that has shipped.
var migrations = []string{
	`CREATE TABLE jobs (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		source     TEXT    NOT NULL,
		album_id   TEXT    NOT NULL,
		artist     TEXT    NOT NULL DEFAULT '',
		title      TEXT    NOT NULL DEFAULT '',
		year       INTEGER NOT NULL DEFAULT 0,
		cover_url  TEXT    NOT NULL DEFAULT '',
		status     TEXT    NOT NULL,
		percent    INTEGER NOT NULL DEFAULT 0,
		reason     TEXT    NOT NULL DEFAULT '',
		created_at TEXT    NOT NULL,
		updated_at TEXT    NOT NULL
	);
	CREATE INDEX jobs_status ON jobs(status, id);`,
	`ALTER TABLE jobs ADD COLUMN folder TEXT NOT NULL DEFAULT '';`,
	// 3: the inbox of albums suggested by ListenBrainz (see inbox.go).
	`CREATE TABLE inbox (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		origin       TEXT    NOT NULL,
		artist       TEXT    NOT NULL,
		title        TEXT    NOT NULL,
		norm_artist  TEXT    NOT NULL,
		norm_title   TEXT    NOT NULL,
		release_date TEXT    NOT NULL DEFAULT '',
		cover_url    TEXT    NOT NULL DEFAULT '',
		mbid         TEXT    NOT NULL DEFAULT '',
		deezer_id    TEXT,
		state        TEXT    NOT NULL,
		job_id       INTEGER,
		created_at   TEXT    NOT NULL,
		requested_at TEXT,
		UNIQUE (norm_artist, norm_title)
	);
	CREATE INDEX inbox_state ON inbox(state, id);`,
	// 4: Web Push subscriptions (TLM-20).
	pushSubscriptionsMigration,
}

// Store keeps jobs in a SQLite file.
type Store struct {
	db *sql.DB
}

// NewStore opens (creating if needed) the database at path and brings its
// schema up to date.
func NewStore(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create db directory: %w", err)
		}
	}

	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("failed to open db: %w", err)
	}
	// One connection: a single-user service, and it makes SQLite's locking a
	// non-issue.
	db.SetMaxOpenConns(1)

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error {
	return s.db.Close()
}

// migrate applies every migration not yet recorded in schema_version,
// which holds one row per applied version. An empty migration is a reserved
// number whose branch has not landed: it is skipped and left unrecorded, so
// a later migration can be applied before it and it still runs when it
// arrives.
func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("failed to create schema_version: %w", err)
	}

	applied, err := s.appliedVersions()
	if err != nil {
		return err
	}

	for i, m := range migrations {
		version := i + 1
		if m == "" || applied[version] {
			continue
		}
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("failed to begin migration %d: %w", version, err)
		}
		if _, err := tx.Exec(m); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d failed: %w", version, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, version); err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to record schema version %d: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("failed to commit migration %d: %w", version, err)
		}
	}
	return nil
}

// appliedVersions reads the set of applied migrations. schema_version used
// to hold a single row, the highest version, with every one below it
// applied; such a table is rewritten to one row per version first.
func (s *Store) appliedVersions() (map[int]bool, error) {
	rows, err := s.db.Query(`SELECT version FROM schema_version`)
	if err != nil {
		return nil, fmt.Errorf("failed to read schema version: %w", err)
	}
	defer rows.Close()

	applied := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("failed to read schema version: %w", err)
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read schema version: %w", err)
	}
	rows.Close()

	if len(applied) != 1 {
		return applied, nil
	}
	var legacy int
	for v := range applied {
		legacy = v
	}
	if legacy <= 1 {
		return applied, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("failed to begin schema_version rewrite: %w", err)
	}
	for v := 1; v < legacy; v++ {
		if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, v); err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("failed to record schema version %d: %w", v, err)
		}
		applied[v] = true
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit schema_version rewrite: %w", err)
	}
	return applied, nil
}

// Version returns the schema version the database is at.
func (s *Store) Version() (int, error) {
	var version int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return 0, fmt.Errorf("failed to read schema version: %w", err)
	}
	return version, nil
}

const jobColumns = `id, source, album_id, artist, title, year, cover_url, status, percent, reason, folder, created_at, updated_at`

func now() time.Time {
	return time.Now().UTC()
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// scanJob reads one jobs row; scan is a *sql.Row's or *sql.Rows' Scan.
func scanJob(scan func(dest ...any) error) (*Job, error) {
	var j Job
	var created, updated string
	if err := scan(&j.ID, &j.Source, &j.AlbumID, &j.Artist, &j.Title, &j.Year, &j.CoverURL,
		&j.Status, &j.Percent, &j.Reason, &j.Folder, &created, &updated); err != nil {
		return nil, err
	}
	j.ServedBy = ServedBy(j.Source, j.Folder)
	j.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	j.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return &j, nil
}

// Create inserts a new queued job and fills in its ID, status and times.
func (s *Store) Create(j *Job) error {
	t := now()
	j.Status = StatusQueued
	j.Percent = 0
	j.Reason = ""
	j.CreatedAt = t
	j.UpdatedAt = t

	res, err := s.db.Exec(`INSERT INTO jobs (source, album_id, artist, title, year, cover_url, status, percent, reason, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.Source, j.AlbumID, j.Artist, j.Title, j.Year, j.CoverURL, j.Status, j.Percent, j.Reason,
		formatTime(t), formatTime(t))
	if err != nil {
		return fmt.Errorf("failed to insert job: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("failed to read job id: %w", err)
	}
	j.ID = id
	return nil
}

// Get returns the job with the given id, or nil if there is none.
func (s *Store) Get(id int64) (*Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE id = ?`, id).Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get job %d: %w", id, err)
	}
	return j, nil
}

// FindActive returns an unfinished job for the same album, or nil.
func (s *Store) FindActive(source, albumID string) (*Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobColumns+` FROM jobs
		WHERE source = ? AND album_id = ? AND status IN (?, ?, ?)
		ORDER BY id LIMIT 1`,
		source, albumID, StatusQueued, StatusDownloading, StatusImporting).Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to find active job: %w", err)
	}
	return j, nil
}

// List returns up to limit jobs, newest first.
func (s *Store) List(limit int) ([]Job, error) {
	rows, err := s.db.Query(`SELECT `+jobColumns+` FROM jobs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to list jobs: %w", err)
	}
	defer rows.Close()

	jobs := []Job{}
	for rows.Next() {
		j, err := scanJob(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("failed to scan job: %w", err)
		}
		jobs = append(jobs, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list jobs: %w", err)
	}
	return jobs, nil
}

// NextQueued returns the oldest queued job, or nil if none is waiting.
func (s *Store) NextQueued() (*Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE status = ? ORDER BY id LIMIT 1`, StatusQueued).Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get next queued job: %w", err)
	}
	return j, nil
}

// Update sets a job's status, percent and reason.
func (s *Store) Update(id int64, status string, percent int, reason string) error {
	_, err := s.db.Exec(`UPDATE jobs SET status = ?, percent = ?, reason = ?, updated_at = ? WHERE id = ?`,
		status, percent, reason, formatTime(now()), id)
	if err != nil {
		return fmt.Errorf("failed to update job %d: %w", id, err)
	}
	return nil
}

// SetFolder records the staging folder a job's album was downloaded into.
func (s *Store) SetFolder(id int64, folder string) error {
	_, err := s.db.Exec(`UPDATE jobs SET folder = ?, updated_at = ? WHERE id = ?`, folder, formatTime(now()), id)
	if err != nil {
		return fmt.Errorf("failed to set folder of job %d: %w", id, err)
	}
	return nil
}

// StartImport moves a failed job to importing, for a retried import, and
// reports whether it did; false means the job was not failed (or another
// retry took it first).
func (s *Store) StartImport(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = ?, percent = 100, reason = '', updated_at = ? WHERE id = ? AND status = ?`,
		StatusImporting, formatTime(now()), id, StatusFailed)
	if err != nil {
		return false, fmt.Errorf("failed to start import of job %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to start import of job %d: %w", id, err)
	}
	return n == 1, nil
}

// Cancel marks a job canceled if, and only if, it is still queued. It
// reports whether it did.
func (s *Store) Cancel(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		StatusCanceled, formatTime(now()), id, StatusQueued)
	if err != nil {
		return false, fmt.Errorf("failed to cancel job %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to cancel job %d: %w", id, err)
	}
	return n == 1, nil
}

// Start moves a queued job to downloading and reports whether it did; false
// means it was canceled (or taken) in the meantime.
func (s *Store) Start(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = ?, percent = 0, reason = '', updated_at = ? WHERE id = ? AND status = ?`,
		StatusDownloading, formatTime(now()), id, StatusQueued)
	if err != nil {
		return false, fmt.Errorf("failed to start job %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to start job %d: %w", id, err)
	}
	return n == 1, nil
}

// RequeueInterrupted puts jobs that were downloading or importing when the
// process stopped back in the queue, and returns how many it moved.
//
// Importing is included: the files are still in staging, rip skips tracks it
// already has, and the import then runs again.
func (s *Store) RequeueInterrupted() (int, error) {
	res, err := s.db.Exec(`UPDATE jobs SET status = ?, percent = 0, updated_at = ? WHERE status IN (?, ?)`,
		StatusQueued, formatTime(now()), StatusDownloading, StatusImporting)
	if err != nil {
		return 0, fmt.Errorf("failed to requeue interrupted jobs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to requeue interrupted jobs: %w", err)
	}
	return int(n), nil
}
