// Package cache remembers recent search results so repeated searches are fast
// and do not cost us supplier calls.
package cache

import (
	"context"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// OfferCache is what the search service needs from a cache.
//
// WHY AN INTERFACE WITH TWO IMPLEMENTATIONS?
//   - LRU (lru.go): in-process memory. Zero setup, extremely fast, but each
//     server instance has its own copy and it is lost on restart.
//   - Redis (redis.go): a shared cache server. Every instance of the service
//     sees the same entries, and they survive a restart of our service.
//
// The search service only knows OfferCache, so switching between them is a
// one-line change in main.go (Liskov Substitution + Dependency Inversion).
type OfferCache interface {
	Get(ctx context.Context, key string) ([]domain.Offer, bool)
	Set(ctx context.Context, key string, offers []domain.Offer, ttl time.Duration)
}
