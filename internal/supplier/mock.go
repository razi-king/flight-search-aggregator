package supplier

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// ErrSupplierDown is what a mock supplier returns when it "fails".
var ErrSupplierDown = errors.New("supplier unavailable")

// Profile describes how a fake supplier behaves, so we can simulate the
// real world: some suppliers are fast and cheap, some slow, some flaky.
type Profile struct {
	Name        string
	MinLatency  time.Duration // fastest possible answer
	MaxLatency  time.Duration // slowest possible answer
	FailureRate float64       // 0.0 = never fails, 0.3 = fails 30% of calls
	MarkupPct   int           // price added on top of the base fare, in percent
	Coverage    float64       // share of the route's flights this supplier sells (0..1)
	// CanReprice: does this supplier offer a revalidation API? Suppliers
	// without one are revalidated by searching again (see Revalidate).
	CanReprice bool
}

// Mock is a fake supplier driven by a Profile.
type Mock struct {
	p Profile
	// rnd decides latency and failures. It is a function (not a *rand.Rand)
	// so tests can inject a fixed value and make the mock predictable.
	rnd func() float64
	// sleep waits for d or until ctx ends. Injectable so tests run instantly.
	sleep func(ctx context.Context, d time.Duration) error
	// now is the clock used for fare movement on Reprice. Injectable for tests.
	now func() time.Time
}

// NewMock builds a Mock with real randomness and real sleeping.
func NewMock(p Profile) *Mock {
	return &Mock{p: p, rnd: rand.Float64, sleep: sleepCtx, now: time.Now}
}

// Name implements Supplier.
func (m *Mock) Name() string { return m.p.Name }

// Search implements Supplier: wait a realistic time, maybe fail, then return
// offers built from the route's schedule.
func (m *Mock) Search(ctx context.Context, q domain.SearchQuery) ([]domain.Offer, error) {
	// Pick a latency somewhere between Min and Max.
	// rnd() is in [0,1); multiplying by the range and adding Min gives a value in [Min, Max).
	span := m.p.MaxLatency - m.p.MinLatency
	latency := m.p.MinLatency + time.Duration(m.rnd()*float64(span))

	// Wait, but give up early if the caller's context is cancelled. This is the
	// behaviour every real supplier client must have (see Supplier docs).
	if err := m.sleep(ctx, latency); err != nil {
		return nil, err
	}
	if m.rnd() < m.p.FailureRate {
		return nil, fmt.Errorf("%s: %w", m.p.Name, ErrSupplierDown)
	}

	// Build the offers this supplier sells for this route and day.
	schedule := Schedule(q)
	offers := make([]domain.Offer, 0, len(schedule)) // pre-size: avoids re-allocations while appending
	for _, f := range schedule {
		// Each supplier sells only part of the route's flights. We decide
		// membership with a hash of (supplier, flight) so the answer is the
		// same on every call: deterministic, unlike rand.
		if hashUnit(m.p.Name+f.FlightNumber) >= m.p.Coverage {
			continue // this supplier does not sell this flight
		}
		offers = append(offers, m.offerFor(q, f))
	}
	return offers, nil
}

// offerFor prices one scheduled flight for query q (DRY: Search and Reprice).
func (m *Mock) offerFor(q domain.SearchQuery, f Flight) domain.Offer {
	// Integer maths for money: base * (100 + markup) / 100, all in paise.
	price := f.BasePaise * int64(100+m.p.MarkupPct) / 100 * int64(q.Adults)
	return domain.Offer{
		ID:           fmt.Sprintf("%s-%s-%s", m.p.Name, f.FlightNumber, q.Date.Format("20060102")),
		Supplier:     m.p.Name,
		Airline:      f.Airline,
		FlightNumber: f.FlightNumber,
		From:         q.From,
		To:           q.To,
		Departure:    f.Departure,
		Arrival:      f.Departure.Add(f.Duration),
		DurationMins: int(f.Duration.Minutes()),
		Stops:        f.Stops,
		Cabin:        q.Cabin,
		PricePaise:   price,
		SeatsLeft:    f.Seats,
	}
}

// Reprice implements Repricer: the "live" price of one offer right now.
//
// To make the demo realistic, fares MOVE: every 2-minute window, a stable hash
// of (offer, window) decides whether this fare went up 3-10 %, down 2-5 %,
// sold out, or stayed the same. Stable means two checks in the same window
// agree, like a real fare cache at the airline.
func (m *Mock) Reprice(ctx context.Context, q domain.SearchQuery, offerID string) (domain.Offer, error) {
	if !m.p.CanReprice {
		return domain.Offer{}, ErrRepriceUnsupported
	}
	// A revalidation call is quicker than a search, but not free.
	if err := m.sleep(ctx, m.p.MinLatency); err != nil {
		return domain.Offer{}, err
	}
	for _, f := range Schedule(q) {
		o := m.offerFor(q, f)
		if o.ID != offerID {
			continue
		}
		if o.SeatsLeft < q.Adults {
			return domain.Offer{}, ErrOfferGone // not enough seats for the party
		}
		window := m.clock().Unix() / 120
		u := hashUnit(fmt.Sprintf("%s|%s|%d", offerID, q.Key(), window))
		switch {
		case u < 0.15: // fare went up 3-10 %
			o.PricePaise += o.PricePaise * int64(3+int(u*1000)%8) / 100
		case u < 0.22: // fare dropped 2-5 %
			o.PricePaise -= o.PricePaise * int64(2+int(u*1000)%4) / 100
		case u >= 0.97: // last seat just sold
			return domain.Offer{}, ErrOfferGone
		}
		return o, nil
	}
	return domain.Offer{}, ErrOfferGone // the flight is not on this route/day
}

// clock returns the injected clock, or the real one for hand-built Mocks.
func (m *Mock) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// Flight is one scheduled flight on a route (before any supplier prices it).
type Flight struct {
	Airline      string
	FlightNumber string
	Departure    time.Time
	Duration     time.Duration
	Stops        int
	BasePaise    int64
	Seats        int
}

// airlines is a fixed list; the index picks the code prefix and name.
var airlines = []struct{ Code, Name string }{
	{"6E", "IndiGo"}, {"AI", "Air India"}, {"QP", "Akasa Air"}, {"SG", "SpiceJet"}, {"UK", "Vistara"},
}

// cabinMultiplier: business costs more than economy. A map gives O(1) lookup.
var cabinMultiplier = map[domain.Cabin]int64{
	domain.CabinEconomy: 1, domain.CabinPremium: 2, domain.CabinBusiness: 4,
}

// Schedule returns the flights that operate on q's route and day.
//
// WHY DETERMINISTIC? Real airlines publish one timetable that every supplier
// resells. To imitate that, every mock supplier must see the SAME flights for
// the same route and day. We seed a random generator with a hash of the route
// and date, so the "random" timetable is identical on every call, in every
// supplier. That is also what makes duplicates appear across suppliers, which
// the aggregator must then remove.
func Schedule(q domain.SearchQuery) []Flight {
	seed := hash64(q.From + q.To + q.Date.Format("2006-01-02"))
	r := rand.New(rand.NewPCG(seed, seed>>1)) // PCG: a fast, good-quality generator

	n := 12 + r.IntN(9) // 12 to 20 flights a day on this route
	flights := make([]Flight, 0, n)
	for i := 0; i < n; i++ {
		a := airlines[r.IntN(len(airlines))]
		dep := q.Date.Add(time.Duration(5*60+r.IntN(17*60)) * time.Minute) // between 05:00 and 22:00
		stops := 0
		if r.IntN(4) == 0 { // about 1 flight in 4 has a stop
			stops = 1
		}
		dur := time.Duration(80+r.IntN(100)+stops*110) * time.Minute
		base := int64(2800+r.IntN(6500)) * 100 * cabinMultiplier[q.Cabin] // rupees → paise
		flights = append(flights, Flight{
			Airline:      a.Name,
			FlightNumber: fmt.Sprintf("%s-%d", a.Code, 100+r.IntN(8900)),
			Departure:    dep,
			Duration:     dur,
			Stops:        stops,
			BasePaise:    base,
			Seats:        1 + r.IntN(9),
		})
	}
	return flights
}

// hash64 turns a string into a 64-bit number using FNV-1a, a simple and fast
// non-cryptographic hash. Same input → same output, always.
func hash64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s)) // writing to a hash never fails
	return h.Sum64()
}

// hashUnit maps a string to a number in [0,1), used for "does this supplier
// sell this flight?" decisions that must be stable between calls.
func hashUnit(s string) float64 {
	return float64(hash64(s)%10000) / 10000
}

// sleepCtx waits for d, or returns early with ctx.Err() if ctx ends first.
//
// HOW: select waits on several channels and runs whichever is ready first.
// time.NewTimer(d).C delivers a value after d; ctx.Done() is closed when the
// context is cancelled or times out.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop() // release the timer if we return early
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DefaultProfiles are the three demo suppliers: one fast and reliable, one
// cheap but sometimes slow, one budget supplier that fails fairly often.
func DefaultProfiles() []Profile {
	return []Profile{
		{Name: "SkyJet", MinLatency: 120 * time.Millisecond, MaxLatency: 450 * time.Millisecond, FailureRate: 0.02, MarkupPct: 6, Coverage: 0.8, CanReprice: true},
		{Name: "AirNova", MinLatency: 200 * time.Millisecond, MaxLatency: 1600 * time.Millisecond, FailureRate: 0.05, MarkupPct: 2, Coverage: 0.7, CanReprice: true},
		{Name: "BudgetWings", MinLatency: 80 * time.Millisecond, MaxLatency: 900 * time.Millisecond, FailureRate: 0.25, MarkupPct: 0, Coverage: 0.5},
	}
}
