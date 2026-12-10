package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Inbox states. An item arrives new (or auto, when it was requested on its
// own), and the user moves a new one to accepted or dismissed.
const (
	InboxNew       = "new"
	InboxAccepted  = "accepted"
	InboxDismissed = "dismissed"
	InboxAuto      = "auto"
)

// InboxItem is one album suggested for the library.
type InboxItem struct {
	ID int64 `json:"id"`
	// Origin is where the suggestion came from: "fresh", "weekly" or
	// "friend:<user>".
	Origin      string `json:"origin"`
	Artist      string `json:"artist"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date,omitempty"`
	CoverURL    string `json:"cover_url,omitempty"`
	// MBID is the MusicBrainz release (or release group) id, if known.
	MBID string `json:"mbid,omitempty"`
	// DeezerID is the matched Deezer album; empty (NULL) when no search
	// result matched, and then the item cannot be accepted.
	DeezerID string `json:"deezer_id,omitempty"`
	State    string `json:"state"`
	// JobID is the download job, once one was requested.
	JobID       int64      `json:"job_id,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	RequestedAt *time.Time `json:"requested_at,omitempty"`
}

// NormalizeName lowercases s and keeps only letters and digits, so "AC/DC"
// and "ac dc" compare equal. The inbox is unique on the normalized artist
// and title.
func NormalizeName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

const inboxColumns = `id, origin, artist, title, release_date, cover_url, mbid, deezer_id, state, job_id, created_at, requested_at`

func scanInbox(scan func(dest ...any) error) (*InboxItem, error) {
	var it InboxItem
	var deezerID sql.NullString
	var jobID sql.NullInt64
	var created string
	var requested sql.NullString
	if err := scan(&it.ID, &it.Origin, &it.Artist, &it.Title, &it.ReleaseDate, &it.CoverURL, &it.MBID,
		&deezerID, &it.State, &jobID, &created, &requested); err != nil {
		return nil, err
	}
	it.DeezerID = deezerID.String
	it.JobID = jobID.Int64
	it.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	if requested.Valid {
		if t, err := time.Parse(time.RFC3339Nano, requested.String); err == nil {
			it.RequestedAt = &t
		}
	}
	return &it, nil
}

func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// AddInbox inserts a new inbox item and fills in its ID, state and time.
// It reports false, and inserts nothing, when the inbox already has an
// album with the same normalized artist and title.
func (s *Store) AddInbox(it *InboxItem) (bool, error) {
	t := now()
	res, err := s.db.Exec(`INSERT INTO inbox (origin, artist, title, norm_artist, norm_title, release_date, cover_url, mbid, deezer_id, state, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (norm_artist, norm_title) DO NOTHING`,
		it.Origin, it.Artist, it.Title, NormalizeName(it.Artist), NormalizeName(it.Title),
		it.ReleaseDate, it.CoverURL, it.MBID, nullString(it.DeezerID), InboxNew, formatTime(t))
	if err != nil {
		return false, fmt.Errorf("failed to insert inbox item: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to insert inbox item: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	id, err := res.LastInsertId()
	if err != nil {
		return false, fmt.Errorf("failed to read inbox item id: %w", err)
	}
	it.ID, it.State, it.CreatedAt = id, InboxNew, t
	return true, nil
}

// HasInbox reports whether the inbox already has the album, in any state.
func (s *Store) HasInbox(artist, title string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox WHERE norm_artist = ? AND norm_title = ?`,
		NormalizeName(artist), NormalizeName(title)).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("failed to look up inbox item: %w", err)
	}
	return n > 0, nil
}

// GetInbox returns the inbox item with the given id, or nil if there is
// none.
func (s *Store) GetInbox(id int64) (*InboxItem, error) {
	it, err := scanInbox(s.db.QueryRow(`SELECT `+inboxColumns+` FROM inbox WHERE id = ?`, id).Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get inbox item %d: %w", id, err)
	}
	return it, nil
}

// ListInbox returns up to limit inbox items in the given state (any state
// when it is ""), newest first.
func (s *Store) ListInbox(state string, limit int) ([]InboxItem, error) {
	var rows *sql.Rows
	var err error
	if state == "" {
		rows, err = s.db.Query(`SELECT `+inboxColumns+` FROM inbox ORDER BY id DESC LIMIT ?`, limit)
	} else {
		rows, err = s.db.Query(`SELECT `+inboxColumns+` FROM inbox WHERE state = ? ORDER BY id DESC LIMIT ?`, state, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to list inbox: %w", err)
	}
	defer rows.Close()

	items := []InboxItem{}
	for rows.Next() {
		it, err := scanInbox(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("failed to scan inbox item: %w", err)
		}
		items = append(items, *it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list inbox: %w", err)
	}
	return items, nil
}

// CountInbox returns how many inbox items are in the given state.
func (s *Store) CountInbox(state string) (int, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox WHERE state = ?`, state).Scan(&n); err != nil {
		return 0, fmt.Errorf("failed to count inbox: %w", err)
	}
	return n, nil
}

// CountAutoSince returns how many items were requested automatically at or
// after since.
func (s *Store) CountAutoSince(since time.Time) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox WHERE state = ? AND requested_at >= ?`,
		InboxAuto, formatTime(since)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("failed to count auto requests: %w", err)
	}
	return n, nil
}

// MarkInboxRequested moves a new item to state (accepted or auto) and links
// its job. It reports false when the item was not new (another click got
// there first, or it was dismissed).
func (s *Store) MarkInboxRequested(id int64, state string, jobID int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE inbox SET state = ?, job_id = ?, requested_at = ? WHERE id = ? AND state = ?`,
		state, jobID, formatTime(now()), id, InboxNew)
	if err != nil {
		return false, fmt.Errorf("failed to mark inbox item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to mark inbox item %d: %w", id, err)
	}
	return n == 1, nil
}

// DismissInbox moves a new item to dismissed and reports whether it did.
func (s *Store) DismissInbox(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE inbox SET state = ? WHERE id = ? AND state = ?`, InboxDismissed, id, InboxNew)
	if err != nil {
		return false, fmt.Errorf("failed to dismiss inbox item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to dismiss inbox item %d: %w", id, err)
	}
	return n == 1, nil
}

// HasJob reports whether any job that was not canceled exists for the
// album.
func (s *Store) HasJob(source, albumID string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE source = ? AND album_id = ? AND status != ?`,
		source, albumID, StatusCanceled).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("failed to look up jobs: %w", err)
	}
	return n > 0, nil
}
