package domain

import (
	"errors"
	"testing"
	"time"
)

func TestNewTrip(t *testing.T) {
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)

	legs, err := NewTrip([]LegInput{{"bom", "DEL", "2026-12-20"}, {"DEL", "BOM", "2026-12-27"}}, 2, "", now)
	if err != nil || len(legs) != 2 || legs[0].From != "BOM" || legs[1].Adults != 2 {
		t.Fatalf("valid return trip: %+v, %v", legs, err)
	}

	cases := map[string]struct {
		legs  []LegInput
		field string
	}{
		"one leg":         {[]LegInput{{"BOM", "DEL", "2026-12-20"}}, "legs"},
		"seven legs":      {make([]LegInput, 7), "legs"},
		"dates backwards": {[]LegInput{{"BOM", "DEL", "2026-12-27"}, {"DEL", "BOM", "2026-12-20"}}, "legs[1].date"},
		"bad airport":     {[]LegInput{{"BOM", "DEL", "2026-12-20"}, {"DEL", "XXX", "2026-12-21"}}, "legs[1].to"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewTrip(tc.legs, 1, "economy", now)
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("want ValidationError, got %v", err)
			}
			if _, ok := verr.Fields[tc.field]; !ok {
				t.Fatalf("want error on %q, got %v", tc.field, verr.Fields)
			}
		})
	}
}
