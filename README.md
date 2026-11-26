# ✈️ Flight Search Aggregator

[![CI](https://github.com/razi-king/flight-search-aggregator/actions/workflows/ci.yml/badge.svg)](https://github.com/razi-king/flight-search-aggregator/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go)
![Redis](https://img.shields.io/badge/Redis-cache-DC382D?logo=redis)

A Go service that asks several airline suppliers for flights **at the same time**, merges their answers, removes duplicates, keeps the cheapest fare per flight and returns the best results. Slow or broken suppliers never slow down or break the whole search.

This is the core problem of every OTA (MakeMyTrip, Skyscanner, Kayak), built at production quality.

## What it shows

| Area | How |
|---|---|
| **Concurrency** | Fan-out/fan-in with goroutines, buffered channels, `WaitGroup` and per-supplier `context.WithTimeout` |
| **Resilience** | Circuit breaker per supplier (closed → open → half-open), panic-safe goroutines, partial results with a per-supplier status report |
| **Load shedding** | Generic **singleflight**: 100 identical concurrent searches cause 1 supplier fan-out |
| **Caching** | Redis (shared, survives restarts) or an in-memory **LRU** (hash map + doubly linked list, O(1)), chosen at start-up |
| **DSA** | O(n) hash-map dedupe vs O(n²), **top-K with a heap** O(n log k), token bucket, FNV hashing |
| **API hygiene** | Validation with all field errors at once, per-IP **token-bucket rate limiting** (429 + `Retry-After`), request IDs, JSON logs, CORS, graceful shutdown |
| **Design** | SOLID: small interfaces (`Supplier`, `OfferCache`, `Fanout`, `Searcher`), decorators, dependency injection in one composition root |

## Benchmarks (`make bench`)

| Operation | Input | Fast version | Naive version | Speed-up |
|---|---|---|---|---|
| Dedupe (hash map vs nested loop) | 6,000 offers | 1.7 ms | 6.8 s | ~4,000× |
| Top 20 (heap vs full sort) | 100,000 offers | 1.9 ms, 8 KB | 153 ms, 19 MB | ~80× |

## Architecture

```
client ──► middleware (request id → recover → log → CORS → rate limit)
             │
             ▼
        HTTP handler  ── validates → domain.SearchQuery
             │
             ▼
        search.Service ── cache hit? ──► return
             │ miss
             ▼
        singleflight ── same search already running? ──► wait for it
             │ first caller
             ▼
        Aggregator ──┬─► [breaker] SkyJet      ─┐
                     ├─► [breaker] AirNova     ─┼─► channel ─► dedupe ─► cache
                     └─► [breaker] BudgetWings ─┘
             │
             ▼
        filter stops → top-K by price/duration/departure → JSON
```

## Run it

```bash
make run                       # in-memory cache, :8080
make up                        # API + Redis with Docker Compose
make race                      # tests with the race detector
```

```bash
curl "localhost:8080/api/v1/search?from=BOM&to=DEL&date=2026-12-20&sort=price&maxStops=0&limit=5"
curl localhost:8080/api/v1/airports
curl localhost:8080/api/v1/suppliers   # circuit breaker states
curl localhost:8080/metrics            # cache hit rate, supplier calls saved
```

### Query parameters

| Param | Default | Notes |
|---|---|---|
| `from`, `to` | — | IATA code, e.g. `BOM`, `DEL` (see `/api/v1/airports`) |
| `date` | — | `YYYY-MM-DD`, today up to 12 months ahead |
| `adults` | 1 | 1–9 |
| `cabin` | economy | `economy`, `premium_economy`, `business` |
| `sort` | price | `price`, `duration`, `departure` |
| `maxStops` | any | `0` = non-stop only |
| `limit` | 20 | 0–100 (`0` = all) |

### Configuration (environment variables)

| Var | Default | |
|---|---|---|
| `PORT` | 8080 | |
| `REDIS_URL` | *(empty → in-memory LRU)* | e.g. `redis://localhost:6379/0` |
| `CACHE_TTL` | 60s | |
| `CACHE_SIZE` | 1000 | LRU entries |
| `SUPPLIER_TIMEOUT` | 1200ms | per supplier |
| `FANOUT_LIMIT` | 3s | whole search |
| `BREAKER_FAILURES` / `BREAKER_COOLDOWN` | 3 / 20s | |
| `RATE_PER_MINUTE` / `RATE_BURST` | 60 / 10 | per client IP |
| `ALLOWED_ORIGINS` | `*` | comma-separated |

## Project layout

```
cmd/api/            composition root: wires everything, graceful shutdown
internal/domain/    SearchQuery (validated), Offer, airports — no dependencies
internal/supplier/  Supplier interface + deterministic mock airlines
internal/resilience circuit breaker + ProtectedSupplier decorator
internal/search/    aggregator (fan-out), service (cache + singleflight), merge (DSA)
internal/cache/     OfferCache interface, generic LRU, Redis implementation
internal/ratelimit/ token bucket per client
internal/httpapi/   handlers, middleware, JSON helpers
internal/config/    env-var config
loadtest/k6.js      load test
```

The suppliers are mocks with realistic latency, failure rates and price markups. Schedules are generated from a hash of route + date, so the same search always returns the same flights. To plug in a real airline, implement the two-method `Supplier` interface. Nothing else changes.

---
Built by **Razi King** · Go backend engineer in travel tech
