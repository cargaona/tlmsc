package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestServedByFollowsFolder(t *testing.T) {
	s, _ := openTemp(t)
	j := &Job{Source: "deezer", AlbumID: "1"}
	s.Create(j)
	if got, _ := s.Get(j.ID); got.ServedBy != "" {
		t.Errorf("served by %q before any download", got.ServedBy)
	}
	s.SetFolder(j.ID, "/staging/A - T (2020) [slskd]")
	if got, _ := s.Get(j.ID); got.ServedBy != "slskd" {
		t.Errorf("slskd folder served by %q", got.ServedBy)
	}
	s.SetFolder(j.ID, "/staging/A - T (2020) [FLAC] [16B-44.1kHz]")
	if got, _ := s.Get(j.ID); got.ServedBy != "deezer" {
		t.Errorf("rip folder served by %q", got.ServedBy)
	}
}

func TestServedByInJobJSON(t *testing.T) {
	data, _ := json.Marshal(Job{Source: "deezer", ServedBy: "slskd", Folder: "/staging/x [slskd]"})
	if s := string(data); !strings.Contains(s, `"served_by":"slskd"`) || strings.Contains(s, "/staging") {
		t.Errorf("job JSON = %s", s)
	}
}
