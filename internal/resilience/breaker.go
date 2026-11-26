// Package resilience protects the search from unreliable suppliers.
//
// THE CIRCUIT BREAKER PATTERN (named after the electrical switch in your house):
//
//	CLOSED    — normal. Calls go through. We count failures in a row.
//	            After N failures in a row the breaker "trips" → OPEN.
//	OPEN      — the supplier is assumed broken. Calls are rejected INSTANTLY,
//	            without waiting for a timeout. After a cool-down → HALF-OPEN.
//	HALF-OPEN — we let ONE trial call through. Success → CLOSED (healed).
//	            Failure → OPEN again for another cool-down.
//
// WHY? Without it, every search waits the full timeout (say 2 s) for a supplier
// that is down. With it, after a few failures we skip that supplier for 30 s,
// searches stay fast, and the broken supplier gets time to recover instead of
// being hammered by retries.
package resilience

import (
	"errors"
	"sync"
	"time"
)

// State is the breaker's current mode.
type State int

const (
	Closed State = iota // iota counts 0, 1, 2... so Closed=0, Open=1, HalfOpen=2
	Open
	HalfOpen
)

// String makes states print nicely in logs and JSON ("open" instead of 1).
func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	default:
		return "half-open"
	}
}

// ErrOpen is returned instead of calling the supplier while the breaker is open.
var ErrOpen = errors.New("circuit breaker open")

// Breaker is a thread-safe circuit breaker for ONE supplier.
type Breaker struct {
	mu sync.Mutex // many searches run at once; the mutex keeps the counters consistent

	failureThreshold int           // failures in a row that trip the breaker
	coolDown         time.Duration // how long to stay open before a trial call
	now              func() time.Time

	state        State
	failures     int       // consecutive failures while closed
	openedAt     time.Time // when we last tripped
	trialRunning bool      // in half-open, is the single trial call already out?
}

// NewBreaker creates a closed breaker.
// `now` is injected (instead of calling time.Now directly) so tests can move
// time forward instantly without sleeping for 30 seconds.
func NewBreaker(failureThreshold int, coolDown time.Duration, now func() time.Time) *Breaker {
	if now == nil {
		now = time.Now
	}
	return &Breaker{failureThreshold: failureThreshold, coolDown: coolDown, now: now}
}

// Allow asks "may I call the supplier now?". It returns ErrOpen if not.
// Every Allow that returns nil MUST be followed by exactly one Record call.
func (b *Breaker) Allow() error {
	b.mu.Lock()
	defer b.mu.Unlock() // unlock however we leave the function

	switch b.state {
	case Closed:
		return nil
	case Open:
		// Has the cool-down passed? If yes, move to half-open and allow ONE trial.
		if b.now().Sub(b.openedAt) < b.coolDown {
			return ErrOpen
		}
		b.state = HalfOpen
		b.trialRunning = true
		return nil
	default: // HalfOpen
		// Only one trial at a time; everybody else is rejected until it reports back.
		if b.trialRunning {
			return ErrOpen
		}
		b.trialRunning = true
		return nil
	}
}

// Record reports how the allowed call went.
func (b *Breaker) Record(success bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if success {
		// Any success heals the breaker completely.
		b.state = Closed
		b.failures = 0
		b.trialRunning = false
		return
	}

	switch b.state {
	case HalfOpen:
		// The trial failed: the supplier is still broken. Open again.
		b.trip()
	case Closed:
		b.failures++
		if b.failures >= b.failureThreshold {
			b.trip()
		}
	}
}

// Release ends an allowed call WITHOUT judging the supplier: used when the
// caller cancelled, which says nothing about the supplier's health. In
// half-open it frees the trial slot so the next call can try again; in closed
// it changes nothing (the failure streak is neither reset nor increased).
func (b *Breaker) Release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == HalfOpen {
		b.trialRunning = false
	}
}

// trip moves to Open and remembers when. Caller must hold the lock.
func (b *Breaker) trip() {
	b.state = Open
	b.openedAt = b.now()
	b.failures = 0
	b.trialRunning = false
}

// State returns the current state (for the /api/v1/suppliers status endpoint).
// It also reports "half-open" once the cool-down has passed, even before the
// next call arrives, so the status page is accurate.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == Open && b.now().Sub(b.openedAt) >= b.coolDown {
		return HalfOpen
	}
	return b.state
}
