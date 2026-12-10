package search

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/cache"
	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/options"
)

// Options are per-request choices that do NOT change which flights exist,
// only how we present them. They are applied AFTER the cache, so one cached
// fan-out serves every sort order, filter and page size.
type Options struct {
	Sort     SortBy
	MaxStops int // -1 = any
	Limit    int // 0 = all
}

// Response is what the HTTP layer sends to the client.
type Response struct {
	Query     QueryEcho        `json:"query"`
	Offers    []domain.Offer   `json:"offers"`
	Total     int              `json:"total"`     // offers after filtering, before limiting
	Cached    bool             `json:"cached"`    // served from cache?
	Shared    bool             `json:"shared"`    // merged with an identical in-flight search?
	Suppliers []SupplierReport `json:"suppliers"` // empty when served from cache
	TookMs    int64            `json:"tookMs"`
}

// QueryEcho repeats the normalised query back to the client.
type QueryEcho struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Date   string `json:"date"`
	Adults int    `json:"adults"`
	Cabin  string `json:"cabin"`
}

// Fanout is the one thing the service needs from the aggregator.
// Depending on this tiny interface instead of *Aggregator lets tests plug in a
// fake fan-out and count how often it ran (Dependency Inversion).
type Fanout interface {
	Search(ctx context.Context, q domain.SearchQuery) Result
}

// Stats are simple counters exposed on /metrics. atomic.Int64 lets many
// goroutines increment them at once without a mutex.
type Stats struct {
	Searches     atomic.Int64
	CacheHits    atomic.Int64
	CacheMisses  atomic.Int64
	SharedFlight atomic.Int64
	Fanouts      atomic.Int64
}

// Service = cache + singleflight + fan-out + presentation (sort/filter/limit).
//
// SINGLE RESPONSIBILITY: the Aggregator only talks to suppliers. The Service
// only decides WHEN to talk to them (cache, merging) and HOW to present the
// result. The HTTP handler only speaks HTTP. Each can be tested alone.
type Service struct {
	fanout      Fanout
	cache       cache.OfferCache
	ttl         time.Duration
	fanoutLimit time.Duration // hard cap for one shared fan-out
	group       SingleFlight[Result]
	options     options.Store // optional: remembers shown options for revalidation
	Stats       Stats
}

// NewService wires the service.
func NewService(f Fanout, c cache.OfferCache, ttl, fanoutLimit time.Duration) *Service {
	return &Service{fanout: f, cache: c, ttl: ttl, fanoutLimit: fanoutLimit}
}

// WithOptionStore makes the service remember every option it shows, so the
// client can revalidate one later by its OptionID. Returns s for chaining.
func (s *Service) WithOptionStore(st options.Store) *Service {
	s.options = st
	return s
}

// stamp gives every offer its OptionID for query q. It builds a NEW slice:
// the input may be shared with other goroutines.
func stamp(q domain.SearchQuery, offers []domain.Offer) []domain.Offer {
	out := make([]domain.Offer, len(offers))
	for i, o := range offers {
		out[i] = o.WithOptionID(q)
	}
	return out
}

// remember stores shown options (no-op without a store).
func (s *Service) remember(q domain.SearchQuery, offers []domain.Offer) {
	if s.options != nil {
		s.options.Put(q, offers)
	}
}

// echo repeats the normalised query back to the client.
func echo(q domain.SearchQuery) QueryEcho {
	return QueryEcho{From: q.From, To: q.To, Date: q.Date.Format("2006-01-02"), Adults: q.Adults, Cabin: string(q.Cabin)}
}

// Search returns presented results for q, using the cache when it can.
func (s *Service) Search(ctx context.Context, q domain.SearchQuery, opt Options) Response {
	start := time.Now()
	s.Stats.Searches.Add(1)
	key := q.Key()

	var (
		offers    []domain.Offer
		suppliers []SupplierReport
		cached    bool
		shared    bool
	)

	// 1. CACHE: the fastest possible answer.
	if hit, ok := s.cache.Get(ctx, key); ok {
		s.Stats.CacheHits.Add(1)
		offers, cached = hit, true
	} else {
		s.Stats.CacheMisses.Add(1)

		// 2. SINGLEFLIGHT: merge with an identical search already running.
		res, _, wasShared := s.group.Do(key, func() (Result, error) {
			s.Stats.Fanouts.Add(1)
			// IMPORTANT: the shared work must not die if the FIRST caller leaves.
			// context.WithoutCancel keeps values but drops cancellation; we then
			// add our own hard limit so the work still cannot run forever.
			workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.fanoutLimit)
			defer cancel()
			r := s.fanout.Search(workCtx, q)
			r.Offers = stamp(q, r.Offers)
			// 3. Cache only useful results (see Result.AnyOK).
			if r.AnyOK() {
				s.cache.Set(workCtx, key, r.Offers, s.ttl)
			}
			return r, nil
		})
		if wasShared {
			s.Stats.SharedFlight.Add(1)
		}
		offers, suppliers, shared = res.Offers, res.Suppliers, wasShared
	}
	// Remember what we are about to show (also on cache hits: refreshes expiry).
	s.remember(q, offers)

	// 4. PRESENTATION. We COPY first: `offers` may be the very slice stored in
	// the in-memory cache or shared with other callers, and FilterMaxStops
	// filters in place. Without the copy, one user's "non-stop only" filter
	// would silently delete flights from everyone else's cached results.
	view := append([]domain.Offer(nil), offers...)
	view = FilterMaxStops(view, opt.MaxStops)
	total := len(view)
	view = TopK(view, opt.Limit, Less(opt.Sort))
	if view == nil {
		view = []domain.Offer{} // JSON [] instead of null: kinder to clients
	}

	return Response{
		Query:     echo(q),
		Offers:    view,
		Total:     total,
		Cached:    cached,
		Shared:    shared,
		Suppliers: suppliers,
		TookMs:    time.Since(start).Milliseconds(),
	}
}
