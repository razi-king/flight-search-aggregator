package search

import "sync"

// SingleFlight merges identical work that is requested at the same moment.
//
// THE PROBLEM (the "thundering herd"): a popular route's cache entry expires,
// and 200 users search BOM→DEL in the same second. Without protection we fire
// 200 × 3 = 600 supplier calls for the same answer.
//
// THE FIX: the first request for a key does the work; requests for the same key
// that arrive while it is running WAIT and receive the same result. 200
// searches → 1 fan-out.
//
// Go has golang.org/x/sync/singleflight; we write a small version ourselves to
// show how it works: a map from key to an in-flight "call" protected by a mutex.
type SingleFlight[T any] struct {
	mu    sync.Mutex
	calls map[string]*call[T] // key → work currently running for that key
}

// call is one piece of in-flight work. Waiters block on wg until it finishes.
type call[T any] struct {
	wg  sync.WaitGroup
	val T
	err error
}

// Do runs fn once per key at a time. shared is true for callers that got
// someone else's result (useful for metrics).
//
// Generics ([T any]) let one implementation serve any result type, instead of
// writing a copy per type (DRY).
func (g *SingleFlight[T]) Do(key string, fn func() (T, error)) (val T, err error, shared bool) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*call[T]) // lazy init: the zero value is usable
	}
	if c, ok := g.calls[key]; ok {
		// Someone is already doing this exact work: wait for it.
		g.mu.Unlock() // never wait while holding the lock, or nobody else could get in
		c.wg.Wait()
		return c.val, c.err, true
	}
	// We are first: register the call so later arrivals find it.
	c := &call[T]{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	// Do the work outside the lock (it may take a second).
	func() {
		// Make sure waiters are released and the key removed EVEN IF fn panics.
		defer func() {
			c.wg.Done()
			g.mu.Lock()
			delete(g.calls, key) // next request after this one starts fresh
			g.mu.Unlock()
		}()
		c.val, c.err = fn()
	}()
	return c.val, c.err, false
}
