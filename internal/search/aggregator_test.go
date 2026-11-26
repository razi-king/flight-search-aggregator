package search

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/resilience"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

// fakeSupplier is a supplier whose behaviour the test controls completely.
// It satisfies supplier.Supplier, which is exactly why the interface exists:
// the aggregator cannot tell a fake from a real airline (Liskov Substitution).
type fakeSupplier struct {
	name   string
	delay  time.Duration
	err    error
	panics bool
	offers []domain.Offer
	calls  atomic.Int64
}

func (f *fakeSupplier) Name() string { return f.name }
func (f *fakeSupplier) Search(ctx context.Context, _ domain.SearchQuery) ([]domain.Offer, error) {
	f.calls.Add(1)
	if f.panics {
		panic("supplier SDK bug")
	}
	select {
	case <-time.After(f.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.offers, f.err
}

func TestAggregatorPartialResults(t *testing.T) {
	good := &fakeSupplier{name: "good", delay: 10 * time.Millisecond, offers: []domain.Offer{offer("6E-1", "good", 4000, 1, 0)}}
	slow := &fakeSupplier{name: "slow", delay: time.Second} // longer than the timeout
	bad := &fakeSupplier{name: "bad", err: errors.New("HTTP 503")}
	boom := &fakeSupplier{name: "boom", panics: true}

	agg := NewAggregator([]supplier.Supplier{good, slow, bad, boom}, 100*time.Millisecond)
	start := time.Now()
	res := agg.Search(context.Background(), domain.SearchQuery{})
	took := time.Since(start)

	// The whole search must take about the TIMEOUT, not the slowest supplier.
	if took > 300*time.Millisecond {
		t.Fatalf("took %v: a slow supplier blocked the whole search", took)
	}
	want := map[string]Status{"good": StatusOK, "slow": StatusTimeout, "bad": StatusError, "boom": StatusError}
	for i, rep := range res.Suppliers {
		if rep.Status != want[rep.Name] {
			t.Errorf("%s: status %s, want %s", rep.Name, rep.Status, want[rep.Name])
		}
		if i == 0 && rep.Name != "good" {
			t.Error("reports must keep the supplier order, not finish order")
		}
	}
	if len(res.Offers) != 1 || !res.AnyOK() {
		t.Fatalf("want the 1 offer from the good supplier, got %d", len(res.Offers))
	}
}

func TestAggregatorSkipsOpenCircuit(t *testing.T) {
	f := &fakeSupplier{name: "flaky", err: errors.New("down")}
	b := resilience.NewBreaker(1, time.Minute, nil)
	agg := NewAggregator([]supplier.Supplier{resilience.Protect(f, b)}, 50*time.Millisecond)

	agg.Search(context.Background(), domain.SearchQuery{}) // fails → trips
	res := agg.Search(context.Background(), domain.SearchQuery{})
	if res.Suppliers[0].Status != StatusSkipped {
		t.Fatalf("status %s, want circuit-open", res.Suppliers[0].Status)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("supplier called %d times: an open circuit must not call it", f.calls.Load())
	}
}

// ── Service: caching and request merging ────────────────────────────────────

// countingFanout counts how many real fan-outs happen.
type countingFanout struct {
	n      atomic.Int64
	delay  time.Duration
	result Result
}

func (c *countingFanout) Search(context.Context, domain.SearchQuery) Result {
	c.n.Add(1)
	time.Sleep(c.delay)
	return c.result
}

// mapCache is the simplest possible OfferCache. Again, the interface lets the
// test swap Redis/LRU for something trivial.
type mapCache struct {
	mu sync.Mutex
	m  map[string][]domain.Offer
}

func (c *mapCache) Get(_ context.Context, k string) ([]domain.Offer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}
func (c *mapCache) Set(_ context.Context, k string, v []domain.Offer, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[k] = v
}

func okResult() Result {
	return Result{
		Offers:    []domain.Offer{offer("A", "s", 300, 0, 1), offer("B", "s", 100, 0, 0), offer("C", "s", 200, 0, 2)},
		Suppliers: []SupplierReport{{Name: "s", Status: StatusOK}},
	}
}

func TestServiceCachesAndMerges(t *testing.T) {
	f := &countingFanout{delay: 50 * time.Millisecond, result: okResult()}
	svc := NewService(f, &mapCache{m: map[string][]domain.Offer{}}, time.Minute, time.Second)
	q := domain.SearchQuery{From: "BOM", To: "DEL", Date: base, Adults: 1, Cabin: domain.CabinEconomy}
	opt := Options{Sort: SortPrice, MaxStops: -1}

	// 20 identical searches at the same moment → singleflight merges them.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); svc.Search(context.Background(), q, opt) }()
	}
	wg.Wait()
	if n := f.n.Load(); n != 1 {
		t.Fatalf("%d fan-outs for 20 concurrent identical searches, want 1", n)
	}

	// A later search is a cache hit.
	resp := svc.Search(context.Background(), q, Options{Sort: SortPrice, MaxStops: 1, Limit: 1})
	if !resp.Cached || f.n.Load() != 1 {
		t.Fatal("second search should come from the cache")
	}
	// Filtering and limiting are applied per request, on top of the cache.
	if resp.Total != 2 || len(resp.Offers) != 1 || resp.Offers[0].FlightNumber != "B" {
		t.Fatalf("got total=%d offers=%+v", resp.Total, resp.Offers)
	}
}

func TestServiceDoesNotCacheTotalFailure(t *testing.T) {
	f := &countingFanout{result: Result{Suppliers: []SupplierReport{{Name: "s", Status: StatusError}}}}
	svc := NewService(f, &mapCache{m: map[string][]domain.Offer{}}, time.Minute, time.Second)
	q := domain.SearchQuery{From: "BOM", To: "DEL", Date: base, Adults: 1, Cabin: domain.CabinEconomy}
	svc.Search(context.Background(), q, Options{MaxStops: -1})
	resp := svc.Search(context.Background(), q, Options{MaxStops: -1})
	if resp.Cached || f.n.Load() != 2 {
		t.Fatal("an all-failed result must not be cached")
	}
	if resp.Offers == nil {
		t.Fatal("offers must be [] in JSON, never null")
	}
}

func TestSingleFlightSurvivesPanic(t *testing.T) {
	var g SingleFlight[int]
	func() {
		defer func() { _ = recover() }()
		g.Do("k", func() (int, error) { panic("boom") })
	}()
	// If the key leaked, this call would wait forever.
	done := make(chan struct{})
	go func() { g.Do("k", func() (int, error) { return 1, nil }); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("key was not released after a panic")
	}
}
