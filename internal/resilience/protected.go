package resilience

import (
	"context"
	"errors"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

// ProtectedSupplier wraps any Supplier with a circuit breaker.
//
// DESIGN PATTERN: DECORATOR. It implements the same Supplier interface as the
// thing it wraps, adds behaviour around the call, and delegates the real work.
// The aggregator cannot tell the difference, so we added resilience WITHOUT
// changing either the aggregator or the supplier (Open/Closed principle), and
// each type keeps a single responsibility (S in SOLID):
//   - Mock: produce offers
//   - Breaker: decide whether calls are allowed
//   - ProtectedSupplier: connect the two
type ProtectedSupplier struct {
	inner   supplier.Supplier
	breaker *Breaker
}

// Protect wraps s with breaker b.
func Protect(s supplier.Supplier, b *Breaker) *ProtectedSupplier {
	return &ProtectedSupplier{inner: s, breaker: b}
}

// Name implements supplier.Supplier by delegating.
func (p *ProtectedSupplier) Name() string { return p.inner.Name() }

// Breaker exposes the breaker so the status endpoint can read its state.
func (p *ProtectedSupplier) Breaker() *Breaker { return p.breaker }

// Search implements supplier.Supplier: ask the breaker, call, report the outcome.
func (p *ProtectedSupplier) Search(ctx context.Context, q domain.SearchQuery) ([]domain.Offer, error) {
	if err := p.breaker.Allow(); err != nil {
		return nil, err // rejected instantly: no waiting on a broken supplier
	}
	offers, err := p.inner.Search(ctx, q)

	// A subtle but important rule: if OUR caller gave up (the user closed the
	// page, or the whole search hit its deadline), that is not the supplier's
	// fault, so it must not count as a supplier failure.
	if err != nil && errors.Is(err, context.Canceled) && ctx.Err() != nil {
		p.breaker.Release() // neutral: neither a success nor a failure
		return nil, err
	}
	p.breaker.Record(err == nil)
	return offers, err
}

// Reprice implements supplier.Repricer, but only passes the call on when the
// wrapped supplier really has that capability. Otherwise it answers
// ErrRepriceUnsupported WITHOUT touching the breaker: a missing feature is not
// a supplier failure. This keeps the decorator honest about capabilities.
func (p *ProtectedSupplier) Reprice(ctx context.Context, q domain.SearchQuery, offerID string) (domain.Offer, error) {
	r, ok := p.inner.(supplier.Repricer)
	if !ok {
		return domain.Offer{}, supplier.ErrRepriceUnsupported
	}
	if err := p.breaker.Allow(); err != nil {
		return domain.Offer{}, err
	}
	o, err := r.Reprice(ctx, q, offerID)
	switch {
	case errors.Is(err, supplier.ErrRepriceUnsupported):
		p.breaker.Release() // capability missing: neutral
	case err != nil && errors.Is(err, context.Canceled) && ctx.Err() != nil:
		p.breaker.Release() // our caller left: not the supplier's fault
	default:
		// "Sold out" is a correct business answer, not a broken supplier.
		p.breaker.Record(err == nil || errors.Is(err, supplier.ErrOfferGone))
	}
	return o, err
}
