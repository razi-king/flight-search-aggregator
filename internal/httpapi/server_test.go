package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/ratelimit"
	"github.com/razi-king/flight-search-aggregator/internal/search"
)

// fakeSearcher records the query the handler built, so we can check parsing
// without running a real search (the handler only depends on the Searcher interface).
type fakeSearcher struct {
	gotQ   domain.SearchQuery
	gotOpt search.Options
}

func (f *fakeSearcher) Search(_ context.Context, q domain.SearchQuery, opt search.Options) search.Response {
	f.gotQ, f.gotOpt = q, opt
	return search.Response{Offers: []domain.Offer{}}
}

var fixedNow = func() time.Time { return time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC) }

// do sends one request through the router and returns the recorder (DRY helper).
func do(t *testing.T, h http.Handler, url string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	return rec
}

func TestSearchParsesParameters(t *testing.T) {
	fs := &fakeSearcher{}
	h := NewServer(fs, nil, &search.Stats{}, fixedNow).Routes()
	rec := do(t, h, "/api/v1/search?from=bom&to=DEL&date=2026-12-20&adults=2&sort=duration&maxStops=0&limit=5")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if fs.gotQ.From != "BOM" || fs.gotQ.Adults != 2 || fs.gotOpt.Sort != search.SortDuration ||
		fs.gotOpt.MaxStops != 0 || fs.gotOpt.Limit != 5 {
		t.Fatalf("parsed wrongly: %+v %+v", fs.gotQ, fs.gotOpt)
	}
}

func TestSearchValidationErrors(t *testing.T) {
	h := NewServer(&fakeSearcher{}, nil, &search.Stats{}, fixedNow).Routes()
	rec := do(t, h, "/api/v1/search?from=BOM&to=BOM&date=2026-12-20&adults=x&sort=cheap&limit=500")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	var body ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	// ALL problems are reported at once, so a form can highlight every bad field.
	for _, f := range []string{"to", "adults", "sort", "limit"} {
		if body.Fields[f] == "" {
			t.Errorf("missing field error for %q: %+v", f, body.Fields)
		}
	}
}

func TestRateLimitReturns429(t *testing.T) {
	lim := ratelimit.New(60, 1, nil) // burst of 1
	h := NewServer(&fakeSearcher{}, nil, &search.Stats{}, fixedNow).Routes(WithRateLimit(lim))
	url := "/api/v1/search?from=BOM&to=DEL&date=2026-12-20"
	if rec := do(t, h, url); rec.Code != http.StatusOK {
		t.Fatalf("first request: %d", rec.Code)
	}
	rec := do(t, h, url)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("second request: %d, Retry-After=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// Health checks are NOT rate limited.
	if rec := do(t, h, "/healthz"); rec.Code != http.StatusOK {
		t.Fatal("healthz must never be rate limited")
	}
}

func TestRecoverTurnsPanicInto500(t *testing.T) {
	h := WithRecover(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("bug") }))
	if rec := do(t, h, "/"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}

// The front page links to searches 30 days ahead, so they are never in the past.
func TestHomeLinksToFutureDate(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	s := NewServer(nil, nil, nil, func() time.Time { return now })
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "date=2027-01-03") {
		t.Fatalf("code %d, body missing future date", rec.Code)
	}
	// other unknown paths still 404
	rec = httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/nope", nil))
	if rec.Code != 404 {
		t.Fatalf("unknown path: %d", rec.Code)
	}
}
