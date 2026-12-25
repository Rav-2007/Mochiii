package server

import (
	"net/http"
	"time"
)

// auditEntry is one line of an order's audit trail, as the API shows it.
type auditEntry struct {
	At   time.Time `json:"at"`
	What string    `json:"what"`
}

// orderAudit answers GET /v1/orders/{id}/audit (docs/api.md, "The four new calls").
func (s *Server) orderAudit(w http.ResponseWriter, id string) {
	if _, err := s.store.Order(id); err != nil {
		writeStoreError(w, err)
		return
	}
	entries := []auditEntry{}
	for _, e := range s.store.Audit(id) {
		entries = append(entries, auditEntry{At: e.At, What: e.What})
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}
