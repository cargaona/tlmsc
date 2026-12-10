// Package health checks that the outside services Crate depends on still
// work: the Deezer login rip downloads with, slskd and Navidrome. A dead or
// Free-tier Deezer ARL used to fail silently (rip "succeeded" and wrote only
// cover.jpg); the checker finds that out before a download does, and keeps
// the last result per source for the UI, the API and MCP.
package health

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// A source is ok, degraded (works, but not the way Crate needs) or down.
const (
	StatusOK       = "ok"
	StatusDegraded = "degraded"
	StatusDown     = "down"
)

// The sources checked.
const (
	SourceDeezer    = "deezer"
	SourceSlskd     = "slskd"
	SourceNavidrome = "navidrome"
)

const (
	// firstDelay leaves startup alone before the first round.
	firstDelay = 10 * time.Second
	// interval is how often the checks run after the first round.
	interval = time.Hour
	// retryInterval replaces interval while any source is not ok, so a fix
	// shows up within minutes rather than an hour.
	retryInterval = 5 * time.Minute
	// checkTimeout bounds one source's check.
	checkTimeout = 20 * time.Second
	// minRecheck is how soon an on-demand round may follow the last one;
	// sooner, the last results are returned as they are.
	minRecheck = 30 * time.Second
)

// Result is one source's last check.
type Result struct {
	Source string `json:"source"`
	Status string `json:"status"`
	// Message is the one plain sentence the user sees.
	Message string `json:"message"`
	// Details adds what the check learned (the account's offer, say).
	Details   string    `json:"details,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// OK reports whether the source is fully working.
func (r Result) OK() bool {
	return r.Status == StatusOK
}

// Check is one source's probe. Run fills in Status, Message and Details;
// the checker sets Source and CheckedAt.
type Check struct {
	Source string
	Run    func(ctx context.Context) Result
}

// Checker runs the checks at startup and every hour (every five minutes
// while a source is down or degraded), and on demand, and keeps the last
// result per source.
type Checker struct {
	checks []Check

	// roundMu keeps two rounds from running at once.
	roundMu   sync.Mutex
	lastRound time.Time

	mu   sync.Mutex
	last map[string]Result
	down func(source, reason string)
	up   func(source string)

	// Swappable in tests.
	now        func() time.Time
	firstDelay time.Duration
	interval   time.Duration
	retry      time.Duration
}

// NewChecker builds a checker for the given checks, run in that order.
func NewChecker(checks ...Check) *Checker {
	return &Checker{
		checks:     checks,
		last:       make(map[string]Result),
		now:        time.Now,
		firstDelay: firstDelay,
		interval:   interval,
		retry:      retryInterval,
	}
}

// Notify registers the transition callbacks: down when a source goes from
// ok (or unchecked) to degraded or down, or changes between those two; up
// when a source that was not ok is ok again. Their signatures match
// crate.Service's NotifySourceDown and NotifySourceUp. Either may be nil.
// They run on the goroutine doing the check and must not block for long.
func (c *Checker) Notify(down func(source, reason string), up func(source string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down, c.up = down, up
}

// Configured reports whether a source has a check, that is, whether it is
// configured at all.
func (c *Checker) Configured(source string) bool {
	for _, ch := range c.checks {
		if ch.Source == source {
			return true
		}
	}
	return false
}

// Result returns a source's last result, and false if it was never checked.
func (c *Checker) Result(source string) (Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.last[source]
	return r, ok
}

// Results returns the last result of every source checked so far, in check
// order.
func (c *Checker) Results() []Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []Result{}
	for _, ch := range c.checks {
		if r, ok := c.last[ch.Source]; ok {
			out = append(out, r)
		}
	}
	return out
}

// Run checks every source after firstDelay and then every interval, or
// every retry while a source is not ok, until ctx is canceled.
func (c *Checker) Run(ctx context.Context) {
	if len(c.checks) == 0 {
		return
	}
	timer := time.NewTimer(c.firstDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		c.round(ctx)
		timer.Reset(c.next())
	}
}

// next is the wait before the next scheduled round.
func (c *Checker) next() time.Duration {
	for _, r := range c.Results() {
		if !r.OK() {
			return c.retry
		}
	}
	return c.interval
}

// CheckNow checks every source and returns the results. A round that ran
// less than minRecheck ago is not repeated: its results are returned.
func (c *Checker) CheckNow(ctx context.Context) []Result {
	c.roundMu.Lock()
	recent := !c.lastRound.IsZero() && c.now().Sub(c.lastRound) < minRecheck
	c.roundMu.Unlock()
	if !recent {
		c.round(ctx)
	}
	return c.Results()
}

// round runs every check once, one after the other.
func (c *Checker) round(ctx context.Context) {
	c.roundMu.Lock()
	defer c.roundMu.Unlock()
	for _, ch := range c.checks {
		if ctx.Err() != nil {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
		r := ch.Run(checkCtx)
		cancel()
		r.Source = ch.Source
		r.CheckedAt = c.now()
		c.record(r)
	}
	c.lastRound = c.now()
}

// record stores a result and fires the transition callbacks.
func (c *Checker) record(r Result) {
	c.mu.Lock()
	prev, seen := c.last[r.Source]
	c.last[r.Source] = r
	down, up := c.down, c.up
	c.mu.Unlock()

	switch {
	case !r.OK() && (!seen || prev.Status != r.Status):
		fmt.Printf("[health] %s is %s: %s\n", r.Source, r.Status, r.Message)
		if down != nil {
			down(r.Source, r.Message)
		}
	case r.OK() && seen && !prev.OK():
		fmt.Printf("[health] %s is ok again\n", r.Source)
		if up != nil {
			up(r.Source)
		}
	}
}
