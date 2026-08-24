package telegram

import (
	"encoding/json"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// The routing layer is hand-rolled around a library that predates topics, so
// the parts that decide *where* a reply goes are the parts worth pinning down.

func TestThreadOf(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"forum topic", `{"message":{"message_thread_id":42,"is_topic_message":true}}`, 42},
		{"general topic sends no thread", `{"message":{"chat":{"id":-100}}}`, 0},
		{"private chat", `{"message":{"chat":{"id":777}}}`, 0},
		// A reply-thread in a plain group also carries message_thread_id, but it
		// is not a destination: echoing it back on send is an error.
		{"reply thread is not a topic", `{"message":{"message_thread_id":9,"is_topic_message":false}}`, 0},
		{"callback from topic", `{"callback_query":{"message":{"message_thread_id":7,"is_topic_message":true}}}`, 7},
		{"garbage does not panic", `not json`, 0},
	}
	for _, c := range cases {
		if got := threadOf(json.RawMessage(c.raw)); got != c.want {
			t.Errorf("%s: threadOf = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestJobIDRoundTrip(t *testing.T) {
	// Supergroup ids are negative and contain no underscore, but the field count
	// is what the parser keys on — pin both.
	for _, tgt := range []Target{
		{ChatID: -1001234567890, ThreadID: 42},
		{ChatID: 777, ThreadID: 0},
	} {
		id := newJobID(tgt, 55)
		got, msgID, ok := parseJobID(id)
		if !ok || got != tgt || msgID != 55 {
			t.Errorf("round trip of %q: got %+v/%d ok=%v, want %+v/55", id, got, msgID, ok, tgt)
		}
	}
}

func TestParseJobIDRejectsOldFormat(t *testing.T) {
	// The two-field form is what this code used before topics. Accepting it would
	// mean guessing which field is missing and aiming an edit at some other
	// message; failing loudly is the point.
	for _, bad := range []string{"777_55", "777_0_55_9", "", "a_b_c"} {
		if _, _, ok := parseJobID(bad); ok {
			t.Errorf("parseJobID(%q) accepted a malformed id", bad)
		}
	}
}

func TestTargetParams(t *testing.T) {
	p := tgbotapi.Params{}
	Target{ChatID: -100, ThreadID: 42}.apply(p)
	if p["chat_id"] != "-100" || p["message_thread_id"] != "42" {
		t.Errorf("topic target: %v", p)
	}

	// Telegram rejects message_thread_id=0; General and private chats must send
	// the key not at all, rather than send a zero.
	p = tgbotapi.Params{}
	Target{ChatID: 777}.apply(p)
	if _, present := p["message_thread_id"]; present {
		t.Errorf("thread 0 must be omitted, got %v", p)
	}
}

func TestParseUserIDs(t *testing.T) {
	out := map[int64]struct{}{}
	if err := parseUserIDs(" 123 , 456,", out); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) != 2 {
		t.Errorf("want 2 ids, got %v", out)
	}
	// A typo in the allow-list must stop the bot at startup, not silently drop a
	// user and leave Carlos locked out of his own bot.
	if err := parseUserIDs("123,nope", map[int64]struct{}{}); err == nil {
		t.Error("a non-numeric id should be an error")
	}
}

func TestSearchStateIsPerTopic(t *testing.T) {
	// The whole reason for rekeying: two topics share one chat id.
	a := Target{ChatID: -100, ThreadID: 1}
	b := Target{ChatID: -100, ThreadID: 2}
	setSearchState(a, &searchState{Index: 1})
	setSearchState(b, &searchState{Index: 2})

	if st, ok := getSearchState(a); !ok || st.Index != 1 {
		t.Errorf("topic 1 was clobbered by topic 2: %+v", st)
	}
	if _, ok := getSearchState(Target{ChatID: -100, ThreadID: 3}); ok {
		t.Error("an untouched topic should have no state")
	}
}
