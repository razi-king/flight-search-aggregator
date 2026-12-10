package httpapi

// stream.go serves the option stream over SERVER-SENT EVENTS (SSE).
//
// WHY SSE AND NOT WEBSOCKET? The data only flows one way (server → browser).
// SSE is plain HTTP: it passes through proxies and CDNs, the browser's
// EventSource reconnects by itself, and the server needs no extra library.
// WebSocket is for two-way traffic (chat, live scoring input).
//
// Wire format, one block per event, blank line between events:
//
//	event: options
//	data: {"supplier":{"name":"SkyJet","status":"ok",...},"options":[...]}
//
//	event: done
//	data: {"total":17,"cached":false,"suppliers":[...],"tookMs":1204}

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/razi-king/flight-search-aggregator/internal/search"
)

// handleStream: GET /api/v1/search/stream?<same parameters as /search>
func (s *Server) handleStream(st Streamer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, opt, fields := s.parseSearch(r)
		if len(fields) > 0 {
			// Before the stream starts we can still answer with a normal 400.
			writeError(w, http.StatusBadRequest, "validation_failed", "Please fix the highlighted parameters.", fields)
			return
		}

		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no") // tell nginx-style proxies not to buffer
		w.WriteHeader(http.StatusOK)

		sink := &sseSink{w: w, rc: http.NewResponseController(w)}
		if err := st.Stream(r.Context(), query, opt, sink); err != nil && r.Context().Err() == nil {
			// Not a client disconnect: tell the client before closing.
			_ = sink.send("error", ErrorBody{Error: "stream_failed", Message: "The search stopped early. Please retry."})
		}
	}
}

// sseSink writes search events as SSE and flushes each one immediately.
type sseSink struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func (k *sseSink) Options(e search.OptionsEvent) error { return k.send("options", e) }
func (k *sseSink) Done(e search.DoneEvent) error       { return k.send("done", e) }

// send writes one event. JSON never contains a raw newline, so one data: line is enough.
func (k *sseSink) send(event string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(k.w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return err // client disconnected
	}
	// Flush pushes the bytes out NOW instead of when the buffer fills.
	return k.rc.Flush()
}
