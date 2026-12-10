package search

import (
	"context"
	"math/rand/v2"
	"sort"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// leg builds a sorted leg of options departing on day `day` at the given hours.
func leg(day int, prices []int64, hours []int) []domain.Offer {
	out := make([]domain.Offer, len(prices))
	for i := range prices {
		dep := base.AddDate(0, 0, day).Add(time.Duration(hours[i]) * time.Hour)
		out[i] = domain.Offer{FlightNumber: "X-" + string(rune('A'+i)), PricePaise: prices[i], Departure: dep, Arrival: dep.Add(2 * time.Hour), DurationMins: 120, OptionID: string(rune('a' + i))}
	}
	sortByPrice(out)
	return out
}

func TestCheapestItinerariesOrderAndConnections(t *testing.T) {
	// Same-day legs: leg 2 must leave >= 90 min after leg 1 lands.
	l1 := leg(0, []int64{100, 200, 300}, []int{6, 9, 12}) // lands 08:00, 11:00, 14:00
	l2 := leg(0, []int64{50, 60, 500}, []int{10, 7, 18})  // departs 10:00, 07:00, 18:00
	its := CheapestItineraries([][]domain.Offer{l1, l2}, 3, 90*time.Minute)

	// Valid pairs: (100@06 → 50@10) = 150, (100 → 500@18) = 600, (200@09 → 500) = 700, (300@12 → 500) = 800.
	// 60@07 never connects; 50@10 only connects after the 06:00 flight.
	want := []int64{150, 600, 700}
	if len(its) != len(want) {
		t.Fatalf("got %d itineraries, want %d", len(its), len(want))
	}
	for i, w := range want {
		if its[i].TotalPricePaise != w {
			t.Errorf("itinerary %d total %d, want %d", i, its[i].TotalPricePaise, w)
		}
		if len(its[i].OptionIDs) != 2 {
			t.Errorf("itinerary %d has %d option ids, want 2", i, len(its[i].OptionIDs))
		}
	}
}

func TestCheapestItinerariesMatchesBruteForce(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	for trial := 0; trial < 200; trial++ {
		nLegs := 2 + r.IntN(3) // 2..4 legs
		legs := make([][]domain.Offer, nLegs)
		for l := range legs {
			n := 1 + r.IntN(6)
			prices, hours := make([]int64, n), make([]int, n)
			for i := range prices {
				prices[i] = int64(1000 + r.IntN(5000))
				hours[i] = 5 + r.IntN(17)
			}
			legs[l] = leg(l/2, prices, hours) // two legs per day: tight connections happen
		}
		k := 1 + r.IntN(8)

		got := CheapestItineraries(legs, k, 90*time.Minute)
		want := bruteForce(legs, k, 90*time.Minute)
		if len(got) != len(want) {
			t.Fatalf("trial %d: got %d itineraries, brute force %d", trial, len(got), len(want))
		}
		for i := range want {
			if got[i].TotalPricePaise != want[i] {
				t.Fatalf("trial %d, rank %d: heap %d, brute force %d", trial, i, got[i].TotalPricePaise, want[i])
			}
		}
	}
}

// bruteForce enumerates EVERY combination: the slow, obviously-correct answer.
func bruteForce(legs [][]domain.Offer, k int, minConn time.Duration) []int64 {
	var totals []int64
	idx := make([]int, len(legs))
	var walk func(l int)
	walk = func(l int) {
		if l == len(legs) {
			if connects(legs, idx, minConn) {
				totals = append(totals, total(legs, idx))
			}
			return
		}
		for i := range legs[l] {
			idx[l] = i
			walk(l + 1)
		}
	}
	walk(0)
	sort.Slice(totals, func(i, j int) bool { return totals[i] < totals[j] })
	if len(totals) > k {
		totals = totals[:k]
	}
	return totals
}

func TestSearchTripRunsLegsInParallel(t *testing.T) {
	// Each leg's supplier takes 100 ms; two legs should take ~100 ms, not 200.
	out := offer("6E-1", "s", 5000, 8, 0)
	back := offer("6E-2", "s", 4000, 8, 0)
	back.Departure = back.Departure.AddDate(0, 0, 7)
	sup := &legAwareSupplier{delay: 100 * time.Millisecond, byFrom: map[string]domain.Offer{"BOM": out, "DEL": back}}
	svc := NewService(NewAggregator(toSuppliersAny(sup), time.Second), &mapCache{m: map[string][]domain.Offer{}}, time.Minute, time.Second)

	legs := []domain.SearchQuery{
		{From: "BOM", To: "DEL", Date: base, Adults: 1, Cabin: domain.CabinEconomy},
		{From: "DEL", To: "BOM", Date: base.AddDate(0, 0, 7), Adults: 1, Cabin: domain.CabinEconomy},
	}
	start := time.Now()
	resp := svc.SearchTrip(context.Background(), legs, TripOptions{MaxStops: -1, Limit: 5, MinConnection: 90 * time.Minute})
	if took := time.Since(start); took > 180*time.Millisecond {
		t.Fatalf("trip took %v; legs should run in parallel", took)
	}
	if len(resp.Itineraries) != 1 || resp.Itineraries[0].TotalPricePaise != 9000 {
		t.Fatalf("itineraries %+v, want one at 9000", resp.Itineraries)
	}
	if resp.Itineraries[0].OptionIDs[0] == "" {
		t.Fatal("itinerary segments must carry OptionIDs for revalidation")
	}
}

// legAwareSupplier answers with a different offer depending on the leg's origin.
type legAwareSupplier struct {
	delay  time.Duration
	byFrom map[string]domain.Offer
}

func (l *legAwareSupplier) Name() string { return "s" }
func (l *legAwareSupplier) Search(ctx context.Context, q domain.SearchQuery) ([]domain.Offer, error) {
	select {
	case <-time.After(l.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []domain.Offer{l.byFrom[q.From]}, nil
}
