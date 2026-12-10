package web

import (
	"net/http/httptest"
	"strings"
	"testing"

	"tlmsc/internal/store"
)

// A queue row says where a downloaded album came from.
func TestQueueShowsServingSource(t *testing.T) {
	e := newTestEnv(t, "", nil)
	for _, folder := range []string{"/staging/A - Soul (2020) [slskd]", "/staging/A - Deez (2020) [FLAC]", ""} {
		j := &store.Job{Source: "deezer", AlbumID: "1", Artist: "Artist", Title: "T"}
		e.store.Create(j)
		e.store.Update(j.ID, store.StatusDone, 100, "")
		e.store.SetFolder(j.ID, folder)
	}
	body := e.do(htmx(httptest.NewRequest("GET", "/queue", nil))).Body.String()
	mustContain(t, body, "via Soulseek", "via Deezer")
	if n := strings.Count(body, `class="job-source"`); n != 2 {
		t.Errorf("%d source labels, want 2 (none for a job with no folder)", n)
	}
}
