package server

import "net/http"

// orderBalance answers GET /v1/orders/{id}/balance (docs/api.md, "The four new calls").
func (s *Server) orderBalance(w http.ResponseWriter, id string) {
	o, err := s.store.Order(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	var paid, refunded int64
	if !o.PaidAt.IsZero() {
		paid = o.TotalCents()
	}
	for _, r := range s.store.Refunds(id) {
		refunded += r.Cents
	}
	writeJSON(w, http.StatusOK, map[string]any{"paid_cents": paid, "refunded_cents": refunded, "balance_cents": paid - refunded})
}
