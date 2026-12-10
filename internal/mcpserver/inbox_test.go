package mcpserver

import (
	"strings"
	"testing"

	"tlmsc/internal/store"
)

func TestInboxTools(t *testing.T) {
	svc, st := newTestService(t)
	cs := connect(t, svc)

	matched := &store.InboxItem{Origin: "weekly", Artist: "Daft Punk", Title: "Discovery", DeezerID: "302127"}
	unmatched := &store.InboxItem{Origin: "friend:contre95", Artist: "X", Title: "Y"}
	st.AddInbox(matched)
	st.AddInbox(unmatched)

	var list InboxListOutput
	call(t, cs, "inbox_list", map[string]any{}, &list)
	if len(list.Items) != 2 || list.Items[1].ID != matched.ID || list.Items[1].DeezerID != "302127" || list.Items[0].Origin != "friend:contre95" {
		t.Fatalf("inbox_list = %+v", list)
	}

	var accepted InboxActionOutput
	call(t, cs, "inbox_accept", map[string]any{"inbox_id": matched.ID}, &accepted)
	if accepted.Item.State != store.InboxAccepted || accepted.Job == nil || accepted.Job.AlbumID != "302127" || accepted.Item.JobID != accepted.Job.ID {
		t.Fatalf("inbox_accept = %+v", accepted)
	}

	res := call(t, cs, "inbox_accept", map[string]any{"inbox_id": unmatched.ID}, nil)
	if !res.IsError || !strings.Contains(errorText(res), "no Deezer match") {
		t.Errorf("accept unmatched: %v %q", res.IsError, errorText(res))
	}

	var dismissed InboxActionOutput
	call(t, cs, "inbox_dismiss", map[string]any{"inbox_id": unmatched.ID}, &dismissed)
	if dismissed.Item.State != store.InboxDismissed {
		t.Errorf("inbox_dismiss = %+v", dismissed)
	}

	if res := call(t, cs, "inbox_dismiss", map[string]any{"inbox_id": 999}, nil); !res.IsError || !strings.Contains(errorText(res), "no inbox item") {
		t.Errorf("dismiss unknown: %q", errorText(res))
	}
	if res := call(t, cs, "inbox_list", map[string]any{"state": "bogus"}, nil); !res.IsError {
		t.Error("bogus state was not a tool error")
	}

	call(t, cs, "inbox_list", map[string]any{"state": "all"}, &list)
	if len(list.Items) != 2 {
		t.Errorf("all = %+v", list)
	}
	call(t, cs, "inbox_list", map[string]any{}, &list)
	if len(list.Items) != 0 {
		t.Errorf("new after decisions = %+v", list)
	}
}
