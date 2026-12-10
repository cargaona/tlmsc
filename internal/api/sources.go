package api

import (
	"net/http"

	"tlmsc/internal/health"
)

// handleSources returns the last health check of every source. With
// ?refresh=true it checks them first (a round from the last half minute is
// reused).
func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	var results []health.Result
	if r.URL.Query().Get("refresh") == "true" {
		results = s.crate.CheckSources(r.Context())
	} else {
		results = s.crate.SourceStatus()
	}
	writeJSON(w, http.StatusOK, map[string][]health.Result{"sources": results})
}
