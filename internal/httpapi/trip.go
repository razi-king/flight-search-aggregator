package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/razi-king/flight-search-aggregator/internal/domain"
	"github.com/razi-king/flight-search-aggregator/internal/search"
)

// handleTrip: GET /api/v1/search/trip?legs=BOM-DEL-2026-12-20,DEL-BOM-2026-12-27&adults=1&cabin=economy&maxStops=0&limit=10
//
// legs is a comma-separated list of FROM-TO-DATE. Two legs = a return trip;
// up to six = multi-city (open-jaw allowed: leg 2 need not start where leg 1 ended).
func (s *Server) handleTrip(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fields := map[string]string{}
	adults := intParam(q.Get("adults"), 1, "adults", fields)
	maxStops := intParam(q.Get("maxStops"), -1, "maxStops", fields)
	limit := intParam(q.Get("limit"), 10, "limit", fields)
	if limit < 1 || limit > 50 {
		fields["limit"] = "limit must be between 1 and 50"
	}

	legs, ok := parseLegs(q.Get("legs"))
	if !ok {
		fields["legs"] = "legs must look like BOM-DEL-2026-12-20,DEL-BOM-2026-12-27"
	} else {
		queries, err := domain.NewTrip(legs, adults, q.Get("cabin"), s.now())
		var verr *domain.ValidationError
		if errors.As(err, &verr) {
			for k, v := range verr.Fields {
				fields[k] = v
			}
		}
		if len(fields) == 0 {
			writeJSON(w, http.StatusOK, s.trips.SearchTrip(r.Context(), queries, search.TripOptions{MaxStops: maxStops, Limit: limit, MinConnection: s.minConn}))
			return
		}
	}
	writeError(w, http.StatusBadRequest, "validation_failed", "Please fix the highlighted parameters.", fields)
}

// parseLegs splits "BOM-DEL-2026-12-20,DEL-BOM-2026-12-27". SplitN(…, 3)
// keeps the date's own hyphens together: ["BOM", "DEL", "2026-12-20"].
func parseLegs(raw string) ([]domain.LegInput, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	parts := strings.Split(raw, ",")
	legs := make([]domain.LegInput, 0, len(parts))
	for _, p := range parts {
		f := strings.SplitN(strings.TrimSpace(p), "-", 3)
		if len(f) != 3 {
			return nil, false
		}
		legs = append(legs, domain.LegInput{From: f[0], To: f[1], Date: f[2]})
	}
	return legs, true
}
