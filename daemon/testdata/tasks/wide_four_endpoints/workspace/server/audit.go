package server

import "net/http"

// orderAudit answers GET /v1/orders/{id}/audit (docs/api.md, "The four new calls").
func (s *Server) orderAudit(w http.ResponseWriter, id string) {
	writeError(w, codeInternal, "GET /v1/orders/{id}/audit is not built yet")
}
