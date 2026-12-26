package server

import "net/http"

// listShipments answers GET /v1/orders/{id}/shipments (docs/api.md, "The four new calls").
func (s *Server) listShipments(w http.ResponseWriter, id string) {
	writeError(w, codeInternal, "GET /v1/orders/{id}/shipments is not built yet")
}
