# ✈️ Flight Search Aggregator

[![CI](https://github.com/razi-king/flight-search-aggregator/actions/workflows/ci.yml/badge.svg)](https://github.com/razi-king/flight-search-aggregator/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/Go-1.23-00ADD8?logo=go)
![Redis](https://img.shields.io/badge/Redis-cache-DC382D?logo=redis)

A Go service that asks several airline suppliers for flights **at the same time**, merges their answers, removes duplicates, keeps the cheapest fare per flight and returns the best results. Slow or broken suppliers never slow down or break the whole search.

This is the core problem of every OTA (MakeMyTrip, Skyscanner, Kayak), built at production quality.

## What it shows

| Area | How |
|---|---|
| **Option stream** | Server-Sent Events: each supplier's options reach the browser the moment it answers, with **incremental de-duplication** (a cheaper copy of a flight replaces the row in place) |
| **Return & multi-city** | Legs searched one-way **in parallel**, then the k cheapest *connecting* itineraries found with a **best-first min-heap** instead of building all n^L combinations (verified against brute force on 200 random cases) |
| **Revalidation** | `POST /revalidate` re-prices options before booking. **Capability-scoped**: suppliers with a reprice API use it, others fall back to a fresh search (shared via singleflight). Reports confirmed / price_changed / sold_out |
| **Concurrency** | Fan-out/fan-in with goroutines, buffered channels, `WaitGroup` and per-supplier `context.WithTimeout` |
| **Resilience** | Circuit breaker per supplier (closed → open → half-open), panic-safe goroutines, partial results with a per-supplier status report |
| **Load shedding** | Generic **singleflight**: 100 identical concurrent searches cause 1 supplier fan-out |
| **Caching** | Redis (shared, survives restarts) or an in-memory **LRU** (hash map + doubly linked list, O(1)), chosen at start-up |
| **DSA** | O(n) hash-map dedupe vs O(n²), **top-K with a heap** O(n log k), token bucket, FNV hashing |
| **API hygiene** | Validation with all field errors at once, per-IP **token-bucket rate limiting** (429 + `Retry-After`), request IDs, JSON logs, CORS, graceful shutdown |
| **Design** | SOLID: small interfaces (`Supplier`, `OfferCache`, `Fanout`, `Searcher`), decorators, dependency injection in one composition root |

## Option stream

A normal search answers once, after the **slowest** supplier. The stream answers after the **fastest**, then keeps adding:

```
GET /api/v1/search/stream?from=BOM&to=DEL&date=2026-12-20

event: options        ← t≈ 90 ms  BudgetWings: 8 options
data: {"supplier":{"name":"BudgetWings","status":"ok",...},"options":[...]}

event: options        ← t≈310 ms  SkyJet: only flights that are NEW or CHEAPER than shown
data: {...}

event: options        ← t≈1200 ms AirNova timed out: status only
data: {"supplier":{"name":"AirNova","status":"timeout"},"options":[]}

event: done           ← totals and the per-supplier report
data: {"total":17,"cached":false,"suppliers":[...],"tookMs":1204}
```

- **Why SSE, not WebSocket:** data flows one way; SSE is plain HTTP, works through proxies, and the browser's `EventSource` reconnects on its own.
- **Incremental de-dup:** a map `flightKey → cheapest price sent` decides per offer, in O(1), whether the client needs it.
- **Flushing through middleware:** the logging wrapper implements `Unwrap()`, so `http.ResponseController.Flush` reaches the real connection.
- **Client leaves mid-stream:** the request context is cancelled, suppliers stop, and the buffered fan-out channel lets every goroutine exit (no leaks; tested).
- The merged result is cached, so the next search or stream for the same query is instant.

## Revalidation (price check before booking)

Every option carries an `optionId` (a hash of the supplier's id **and** the search, so 1 adult and 3 adults get different ids). Options shown to users are kept for 15 minutes.

```bash
curl -X POST localhost:8080/api/v1/revalidate -d '{"optionIds":["5d839d5631d58fb1","f0d3ea49b65922e7"]}'
```

| Status | Meaning |
|---|---|
| `confirmed` | Same price, bookable |
| `price_changed` | Bookable at `newPricePaise`; `diffPaise` says by how much. The new price is stored, so a second check confirms it |
| `sold_out` | No longer bookable |
| `expired` | Option no longer remembered; search again |
| `unavailable` | Supplier did not answer; retry |

All options in a request (e.g. every segment of a trip) are checked **in parallel**. `method` says whether the supplier's own **reprice** API was used or the **research** fallback. In the demo, SkyJet and AirNova can reprice and BudgetWings cannot. Repriced fares move in 2-minute windows (some up 3–10 %, some down 2–5 %, a few sell out), so price changes show up in the demo.

## Return and multi-city

```
GET /api/v1/search/trip?legs=BOM-DEL-2026-12-20,DEL-BOM-2026-12-27&limit=10      return
GET /api/v1/search/trip?legs=BOM-DXB-2026-12-20,DXB-MCT-2026-12-20,MCT-BOM-2026-12-27   multi-city (≤ 6 legs)
```

1. **Parallel legs.** Each leg is a normal one-way search, so it gets the cache and singleflight too. Total time ≈ the slowest leg.
2. **K cheapest connecting combinations.** Each leg's options are sorted by price. `[0,0,…]` is the cheapest combination; the next one is always one step away in one leg. So a min-heap pops the cheapest, keeps it if every leg departs ≥ 90 minutes after the previous one lands (`MIN_CONNECTION`), and pushes its neighbours (a set prevents duplicates). Results come out in price order, and it stops after k. Cost O(P · L · log P) for P pops, against O(n^L log n^L) to build and sort everything (60³ = 216,000 for three legs).
3. Each itinerary returns its `optionIds`, ready for `/revalidate`.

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
curl -N "localhost:8080/api/v1/search/stream?from=BOM&to=DEL&date=2026-12-20"   # option stream
curl "localhost:8080/api/v1/search/trip?legs=BOM-DEL-2026-12-20,DEL-BOM-2026-12-27"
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
| `OPTION_TTL` | 15m | how long a shown option can be revalidated |
| `OPTION_STORE_SIZE` | 50000 | max options remembered |
| `MIN_CONNECTION` | 90m | shortest layover between trip legs |

## Project layout

```
cmd/api/            composition root: wires everything, graceful shutdown
internal/domain/    SearchQuery (validated), Offer, airports — no dependencies
internal/supplier/  Supplier interface + deterministic mock airlines
internal/resilience circuit breaker + ProtectedSupplier decorator
internal/search/    aggregator (fan-out + stream), service (cache + singleflight), stream (live de-dup),
                    trip (parallel legs + heap combinations), revalidate, merge (DSA)
internal/options/   option store: optionId → offer + the search it was priced for
internal/cache/     OfferCache interface, generic LRU, Redis implementation
internal/ratelimit/ token bucket per client
internal/httpapi/   handlers, SSE stream, middleware, JSON helpers, embedded demo page
internal/config/    env-var config
loadtest/k6.js      load test
```

The suppliers are mocks with realistic latency, failure rates and price markups. Schedules are generated from a hash of route + date, so the same search always returns the same flights. To plug in a real airline, implement the two-method `Supplier` interface. Nothing else changes. If it has a revalidation API, also implement `Repricer`; otherwise revalidation falls back to a fresh search automatically.

**Single-instance note:** the option store is in memory. With several instances behind a load balancer, move it to Redis (the `options.Store` interface is already there) or use sticky sessions.

---
Built by **Razi King** · Go backend engineer in travel tech
