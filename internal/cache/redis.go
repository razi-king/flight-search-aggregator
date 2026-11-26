package cache

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// RedisOfferCache stores offers in Redis as JSON with an expiry.
//
// Redis is an in-memory key-value database. `SET key value EX 60` stores a value
// that Redis deletes by itself after 60 seconds, so expiry is handled for us.
// All instances of our service share it.
type RedisOfferCache struct {
	rdb    *redis.Client
	prefix string // namespacing: "fsa:offers:BOM-DEL-..." avoids clashing with other apps' keys
}

// NewRedisOfferCache connects to Redis at the given URL, e.g. redis://localhost:6379/0.
func NewRedisOfferCache(url string) (*RedisOfferCache, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	return &RedisOfferCache{rdb: redis.NewClient(opt), prefix: "fsa:offers:"}, nil
}

// Ping checks the connection (used at startup and by the readiness check).
func (r *RedisOfferCache) Ping(ctx context.Context) error { return r.rdb.Ping(ctx).Err() }

// Get implements OfferCache.
//
// A cache must NEVER break the search: if Redis is down or the data is
// corrupt, we log it and report a miss, and the search simply calls suppliers.
// This is called "failing open".
func (r *RedisOfferCache) Get(ctx context.Context, key string) ([]domain.Offer, bool) {
	raw, err := r.rdb.Get(ctx, r.prefix+key).Bytes()
	if err != nil {
		if err != redis.Nil { // redis.Nil just means "no such key": a normal miss
			slog.Warn("redis get failed, treating as miss", "err", err)
		}
		return nil, false
	}
	var offers []domain.Offer
	if err := json.Unmarshal(raw, &offers); err != nil {
		slog.Warn("corrupt cache entry, treating as miss", "key", key, "err", err)
		return nil, false
	}
	return offers, true
}

// Set implements OfferCache. Errors are logged, not returned (see Get).
func (r *RedisOfferCache) Set(ctx context.Context, key string, offers []domain.Offer, ttl time.Duration) {
	raw, err := json.Marshal(offers)
	if err != nil {
		slog.Warn("could not encode offers for cache", "err", err)
		return
	}
	if err := r.rdb.Set(ctx, r.prefix+key, raw, ttl).Err(); err != nil {
		slog.Warn("redis set failed", "err", err)
	}
}

// Close releases the connection pool.
func (r *RedisOfferCache) Close() error { return r.rdb.Close() }
