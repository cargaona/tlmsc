package mcpserver

import (
	"testing"

	"tlmsc/internal/store"
)

func TestListJobsShowsServingSource(t *testing.T) {
	svc, st := newTestService(t)
	cs := connect(t, svc)

	j := &store.Job{Source: "deezer", AlbumID: "1", Artist: "A", Title: "T"}
	st.Create(j)
	st.Update(j.ID, store.StatusDone, 100, "")
	st.SetFolder(j.ID, "/staging/A - T (2020) [slskd]")

	var jobs ListJobsOutput
	call(t, cs, "list_jobs", map[string]any{}, &jobs)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].ServedBy != "slskd" || jobs.Jobs[0].Source != "deezer" {
		t.Errorf("list_jobs = %+v", jobs)
	}
}
