// Package httpapi exposes the search over HTTP. It knows about URLs, query
// strings, status codes and JSON — and nothing about how flights are found.
package httpapi

import (
	"encoding/json"
	"net/http"
)

// ErrorBody is the ONE error shape the whole API uses:
//
//	{"error": "validation_failed", "message": "...", "fields": {"date": "..."}}
//
// Clients can always read `error` (machine code) and `message` (human text).
type ErrorBody struct {
	Error   string            `json:"error"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// writeJSON writes any value as JSON with a status code.
//
// DRY: every handler calls this instead of repeating the three lines that set
// the header, write the status and encode the body. Change the format once,
// it changes everywhere.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client hung up? nothing useful to do with the error
}

// writeError writes an ErrorBody. Same DRY reasoning as writeJSON.
func writeError(w http.ResponseWriter, status int, code, msg string, fields map[string]string) {
	writeJSON(w, status, ErrorBody{Error: code, Message: msg, Fields: fields})
}
