package search

import (
	"container/heap"
	"sort"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// ─────────────────────────────────────────────────────────────────────────────
// 1. DEDUPLICATION
//
// Suppliers resell the same flights. After the fan-out we may have the same
// physical flight 2 or 3 times at different prices. We keep ONE copy per
// flight: the cheapest.
// ─────────────────────────────────────────────────────────────────────────────

// DedupeCheapest keeps the cheapest offer for every distinct flight.
//
// ALGORITHM: one pass with a hash map.
//
//	map key   = offer.DedupeKey()  (flight number + departure + cabin)
//	map value = index of the cheapest offer seen so far for that key
//
// For each offer: look up its key (O(1) on average). If new, remember it. If
// already seen and this one is cheaper, replace it.
//
// COMPLEXITY: O(n) time, O(u) extra memory (u = number of unique flights).
//
// WHY NOT NESTED LOOPS? See DedupeNaive below: comparing every offer with every
// other one is O(n²). With 60 offers that is ~3,600 comparisons vs 60 map
// operations; with 6,000 offers it is 36 million vs 6,000. The benchmark in
// merge_test.go measures the real gap.
//
// WHY STORE THE INDEX, NOT THE OFFER? We also want to keep the ORIGINAL ORDER
// of first appearance, so results are stable between runs. `out` holds the
// result in order; the map points into it so we can overwrite in place.
func DedupeCheapest(offers []domain.Offer) []domain.Offer {
	// Pre-sizing the map with len(offers) avoids rehashing as it grows.
	pos := make(map[string]int, len(offers))
	out := make([]domain.Offer, 0, len(offers))

	for _, o := range offers {
		key := o.DedupeKey()
		if i, seen := pos[key]; seen {
			// Same flight again: keep whichever is cheaper.
			if o.PricePaise < out[i].PricePaise {
				out[i] = o
			}
			continue
		}
		// First time we see this flight.
		pos[key] = len(out)
		out = append(out, o)
	}
	return out
}

// DedupeNaive is the SLOW way, kept on purpose for the benchmark and for
// teaching. Never use it in real code.
//
// For each offer it scans everything kept so far → O(n²) comparisons.
func DedupeNaive(offers []domain.Offer) []domain.Offer {
	out := make([]domain.Offer, 0, len(offers))
	for _, o := range offers {
		found := false
		for i := range out { // inner loop over all kept offers: this is the n² part
			if out[i].DedupeKey() == o.DedupeKey() {
				if o.PricePaise < out[i].PricePaise {
					out[i] = o
				}
				found = true
				break
			}
		}
		if !found {
			out = append(out, o)
		}
	}
	return out
}

// ─────────────────────────────────────────────────────────────────────────────
// 2. ORDERING
// ─────────────────────────────────────────────────────────────────────────────

// SortBy names a sort order the API accepts.
type SortBy string

const (
	SortPrice     SortBy = "price"     // cheapest first (default)
	SortDuration  SortBy = "duration"  // fastest first
	SortDeparture SortBy = "departure" // earliest first
)

// Less returns the "comes before" function for a sort order.
//
// WHY RETURN A FUNCTION? Both Sort and TopK need the same comparison. Writing
// it once and passing it around is DRY (Don't Repeat Yourself): if we change
// how ties are broken, it changes everywhere.
//
// TIE-BREAKS: when two offers have the same price, we compare departure, then
// flight number. A total order makes results identical on every run, which
// matters for tests, caching and users clicking "next page".
func Less(by SortBy) func(a, b domain.Offer) bool {
	tie := func(a, b domain.Offer) bool {
		if !a.Departure.Equal(b.Departure) {
			return a.Departure.Before(b.Departure)
		}
		return a.FlightNumber < b.FlightNumber
	}
	switch by {
	case SortDuration:
		return func(a, b domain.Offer) bool {
			if a.DurationMins != b.DurationMins {
				return a.DurationMins < b.DurationMins
			}
			return tie(a, b)
		}
	case SortDeparture:
		return tie
	default: // SortPrice
		return func(a, b domain.Offer) bool {
			if a.PricePaise != b.PricePaise {
				return a.PricePaise < b.PricePaise
			}
			return tie(a, b)
		}
	}
}

// SortAll sorts every offer. O(n log n). Go's sort uses pdqsort, a fast hybrid
// of quicksort, heapsort and insertion sort.
func SortAll(offers []domain.Offer, less func(a, b domain.Offer) bool) {
	sort.Slice(offers, func(i, j int) bool { return less(offers[i], offers[j]) })
}

// ─────────────────────────────────────────────────────────────────────────────
// 3. TOP-K WITH A HEAP
//
// The UI shows the best 20 results. If we have n offers, sorting ALL of them
// costs O(n log n) just to throw most away. A heap finds the best k in
// O(n log k). With n = 100,000 and k = 20: n·log₂n ≈ 1.7M vs n·log₂k ≈ 430K.
//
// WHAT IS A HEAP? A binary tree stored in a slice where every parent is
// "bigger" than its children (a max-heap). The biggest item is always at
// index 0. Push and Pop both cost O(log k) because they only walk one
// root-to-leaf path. Go provides the algorithm in container/heap; we provide
// the slice and the comparison.
//
// THE TRICK: to keep the k SMALLEST offers we use a MAX-heap of size k. Its
// top is the WORST of the current best k. Each new offer is compared with that
// top: if the new one is better, it replaces the top (the worst gets kicked
// out). After one pass, the heap holds exactly the best k.
//
// WHEN NOT TO USE IT: if k is close to n (the user wants everything), a plain
// sort is simpler and as fast. TopK falls back to SortAll in that case.
// ─────────────────────────────────────────────────────────────────────────────

// offerMaxHeap implements heap.Interface (Len, Less, Swap, Push, Pop).
// Its Less is REVERSED ("worse comes first") so index 0 holds the worst offer.
type offerMaxHeap struct {
	items  []domain.Offer
	better func(a, b domain.Offer) bool
}

func (h *offerMaxHeap) Len() int           { return len(h.items) }
func (h *offerMaxHeap) Less(i, j int) bool { return h.better(h.items[j], h.items[i]) } // reversed → max-heap
func (h *offerMaxHeap) Swap(i, j int)      { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *offerMaxHeap) Push(x any)         { h.items = append(h.items, x.(domain.Offer)) }
func (h *offerMaxHeap) Pop() any {
	last := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return last
}

// TopK returns the k best offers in order, without sorting the whole list.
func TopK(offers []domain.Offer, k int, less func(a, b domain.Offer) bool) []domain.Offer {
	if k <= 0 || k >= len(offers) {
		// Want everything (or nothing to trim)? A normal sort is simplest.
		out := append([]domain.Offer(nil), offers...) // copy so we never reorder the caller's slice
		SortAll(out, less)
		return out
	}

	h := &offerMaxHeap{items: make([]domain.Offer, 0, k), better: less}
	for _, o := range offers {
		if h.Len() < k {
			heap.Push(h, o) // fill up to k items first: O(log k)
			continue
		}
		// h.items[0] is the WORST of the best-k so far.
		if less(o, h.items[0]) {
			h.items[0] = o // replace the worst...
			heap.Fix(h, 0) // ...and sift it down to restore the heap order: O(log k)
		}
	}

	// The heap is not sorted, only "partially ordered". Sort the k survivors: O(k log k).
	out := h.items
	SortAll(out, less)
	return out
}

// ─────────────────────────────────────────────────────────────────────────────
// 4. FILTERING
// ─────────────────────────────────────────────────────────────────────────────

// FilterMaxStops keeps offers with at most maxStops stops (maxStops < 0 = no limit).
//
// IN-PLACE FILTER: we reuse the same backing array (`out := offers[:0]`) so no
// new memory is allocated. Safe because we only ever write to positions we
// have already read. O(n) time, O(1) extra memory.
func FilterMaxStops(offers []domain.Offer, maxStops int) []domain.Offer {
	if maxStops < 0 {
		return offers
	}
	out := offers[:0]
	for _, o := range offers {
		if o.Stops <= maxStops {
			out = append(out, o)
		}
	}
	return out
}
