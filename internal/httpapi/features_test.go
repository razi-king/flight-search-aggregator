package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/search"
)

// streamingSearcher implements Search AND Stream, so the router registers
// the stream endpoint; it emits two option events and a done event.
type streamingSearcher struct{ fakeSearcher }

func (s *streamingSearcher) Stream(_ context.Context, q domain.SearchQuery, _ search.Options, sink search.StreamSink) error {
	_ = sink.Options(search.OptionsEvent{Supplier: search.SupplierReport{Name: "fast", Status: search.StatusOK}, Options: []domain.Offer{{FlightNumber: "6E-1"}}})
	_ = sink.Options(search.OptionsEvent{Supplier: search.SupplierReport{Name: "slow", Status: search.StatusTimeout}, Options: []domain.Offer{}})
	return sink.Done(search.DoneEvent{Query: search.QueryEcho{From: q.From}, Total: 1})
}

func TestStreamEndpointWritesServerSentEvents(t *testing.T) {
	// Through the real middleware chain, to prove flushing works through the wrappers.
	h := Chain(NewServer(&streamingSearcher{}, nil, &search.Stats{}, fixedNow).Routes(), WithRequestID, WithRecover, WithLogging)
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/search/stream?from=BOM&to=DEL&date=2026-12-20")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q, want text/event-stream", ct)
	}
	var events []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if name, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			events = append(events, name)
		}
	}
	if got := strings.Join(events, ","); got != "options,options,done" {
		t.Fatalf("events %q, want options,options,done", got)
	}
}

func TestStreamEndpointValidatesBeforeStreaming(t *testing.T) {
	h := NewServer(&streamingSearcher{}, nil, &search.Stats{}, fixedNow).Routes()
	rec := do(t, h, "/api/v1/search/stream?from=BOM&to=BOM&date=2026-12-20")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400 JSON before any event is sent", rec.Code)
	}
}

func TestStreamNotRegisteredWithoutCapability(t *testing.T) {
	h := NewServer(&fakeSearcher{}, nil, &search.Stats{}, fixedNow).Routes()
	if rec := do(t, h, "/api/v1/search/stream?from=BOM&to=DEL&date=2026-12-20"); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 when the searcher cannot stream", rec.Code)
	}
}

// fakeTrips records the legs the handler parsed.
type fakeTrips struct {
	legs []domain.SearchQuery
	opt  search.TripOptions
}

func (f *fakeTrips) SearchTrip(_ context.Context, legs []domain.SearchQuery, opt search.TripOptions) search.TripResponse {
	f.legs, f.opt = legs, opt
	return search.TripResponse{Itineraries: []search.Itinerary{}}
}

func TestTripEndpoint(t *testing.T) {
	ft := &fakeTrips{}
	h := NewServer(&fakeSearcher{}, nil, &search.Stats{}, fixedNow).WithTrips(ft, 90*time.Minute).Routes()

	rec := do(t, h, "/api/v1/search/trip?legs=bom-DEL-2026-12-20,DEL-BOM-2026-12-27&adults=2&maxStops=0&limit=5")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(ft.legs) != 2 || ft.legs[0].From != "BOM" || ft.legs[1].Date.Day() != 27 || ft.legs[1].Adults != 2 ||
		ft.opt.Limit != 5 || ft.opt.MaxStops != 0 || ft.opt.MinConnection != 90*time.Minute {
		t.Fatalf("parsed wrongly: %+v %+v", ft.legs, ft.opt)
	}

	for _, bad := range []string{"", "BOM-DEL", "BOM-DEL-2026-12-20", "BOM-DEL-2026-12-27,DEL-BOM-2026-12-20"} {
		if rec := do(t, h, "/api/v1/search/trip?legs="+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("legs=%q: status %d, want 400", bad, rec.Code)
		}
	}
}

// fakeReval echoes the ids it was asked to check.
type fakeReval struct{ got []string }

func (f *fakeReval) Revalidate(_ context.Context, ids []string) search.RevalidateResponse {
	f.got = ids
	return search.RevalidateResponse{Results: []search.RevalidateResult{}, Bookable: true}
}

func TestRevalidateEndpoint(t *testing.T) {
	fr := &fakeReval{}
	h := NewServer(&fakeSearcher{}, nil, &search.Stats{}, fixedNow).WithRevalidator(fr).Routes()
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/revalidate", strings.NewReader(body)))
		return rec
	}

	rec := post(`{"optionIds": ["a", " b ", "a", ""]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if strings.Join(fr.got, ",") != "a,b" {
		t.Fatalf("ids %v, want trimmed and de-duplicated [a b]", fr.got)
	}
	var body search.RevalidateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.Bookable {
		t.Fatalf("body %s (%v)", rec.Body, err)
	}

	many := `{"optionIds":["1","2","3","4","5","6","7","8","9","10","11"]}`
	for name, b := range map[string]string{"not json": "nope", "typo field": `{"optionId":["a"]}`, "empty": `{"optionIds":[]}`, "too many": many} {
		if rec := post(b); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}
