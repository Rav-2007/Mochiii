package server

import (
	"net/http"

	"example.com/shipdesk/model"
)

// listShipments answers GET /v1/orders/{id}/shipments (docs/api.md, "The four new calls").
func (s *Server) listShipments(w http.ResponseWriter, id string) {
	if _, err := s.store.Order(id); err != nil {
		writeStoreError(w, err)
		return
	}
	shipments := s.store.Shipments(id)
	if shipments == nil {
		shipments = []model.Shipment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"shipments": shipments})
}
