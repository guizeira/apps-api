// Package ratelimit is a rolling-window counter keyed by caller identity
// (IP address for anonymous, token for authenticated). It is sized for a
// personal-use facade, not a multi-tenant SaaS: all state lives in memory,
// and garbage collection is opportunistic (runs when the map doubles).
//
// A request is allowed if the identity has recorded strictly fewer than
// `limit` events inside the trailing `window`.
package ratelimit

import (
	"sync"
	"time"
)

// Limiter is safe for concurrent use by multiple goroutines.
type Limiter struct {
	limit  int
	window time.Duration

	mu     sync.Mutex
	events map[string][]time.Time
	// gcHigh triggers a sweep of empty entries once len(events) crosses it,
	// doubling each time to amortize work.
	gcHigh int
}

// New returns a limiter that allows up to `limit` events per identity in
// any trailing window of `d`.
func New(limit int, d time.Duration) *Limiter {
	return &Limiter{
		limit:  limit,
		window: d,
		events: make(map[string][]time.Time),
		gcHigh: 1024,
	}
}

// Allow records an attempt for id and returns whether it fits under the limit.
// It also returns the time until the oldest in-window event ages out, which
// callers surface as a Retry-After hint.
func (l *Limiter) Allow(id string) (ok bool, retryAfter time.Duration) {
	now := time.Now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	hist := l.events[id]
	// Drop stale events from the head of the slice.
	keep := 0
	for _, t := range hist {
		if t.After(cutoff) {
			break
		}
		keep++
	}
	if keep > 0 {
		hist = hist[keep:]
	}

	if len(hist) >= l.limit {
		l.events[id] = hist
		return false, l.window - now.Sub(hist[0])
	}

	l.events[id] = append(hist, now)

	// Opportunistic GC: when the map has many entries, scan and drop ones
	// whose history is entirely outside the window.
	if len(l.events) >= l.gcHigh {
		for k, v := range l.events {
			if len(v) == 0 || v[len(v)-1].Before(cutoff) {
				delete(l.events, k)
			}
		}
		l.gcHigh *= 2
	}
	return true, 0
}

// Limit returns the maximum events per window (for surfacing in headers).
func (l *Limiter) Limit() int { return l.limit }

// Window returns the configured window duration.
func (l *Limiter) Window() time.Duration { return l.window }
