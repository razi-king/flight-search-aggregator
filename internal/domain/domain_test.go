package domain

import (
	"errors"
	"testing"
	"time"
)

// A fixed "today" makes date checks deterministic, whatever day the tests run.
var today = time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)

func TestNewSearchQuery(t *testing.T) {
	// TABLE-DRIVEN TEST: each row is one scenario. Adding a case is one line,
	// and the checking code below is written once (DRY).
	tests := []struct {
		name                     string
		from, to, date, cabin    string
		adults                   int
		wantErrField             string // "" means we expect success
	}{
		{"valid, normalises case and spaces", " bom", "del ", "2026-12-20", "", 1, ""},
		{"same day is allowed", "BOM", "DEL", "2026-11-26", "economy", 2, ""},
		{"unknown origin", "XXX", "DEL", "2026-12-20", "", 1, "from"},
		{"same origin and destination", "BOM", "BOM", "2026-12-20", "", 1, "to"},
		{"bad date format", "BOM", "DEL", "20-12-2026", "", 1, "date"},
		{"date in the past", "BOM", "DEL", "2026-11-25", "", 1, "date"},
		{"date too far ahead", "BOM", "DEL", "2028-01-01", "", 1, "date"},
		{"too many adults", "BOM", "DEL", "2026-12-20", "", 10, "adults"},
		{"bad cabin", "BOM", "DEL", "2026-12-20", "first", 1, "cabin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q, err := NewSearchQuery(tt.from, tt.to, tt.date, tt.adults, tt.cabin, today)
			if tt.wantErrField == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if q.From != "BOM" || q.To != "DEL" || q.Cabin != CabinEconomy {
					t.Fatalf("not normalised: %+v", q)
				}
				return
			}
			var verr *ValidationError
			if !errors.As(err, &verr) || verr.Fields[tt.wantErrField] == "" {
				t.Fatalf("want error on %q, got %v", tt.wantErrField, err)
			}
			if !errors.Is(err, ErrInvalid) {
				t.Fatal("errors.Is(err, ErrInvalid) should be true")
			}
		})
	}
}

func TestKeyAndDedupeKey(t *testing.T) {
	q, _ := NewSearchQuery("BOM", "DEL", "2026-12-20", 1, "economy", today)
	if got := q.Key(); got != "BOM-DEL-2026-12-20-1-economy" {
		t.Fatalf("Key() = %q", got)
	}
	dep := time.Date(2026, 12, 20, 6, 10, 0, 0, time.UTC)
	a := Offer{FlightNumber: "6E-2031", Departure: dep, Cabin: CabinEconomy, Supplier: "A", PricePaise: 500000}
	b := Offer{FlightNumber: "6E-2031", Departure: dep, Cabin: CabinEconomy, Supplier: "B", PricePaise: 450000}
	if a.DedupeKey() != b.DedupeKey() {
		t.Fatal("same flight from two suppliers must share a dedupe key")
	}
}
