package cache

import (
	"context"
	"sync"
	"time"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
)

// ─────────────────────────────────────────────────────────────────────────────
// LRU = "Least Recently Used" cache with a fixed capacity.
//
// When the cache is full and a new item arrives, we throw away the item that
// was used LONGEST AGO. Recently used routes (BOM→DEL today) stay; old ones go.
//
// THE CLASSIC DESIGN: HASH MAP + DOUBLY LINKED LIST → every operation is O(1).
//
//	map:  key ──────────────► node
//	list: [most recent] ⇄ node ⇄ node ⇄ node ⇄ [least recent]
//
//	Get(key):  map finds the node in O(1); move it to the FRONT in O(1)
//	           (a doubly linked list can unlink a node it already holds without
//	           searching, because each node knows its prev and next).
//	Set(key):  insert at the front; if over capacity, remove the BACK node,
//	           which is exactly the least recently used one, in O(1).
//
// WHY NOT ONLY A MAP? A map has no order, so finding the least recently used
// key would mean scanning all keys: O(n) per eviction.
// WHY NOT A SLICE ORDERED BY USE? Moving an item to the front of a slice shifts
// every element after it: O(n) per Get.
// WHY DOUBLY (not singly) LINKED? To unlink a node we must update its previous
// node's `next`; with only `next` pointers we would have to walk from the head
// to find the previous node: O(n).
//
// Go's standard library has container/list; we write the list by hand here so
// every step is visible.
// ─────────────────────────────────────────────────────────────────────────────

// node is one entry, linked to its neighbours.
type node[K comparable, V any] struct {
	key       K // kept in the node so eviction can delete it from the map
	value     V
	expiresAt time.Time
	prev      *node[K, V]
	next      *node[K, V]
}

// LRU is a generic, thread-safe LRU cache with per-item expiry (TTL).
// K comparable: keys must support == (strings, ints...). V any: any value type.
type LRU[K comparable, V any] struct {
	mu       sync.Mutex
	capacity int
	items    map[K]*node[K, V]
	// head and tail are SENTINEL nodes: permanent dummy nodes at both ends.
	// With them, every real node always has a prev and a next, so insert and
	// remove need no "is this the first node?" special cases (fewer bugs).
	head, tail *node[K, V]
	now        func() time.Time // injectable clock for tests
}

// NewLRU creates an empty cache holding at most capacity items.
func NewLRU[K comparable, V any](capacity int, now func() time.Time) *LRU[K, V] {
	if now == nil {
		now = time.Now
	}
	head, tail := &node[K, V]{}, &node[K, V]{}
	head.next, tail.prev = tail, head // empty list: head ⇄ tail
	return &LRU[K, V]{capacity: capacity, items: make(map[K]*node[K, V], capacity), head: head, tail: tail, now: now}
}

// Get returns the value and true if present and not expired. O(1).
func (c *LRU[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var zero V // the "empty" value of type V, returned on a miss
	n, ok := c.items[key]
	if !ok {
		return zero, false
	}
	// LAZY EXPIRY: we do not run a background timer per item; we just check
	// the deadline when someone asks. Expired items are removed on access (or
	// pushed out by eviction), which is cheaper than scanning.
	if c.now().After(n.expiresAt) {
		c.unlink(n)
		delete(c.items, key)
		return zero, false
	}
	c.moveToFront(n) // it was just used: now the MOST recently used
	return n.value, true
}

// Set stores a value for ttl, evicting the least recently used item if full. O(1).
func (c *LRU[K, V]) Set(key K, value V, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if n, ok := c.items[key]; ok {
		// Update in place and mark as most recent.
		n.value, n.expiresAt = value, c.now().Add(ttl)
		c.moveToFront(n)
		return
	}
	n := &node[K, V]{key: key, value: value, expiresAt: c.now().Add(ttl)}
	c.items[key] = n
	c.pushFront(n)

	if len(c.items) > c.capacity {
		lru := c.tail.prev // the real node just before the tail sentinel = least recently used
		c.unlink(lru)
		delete(c.items, lru.key)
	}
}

// Len returns how many items are stored (including not-yet-noticed expired ones).
func (c *LRU[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// Keys returns keys from most to least recently used (handy in tests).
func (c *LRU[K, V]) Keys() []K {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]K, 0, len(c.items))
	for n := c.head.next; n != c.tail; n = n.next { // walk the list front to back
		keys = append(keys, n.key)
	}
	return keys
}

// ── linked-list helpers (caller holds the lock) ─────────────────────────────

// pushFront inserts n right after the head sentinel.
func (c *LRU[K, V]) pushFront(n *node[K, V]) {
	n.prev = c.head
	n.next = c.head.next
	c.head.next.prev = n
	c.head.next = n
}

// unlink removes n from wherever it is by connecting its neighbours to each other.
func (c *LRU[K, V]) unlink(n *node[K, V]) {
	n.prev.next = n.next
	n.next.prev = n.prev
	n.prev, n.next = nil, nil // help the garbage collector and catch misuse
}

// moveToFront = unlink + pushFront, both O(1).
func (c *LRU[K, V]) moveToFront(n *node[K, V]) {
	c.unlink(n)
	c.pushFront(n)
}

// ── adapter: LRU as an OfferCache ──────────────────────────────────────────

// MemoryOfferCache adapts the generic LRU to the OfferCache interface.
// DESIGN PATTERN: ADAPTER. The LRU knows nothing about flights (reusable for
// anything); this thin wrapper gives it the exact methods the search needs.
type MemoryOfferCache struct{ lru *LRU[string, []domain.Offer] }

// NewMemoryOfferCache creates an in-memory offer cache with the given capacity.
func NewMemoryOfferCache(capacity int) *MemoryOfferCache {
	return &MemoryOfferCache{lru: NewLRU[string, []domain.Offer](capacity, nil)}
}

// Get implements OfferCache.
func (m *MemoryOfferCache) Get(_ context.Context, key string) ([]domain.Offer, bool) {
	return m.lru.Get(key)
}

// Set implements OfferCache.
func (m *MemoryOfferCache) Set(_ context.Context, key string, offers []domain.Offer, ttl time.Duration) {
	m.lru.Set(key, offers, ttl)
}
