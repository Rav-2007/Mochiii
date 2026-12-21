package server

import (
	"net/http"
	"strings"
)

func (s *Server) createRefund(w http.ResponseWriter, r *http.Request, orderID string) {
	var req struct {
		Cents  int64  `json:"cents"`
		Reason string `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Cents <= 0 {
		writeError(w, codeInvalid, "a refund is more than nothing")
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		writeError(w, codeInvalid, "a refund needs a reason")
		return
	}
	refund, err := s.store.Refund(orderID, req.Cents, req.Reason)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, refund)
}

func (s *Server) listRefunds(w http.ResponseWriter, orderID string) {
	if _, err := s.store.Order(orderID); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": s.store.Refunds(orderID)})
}
