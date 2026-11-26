// Package ratelimit stops one client from overloading the service.
//
// # THE TOKEN BUCKET ALGORITHM
//
// Picture a bucket per client that holds at most `burst` tokens. Tokens drip
// in at `rate` per second. Every request takes one token; no token → rejected
// (HTTP 429 Too Many Requests).
//
//   - burst lets a client do a quick flurry (open a few tabs) without errors.
//   - rate caps their long-run average.
//
// WHY THIS ALGORITHM?
//   - Fixed window ("max 60 per minute, counter resets at :00") lets a client
//     send 60 at 00:59 and 60 more at 01:00 → 120 in two seconds. The bucket
//     has no such edge.
//   - Sliding log (store every request time) is exact but costs O(requests)
//     memory per client. The bucket needs just two numbers per client: O(1).
//
// LAZY REFILL: we do not run a timer that adds tokens every second. When a
// request arrives we compute how many tokens WOULD have dripped in since the
// last request: elapsed × rate. Same result, no background work.
package ratelimit

import (
	"math"
	"sync"
	"time"
)

// bucket is the state for ONE client: two numbers.
type bucket struct {
	tokens float64   // may be fractional between requests
	last   time.Time // when we last updated tokens
}

// Limiter holds one bucket per key (usually the client's IP address).
type Limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens added per second
	burst   float64 // bucket size
	buckets map[string]*bucket
	now     func() time.Time
}

// New creates a limiter allowing `perMinute` requests per minute on average,
// with bursts up to `burst`.
func New(perMinute, burst int, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	return &Limiter{rate: float64(perMinute) / 60, burst: float64(burst), buckets: map[string]*bucket{}, now: now}
}

// Allow takes one token for key. It returns whether the request may proceed
// and, if not, how long until a token will be available (for the Retry-After header).
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	b, exists := l.buckets[key]
	if !exists {
		b = &bucket{tokens: l.burst, last: now} // new clients start with a full bucket
		l.buckets[key] = b
	}

	// Lazy refill: add the tokens earned since last time, never above burst.
	elapsed := now.Sub(b.last).Seconds()
	b.tokens = math.Min(l.burst, b.tokens+elapsed*l.rate)
	b.last = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	// How long until we reach 1 token? (missing tokens) / (tokens per second).
	wait := (1 - b.tokens) / l.rate
	return false, time.Duration(wait * float64(time.Second))
}

// Cleanup deletes buckets idle for longer than maxIdle.
//
// WHY? Every new IP adds a map entry; without cleanup the map grows forever
// (a memory leak). An idle bucket would be full again anyway, so deleting it
// changes nothing for that client. Called periodically from main.go.
func (l *Limiter) Cleanup(maxIdle time.Duration) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := l.now().Add(-maxIdle)
	removed := 0
	for k, b := range l.buckets { // deleting from a map while ranging over it is safe in Go
		if b.last.Before(cutoff) {
			delete(l.buckets, k)
			removed++
		}
	}
	return removed
}
