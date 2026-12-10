// Package supplier defines what a flight supplier is, and provides fake
// ("mock") suppliers so the project runs without real airline API keys.
package supplier

import (
	"context"
	"errors"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// Supplier is anything that can search flights.
//
// WHY AN INTERFACE? (SOLID: Interface Segregation + Dependency Inversion)
//   - The aggregator depends on this small interface, not on a concrete airline.
//     Adding a real supplier (TripJack, Amadeus...) means writing one new type
//     with these two methods; the aggregator does not change. That is the
//     Open/Closed principle: open for extension, closed for modification.
//   - The interface has only the two methods the aggregator needs. A supplier
//     may also support booking, but searching code should not have to know.
//   - Tests can pass a fake Supplier that fails or panics on purpose.
type Supplier interface {
	// Name identifies the supplier in logs, metrics and API responses.
	Name() string
	// Search returns this supplier's offers for the query. It MUST respect
	// ctx: when ctx is cancelled or times out, return quickly with ctx.Err().
	Search(ctx context.Context, q domain.SearchQuery) ([]domain.Offer, error)
}

// ─────────────────────────────────────────────────────────────────────────────
// REVALIDATION (re-pricing an option just before booking)
//
// Fares move between search and booking: seats sell, fare buckets close.
// Booking at the old price either fails at the airline or loses us money, so
// every booking flow first asks the supplier "is option X still this price?".
//
// Not every supplier has a revalidation API. This is a CAPABILITY, modelled as
// a separate small interface (Interface Segregation): a supplier that can
// re-price implements Repricer; one that cannot doesn't, and we fall back to
// searching again and finding the same option in the fresh results.
// ─────────────────────────────────────────────────────────────────────────────

// ErrRepriceUnsupported means the supplier has no revalidation API. Callers
// fall back to a fresh search.
var ErrRepriceUnsupported = errors.New("supplier cannot re-price; use a fresh search")

// ErrOfferGone means the option no longer exists (sold out, flight cancelled).
var ErrOfferGone = errors.New("offer no longer available")

// Repricer is the optional revalidation capability.
type Repricer interface {
	// Reprice returns the offer's CURRENT price and seats for query q.
	// It returns ErrOfferGone if it can no longer be sold, and
	// ErrRepriceUnsupported if this supplier (or this decorator's inner
	// supplier) has no revalidation API.
	Reprice(ctx context.Context, q domain.SearchQuery, offerID string) (domain.Offer, error)
}

// Method says HOW an option was revalidated, shown to the client and in logs.
type Method string

const (
	MethodReprice  Method = "reprice"  // the supplier's own revalidation API
	MethodResearch Method = "research" // fallback: a fresh search, find the same offer
)

// Revalidate gets the current state of one offer from supplier s, using its
// revalidation API when it has one and a fresh search otherwise.
func Revalidate(ctx context.Context, s Supplier, q domain.SearchQuery, offerID string) (domain.Offer, Method, error) {
	if r, ok := s.(Repricer); ok {
		o, err := r.Reprice(ctx, q, offerID)
		if !errors.Is(err, ErrRepriceUnsupported) {
			return o, MethodReprice, err
		}
	}
	offers, err := s.Search(ctx, q)
	if err != nil {
		return domain.Offer{}, MethodResearch, err
	}
	// Linear scan: one supplier returns tens of offers, so O(n) is fine here.
	for _, o := range offers {
		if o.ID == offerID {
			return o, MethodResearch, nil
		}
	}
	return domain.Offer{}, MethodResearch, ErrOfferGone
}
