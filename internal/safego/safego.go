// Package safego starts goroutines that cannot crash the whole program.
//
// THE PROBLEM: in Go, a panic (a runtime crash such as a nil pointer or an
// index out of range) inside a goroutine kills the ENTIRE process if nobody
// recovers it. HTTP servers recover panics inside request handlers, but NOT
// inside goroutines that a handler starts. One buggy supplier adapter could
// take the whole search service down.
//
// THE FIX: every background goroutine is started through Go(), which installs
// a deferred recover() first. A panic becomes an ordinary error we can log.
package safego

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// Go runs fn in a new goroutine and turns a panic into a call to onPanic.
//
// name    — used in logs so we know WHICH goroutine panicked.
// fn      — the work to do.
// onPanic — optional; receives the panic as an error (e.g. to report a failed
//
//	supplier). May be nil.
func Go(name string, fn func(), onPanic func(error)) {
	go func() {
		// defer runs when this function returns OR panics. recover() only works
		// inside a deferred function; it stops the panic and returns its value.
		defer func() {
			if r := recover(); r != nil {
				err := fmt.Errorf("panic in %s: %v", name, r)
				// debug.Stack() gives the stack trace so we can find the bug later.
				slog.Error("goroutine panicked", "goroutine", name, "panic", r, "stack", string(debug.Stack()))
				if onPanic != nil {
					onPanic(err)
				}
			}
		}()
		fn()
	}()
}
