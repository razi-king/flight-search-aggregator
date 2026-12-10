package options

import (
	"testing"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// clock is a fake time source the test moves forward by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func opt(id string) domain.Offer { return domain.Offer{OptionID: id, PricePaise: 450000} }

func TestPutGetAndExpiry(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := NewMemory(15*time.Minute, 100, c.now)
	q := domain.SearchQuery{From: "BOM", To: "DEL"}

	s.Put(q, []domain.Offer{opt("a"), opt("b"), {OptionID: ""}})
	if s.Len() != 2 {
		t.Fatalf("stored %d options, want 2 (blank ids skipped)", s.Len())
	}
	e, ok := s.Get("a")
	if !ok || e.Query.From != "BOM" || e.Offer.PricePaise != 450000 {
		t.Fatalf("Get(a) = %+v, %v", e, ok)
	}

	c.t = c.t.Add(16 * time.Minute)
	if _, ok := s.Get("a"); ok {
		t.Fatal("expired option still returned")
	}
}

func TestPutRefreshesExpiry(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := NewMemory(10*time.Minute, 100, c.now)
	q := domain.SearchQuery{}
	s.Put(q, []domain.Offer{opt("a")})
	c.t = c.t.Add(8 * time.Minute)
	s.Put(q, []domain.Offer{opt("a")}) // shown again, e.g. from the search cache
	c.t = c.t.Add(8 * time.Minute)     // 16 min after first Put, 8 after the refresh
	if _, ok := s.Get("a"); !ok {
		t.Fatal("refreshed option expired too early")
	}
}

func TestCapacityIsBounded(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := NewMemory(time.Minute, 2, c.now)
	s.Put(domain.SearchQuery{}, []domain.Offer{opt("a"), opt("b"), opt("c")})
	if s.Len() != 2 {
		t.Fatalf("len %d, want cap 2", s.Len())
	}
	// After expiry, a sweep frees room for new options.
	c.t = c.t.Add(2 * time.Minute)
	s.Put(domain.SearchQuery{}, []domain.Offer{opt("d")})
	if _, ok := s.Get("d"); !ok {
		t.Fatal("new option rejected although old ones had expired")
	}
}
