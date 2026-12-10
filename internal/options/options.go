// Package options remembers every option (priced offer) we showed a user, so
// they can come back with just its OptionID to revalidate the price or book.
//
// WHY A SEPARATE STORE FROM THE SEARCH CACHE?
// The search cache answers "what flights exist for BOM→DEL on the 20th?" and
// lives about a minute. The option store answers "what exactly did we show
// under id 3f9a…, for which search?" and must live as long as a user might
// take to decide and pay (~15 minutes). Different questions, different
// lifetimes, different keys.
package options

import (
	"sync"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// Entry is one stored option: the offer AND the search it was priced for
// (revalidation must ask the supplier the same question again).
type Entry struct {
	Offer   domain.Offer
	Query   domain.SearchQuery
	Expires time.Time
}

// Store is what the search and revalidation code need. An interface so a
// Redis-backed store can replace the memory one when running several instances.
type Store interface {
	Put(q domain.SearchQuery, offers []domain.Offer)
	Get(optionID string) (Entry, bool)
}

// Memory is an in-process Store with a time-to-live and a size cap.
type Memory struct {
	mu      sync.Mutex
	items   map[string]Entry
	ttl     time.Duration
	max     int
	now     func() time.Time
	lastGC  time.Time
	gcEvery time.Duration
}

// NewMemory builds a store. max caps memory use: when full, expired entries
// are swept first and, if still full, new options are not stored (old ones
// still work). now may be nil (real clock); tests pass a fake clock.
func NewMemory(ttl time.Duration, max int, now func() time.Time) *Memory {
	if now == nil {
		now = time.Now
	}
	return &Memory{items: make(map[string]Entry), ttl: ttl, max: max, now: now, lastGC: now(), gcEvery: ttl / 2}
}

// Put stores every offer that carries an OptionID.
// Storing again (a cache hit showing the same options) refreshes the expiry.
func (m *Memory) Put(q domain.SearchQuery, offers []domain.Offer) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.Sub(m.lastGC) > m.gcEvery || len(m.items)+len(offers) > m.max {
		m.sweepLocked(now)
	}
	for _, o := range offers {
		if o.OptionID == "" {
			continue
		}
		if _, exists := m.items[o.OptionID]; !exists && len(m.items) >= m.max {
			continue // full: refuse new entries rather than grow without bound
		}
		m.items[o.OptionID] = Entry{Offer: o, Query: q, Expires: now.Add(m.ttl)}
	}
}

// Get returns the option if it exists and has not expired.
func (m *Memory) Get(optionID string) (Entry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.items[optionID]
	if !ok {
		return Entry{}, false
	}
	if m.now().After(e.Expires) {
		delete(m.items, optionID) // lazy expiry: clean up on read
		return Entry{}, false
	}
	return e, true
}

// Len reports how many options are stored (for metrics and tests).
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// sweepLocked deletes expired entries. Caller holds m.mu. O(n), but it runs
// at most every ttl/2 or when the store is full, so it is cheap on average.
func (m *Memory) sweepLocked(now time.Time) {
	for id, e := range m.items {
		if now.After(e.Expires) {
			delete(m.items, id)
		}
	}
	m.lastGC = now
}
