package resilience

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// fakeClock lets the test move time forward instantly.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time           { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func TestBreakerLifecycle(t *testing.T) {
	clk := &fakeClock{t: time.Unix(0, 0)}
	b := NewBreaker(3, 10*time.Second, clk.now)

	// CLOSED: two failures are not enough to trip.
	for i := 0; i < 2; i++ {
		if err := b.Allow(); err != nil {
			t.Fatal("closed breaker must allow")
		}
		b.Record(false)
	}
	if b.State() != Closed {
		t.Fatalf("state = %v, want closed", b.State())
	}

	// Third failure in a row trips it.
	_ = b.Allow()
	b.Record(false)
	if b.State() != Open {
		t.Fatalf("state = %v, want open", b.State())
	}
	if err := b.Allow(); !errors.Is(err, ErrOpen) {
		t.Fatal("open breaker must reject instantly")
	}

	// After the cool-down: HALF-OPEN lets exactly one trial through.
	clk.advance(10 * time.Second)
	if err := b.Allow(); err != nil {
		t.Fatal("first call after cool-down is the trial and must be allowed")
	}
	if err := b.Allow(); !errors.Is(err, ErrOpen) {
		t.Fatal("a second concurrent trial must be rejected")
	}

	// Trial fails → open again.
	b.Record(false)
	if b.State() != Open {
		t.Fatalf("failed trial: state = %v, want open", b.State())
	}

	// Next trial succeeds → closed (healed).
	clk.advance(10 * time.Second)
	_ = b.Allow()
	b.Record(true)
	if b.State() != Closed {
		t.Fatalf("successful trial: state = %v, want closed", b.State())
	}
}

func TestSuccessResetsFailureStreak(t *testing.T) {
	b := NewBreaker(3, time.Second, nil)
	for _, ok := range []bool{false, false, true, false, false} { // never 3 failures IN A ROW
		_ = b.Allow()
		b.Record(ok)
	}
	if b.State() != Closed {
		t.Fatal("non-consecutive failures must not trip the breaker")
	}
}

// stubSupplier returns a fixed error.
type stubSupplier struct{ err error }

func (s stubSupplier) Name() string { return "stub" }
func (s stubSupplier) Search(context.Context, domain.SearchQuery) ([]domain.Offer, error) {
	return nil, s.err
}

func TestCallerCancelDoesNotCountAgainstSupplier(t *testing.T) {
	b := NewBreaker(1, time.Minute, nil) // a single failure would trip it
	p := Protect(stubSupplier{err: context.Canceled}, b)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the USER gave up
	_, _ = p.Search(ctx, domain.SearchQuery{})
	if b.State() != Closed {
		t.Fatal("a cancelled request is not the supplier's fault")
	}

	// A real supplier error does count.
	_, _ = Protect(stubSupplier{err: errors.New("boom")}, b).Search(context.Background(), domain.SearchQuery{})
	if b.State() != Open {
		t.Fatal("a real error should trip a threshold-1 breaker")
	}
}
