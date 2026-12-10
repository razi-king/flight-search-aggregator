package domain

import (
	"errors"
	"fmt"
	"time"
)

// A TRIP is several one-way legs booked together:
//
//	return       BOM→DEL on the 20th, DEL→BOM on the 27th   (2 legs)
//	multi-city   BOM→DXB, DXB→IST, IST→BOM                  (up to 6 legs)
//
// Suppliers often only search ONE-WAY, so a trip is searched as its legs in
// parallel and the legs are then combined (see search/trip.go).

// MaxLegs keeps one trip request from fanning out without bound.
const MaxLegs = 6

// LegInput is one leg as the user typed it, before validation.
type LegInput struct {
	From, To, Date string
}

// NewTrip validates every leg (same rules as a one-way search) plus the
// trip-level rules: 2..6 legs, and dates that never go backwards.
// Field errors are keyed "legs[0].date" etc., so a UI can point at the leg.
func NewTrip(legs []LegInput, adults int, cabin string, now time.Time) ([]SearchQuery, error) {
	fields := map[string]string{}
	if len(legs) < 2 || len(legs) > MaxLegs {
		fields["legs"] = fmt.Sprintf("a trip needs 2 to %d legs; use the one-way search for a single flight", MaxLegs)
		return nil, &ValidationError{Fields: fields}
	}

	out := make([]SearchQuery, 0, len(legs))
	for i, l := range legs {
		q, err := NewSearchQuery(l.From, l.To, l.Date, adults, cabin, now)
		var verr *ValidationError
		if errors.As(err, &verr) {
			for k, v := range verr.Fields {
				if k == "adults" || k == "cabin" {
					fields[k] = v // trip-wide, report once
				} else {
					fields[fmt.Sprintf("legs[%d].%s", i, k)] = v
				}
			}
			continue
		}
		if len(out) > 0 && q.Date.Before(out[len(out)-1].Date) {
			fields[fmt.Sprintf("legs[%d].date", i)] = "each leg must be on or after the previous leg's date"
		}
		out = append(out, q)
	}
	if len(fields) > 0 {
		return nil, &ValidationError{Fields: fields}
	}
	return out, nil
}
