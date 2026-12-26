package server

import "net/http"

// refundReport answers GET /v1/reports/refunds (docs/api.md, "The four new calls").
func (s *Server) refundReport(w http.ResponseWriter) {
	writeError(w, codeInternal, "GET /v1/reports/refunds is not built yet")
}
