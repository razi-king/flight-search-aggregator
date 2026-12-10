package supplier

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

func TestScheduleIsDeterministic(t *testing.T) {
	q := domain.SearchQuery{From: "BOM", To: "DEL", Date: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Adults: 1}
	a, b := Schedule(q), Schedule(q)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("the same route+date must always give the same flights")
	}
	if len(a) < 12 || len(a) > 20 {
		t.Fatalf("got %d flights, want 12-20", len(a))
	}
}

func TestMockRespectsContextCancel(t *testing.T) {
	m := NewMock(Profile{Name: "slow", MinLatency: time.Second, MaxLatency: time.Second, Coverage: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := m.Search(ctx, domain.SearchQuery{From: "BOM", To: "DEL", Adults: 1})
	if err == nil || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("mock must stop waiting when the context ends (err=%v)", err)
	}
}

func TestRepriceCapabilityAndFareMovement(t *testing.T) {
	q := domain.SearchQuery{From: "BOM", To: "DEL", Date: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Adults: 1, Cabin: domain.CabinEconomy}
	noWait := func(context.Context, time.Duration) error { return nil }

	// A supplier without the capability says so, and Revalidate falls back to search.
	plain := &Mock{p: Profile{Name: "plain", Coverage: 1}, rnd: func() float64 { return 0.5 }, sleep: noWait}
	if _, err := plain.Reprice(context.Background(), q, "x"); !errors.Is(err, ErrRepriceUnsupported) {
		t.Fatalf("plain.Reprice err = %v, want ErrRepriceUnsupported", err)
	}
	offers, _ := plain.Search(context.Background(), q)
	o, method, err := Revalidate(context.Background(), plain, q, offers[0].ID)
	if err != nil || method != MethodResearch || o.ID != offers[0].ID {
		t.Fatalf("fallback: %v %s %s", err, method, o.ID)
	}

	// A repricing supplier: within one 2-minute window the answer is stable,
	// and across many windows the fare sometimes moves.
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rp := &Mock{p: Profile{Name: "rp", Coverage: 1, CanReprice: true}, rnd: func() float64 { return 0.5 }, sleep: noWait, now: func() time.Time { return now }}
	offers, _ = rp.Search(context.Background(), q)
	id := offers[0].ID
	a, errA := rp.Reprice(context.Background(), q, id)
	b, errB := rp.Reprice(context.Background(), q, id)
	if a.PricePaise != b.PricePaise || (errA == nil) != (errB == nil) {
		t.Fatalf("same window gave different answers: %d/%v vs %d/%v", a.PricePaise, errA, b.PricePaise, errB)
	}
	moved := 0
	for w := 0; w < 200; w++ {
		now = now.Add(2 * time.Minute)
		cur, err := rp.Reprice(context.Background(), q, id)
		if err != nil || cur.PricePaise != offers[0].PricePaise {
			moved++
		}
	}
	if moved == 0 || moved == 200 {
		t.Fatalf("fare moved in %d of 200 windows; want some but not all", moved)
	}

	// Unknown offer ids are gone.
	if _, err := rp.Reprice(context.Background(), q, "no-such-offer"); !errors.Is(err, ErrOfferGone) {
		t.Fatalf("unknown id err = %v, want ErrOfferGone", err)
	}
}
