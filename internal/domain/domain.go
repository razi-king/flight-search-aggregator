// Package domain holds the core business types of the flight search: what a
// traveller asks for (SearchQuery) and what a supplier offers back (Offer).
//
// WHY A SEPARATE PACKAGE?
// These types are shared by every other layer (suppliers, search, cache, HTTP).
// Keeping them in one small package with NO dependencies on the other layers
// means nothing here changes when we swap Redis for memory, or HTTP for gRPC.
// This is the "Dependency Inversion" idea from SOLID: high-level business types
// do not depend on low-level details; the details depend on them.
package domain

import (
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"
)

// Cabin is the class of travel. We use a named string type (not a plain string)
// so the compiler stops us from passing, say, an airport code where a cabin is
// expected. This is called "type safety".
type Cabin string

// The cabins we support. Declared as constants so a typo like "econmy" is a
// compile error instead of a silent bug.
const (
	CabinEconomy  Cabin = "economy"
	CabinPremium  Cabin = "premium"
	CabinBusiness Cabin = "business"
)

// validCabins is a SET implemented with a map whose values are empty structs.
// WHY A MAP? Checking "is this cabin allowed?" is a lookup. A map lookup is
// O(1) (constant time) while scanning a slice would be O(n). With 3 items the
// speed difference is tiny, but the habit matters, and the code reads clearly.
// WHY struct{}? An empty struct takes 0 bytes, so the map stores only the keys.
var validCabins = map[Cabin]struct{}{
	CabinEconomy:  {},
	CabinPremium:  {},
	CabinBusiness: {},
}

// SearchQuery is everything a traveller tells us when they search.
type SearchQuery struct {
	From   string    // origin airport, 3-letter IATA code, e.g. "BOM"
	To     string    // destination airport, e.g. "DEL"
	Date   time.Time // departure date (only the day matters, time is midnight UTC)
	Adults int       // number of passengers, 1 to 9
	Cabin  Cabin     // class of travel
}

// Key returns a short string that uniquely identifies this search.
//
// WHY? The cache and the singleflight group both need a key: two users asking
// for the SAME route, date, passengers and cabin should share one result.
// fmt.Sprintf builds the string, e.g. "BOM-DEL-2026-12-20-1-economy".
func (q SearchQuery) Key() string {
	return fmt.Sprintf("%s-%s-%s-%d-%s", q.From, q.To, q.Date.Format("2006-01-02"), q.Adults, q.Cabin)
}

// ValidationError collects every problem with a query at once, so the user can
// fix all of them in one go instead of one error per request.
type ValidationError struct {
	// Fields maps the field name ("from", "date"...) to a human message.
	Fields map[string]string
}

// Error makes ValidationError satisfy Go's built-in `error` interface.
// Any type with an `Error() string` method can be returned as an error.
func (e *ValidationError) Error() string {
	return "invalid search query"
}

// ErrInvalid is a "sentinel" error: a fixed value callers can compare against
// with errors.Is, without caring about the exact message.
var ErrInvalid = errors.New("invalid search query")

// Is lets errors.Is(err, ErrInvalid) return true for any *ValidationError.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalid }

// NewSearchQuery cleans up raw user input and validates it.
//
// WHY A CONSTRUCTOR INSTEAD OF BUILDING THE STRUCT DIRECTLY?
// It guarantees that every SearchQuery that exists in the program is valid.
// The rest of the code can then trust it and skip re-checking ("parse, don't
// validate"). `now` is passed in instead of calling time.Now() inside, so tests
// can pretend it is any day they like (this is called dependency injection).
func NewSearchQuery(from, to, date string, adults int, cabin string, now time.Time) (SearchQuery, error) {
	// Normalise: "bom " and "BOM" mean the same airport.
	from = strings.ToUpper(strings.TrimSpace(from))
	to = strings.ToUpper(strings.TrimSpace(to))
	c := Cabin(strings.ToLower(strings.TrimSpace(cabin)))
	if c == "" {
		c = CabinEconomy // sensible default so the parameter is optional
	}

	// We collect errors in a map instead of returning at the first one.
	fields := map[string]string{}

	// Airport checks use the Airports map (airports.go): O(1) lookups.
	if _, ok := Airports[from]; !ok {
		fields["from"] = "unknown origin airport; use a 3-letter IATA code such as BOM"
	}
	if _, ok := Airports[to]; !ok {
		fields["to"] = "unknown destination airport; use a 3-letter IATA code such as DEL"
	}
	if from == to && from != "" {
		fields["to"] = "destination must be different from origin"
	}

	// time.Parse needs a "reference layout". Go's layouts are written using the
	// special date 2006-01-02 15:04:05 instead of letters like YYYY-MM-DD.
	day, err := time.Parse("2006-01-02", strings.TrimSpace(date))
	today := now.UTC().Truncate(24 * time.Hour) // midnight today, UTC
	switch {
	case err != nil:
		fields["date"] = "date must look like 2026-12-20"
	case day.Before(today):
		fields["date"] = "date cannot be in the past"
	case day.After(today.AddDate(1, 0, 0)):
		fields["date"] = "date must be within the next 12 months"
	}

	if adults < 1 || adults > 9 {
		fields["adults"] = "adults must be between 1 and 9"
	}
	if _, ok := validCabins[c]; !ok {
		fields["cabin"] = "cabin must be economy, premium or business"
	}

	// len() on a map is O(1): Go keeps the count.
	if len(fields) > 0 {
		return SearchQuery{}, &ValidationError{Fields: fields}
	}
	return SearchQuery{From: from, To: to, Date: day, Adults: adults, Cabin: c}, nil
}

// Offer is one bookable flight returned by a supplier.
type Offer struct {
	ID           string    `json:"id"`           // supplier's own reference, needed to book later
	Supplier     string    `json:"supplier"`     // which supplier returned it
	Airline      string    `json:"airline"`      // marketing airline name
	FlightNumber string    `json:"flightNumber"` // e.g. "6E-2031"
	From         string    `json:"from"`
	To           string    `json:"to"`
	Departure    time.Time `json:"departure"`
	Arrival      time.Time `json:"arrival"`
	// DurationMins is the flight time in minutes. We keep ONE field for it
	// (not also a time.Duration) so there is a single source of truth that
	// survives being saved as JSON in Redis and read back (DRY).
	DurationMins int   `json:"durationMinutes"`
	Stops        int   `json:"stops"`
	Cabin        Cabin `json:"cabin"`
	// PricePaise stores money as an INTEGER number of paise (1 rupee = 100 paise).
	// WHY NOT A float64 OF RUPEES? Floats cannot represent most decimals exactly
	// (0.1 + 0.2 != 0.3), and money must never drift by a paisa. Integers are exact.
	PricePaise int64 `json:"pricePaise"`
	SeatsLeft  int   `json:"seatsLeft"`
	// OptionID is OUR id for "this offer, for this search" (see WithOptionID).
	// The client sends it back to revalidate the price before booking.
	OptionID string `json:"optionId,omitempty"`
}

// WithOptionID returns a copy of o stamped with a stable option id.
//
// WHY NOT JUST USE o.ID? The supplier's id names a flight, not a price: the
// same flight costs more for 3 adults than for 1, or in business. The option
// id hashes the supplier id TOGETHER WITH the search key, so each priced
// option is unique, and the same search always produces the same ids (so a
// cached result and a fresh one agree).
func (o Offer) WithOptionID(q SearchQuery) Offer {
	h := fnv.New64a()
	_, _ = h.Write([]byte(q.Key() + "|" + o.Supplier + "|" + o.ID))
	o.OptionID = fmt.Sprintf("%016x", h.Sum64())
	return o
}

// DedupeKey identifies the SAME physical flight across suppliers.
//
// Two suppliers selling "6E-2031 departing 06:10" are selling one plane seat
// map; we want to show it once. The key is airline flight number + departure
// minute + cabin. We deliberately do NOT include price or supplier.
func (o Offer) DedupeKey() string {
	return o.FlightNumber + "|" + o.Departure.UTC().Format("2006-01-02T15:04") + "|" + string(o.Cabin)
}
