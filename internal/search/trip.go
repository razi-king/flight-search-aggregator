package search

// trip.go — RETURN and MULTI-CITY search.
//
// STEP 1: PARALLEL LEGS. Many suppliers only search one-way. A return trip is
// two one-way searches, a 3-city trip three. They are independent, so they run
// at the same time through the normal Search (each leg gets the cache and
// singleflight for free: a popular DEL→BOM return leg is often already cached).
//
// STEP 2: COMBINE. With 40 options per leg, a 3-leg trip has 40³ = 64,000
// combinations. We only want the cheapest k (say 10) that actually connect
// (you cannot board leg 2 before leg 1 lands). Generating all 64,000 and
// sorting is wasteful. Instead:
//
// "K CHEAPEST COMBINATIONS" WITH A MIN-HEAP (best-first search)
//
//	Sort each leg by price. The cheapest combination is [0,0,0] (the cheapest
//	option of every leg). The NEXT cheapest must be one step away from an
//	already-seen combination in exactly one leg: [1,0,0], [0,1,0] or [0,0,1].
//	So: pop the cheapest combination from a min-heap, emit it if the flights
//	connect, push its L neighbours (skipping ones already seen), repeat.
//
//	Combinations come out in price order, so we stop after k valid ones.
//	Cost: O(P · L · log P) where P = combinations popped (≈ k when most
//	connect), instead of O(n^L · log n^L) for "build everything and sort".

import (
	"container/heap"
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/safego"
)

// perLegCap bounds how many options of each leg enter the combination step.
// The cheapest k trips almost always use cheap legs; 60 is plenty.
const perLegCap = 60

// maxPopsPerResult bounds the best-first search when few combinations
// connect (e.g. same-day legs with tight timing), so a request cannot spin.
const maxPopsPerResult = 200

// TripOptions are the presentation choices for a trip search.
type TripOptions struct {
	MaxStops      int           // per leg; -1 = any
	Limit         int           // itineraries to return
	MinConnection time.Duration // shortest allowed gap between landing and next take-off
}

// Itinerary is one bookable combination: one option per leg.
type Itinerary struct {
	TotalPricePaise   int64          `json:"totalPricePaise"`
	TotalDurationMins int            `json:"totalDurationMinutes"` // time in the air
	Segments          []domain.Offer `json:"segments"`
	// OptionIDs, in leg order, ready to POST to /api/v1/revalidate.
	OptionIDs []string `json:"optionIds"`
}

// LegSummary reports how each leg's one-way search went.
type LegSummary struct {
	Query     QueryEcho        `json:"query"`
	Options   int              `json:"options"`
	Cached    bool             `json:"cached"`
	Shared    bool             `json:"shared"`
	Suppliers []SupplierReport `json:"suppliers"`
}

// TripResponse is the answer to a trip search.
type TripResponse struct {
	Legs        []LegSummary `json:"legs"`
	Itineraries []Itinerary  `json:"itineraries"`
	TookMs      int64        `json:"tookMs"`
}

// SearchTrip searches every leg in parallel, then combines the cheapest
// connecting itineraries.
func (s *Service) SearchTrip(ctx context.Context, legs []domain.SearchQuery, opt TripOptions) TripResponse {
	start := time.Now()
	responses := make([]Response, len(legs))

	var wg sync.WaitGroup
	for i, q := range legs {
		wg.Add(1)
		safego.Go("trip-leg", func() {
			defer wg.Done()
			// Limit 0 = all options, sorted by price; each goroutine writes only its own index.
			responses[i] = s.Search(ctx, q, Options{Sort: SortPrice, MaxStops: opt.MaxStops, Limit: 0})
		}, nil)
	}
	wg.Wait()

	summaries := make([]LegSummary, len(legs))
	options := make([][]domain.Offer, len(legs))
	for i, r := range responses {
		summaries[i] = LegSummary{Query: r.Query, Options: r.Total, Cached: r.Cached, Shared: r.Shared, Suppliers: r.Suppliers}
		if summaries[i].Suppliers == nil {
			summaries[i].Suppliers = []SupplierReport{}
		}
		legOpts := r.Offers
		if len(legOpts) > perLegCap {
			legOpts = legOpts[:perLegCap] // already sorted by price
		}
		options[i] = legOpts
	}

	its := CheapestItineraries(options, opt.Limit, opt.MinConnection)
	if its == nil {
		its = []Itinerary{}
	}
	return TripResponse{Legs: summaries, Itineraries: its, TookMs: time.Since(start).Milliseconds()}
}

// CheapestItineraries returns up to k connecting itineraries, cheapest first.
// Each legs[i] MUST be sorted by price ascending.
func CheapestItineraries(legs [][]domain.Offer, k int, minConn time.Duration) []Itinerary {
	if k <= 0 || len(legs) == 0 {
		return nil
	}
	for _, l := range legs {
		if len(l) == 0 {
			return nil // a leg with no options means no trip at all
		}
	}

	h := &comboHeap{legs: legs}
	seen := map[string]bool{} // "1,0,3" → already pushed (each combination once)
	push := func(idx []int) {
		key := comboKey(idx)
		if seen[key] {
			return
		}
		seen[key] = true
		heap.Push(h, combo{idx: idx, total: total(legs, idx)})
	}
	push(make([]int, len(legs))) // [0,0,...,0]: the cheapest combination

	var out []Itinerary
	for pops := 0; h.Len() > 0 && len(out) < k && pops < k*maxPopsPerResult; pops++ {
		c := heap.Pop(h).(combo)
		if connects(legs, c.idx, minConn) {
			out = append(out, build(legs, c))
		}
		// Neighbours: the next-cheapest option in ONE leg.
		for leg := range c.idx {
			if c.idx[leg]+1 < len(legs[leg]) {
				next := append([]int(nil), c.idx...) // copy: c.idx must not change
				next[leg]++
				push(next)
			}
		}
	}
	return out
}

// combo is one combination: an option index per leg, and its total price.
type combo struct {
	idx   []int
	total int64
}

// comboHeap is a min-heap of combinations by total price (container/heap).
// Ties break on the index tuple so results are deterministic.
type comboHeap struct {
	items []combo
	legs  [][]domain.Offer
}

func (h *comboHeap) Len() int { return len(h.items) }
func (h *comboHeap) Less(i, j int) bool {
	a, b := h.items[i], h.items[j]
	if a.total != b.total {
		return a.total < b.total
	}
	return comboKey(a.idx) < comboKey(b.idx)
}
func (h *comboHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *comboHeap) Push(x any)    { h.items = append(h.items, x.(combo)) }
func (h *comboHeap) Pop() any {
	last := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return last
}

func comboKey(idx []int) string {
	parts := make([]string, len(idx))
	for i, v := range idx {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

func total(legs [][]domain.Offer, idx []int) int64 {
	var t int64
	for leg, i := range idx {
		t += legs[leg][i].PricePaise
	}
	return t
}

// connects reports whether every leg departs at least minConn after the
// previous one lands.
func connects(legs [][]domain.Offer, idx []int, minConn time.Duration) bool {
	for leg := 1; leg < len(idx); leg++ {
		prev, next := legs[leg-1][idx[leg-1]], legs[leg][idx[leg]]
		if next.Departure.Sub(prev.Arrival) < minConn {
			return false
		}
	}
	return true
}

func build(legs [][]domain.Offer, c combo) Itinerary {
	it := Itinerary{TotalPricePaise: c.total, Segments: make([]domain.Offer, len(c.idx)), OptionIDs: make([]string, len(c.idx))}
	for leg, i := range c.idx {
		o := legs[leg][i]
		it.Segments[leg] = o
		it.OptionIDs[leg] = o.OptionID
		it.TotalDurationMins += o.DurationMins
	}
	return it
}

// sortByPrice sorts in place by price (used by tests and callers that need it).
func sortByPrice(offers []domain.Offer) {
	sort.SliceStable(offers, func(i, j int) bool { return offers[i].PricePaise < offers[j].PricePaise })
}
