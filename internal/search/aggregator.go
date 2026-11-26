// Package search turns one traveller's query into a merged, de-duplicated,
// sorted list of offers from many suppliers.
package search

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/resilience"
	"github.com/razi-king/flight-search-aggregator/internal/safego"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

// Status says what happened with one supplier during one search.
type Status string

const (
	StatusOK      Status = "ok"
	StatusTimeout Status = "timeout"      // did not answer within the per-supplier timeout
	StatusError   Status = "error"        // answered with an error (or panicked)
	StatusSkipped Status = "circuit-open" // not called: its circuit breaker is open
)

// SupplierReport is shown to the client so they know which suppliers
// answered. A partial result is honest only if we say it is partial.
type SupplierReport struct {
	Name      string `json:"name"`
	Status    Status `json:"status"`
	Offers    int    `json:"offers"`
	LatencyMs int64  `json:"latencyMs"`
	Error     string `json:"error,omitempty"`
}

// Result is what one fan-out produces before per-request sorting/limiting.
type Result struct {
	Offers    []domain.Offer   // merged and de-duplicated
	Suppliers []SupplierReport // one per supplier, in a stable order
}

// AnyOK reports whether at least one supplier answered. We only cache results
// where this is true: caching "everything failed" would serve an empty page
// for minutes after the suppliers recover.
func (r Result) AnyOK() bool {
	for _, s := range r.Suppliers {
		if s.Status == StatusOK {
			return true
		}
	}
	return false
}

// Aggregator fans a query out to every supplier in parallel.
type Aggregator struct {
	suppliers []supplier.Supplier
	timeout   time.Duration // per supplier; the slowest supplier cannot exceed it
}

// NewAggregator wires the aggregator with its suppliers.
// Suppliers are INJECTED (passed in) rather than created here, so main.go
// decides which suppliers exist and tests can pass fakes. (Dependency Injection.)
func NewAggregator(suppliers []supplier.Supplier, timeout time.Duration) *Aggregator {
	return &Aggregator{suppliers: suppliers, timeout: timeout}
}

// Suppliers returns the configured suppliers (used by the status endpoint).
func (a *Aggregator) Suppliers() []supplier.Supplier { return a.suppliers }

// reply is what each supplier goroutine sends back over the channel.
type reply struct {
	index  int // position in a.suppliers, so reports keep a stable order
	offers []domain.Offer
	err    error
	took   time.Duration
}

// Search calls all suppliers at the same time and merges their answers.
//
// THE FAN-OUT / FAN-IN PATTERN
//
//	           ┌─► goroutine: SkyJet ─────┐
//	query ─────┼─► goroutine: AirNova ────┼──► channel ──► merge ──► Result
//	           └─► goroutine: BudgetWings ┘
//
// Total time ≈ the SLOWEST supplier (capped by the timeout), not the SUM.
// With 3 suppliers at 400/900/300 ms: sequential = 1,600 ms, parallel ≈ 900 ms.
func (a *Aggregator) Search(ctx context.Context, q domain.SearchQuery) Result {
	n := len(a.suppliers)

	// BUFFERED channel with room for every reply. WHY? If the channel were
	// unbuffered and we stopped reading early, the remaining goroutines would
	// block forever on `ch <- reply` — a goroutine leak. With capacity n every
	// sender can always deliver and exit, whatever the receiver does.
	ch := make(chan reply, n)

	// WaitGroup counts running goroutines so we know when to close the channel.
	var wg sync.WaitGroup

	for i, s := range a.suppliers {
		wg.Add(1) // must happen BEFORE starting the goroutine, or Wait could return too early

		// Each supplier gets its OWN deadline derived from the request's context:
		// if the user cancels, every child context is cancelled too.
		sctx, cancel := context.WithTimeout(ctx, a.timeout)

		// `i, s` are passed as arguments... since Go 1.22 the loop variables are
		// per-iteration so capturing them is safe, but being explicit costs nothing.
		idx, sup := i, s

		start := time.Now()
		safego.Go("supplier:"+sup.Name(), func() {
			// DEFER ORDER MATTERS. Deferred calls run in REVERSE order (last in,
			// first out), so on return or panic this goroutine:
			//   1. recovers a panic and sends an error reply,
			//   2. releases the timeout timer (cancel),
			//   3. tells the WaitGroup it is done.
			// Sending BEFORE wg.Done() is essential: once every goroutine has called
			// Done, the closer goroutine closes the channel, and sending on a closed
			// channel would itself panic.
			defer wg.Done()
			defer cancel()
			defer func() {
				if p := recover(); p != nil {
					ch <- reply{index: idx, err: fmt.Errorf("supplier panicked: %v", p), took: time.Since(start)}
				}
			}()
			offers, err := sup.Search(sctx, q)
			ch <- reply{index: idx, offers: offers, err: err, took: time.Since(start)}
		}, nil)
	}

	// Close the channel once every goroutine has finished, so the range loop
	// below knows there is nothing more to read. This runs in its own goroutine
	// because wg.Wait() blocks, and we want to start reading immediately.
	safego.Go("aggregator:closer", func() {
		wg.Wait()
		close(ch)
	}, nil)

	// FAN-IN: read replies as they arrive.
	reports := make([]SupplierReport, n)
	var all []domain.Offer
	for r := range ch {
		rep := SupplierReport{Name: a.suppliers[r.index].Name(), LatencyMs: r.took.Milliseconds()}
		switch {
		case r.err == nil:
			rep.Status = StatusOK
			rep.Offers = len(r.offers)
			all = append(all, r.offers...)
		case errors.Is(r.err, resilience.ErrOpen):
			rep.Status = StatusSkipped
		case errors.Is(r.err, context.DeadlineExceeded):
			rep.Status = StatusTimeout
			rep.Error = "no answer within " + a.timeout.String()
		default:
			rep.Status = StatusError
			rep.Error = r.err.Error()
		}
		if rep.Status != StatusOK {
			slog.Warn("supplier did not return offers", "supplier", rep.Name, "status", rep.Status, "err", r.err)
		}
		reports[r.index] = rep // by index, so the order is stable whatever finished first
	}

	return Result{Offers: DedupeCheapest(all), Suppliers: reports}
}
