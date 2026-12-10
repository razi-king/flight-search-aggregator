// Command api runs the Flight Search Aggregator HTTP server.
//
// main.go is the "composition root": the ONE place that creates the concrete
// pieces (suppliers, breakers, cache, limiter) and plugs them together. Every
// other package only knows interfaces. To add a supplier or switch cache, you
// change this file and nothing else.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/cache"
	"github.com/razi-king/flight-search-aggregator/internal/config"
	"github.com/razi-king/flight-search-aggregator/internal/httpapi"
	"github.com/razi-king/flight-search-aggregator/internal/options"
	"github.com/razi-king/flight-search-aggregator/internal/ratelimit"
	"github.com/razi-king/flight-search-aggregator/internal/resilience"
	"github.com/razi-king/flight-search-aggregator/internal/safego"
	"github.com/razi-king/flight-search-aggregator/internal/search"
	"github.com/razi-king/flight-search-aggregator/internal/supplier"
)

func main() {
	// JSON logs: one object per line, easy for log tools to search.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("server stopped with error", "err", err)
		os.Exit(1)
	}
}

// run builds everything and serves until Ctrl+C / SIGTERM. Returning an error
// (instead of calling os.Exit deep inside) keeps deferred cleanup working.
func run() error {
	cfg := config.Load()

	// ctx is cancelled when the process receives Ctrl+C (SIGINT) or SIGTERM
	// (what Docker/Render send when stopping a container).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1. Suppliers, each wrapped in its own circuit breaker (decorator).
	var suppliers []supplier.Supplier
	var protected []*resilience.ProtectedSupplier
	for _, p := range supplier.DefaultProfiles() {
		ps := resilience.Protect(supplier.NewMock(p), resilience.NewBreaker(cfg.BreakerFailures, cfg.BreakerCoolDown, nil))
		protected = append(protected, ps)
		suppliers = append(suppliers, ps) // a *ProtectedSupplier IS a supplier.Supplier
	}

	// 2. Cache: Redis if configured, otherwise the in-memory LRU.
	var offerCache cache.OfferCache = cache.NewMemoryOfferCache(cfg.CacheSize)
	if cfg.RedisURL != "" {
		rc, err := cache.NewRedisOfferCache(cfg.RedisURL)
		if err != nil {
			return err
		}
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := rc.Ping(pingCtx); err != nil {
			return errors.New("cannot reach Redis at REDIS_URL: " + err.Error())
		}
		defer rc.Close()
		offerCache = rc
		slog.Info("using Redis cache")
	} else {
		slog.Info("REDIS_URL not set, using in-memory LRU cache", "capacity", cfg.CacheSize)
	}

	// 3. The search pipeline.
	agg := search.NewAggregator(suppliers, cfg.SupplierTimeout)
	// Options shown to users are remembered for 15 minutes so they can be
	// revalidated (re-priced) by id before booking.
	optionStore := options.NewMemory(cfg.OptionTTL, cfg.OptionStoreSize, nil)
	svc := search.NewService(agg, offerCache, cfg.CacheTTL, cfg.FanoutLimit).WithOptionStore(optionStore)

	// 4. Rate limiter + a background janitor that forgets idle clients.
	limiter := ratelimit.New(cfg.RatePerMinute, cfg.RateBurst, nil)
	safego.Go("ratelimit-cleanup", func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				limiter.Cleanup(10 * time.Minute)
			}
		}
	}, nil)

	// 5. HTTP: the status endpoint reads each breaker's state through a closure.
	statuses := func() []httpapi.SupplierStatus {
		out := make([]httpapi.SupplierStatus, 0, len(protected))
		for _, p := range protected {
			out = append(out, httpapi.SupplierStatus{Name: p.Name(), Circuit: p.Breaker().State().String()})
		}
		return out
	}
	reval := search.NewRevalidator(suppliers, optionStore, cfg.SupplierTimeout)
	api := httpapi.NewServer(svc, statuses, &svc.Stats, nil).
		WithRevalidator(reval).
		WithTrips(svc, cfg.MinConnection)
	handler := httpapi.Chain(api.Routes(httpapi.WithRateLimit(limiter)),
		httpapi.WithRequestID, httpapi.WithRecover, httpapi.WithLogging, httpapi.WithCORS(cfg.AllowedOrigins))

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second, // protects against slow-header ("slowloris") attacks
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// 6. Serve in the background; wait for a shutdown signal or a server error.
	errCh := make(chan error, 1)
	safego.Go("http-server", func() {
		slog.Info("listening", "port", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}, nil)

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	// 7. GRACEFUL SHUTDOWN: stop accepting new connections, let in-flight
	// searches finish (up to 10 s), then exit. Users mid-search get answers.
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
