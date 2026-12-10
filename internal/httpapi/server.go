package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/search"
)

// Searcher is what the handlers need from the search service.
// The HTTP layer depends on this interface, not on *search.Service, so a test
// can hand it a fake and check the HTTP behaviour alone (Dependency Inversion).
type Searcher interface {
	Search(ctx context.Context, q domain.SearchQuery, opt search.Options) search.Response
}

// Streamer is the optional "option stream" capability (see stream.go).
type Streamer interface {
	Stream(ctx context.Context, q domain.SearchQuery, opt search.Options, sink search.StreamSink) error
}

// SupplierStatus describes one supplier's circuit breaker for /api/v1/suppliers.
type SupplierStatus struct {
	Name    string `json:"name"`
	Circuit string `json:"circuit"` // closed | open | half-open
}

// StatusSource lists supplier statuses (implemented in main.go over the breakers).
type StatusSource func() []SupplierStatus

// Server holds the handlers' dependencies.
type Server struct {
	searcher Searcher
	statuses StatusSource
	stats    *search.Stats
	now      func() time.Time
	reval    Revalidator // optional; nil = endpoint not registered
	trips    TripSearcher
	minConn  time.Duration
}

// TripSearcher searches return and multi-city trips (see search/trip.go).
type TripSearcher interface {
	SearchTrip(ctx context.Context, legs []domain.SearchQuery, opt search.TripOptions) search.TripResponse
}

// WithTrips enables GET /api/v1/search/trip. minConn is the shortest allowed
// layover between legs. Returns s for chaining.
func (s *Server) WithTrips(ts TripSearcher, minConn time.Duration) *Server {
	s.trips, s.minConn = ts, minConn
	return s
}

// Revalidator re-prices options by id (see search/revalidate.go).
type Revalidator interface {
	Revalidate(ctx context.Context, optionIDs []string) search.RevalidateResponse
}

// WithRevalidator enables POST /api/v1/revalidate. Returns s for chaining.
func (s *Server) WithRevalidator(rv Revalidator) *Server {
	s.reval = rv
	return s
}

// NewServer wires the HTTP server.
func NewServer(s Searcher, statuses StatusSource, stats *search.Stats, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	return &Server{searcher: s, statuses: statuses, stats: stats, now: now}
}

// Routes returns the router. Go 1.22+ routing understands "METHOD /path".
// searchMW wraps ONLY the search endpoint (rate limiting should not block health checks).
func (s *Server) Routes(searchMW ...Middleware) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/search", Chain(http.HandlerFunc(s.handleSearch), searchMW...))
	// Optional capabilities: registered only when the searcher supports them,
	// so small test fakes that only implement Search keep working.
	if st, ok := s.searcher.(Streamer); ok {
		mux.Handle("GET /api/v1/search/stream", Chain(s.handleStream(st), searchMW...))
	}
	if s.trips != nil {
		mux.Handle("GET /api/v1/search/trip", Chain(http.HandlerFunc(s.handleTrip), searchMW...))
	}
	if s.reval != nil {
		mux.Handle("POST /api/v1/revalidate", Chain(http.HandlerFunc(s.handleRevalidate), searchMW...))
	}
	mux.HandleFunc("GET /api/v1/airports", s.handleAirports)
	mux.HandleFunc("GET /{$}", s.handleHome) // browser front page; {$} = exactly "/"
	mux.HandleFunc("GET /api/v1/suppliers", s.handleSuppliers)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return mux
}

// handleSearch: GET /api/v1/search?from=BOM&to=DEL&date=2026-12-20&adults=1&cabin=economy&sort=price&maxStops=0&limit=20
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	query, opt, fields := s.parseSearch(r)
	if len(fields) > 0 {
		writeError(w, http.StatusBadRequest, "validation_failed", "Please fix the highlighted parameters.", fields)
		return
	}
	writeJSON(w, http.StatusOK, s.searcher.Search(r.Context(), query, opt))
}

// parseSearch reads and validates the search parameters shared by the normal
// and the streaming endpoint (DRY). fields is non-empty when anything is wrong.
func (s *Server) parseSearch(r *http.Request) (domain.SearchQuery, search.Options, map[string]string) {
	q := r.URL.Query() // parses the ?key=value&... part into a map

	// Parse the numbers. intParam returns the default when absent, and records
	// a field error when present but not a number.
	fields := map[string]string{}
	adults := intParam(q.Get("adults"), 1, "adults", fields)
	maxStops := intParam(q.Get("maxStops"), -1, "maxStops", fields)
	limit := intParam(q.Get("limit"), 20, "limit", fields)
	if limit < 0 || limit > 100 {
		fields["limit"] = "limit must be between 0 and 100 (0 = all)"
	}

	sortBy := search.SortBy(q.Get("sort"))
	switch sortBy {
	case "", search.SortPrice, search.SortDuration, search.SortDeparture:
	default:
		fields["sort"] = "sort must be price, duration or departure"
	}

	query, err := domain.NewSearchQuery(q.Get("from"), q.Get("to"), q.Get("date"), adults, q.Get("cabin"), s.now())
	var verr *domain.ValidationError
	if errors.As(err, &verr) { // errors.As: "is err a *ValidationError? if so, give it to me"
		for k, v := range verr.Fields {
			fields[k] = v
		}
	}
	return query, search.Options{Sort: sortBy, MaxStops: maxStops, Limit: limit}, fields
}

// intParam parses an optional integer query parameter.
// DRY: three parameters share this instead of three copies of the same if/else.
func intParam(raw string, def int, name string, fields map[string]string) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		fields[name] = name + " must be a whole number"
		return def
	}
	return n
}

// handleAirports lists known airports, sorted by code, for a UI dropdown.
func (s *Server) handleAirports(w http.ResponseWriter, _ *http.Request) {
	list := make([]domain.Airport, 0, len(domain.Airports))
	for _, a := range domain.Airports {
		list = append(list, a)
	}
	// Maps have NO order in Go (iteration order is deliberately random), so we sort.
	sort.Slice(list, func(i, j int) bool { return list[i].Code < list[j].Code })
	writeJSON(w, http.StatusOK, map[string]any{"airports": list})
}

// handleSuppliers shows each supplier's circuit breaker state.
func (s *Server) handleSuppliers(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"suppliers": s.statuses()})
}

// handleMetrics exposes counters, including the cache hit rate.
func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	hits, misses := s.stats.CacheHits.Load(), s.stats.CacheMisses.Load()
	rate := 0.0
	if hits+misses > 0 {
		rate = float64(hits) / float64(hits+misses)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"searches":           s.stats.Searches.Load(),
		"cacheHits":          hits,
		"cacheMisses":        misses,
		"cacheHitRate":       rate,
		"fanouts":            s.stats.Fanouts.Load(),
		"sharedInFlight":     s.stats.SharedFlight.Load(),
		"supplierCallsSaved": hits + s.stats.SharedFlight.Load(),
	})
}
