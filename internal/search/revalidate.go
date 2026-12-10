package search

// revalidate.go — "is this option still this price?" before booking.
//
// The client sends back the OptionIDs it wants to book (one for a one-way,
// two for a return, up to six for a multi-city trip). For each, we look up
// what we showed (option store), ask the supplier for the live price (its
// revalidation API, or a fresh search when it has none), and report:
//
//	confirmed      same price, still bookable
//	price_changed  bookable, but at newPricePaise (show the user before charging!)
//	sold_out       no longer bookable
//	expired        we no longer remember this option: search again
//	unavailable    supplier did not answer: retry shortly
//
// All options of a trip are checked IN PARALLEL: a 3-leg trip takes as long
// as the slowest check, not the sum.

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/options"
	"github.com/razi-king/flight-search-aggregator/internal/safego"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

// RevalidateStatus is the outcome for one option.
type RevalidateStatus string

const (
	RevalConfirmed    RevalidateStatus = "confirmed"
	RevalPriceChanged RevalidateStatus = "price_changed"
	RevalSoldOut      RevalidateStatus = "sold_out"
	RevalExpired      RevalidateStatus = "expired"
	RevalUnavailable  RevalidateStatus = "unavailable"
)

// RevalidateResult is the answer for one option.
type RevalidateResult struct {
	OptionID      string           `json:"optionId"`
	Status        RevalidateStatus `json:"status"`
	Method        supplier.Method  `json:"method,omitempty"`
	Supplier      string           `json:"supplier,omitempty"`
	OldPricePaise int64            `json:"oldPricePaise,omitempty"`
	NewPricePaise int64            `json:"newPricePaise,omitempty"`
	DiffPaise     int64            `json:"diffPaise"` // new - old; positive = more expensive
	Offer         *domain.Offer    `json:"offer,omitempty"`
	Error         string           `json:"error,omitempty"`
}

// RevalidateResponse covers every option in the request.
type RevalidateResponse struct {
	Results       []RevalidateResult `json:"results"`
	Bookable      bool               `json:"bookable"` // every option confirmed or price_changed
	PriceChanged  bool               `json:"priceChanged"`
	TotalOldPaise int64              `json:"totalOldPricePaise"`
	TotalNewPaise int64              `json:"totalNewPricePaise"`
	TookMs        int64              `json:"tookMs"`
}

// Revalidator re-prices stored options against their suppliers.
type Revalidator struct {
	suppliers map[string]supplier.Supplier // by Name(): O(1) lookup per option
	store     options.Store
	timeout   time.Duration
}

// NewRevalidator wires the revalidator with the same (breaker-protected)
// suppliers the search uses.
func NewRevalidator(sups []supplier.Supplier, store options.Store, timeout time.Duration) *Revalidator {
	m := make(map[string]supplier.Supplier, len(sups))
	for _, s := range sups {
		m[s.Name()] = s
	}
	return &Revalidator{suppliers: m, store: store, timeout: timeout}
}

// Revalidate checks every option in parallel; results keep the request order.
func (rv *Revalidator) Revalidate(ctx context.Context, optionIDs []string) RevalidateResponse {
	start := time.Now()
	results := make([]RevalidateResult, len(optionIDs))

	// Suppliers WITHOUT a revalidation API are re-searched. Three options from
	// the same supplier and search would mean three identical searches, so
	// they share one through singleflight (scoped to this request).
	shared := &SingleFlight[[]domain.Offer]{}

	// Each goroutine writes ONLY its own index of results, so no mutex is
	// needed: different slice elements are different memory locations.
	var wg sync.WaitGroup
	for i, id := range optionIDs {
		wg.Add(1)
		safego.Go("revalidate", func() {
			// Deferred calls run last-in first-out, so a panic is turned into
			// a result FIRST, and only then is the WaitGroup told we are done.
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					results[i] = RevalidateResult{OptionID: id, Status: RevalUnavailable, Error: "supplier adapter crashed"}
				}
			}()
			results[i] = rv.one(ctx, id, shared)
		}, nil)
	}
	wg.Wait()

	resp := RevalidateResponse{Results: results, Bookable: len(results) > 0, TookMs: time.Since(start).Milliseconds()}
	for _, r := range results {
		resp.TotalOldPaise += r.OldPricePaise
		resp.TotalNewPaise += r.NewPricePaise
		switch r.Status {
		case RevalConfirmed:
		case RevalPriceChanged:
			resp.PriceChanged = true
		default:
			resp.Bookable = false
		}
	}
	return resp
}

// one revalidates a single option.
func (rv *Revalidator) one(ctx context.Context, id string, shared *SingleFlight[[]domain.Offer]) RevalidateResult {
	res := RevalidateResult{OptionID: id}
	entry, ok := rv.store.Get(id)
	if !ok {
		res.Status = RevalExpired
		res.Error = "option not found or expired; search again"
		return res
	}
	old := entry.Offer
	res.Supplier = old.Supplier
	res.OldPricePaise = old.PricePaise

	sup, ok := rv.suppliers[old.Supplier]
	if !ok {
		res.Status = RevalUnavailable
		res.Error = "supplier no longer configured"
		return res
	}

	cctx, cancel := context.WithTimeout(ctx, rv.timeout)
	defer cancel()
	cur, method, err := supplier.Revalidate(cctx, sharedSearch{Supplier: sup, group: shared}, entry.Query, old.ID)
	res.Method = method
	switch {
	case errors.Is(err, supplier.ErrOfferGone):
		res.Status = RevalSoldOut
		return res
	case err != nil:
		res.Status = RevalUnavailable
		res.Error = err.Error()
		return res
	}

	cur.OptionID = id // same option, fresh price
	res.Offer = &cur
	res.NewPricePaise = cur.PricePaise
	res.DiffPaise = cur.PricePaise - old.PricePaise
	if res.DiffPaise == 0 {
		res.Status = RevalConfirmed
	} else {
		res.Status = RevalPriceChanged
	}
	// Remember the new price, so booking (and a second check) uses it.
	rv.store.Put(entry.Query, []domain.Offer{cur})
	return res
}

// sharedSearch decorates a supplier so concurrent identical searches share one
// call. Reprice is passed straight through (it is per-option, nothing to share).
type sharedSearch struct {
	supplier.Supplier
	group *SingleFlight[[]domain.Offer]
}

func (s sharedSearch) Search(ctx context.Context, q domain.SearchQuery) ([]domain.Offer, error) {
	offers, err, _ := s.group.Do(s.Name()+"|"+q.Key(), func() ([]domain.Offer, error) {
		return s.Supplier.Search(ctx, q)
	})
	return offers, err
}

func (s sharedSearch) Reprice(ctx context.Context, q domain.SearchQuery, offerID string) (domain.Offer, error) {
	if r, ok := s.Supplier.(supplier.Repricer); ok {
		return r.Reprice(ctx, q, offerID)
	}
	return domain.Offer{}, supplier.ErrRepriceUnsupported
}
