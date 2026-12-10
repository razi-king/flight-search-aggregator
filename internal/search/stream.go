package search

// stream.go — the OPTION STREAM.
//
// A normal search waits for the slowest supplier, then answers once. Users
// stare at a spinner for ~1.5 s even though the fastest supplier answered in
// 100 ms. Real OTAs (and most B2B flight APIs) instead STREAM options: the
// page fills in as each supplier answers, and better prices replace worse
// ones in place.
//
//	t=  90 ms  BudgetWings answers ─► event "options" (8 options)
//	t= 310 ms  SkyJet answers      ─► event "options" (5 new + 3 cheaper)
//	t=1200 ms  AirNova times out   ─► event "options" (status timeout, 0 options)
//	           all done             ─► event "done"   (total, per-supplier report)
//
// THE INTERESTING PART: incremental de-duplication. Two suppliers sell the same
// physical flight. We keep a map dedupeKey → cheapest price SO FAR and only send
// an option if it is new, or cheaper than what the user already sees. The
// client keys rows by the same flight key, so a cheaper option replaces the
// old row instead of adding a duplicate. Each offer is looked at once: O(n).

import (
	"context"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// OptionsEvent is one supplier's contribution to a streamed search.
type OptionsEvent struct {
	Supplier SupplierReport `json:"supplier"`
	// Options that are new, or cheaper than the same flight sent earlier.
	Options []domain.Offer `json:"options"`
}

// DoneEvent closes a streamed search.
type DoneEvent struct {
	Query     QueryEcho        `json:"query"`
	Total     int              `json:"total"`  // distinct options after filtering
	Cached    bool             `json:"cached"` // whole answer came from the cache
	Suppliers []SupplierReport `json:"suppliers"`
	TookMs    int64            `json:"tookMs"`
}

// StreamSink receives events. The HTTP layer implements it with Server-Sent
// Events; a test implements it with a slice. Returning an error (client gone)
// stops the stream.
type StreamSink interface {
	Options(OptionsEvent) error
	Done(DoneEvent) error
}

// StreamFanout is the optional capability of fanning out progressively. The
// real Aggregator has it; simple test fakes may not (see Stream's fallback).
type StreamFanout interface {
	Stream(ctx context.Context, q domain.SearchQuery) <-chan Batch
}

// liveDedupe remembers the cheapest price already sent for each flight.
type liveDedupe struct {
	best     map[string]int64
	maxStops int
}

// admit returns the offers worth sending now: new flights, or cheaper copies.
func (d *liveDedupe) admit(offers []domain.Offer) []domain.Offer {
	out := make([]domain.Offer, 0, len(offers))
	for _, o := range offers {
		if d.maxStops >= 0 && o.Stops > d.maxStops {
			continue
		}
		key := o.DedupeKey()
		if price, seen := d.best[key]; seen && o.PricePaise >= price {
			continue // user already sees this flight at the same or a better price
		}
		d.best[key] = o.PricePaise
		out = append(out, o)
	}
	return out
}

// Stream runs a search and reports options to sink as they arrive.
//
// Cache hit: one "options" event with everything, then "done" (cached=true).
// Miss: one "options" event per supplier, then "done"; the merged result is
// cached so the next normal search or stream is instant.
//
// Streams do not use singleflight: sharing would mean every waiting client
// sees options only when the leader's stream ends, which defeats the point.
func (s *Service) Stream(ctx context.Context, q domain.SearchQuery, opt Options, sink StreamSink) error {
	start := time.Now()
	s.Stats.Searches.Add(1)
	key := q.Key()
	live := &liveDedupe{best: map[string]int64{}, maxStops: opt.MaxStops}

	if hit, ok := s.cache.Get(ctx, key); ok {
		s.Stats.CacheHits.Add(1)
		s.remember(q, hit)
		sent := live.admit(hit)
		if err := sink.Options(OptionsEvent{Supplier: SupplierReport{Name: "cache", Status: StatusOK, Offers: len(hit)}, Options: sent}); err != nil {
			return err
		}
		return sink.Done(DoneEvent{Query: echo(q), Total: len(sent), Cached: true, Suppliers: []SupplierReport{}, TookMs: time.Since(start).Milliseconds()})
	}
	s.Stats.CacheMisses.Add(1)
	s.Stats.Fanouts.Add(1)

	// The request context: if the client disconnects, suppliers are cancelled.
	ctx, cancel := context.WithTimeout(ctx, s.fanoutLimit)
	defer cancel()

	batches := s.batches(ctx, q)
	var (
		all     []domain.Offer
		reports []SupplierReport
	)
	for b := range batches {
		offers := stamp(q, b.Offers)
		all = append(all, offers...)
		reports = append(reports, b.Report)
		s.remember(q, offers)
		if err := sink.Options(OptionsEvent{Supplier: b.Report, Options: live.admit(offers)}); err != nil {
			cancel() // client gone: stop the suppliers, let the stream goroutine exit
			return err
		}
	}

	res := Result{Offers: DedupeCheapest(all), Suppliers: reports}
	if res.AnyOK() {
		s.cache.Set(ctx, key, res.Offers, s.ttl)
	}
	return sink.Done(DoneEvent{Query: echo(q), Total: len(live.best), Suppliers: reports, TookMs: time.Since(start).Milliseconds()})
}

// batches returns per-supplier batches, from a real stream when the fan-out
// supports it, otherwise by running a normal search and replaying its reports
// (offers arrive together, but the protocol stays the same).
func (s *Service) batches(ctx context.Context, q domain.SearchQuery) <-chan Batch {
	if sf, ok := s.fanout.(StreamFanout); ok {
		return sf.Stream(ctx, q)
	}
	r := s.fanout.Search(ctx, q)
	out := make(chan Batch, 1)
	out <- Batch{Report: SupplierReport{Name: "all", Status: StatusOK, Offers: len(r.Offers)}, Offers: r.Offers}
	close(out)
	return out
}
