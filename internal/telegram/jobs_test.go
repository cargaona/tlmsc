package telegram

import (
	"strings"
	"testing"

	"tlmsc/internal/store"
)

func TestJobStatusText(t *testing.T) {
	base := store.Job{Artist: "AC/DC", Title: "Back In Black"}
	cases := map[string]struct {
		status, reason string
		percent        int
		want           string
	}{
		"queued":       {store.StatusQueued, "", 0, "Queued for download"},
		"downloading":  {store.StatusDownloading, "", 40, "Downloading\\.\\.\\. 40%"},
		"importing":    {store.StatusImporting, "", 100, "Importing to library"},
		"done":         {store.StatusDone, "", 100, "Imported to library"},
		"done nothing": {store.StatusDone, "Downloaded; nothing new.", 100, "Downloaded; nothing new\\."},
		"failed":       {store.StatusFailed, "Download failed: login (expired)", 0, "login \\(expired\\)"},
		"canceled":     {store.StatusCanceled, "", 0, "Canceled"},
		"import fail":  {store.StatusFailed, "Downloaded, but the import failed: beets imported nothing", 100, "Use /import to retry\\."},
	}
	for name, c := range cases {
		j := base
		j.Status, j.Reason, j.Percent = c.status, c.reason, c.percent
		got := jobStatusText(j)
		if !strings.HasPrefix(got, "*AC/DC \\- Back In Black*") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q does not contain %q", name, got, c.want)
		}
	}
}
