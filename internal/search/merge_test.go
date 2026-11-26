package search

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

var base = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)

// offer is a tiny builder so each test row stays short and readable (DRY).
func offer(flight, supplier string, price int64, depHour, stops int) domain.Offer {
	return domain.Offer{
		ID: flight + "-" + supplier, FlightNumber: flight, Supplier: supplier,
		Departure: base.Add(time.Duration(depHour) * time.Hour), Cabin: domain.CabinEconomy,
		PricePaise: price, Stops: stops, DurationMins: 120 + 30*stops,
	}
}

func TestDedupeKeepsCheapestPerFlight(t *testing.T) {
	in := []domain.Offer{
		offer("6E-1", "A", 5000, 1, 0),
		offer("6E-1", "B", 4500, 1, 0), // same flight, cheaper → wins
		offer("AI-2", "A", 7000, 2, 0),
		offer("6E-1", "C", 4800, 1, 0), // same flight, not cheaper
	}
	got := DedupeCheapest(in)
	if len(got) != 2 {
		t.Fatalf("got %d offers, want 2", len(got))
	}
	if got[0].Supplier != "B" || got[0].PricePaise != 4500 {
		t.Fatalf("6E-1 should come from B at 4500, got %+v", got[0])
	}
	// The fast and the naive version must agree: the naive one is our "oracle".
	if !reflect.DeepEqual(got, DedupeNaive(in)) {
		t.Fatal("DedupeCheapest and DedupeNaive disagree")
	}
}

func TestTopKMatchesFullSort(t *testing.T) {
	// PROPERTY-STYLE TEST: on many random inputs, TopK(k) must equal the first k
	// of a full sort. If the heap logic had any off-by-one, this would catch it.
	r := rand.New(rand.NewPCG(1, 2))
	for trial := 0; trial < 200; trial++ {
		n := r.IntN(60)
		in := make([]domain.Offer, n)
		for i := range in {
			in[i] = offer(fmt.Sprintf("F%d", i), "A", int64(r.IntN(20)*100), r.IntN(10), r.IntN(3))
		}
		for _, by := range []SortBy{SortPrice, SortDuration, SortDeparture} {
			k := r.IntN(n + 3)
			want := append([]domain.Offer(nil), in...)
			SortAll(want, Less(by))
			if k < len(want) {
				want = want[:k]
			}
			got := TopK(in, k, Less(by))
			if k == 0 { // k<=0 means "all"
				got, want = got[:0], want[:0]
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("trial %d by=%s k=%d mismatch", trial, by, k)
			}
		}
	}
}

func TestTopKDoesNotMutateInput(t *testing.T) {
	in := []domain.Offer{offer("A", "x", 300, 0, 0), offer("B", "x", 100, 0, 0), offer("C", "x", 200, 0, 0)}
	before := append([]domain.Offer(nil), in...)
	_ = TopK(in, 2, Less(SortPrice))
	if !reflect.DeepEqual(in, before) {
		t.Fatal("TopK must not reorder the caller's slice (it may be a cached value)")
	}
}

func TestFilterMaxStops(t *testing.T) {
	in := []domain.Offer{offer("A", "x", 1, 0, 0), offer("B", "x", 1, 0, 2), offer("C", "x", 1, 0, 1)}
	got := FilterMaxStops(in, 1)
	if len(got) != 2 || got[0].FlightNumber != "A" || got[1].FlightNumber != "C" {
		t.Fatalf("got %+v", got)
	}
}

// ── BENCHMARKS ───────────────────────────────────────────────────────────────
// Run with:  go test -bench . -benchmem ./internal/search
// They prove the Big-O claims in the docs with real numbers.

// makeOffers builds n offers where every flight appears about 3 times
// (3 suppliers), which is what a real fan-out looks like.
func makeOffers(n int) []domain.Offer {
	out := make([]domain.Offer, n)
	for i := range out {
		out[i] = offer(fmt.Sprintf("F%d", i/3), fmt.Sprintf("S%d", i%3), int64((i*7919)%10000), i%24, i%3)
	}
	return out
}

func BenchmarkDedupe(b *testing.B) {
	for _, n := range []int{60, 600, 6000} {
		in := makeOffers(n)
		b.Run(fmt.Sprintf("hashmap/n=%d", n), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				DedupeCheapest(in)
			}
		})
		b.Run(fmt.Sprintf("naive/n=%d", n), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				DedupeNaive(in)
			}
		})
	}
}

func BenchmarkTop20(b *testing.B) {
	for _, n := range []int{100, 10000, 100000} {
		in := makeOffers(n)
		b.Run(fmt.Sprintf("heap/n=%d", n), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				TopK(in, 20, Less(SortPrice))
			}
		})
		b.Run(fmt.Sprintf("fullsort/n=%d", n), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				cp := append([]domain.Offer(nil), in...)
				SortAll(cp, Less(SortPrice))
				_ = cp[:20]
			}
		})
	}
}
