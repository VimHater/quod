package server

import (
	"encoding/json"
	"net/http"
	"strconv"

	"mathprover/internal/jobs"
)

// memory returns the caller's lemma memory.
func (s *Server) memory(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	v, err := m.Memory(principal(r))
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// setMemory turns it on or off: {"on": false}.
func (s *Server) setMemory(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	var req struct {
		On *bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || req.On == nil {
		writeError(w, http.StatusBadRequest, "bad_request", `body must be {"on": true} or {"on": false}`)
		return
	}
	if err := m.SetMemory(principal(r), *req.On); err != nil {
		writeManagerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// forget deletes one lemma, or all without an id.
func (s *Server) forget(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	var id int64
	if v := r.PathValue("id"); v != "" {
		var err error
		if id, err = strconv.ParseInt(v, 10, 64); err != nil || id <= 0 {
			writeManagerError(w, jobs.ErrNotFound)
			return
		}
	}
	if err := m.Forget(principal(r), id); err != nil {
		writeManagerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
