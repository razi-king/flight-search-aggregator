package httpapi

import (
	_ "embed" // enables //go:embed
	"net/http"
	"strings"
)

// homePage is the interactive demo, compiled INTO the binary with go:embed:
// one file to deploy, no static-file folder to forget.
//
//go:embed web/index.html
var homePage string

// handleHome serves the demo page. It shows the option stream live, return
// and multi-city search, and price revalidation. The example links use dates
// 30 and 37 days from today (s.now), so they never point at the past, which
// the search would reject.
func (s *Server) handleHome(w http.ResponseWriter, _ *http.Request) {
	now := s.now()
	page := strings.NewReplacer(
		"{{DATE}}", now.AddDate(0, 0, 30).Format("2006-01-02"),
		"{{DATE2}}", now.AddDate(0, 0, 37).Format("2006-01-02"),
	).Replace(homePage)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
}
