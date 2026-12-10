package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"math"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// Middleware wraps a handler to add behaviour before/after it (logging,
// recovery...). Each middleware does ONE job (Single Responsibility) and they
// are chained, so a new concern never means editing the handlers.
type Middleware func(http.Handler) http.Handler

// Chain applies middlewares so that the FIRST listed is the OUTERMOST, i.e.
// runs first on the way in. We loop backwards because each wrap puts the new
// layer outside the previous one.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

type ctxKey struct{} // private type: no other package can collide with our context key

// RequestID returns the id stored by WithRequestID.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// WithRequestID gives every request an id (reusing X-Request-ID if the caller
// sent one) and echoes it in the response, so one search can be traced through
// all log lines.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" || len(id) > 64 {
			b := make([]byte, 8)
			_, _ = rand.Read(b) // crypto/rand: unpredictable ids
			id = hex.EncodeToString(b)
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
	})
}

// statusRecorder remembers the status code a handler wrote, for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap exposes the real ResponseWriter. http.ResponseController uses it to
// reach Flush through this wrapper; without it, streaming responses would sit
// in a buffer until the handler returned.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// WithLogging writes one structured log line per request.
func WithLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		slog.Info("http request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
			"durationMs", time.Since(start).Milliseconds(), "requestId", RequestID(r.Context()))
	})
}

// WithRecover turns a panic inside a handler into a clean 500 response.
func WithRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				slog.Error("handler panic", "panic", p, "stack", string(debug.Stack()), "requestId", RequestID(r.Context()))
				writeError(w, http.StatusInternalServerError, "internal", "Something went wrong.", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// WithCORS lets browsers on the listed origins call the API (e.g. a React UI).
func WithCORS(origins []string) Middleware {
	allowed := make(map[string]bool, len(origins)) // set for O(1) checks
	for _, o := range origins {
		allowed[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if o := r.Header.Get("Origin"); allowed[o] || allowed["*"] {
				w.Header().Set("Access-Control-Allow-Origin", o)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Request-ID")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent) // preflight answered, no body
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Limiter is what the rate-limit middleware needs. An interface so tests and
// other implementations (e.g. a Redis-backed limiter) can be plugged in.
type Limiter interface {
	Allow(key string) (bool, time.Duration)
}

// WithRateLimit rejects clients that exceed their budget with 429.
func WithRateLimit(l Limiter) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok, retry := l.Allow(clientIP(r))
			if !ok {
				// Retry-After is in whole seconds; round UP so the client never retries too early.
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
				writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many searches. Please slow down.", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// clientIP finds the caller's IP. Behind a proxy (Render, a load balancer)
// RemoteAddr is the proxy, so we trust the first X-Forwarded-For entry.
// (Only trust that header when you know a proxy sets it.)
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
