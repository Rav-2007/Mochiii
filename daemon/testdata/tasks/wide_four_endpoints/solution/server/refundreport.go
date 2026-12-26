package server

import "net/http"

// refundReport answers GET /v1/reports/refunds (docs/api.md, "The four new calls").
func (s *Server) refundReport(w http.ResponseWriter) {
	count, cents := 0, int64(0)
	for _, o := range s.store.Orders() {
		for _, r := range s.store.Refunds(o.ID) {
			count++
			cents += r.Cents
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": count, "cents": cents})
}
