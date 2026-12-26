package server

import "net/http"

// orderBalance answers GET /v1/orders/{id}/balance (docs/api.md, "The four new calls").
func (s *Server) orderBalance(w http.ResponseWriter, id string) {
	writeError(w, codeInternal, "GET /v1/orders/{id}/balance is not built yet")
}
