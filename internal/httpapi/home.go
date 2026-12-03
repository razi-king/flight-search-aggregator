package httpapi

import (
	"fmt"
	"net/http"
)

// handleHome is a small front page for people who open the service in a
// browser (for example from the portfolio). The API itself is JSON only, so
// without this a visitor would land on a 404.
//
// The example links use a date 30 days from today (s.now), so they never
// point at a date in the past, which the search would reject.
func (s *Server) handleHome(w http.ResponseWriter, _ *http.Request) {
	date := s.now().AddDate(0, 0, 30).Format("2006-01-02")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, homeHTML, date, date, date)
}

const homeHTML = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Flight Search Aggregator · live demo</title>
<style>body{font:16px/1.6 system-ui,sans-serif;max-width:760px;margin:40px auto;padding:0 20px;background:#0b0d1a;color:#e8ecff}
code{font-family:ui-monospace,monospace;background:#151936;border-radius:6px;padding:2px 6px}a{color:#5ef0ff}h1{margin-bottom:0}p.s{color:#9aa3d0;margin-top:4px}li{margin:8px 0}</style>
<h1>Flight Search Aggregator</h1><p class="s">Go · fan-out to suppliers · circuit breakers · singleflight · LRU or Redis cache · top-K heap</p>
<p>One search asks every supplier in parallel, merges and de-duplicates the offers, and returns the cheapest. Try it (JSON):</p>
<ul>
<li><a href="/api/v1/search?from=BOM&to=DXB&date=%s&sort=price&limit=5">Cheapest 5: Mumbai → Dubai</a></li>
<li><a href="/api/v1/search?from=BOM&to=DEL&date=%s&sort=duration&maxStops=0&limit=5">Fastest nonstop: Mumbai → Delhi</a></li>
<li><a href="/api/v1/search?from=DEL&to=BLR&date=%s&sort=price&limit=5">Cheapest 5: Delhi → Bengaluru</a></li>
<li><a href="/api/v1/suppliers">Circuit breaker state of each supplier</a></li>
<li><a href="/metrics">Metrics: cache hit rate, supplier calls saved by singleflight</a></li>
<li><a href="/api/v1/airports">Airports</a></li>
</ul>
<p>Run the same search twice: the second answer comes from the cache. Code: <a href="https://github.com/razi-king/flight-search-aggregator">github.com/razi-king/flight-search-aggregator</a></p>`
