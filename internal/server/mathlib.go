package server

import (
	"net/http"

	"mathprover/internal/jobs"
)

// maxSearches caps a client's Mathlib searches running at once.
const maxSearches = 2

// mathlib searches Mathlib; no model is involved.
func (s *Server) mathlib(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	pid := principal(r).ID
	if !s.searches.acquire(pid) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "too_many_searches", "wait for the previous search to finish")
		return
	}
	defer s.searches.release(pid)
	res, err := m.SearchMathlib(r.Context(), r.URL.Query().Get("kind"), r.URL.Query().Get("q"))
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
