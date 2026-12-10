package ask

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"tlmsc/internal/crate"
	"tlmsc/internal/store"
)

// scriptModel answers each call with the next reply, in two deltas so the
// fence filter is exercised, and keeps the requests.
type scriptModel struct {
	replies  []string
	requests []Request
}

func (m *scriptModel) Stream(ctx context.Context, req Request, onText func(string)) (string, error) {
	m.requests = append(m.requests, req)
	if len(m.requests) > len(m.replies) {
		return "", fmt.Errorf("no reply %d", len(m.requests))
	}
	r := m.replies[len(m.requests)-1]
	half := len(r) / 2
	onText(r[:half])
	onText(r[half:])
	return r, nil
}

// countingCrate records every call to the read-only port.
type countingCrate struct{ calls []string }

func (c *countingCrate) Search(q string) crate.SearchResult {
	c.calls = append(c.calls, "search:"+q)
	return crate.SearchResult{Candidates: []crate.Candidate{{Source: "deezer", AlbumID: "555", Artist: "Daft Punk", Title: "Homework"}}}
}
func (c *countingCrate) LibraryHas(a, t string) (bool, error) {
	c.calls = append(c.calls, "has:"+a+"/"+t)
	return true, nil
}
func (c *countingCrate) Jobs(n int) ([]store.Job, error) {
	c.calls = append(c.calls, "jobs")
	return []store.Job{{ID: 7, Artist: "Air", Title: "Moon Safari", Status: store.StatusQueued}}, nil
}
func (c *countingCrate) Inbox(state string) ([]store.InboxItem, error) {
	c.calls = append(c.calls, "inbox:"+state)
	if err := crate.CheckInboxState(state); err != nil {
		return nil, err
	}
	return []store.InboxItem{{ID: 3, Artist: "Bonobo", Title: "Migration", DeezerID: "999", State: "new"}}, nil
}

func block(json string) string {
	return "\n```crate-actions\n" + json + "\n```"
}

func collect(t *testing.T, s *Service, key, q string) (string, *Result, error) {
	t.Helper()
	var sb strings.Builder
	res, err := s.Ask(context.Background(), key, q, func(e Event) {
		if e.Kind == "text" {
			sb.WriteString(e.Text)
		}
	})
	return sb.String(), res, err
}

func TestWriteActionsBecomeButtonsAndNeverRun(t *testing.T) {
	m := &scriptModel{replies: []string{
		"Checking." + block(`{"actions":[{"tool":"list_jobs","args":{}},{"tool":"inbox_list","args":{}}]}`),
		"Here you go." + block(`{"actions":[
			{"tool":"request_download","args":{"source":"deezer","id":"999"}},
			{"tool":"request_download","args":{"source":"deezer","id":"999"}},
			{"tool":"cancel_job","args":{"id":7}},
			{"tool":"inbox_accept","args":{"id":"3"}}]}`),
	}}
	c := &countingCrate{}
	s := New(m, c, Options{})
	shown, res, err := collect(t, s, "k", "what's going on?")
	if err != nil {
		t.Fatal(err)
	}
	// Only the reads ran; the port has no write methods at all.
	if strings.Join(c.calls, ",") != "jobs,inbox:new" {
		t.Errorf("crate calls %v", c.calls)
	}
	if len(res.Actions) != 3 {
		t.Fatalf("actions %+v (want the duplicate dropped)", res.Actions)
	}
	want := []Action{
		{Tool: "request_download", Source: "deezer", AlbumID: "999", Label: "Bonobo – Migration"},
		{Tool: "cancel_job", ID: 7, Label: "Air – Moon Safari"},
		{Tool: "inbox_accept", ID: 3, Label: "Bonobo – Migration"},
	}
	for i, w := range want {
		if res.Actions[i] != w {
			t.Errorf("action %d = %+v, want %+v", i, res.Actions[i], w)
		}
	}
	if strings.Contains(shown, "crate-actions") || strings.Contains(shown, "request_download") {
		t.Errorf("block shown: %q", shown)
	}
}

func TestMalformedAndUnknownActions(t *testing.T) {
	cases := []struct {
		reply string
		note  string
	}{
		{"Hm." + block(`{"actions":[{"tool":"search_release"`), "wasn't valid JSON"},
		{"Hm.\n```crate-actions\nnot json at all", "wasn't valid JSON"},
		{"Hm." + block(`{"actions":[{"tool":"rm_rf","args":{}}]}`), `unknown action "rm_rf"`},
		{"Hm." + block(`{"actions":[{"tool":"request_download","args":{"source":"deezer","id":"--exec"}}]}`), "invalid album"},
		{"Hm." + block(`{"actions":[{"tool":"request_download","args":{"source":"ftp","id":"1"}}]}`), "invalid album"},
		{"Hm." + block(`{"actions":[{"tool":"cancel_job","args":{"id":-1}}]}`), "valid job id"},
		{"Hm." + block(`{"actions":[{"tool":"inbox_accept","args":{"id":"x"}}]}`), "valid item id"},
		{"Hm." + block(`{"actions":[]}`) + block(`{"actions":[]}`), "second actions block"},
	}
	for _, c := range cases {
		m := &scriptModel{replies: []string{c.reply}}
		cr := &countingCrate{}
		_, res, err := collect(t, New(m, cr, Options{}), "k", "q")
		if err != nil {
			t.Errorf("%q: %v", c.reply, err)
			continue
		}
		if len(res.Actions) != 0 || len(cr.calls) != 0 || len(m.requests) != 1 {
			t.Errorf("%q: actions %+v, calls %v, %d rounds", c.reply, res.Actions, cr.calls, len(m.requests))
		}
		if !strings.Contains(strings.Join(res.Notes, " "), c.note) {
			t.Errorf("%q: notes %v, want %q", c.reply, res.Notes, c.note)
		}
	}
}

func TestMaxRounds(t *testing.T) {
	again := "Still looking." + block(`{"actions":[{"tool":"search_release","args":{"query":"x"}}]}`)
	m := &scriptModel{replies: []string{again, again, again, again, again, again}}
	c := &countingCrate{}
	_, res, err := collect(t, New(m, c, Options{}), "k", "loop forever")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.requests) != 4 || res.Rounds != 4 {
		t.Errorf("%d model calls, %d rounds; want 4", len(m.requests), res.Rounds)
	}
	if len(c.calls) != 3 {
		t.Errorf("%d tool runs, want 3 (none after the last round)", len(c.calls))
	}
	if !strings.Contains(strings.Join(res.Notes, " "), "Stopped after 4 rounds") {
		t.Errorf("notes %v", res.Notes)
	}
}

func TestToolResultsAreDataAndHistoryIsKept(t *testing.T) {
	m := &scriptModel{replies: []string{
		block(`{"actions":[{"tool":"library_has","args":{"artist":"Air","title":"Moon Safari"}},{"tool":"search_release","args":{"query":""}}]}`),
		"You have it.",
		"Second answer.",
	}}
	s := New(m, &countingCrate{}, Options{})
	if _, _, err := collect(t, s, "k", "do I have moon safari?"); err != nil {
		t.Fatal(err)
	}
	results := m.requests[1].Messages[2].Content
	if !strings.HasPrefix(results, resultsPrefix) || !strings.Contains(results, `"in_library":true`) ||
		!strings.Contains(results, `"error":"query must be 1 to 200 characters"`) {
		t.Errorf("tool results %q", results)
	}
	if _, _, err := collect(t, s, "k", "and now?"); err != nil {
		t.Fatal(err)
	}
	msgs := m.requests[2].Messages
	if len(msgs) != 5 || msgs[0].Content != "do I have moon safari?" || msgs[3].Content != "You have it." || msgs[4].Content != "and now?" {
		t.Errorf("history %+v", msgs)
	}
	// Another session starts fresh.
	m.replies = append(m.replies, "Hi.")
	if _, _, err := collect(t, s, "other", "hello"); err != nil {
		t.Fatal(err)
	}
	if n := len(m.requests[3].Messages); n != 1 {
		t.Errorf("other session sent %d messages", n)
	}
}

func TestConversationTTLTurnsAndReset(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	m := &scriptModel{}
	for i := 0; i < 30; i++ {
		m.replies = append(m.replies, fmt.Sprintf("a%d", i))
	}
	s := New(m, &countingCrate{}, Options{MaxTurns: 2, TTL: time.Minute, Now: func() time.Time { return now }})
	for i := 0; i < 3; i++ {
		if _, _, err := collect(t, s, "k", fmt.Sprintf("q%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if msgs := m.requests[2].Messages; len(msgs) != 5 {
		t.Errorf("third question sent %d messages, want 5", len(msgs))
	}
	collect(t, s, "k", "q3")
	if msgs := m.requests[3].Messages; len(msgs) != 5 || msgs[0].Content != "q1" {
		t.Errorf("trim to 2 turns: %+v", msgs)
	}
	now = now.Add(2 * time.Minute)
	collect(t, s, "k", "after ttl")
	if n := len(m.requests[4].Messages); n != 1 {
		t.Errorf("after the TTL sent %d messages, want 1", n)
	}
	s.Reset("k")
	collect(t, s, "k", "after reset")
	if n := len(m.requests[5].Messages); n != 1 {
		t.Errorf("after reset sent %d messages, want 1", n)
	}
}

func TestFailedTurnIsNotKeptAndBusyIsRefused(t *testing.T) {
	m := &scriptModel{} // no replies: every call fails
	s := New(m, &countingCrate{}, Options{})
	if _, _, err := collect(t, s, "k", "q"); err == nil {
		t.Fatal("no error from a failing model")
	}
	m.replies = []string{"x", "y"}
	m.requests = nil
	if _, _, err := collect(t, s, "k", "again"); err != nil {
		t.Fatal(err)
	}
	if len(m.requests[0].Messages) != 1 {
		t.Errorf("failed turn kept: %+v", m.requests[0].Messages)
	}

	if _, _, err := s.conv.begin("busy"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := collect(t, s, "busy", "q"); err == nil {
		t.Error("a second question in a busy session was accepted")
	}
	if _, _, err := collect(t, s, "k", strings.Repeat("x", maxQuestionRunes+1)); err == nil {
		t.Error("an overlong question was accepted")
	}
}

func TestFenceFilter(t *testing.T) {
	cases := []struct {
		pieces []string
		want   string
	}{
		{[]string{"plain ", "text"}, "plain text"},
		{[]string{"answer\n`", "``crate-", "actions\n{}\n```"}, "answer\n"},
		{[]string{"code: ``", "`go\nx\n```"}, "code: ```go\nx\n```"},
		{[]string{"ends with `"}, "ends with `"},
	}
	for _, c := range cases {
		var f fenceFilter
		var sb strings.Builder
		for _, p := range c.pieces {
			sb.WriteString(f.Write(p))
		}
		sb.WriteString(f.Flush())
		if sb.String() != c.want {
			t.Errorf("%q -> %q, want %q", c.pieces, sb.String(), c.want)
		}
	}
}

func TestParseReplyProse(t *testing.T) {
	prose, calls, notes := ParseReply("  Hello.  " + block(`{"actions":[{"tool":"list_jobs"}]}`))
	if prose != "Hello." || len(calls) != 1 || calls[0].Tool != "list_jobs" || len(notes) != 0 {
		t.Errorf("prose %q calls %+v notes %v", prose, calls, notes)
	}
	var many []string
	for i := 0; i < maxCalls+2; i++ {
		many = append(many, `{"tool":"list_jobs"}`)
	}
	_, calls, notes = ParseReply(block(`{"actions":[` + strings.Join(many, ",") + `]}`))
	if len(calls) != maxCalls || len(notes) != 1 {
		t.Errorf("%d calls, notes %v", len(calls), notes)
	}
}
