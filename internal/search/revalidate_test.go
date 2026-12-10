package search

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/options"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

// repricingSupplier has a revalidation API whose answer the test controls.
type repricingSupplier struct {
	fakeSupplier
	price    int64
	gone     bool
	repriced atomic.Int64
}

func (r *repricingSupplier) Reprice(_ context.Context, _ domain.SearchQuery, id string) (domain.Offer, error) {
	r.repriced.Add(1)
	if r.gone {
		return domain.Offer{}, supplier.ErrOfferGone
	}
	o := offer("6E-1", r.name, r.price, 1, 0)
	o.ID = id
	return o, nil
}

// panickySupplier crashes on Reprice (a buggy adapter).
type panickySupplier struct{ fakeSupplier }

func (p *panickySupplier) Reprice(context.Context, domain.SearchQuery, string) (domain.Offer, error) {
	panic("nil pointer in adapter")
}

// shown stores an offer as if a search had shown it; returns its OptionID.
func shown(st options.Store, o domain.Offer) string {
	q := streamQuery()
	o = o.WithOptionID(q)
	st.Put(q, []domain.Offer{o})
	return o.OptionID
}

func TestRevalidateOutcomes(t *testing.T) {
	st := options.NewMemory(time.Minute, 100, nil)

	same := &repricingSupplier{fakeSupplier: fakeSupplier{name: "same"}, price: 5000}
	up := &repricingSupplier{fakeSupplier: fakeSupplier{name: "up"}, price: 5400}
	gone := &repricingSupplier{fakeSupplier: fakeSupplier{name: "gone"}, gone: true}
	// No Reprice method: must fall back to a fresh search and find the offer.
	plain := &fakeSupplier{name: "plain", offers: []domain.Offer{offer("AI-2", "plain", 7000, 2, 0)}}
	down := &fakeSupplier{name: "down", err: errors.New("HTTP 503")}
	boom := &panickySupplier{fakeSupplier: fakeSupplier{name: "boom"}}

	ids := []string{
		shown(st, offer("6E-1", "same", 5000, 1, 0)),
		shown(st, offer("6E-1", "up", 5000, 1, 0)),
		shown(st, offer("6E-1", "gone", 5000, 1, 0)),
		shown(st, offer("AI-2", "plain", 7000, 2, 0)),
		shown(st, offer("UK-9", "down", 9000, 3, 0)),
		shown(st, offer("6E-1", "boom", 5000, 1, 0)),
		"never-shown",
	}
	rv := NewRevalidator([]supplier.Supplier{same, up, gone, plain, down, boom}, st, time.Second)
	resp := rv.Revalidate(context.Background(), ids)

	want := []struct {
		status RevalidateStatus
		method supplier.Method
	}{
		{RevalConfirmed, supplier.MethodReprice},
		{RevalPriceChanged, supplier.MethodReprice},
		{RevalSoldOut, supplier.MethodReprice},
		{RevalConfirmed, supplier.MethodResearch},
		{RevalUnavailable, supplier.MethodResearch},
		{RevalUnavailable, ""},
		{RevalExpired, ""},
	}
	for i, w := range want {
		got := resp.Results[i]
		if got.Status != w.status || got.Method != w.method {
			t.Errorf("option %d (%s): got %s/%s, want %s/%s (%s)", i, got.Supplier, got.Status, got.Method, w.status, w.method, got.Error)
		}
	}
	if up := resp.Results[1]; up.DiffPaise != 400 || up.NewPricePaise != 5400 {
		t.Errorf("price change: diff %d new %d, want +400 / 5400", up.DiffPaise, up.NewPricePaise)
	}
	if resp.Bookable || !resp.PriceChanged {
		t.Errorf("bookable=%v priceChanged=%v, want false/true", resp.Bookable, resp.PriceChanged)
	}
}

func TestRevalidateStoresNewPrice(t *testing.T) {
	st := options.NewMemory(time.Minute, 100, nil)
	up := &repricingSupplier{fakeSupplier: fakeSupplier{name: "up"}, price: 5400}
	id := shown(st, offer("6E-1", "up", 5000, 1, 0))
	rv := NewRevalidator([]supplier.Supplier{up}, st, time.Second)

	first := rv.Revalidate(context.Background(), []string{id})
	second := rv.Revalidate(context.Background(), []string{id})
	if first.Results[0].Status != RevalPriceChanged {
		t.Fatalf("first check: %s, want price_changed", first.Results[0].Status)
	}
	// The user has now SEEN the new price, so a second check confirms it.
	if second.Results[0].Status != RevalConfirmed || !second.Bookable {
		t.Fatalf("second check: %s bookable=%v, want confirmed/true", second.Results[0].Status, second.Bookable)
	}
}

func TestRevalidateRunsInParallel(t *testing.T) {
	st := options.NewMemory(time.Minute, 100, nil)
	var sups []supplier.Supplier
	var ids []string
	for _, name := range []string{"a", "b", "c", "d"} {
		// Each check takes 100 ms through the search fallback.
		f := &fakeSupplier{name: name, delay: 100 * time.Millisecond, offers: []domain.Offer{offer("6E-1", name, 5000, 1, 0)}}
		sups = append(sups, f)
		ids = append(ids, shown(st, offer("6E-1", name, 5000, 1, 0)))
	}
	start := time.Now()
	resp := NewRevalidator(sups, st, time.Second).Revalidate(context.Background(), ids)
	if took := time.Since(start); took > 250*time.Millisecond {
		t.Fatalf("4 checks took %v; they should run in parallel (~100 ms)", took)
	}
	if !resp.Bookable {
		t.Fatalf("all four should be bookable: %+v", resp.Results)
	}
}

func TestRevalidateSharesFallbackSearch(t *testing.T) {
	st := options.NewMemory(time.Minute, 100, nil)
	plain := &fakeSupplier{name: "plain", delay: 30 * time.Millisecond, offers: []domain.Offer{
		offer("6E-1", "plain", 5000, 1, 0), offer("AI-2", "plain", 6000, 2, 0), offer("QP-3", "plain", 7000, 3, 0),
	}}
	var ids []string
	for _, o := range plain.offers {
		ids = append(ids, shown(st, o))
	}
	resp := NewRevalidator([]supplier.Supplier{plain}, st, time.Second).Revalidate(context.Background(), ids)
	if !resp.Bookable {
		t.Fatalf("want all confirmed: %+v", resp.Results)
	}
	if n := plain.calls.Load(); n != 1 {
		t.Fatalf("supplier searched %d times for 3 options of one search; want 1 shared search", n)
	}
}
