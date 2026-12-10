package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
)

// maxRevalidate caps one request: a 6-leg trip plus some margin. Without a
// cap, one request could make us call suppliers hundreds of times.
const maxRevalidate = 10

// revalidateRequest is the JSON body of POST /api/v1/revalidate.
type revalidateRequest struct {
	OptionIDs []string `json:"optionIds"`
}

// handleRevalidate: POST /api/v1/revalidate  {"optionIds": ["3f9a...", "b21c..."]}
func (s *Server) handleRevalidate(w http.ResponseWriter, r *http.Request) {
	// MaxBytesReader stops a client from sending a huge body to exhaust memory.
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var req revalidateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields() // a typo like "optionId" is an error, not silently ignored
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", `Send JSON like {"optionIds": ["..."]}.`, nil)
		return
	}

	// Clean and de-duplicate ids, keeping order (a set + a slice).
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.OptionIDs))
	for _, id := range req.OptionIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 0:
		writeError(w, http.StatusBadRequest, "validation_failed", "Please fix the highlighted parameters.", map[string]string{"optionIds": "send at least one option id"})
		return
	case len(ids) > maxRevalidate:
		writeError(w, http.StatusBadRequest, "validation_failed", "Please fix the highlighted parameters.", map[string]string{"optionIds": "at most 10 options per request"})
		return
	}
	writeJSON(w, http.StatusOK, s.reval.Revalidate(r.Context(), ids))
}
