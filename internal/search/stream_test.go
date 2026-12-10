package search

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/options"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

// recordingSink collects stream events in order, with arrival times.
type recordingSink struct {
	events []OptionsEvent
	at     []time.Duration
	done   *DoneEvent
	start  time.Time
	failAt int // return an error on this Options call (1-based); 0 = never
	optsN  int
}

func (r *recordingSink) Options(e OptionsEvent) error {
	r.optsN++
	if r.failAt > 0 && r.optsN == r.failAt {
		return errors.New("client went away")
	}
	r.events = append(r.events, e)
	r.at = append(r.at, time.Since(r.start))
	return nil
}

func (r *recordingSink) Done(e DoneEvent) error { r.done = &e; return nil }

func streamQuery() domain.SearchQuery {
	return domain.SearchQuery{From: "BOM", To: "DEL", Date: base, Adults: 1, Cabin: domain.CabinEconomy}
}

// TestStreamSendsFastSupplierFirst: the point of the option stream. The fast
// supplier's options must reach the client long before the slow supplier answers.
func TestStreamSendsFastSupplierFirst(t *testing.T) {
	fast := &fakeSupplier{name: "fast", delay: 10 * time.Millisecond, offers: []domain.Offer{offer("6E-1", "fast", 5000, 1, 0)}}
	slow := &fakeSupplier{name: "slow", delay: 200 * time.Millisecond, offers: []domain.Offer{offer("AI-2", "slow", 6000, 2, 0)}}
	agg := NewAggregator(toSuppliers(fast, slow), time.Second)
	svc := NewService(agg, &mapCache{m: map[string][]domain.Offer{}}, time.Minute, 2*time.Second)

	sink := &recordingSink{start: time.Now()}
	if err := svc.Stream(context.Background(), streamQuery(), Options{MaxStops: -1}, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 2 || sink.done == nil {
		t.Fatalf("got %d option events, done=%v; want 2 and done", len(sink.events), sink.done != nil)
	}
	if sink.events[0].Supplier.Name != "fast" {
		t.Fatalf("first event from %q, want fast", sink.events[0].Supplier.Name)
	}
	if sink.at[0] > 150*time.Millisecond {
		t.Fatalf("first options arrived after %v; streaming should not wait for the slow supplier", sink.at[0])
	}
	if sink.done.Total != 2 {
		t.Fatalf("done.Total = %d, want 2", sink.done.Total)
	}
}

// TestStreamSendsOnlyNewOrCheaper: incremental de-duplication across suppliers.
func TestStreamSendsOnlyNewOrCheaper(t *testing.T) {
	first := &fakeSupplier{name: "first", delay: 5 * time.Millisecond, offers: []domain.Offer{
		offer("6E-1", "first", 5000, 1, 0),
		offer("AI-2", "first", 4000, 2, 0),
	}}
	second := &fakeSupplier{name: "second", delay: 60 * time.Millisecond, offers: []domain.Offer{
		offer("6E-1", "second", 4800, 1, 0), // same flight, cheaper  -> sent
		offer("AI-2", "second", 4100, 2, 0), // same flight, dearer   -> skipped
		offer("QP-3", "second", 3900, 3, 0), // new flight            -> sent
	}}
	svc := NewService(NewAggregator(toSuppliers(first, second), time.Second), &mapCache{m: map[string][]domain.Offer{}}, time.Minute, 2*time.Second)

	sink := &recordingSink{start: time.Now()}
	if err := svc.Stream(context.Background(), streamQuery(), Options{MaxStops: -1}, sink); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, o := range sink.events[1].Options {
		got[o.FlightNumber] = o.PricePaise
	}
	if len(got) != 2 || got["6E-1"] != 4800 || got["QP-3"] != 3900 {
		t.Fatalf("second batch sent %v; want only 6E-1 at 4800 and QP-3", got)
	}
	if sink.done.Total != 3 {
		t.Fatalf("done.Total = %d, want 3 distinct flights", sink.done.Total)
	}
}

// TestStreamCachesAndStoresOptions: after a stream, a normal search is a cache
// hit, and every streamed option can be found by its OptionID.
func TestStreamCachesAndStoresOptions(t *testing.T) {
	sup := &fakeSupplier{name: "s", delay: time.Millisecond, offers: []domain.Offer{offer("6E-1", "s", 5000, 1, 0)}}
	store := options.NewMemory(15*time.Minute, 100, nil)
	svc := NewService(NewAggregator(toSuppliers(sup), time.Second), &mapCache{m: map[string][]domain.Offer{}}, time.Minute, time.Second).WithOptionStore(store)

	sink := &recordingSink{start: time.Now()}
	if err := svc.Stream(context.Background(), streamQuery(), Options{MaxStops: -1}, sink); err != nil {
		t.Fatal(err)
	}
	id := sink.events[0].Options[0].OptionID
	if id == "" {
		t.Fatal("streamed option has no OptionID")
	}
	if _, ok := store.Get(id); !ok {
		t.Fatal("streamed option not in the option store")
	}
	resp := svc.Search(context.Background(), streamQuery(), Options{MaxStops: -1})
	if !resp.Cached || resp.Offers[0].OptionID != id {
		t.Fatalf("follow-up search cached=%v id=%q; want cache hit with the same OptionID %q", resp.Cached, resp.Offers[0].OptionID, id)
	}
	if sup.calls.Load() != 1 {
		t.Fatalf("supplier called %d times, want 1", sup.calls.Load())
	}
}

// TestStreamStopsWhenClientLeaves: a sink error ends the stream promptly.
func TestStreamStopsWhenClientLeaves(t *testing.T) {
	fast := &fakeSupplier{name: "fast", delay: time.Millisecond, offers: []domain.Offer{offer("6E-1", "fast", 5000, 1, 0)}}
	slow := &fakeSupplier{name: "slow", delay: 2 * time.Second}
	svc := NewService(NewAggregator(toSuppliers(fast, slow), 5*time.Second), &mapCache{m: map[string][]domain.Offer{}}, time.Minute, 5*time.Second)

	start := time.Now()
	err := svc.Stream(context.Background(), streamQuery(), Options{MaxStops: -1}, &recordingSink{start: start, failAt: 1})
	if err == nil {
		t.Fatal("want the sink's error back")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("stream kept running %v after the client left", time.Since(start))
	}
}

// toSuppliers converts fakes to the interface slice the aggregator takes.
func toSuppliers(fs ...*fakeSupplier) []supplier.Supplier {
	out := make([]supplier.Supplier, len(fs))
	for i, f := range fs {
		out[i] = f
	}
	return out
}

// toSuppliersAny converts any suppliers to the interface slice.
func toSuppliersAny(ss ...supplier.Supplier) []supplier.Supplier { return ss }
