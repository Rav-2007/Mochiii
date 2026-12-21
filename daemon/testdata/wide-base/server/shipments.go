package server

import (
	"net/http"

	"example.com/shipdesk/model"
)

// createShipment records a parcel and moves a packed order to shipped.
func (s *Server) createShipment(w http.ResponseWriter, r *http.Request, orderID string) {
	var req struct {
		Carrier  string `json:"carrier"`
		Tracking string `json:"tracking"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !model.KnownCarrier(req.Carrier) {
		writeError(w, codeInvalid, "there is no carrier "+req.Carrier)
		return
	}
	if _, err := s.store.MoveOrder(orderID, model.StatusShipped); err != nil {
		writeStoreError(w, err)
		return
	}
	sh, err := s.store.AddShipment(orderID, req.Carrier, req.Tracking)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}
