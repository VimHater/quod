package server

import (
	"net/http"

	"mathprover/internal/jobs"
)

type messageRequest struct {
	Text    string       `json:"text"`
	Options jobs.Options `json:"options"`
}

// say adds a message to the job's chat and starts answering it.
func (s *Server) say(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	var req messageRequest
	if !readJSON(w, r, int64(m.Config().MaxInputBytes)*6+16<<10, &req) {
		return
	}
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	j, err := m.Say(j.ID, req.Text, req.Options, principal(r))
	if err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, j.View(false))
}

// chatEvents streams the chat's items; an item is sent again, whole, when
// its text grows. Event ids are chat revisions.
func (s *Server) chatEvents(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	s.stream(w, r, func(after int) (msgs []sseMessage, changed <-chan struct{}, done bool) {
		items, changed, idle := j.ChatSince(after)
		for _, it := range items {
			msgs = append(msgs, sseMessage{it.Rev, "item", it})
		}
		return msgs, changed, idle
	})
}

func (s *Server) stopChat(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	if err := m.StopChat(j.ID); err != nil {
		writeManagerError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
