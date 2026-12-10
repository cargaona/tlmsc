package ask

import (
	"fmt"
	"sync"
	"time"
)

// maxLabels bounds the item names a conversation remembers.
const maxLabels = 500

// maxConversations bounds how many sessions are kept; the oldest go first.
const maxConversations = 50

// conversation is one session's chat, kept in memory only.
type conversation struct {
	// turns holds each question's messages: the question, the replies and
	// the tool results in between.
	turns  [][]Message
	labels map[string]string
	seen   time.Time
	busy   bool
}

// conversations are the chats, keyed by session.
type conversations struct {
	mu       sync.Mutex
	m        map[string]*conversation
	maxTurns int
	ttl      time.Duration
	now      func() time.Time
}

func newConversations(maxTurns int, ttl time.Duration, now func() time.Time) *conversations {
	return &conversations{m: map[string]*conversation{}, maxTurns: maxTurns, ttl: ttl, now: now}
}

// begin marks a session busy and returns copies of its history and labels.
// A session answers one question at a time.
func (c *conversations) begin(key string) ([]Message, map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep()
	conv, ok := c.m[key]
	if !ok {
		conv = &conversation{labels: map[string]string{}}
		c.m[key] = conv
	}
	if conv.busy {
		return nil, nil, fmt.Errorf("still answering the last question")
	}
	conv.busy = true
	conv.seen = c.now()
	var history []Message
	for _, t := range conv.turns {
		history = append(history, t...)
	}
	labels := make(map[string]string, len(conv.labels))
	for k, v := range conv.labels {
		labels[k] = v
	}
	return history, labels, nil
}

// end saves a finished turn (nil when it failed) and frees the session.
func (c *conversations) end(key string, turn []Message, labels map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	conv, ok := c.m[key]
	if !ok {
		// Reset while the question was being answered.
		return
	}
	conv.busy = false
	conv.seen = c.now()
	if turn != nil {
		conv.turns = append(conv.turns, turn)
		if len(conv.turns) > c.maxTurns {
			conv.turns = conv.turns[len(conv.turns)-c.maxTurns:]
		}
	}
	if len(labels) > maxLabels {
		labels = map[string]string{}
	}
	conv.labels = labels
}

// reset forgets a session's chat.
func (c *conversations) reset(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, key)
}

// sweep drops idle chats past the TTL, then the oldest over the cap.
// Callers hold mu.
func (c *conversations) sweep() {
	now := c.now()
	for k, conv := range c.m {
		if !conv.busy && now.Sub(conv.seen) > c.ttl {
			delete(c.m, k)
		}
	}
	for len(c.m) > maxConversations {
		oldest := ""
		for k, conv := range c.m {
			if oldest == "" || conv.seen.Before(c.m[oldest].seen) {
				oldest = k
			}
		}
		delete(c.m, oldest)
	}
}
