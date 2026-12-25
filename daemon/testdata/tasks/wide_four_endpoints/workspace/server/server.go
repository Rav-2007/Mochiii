// Package server is the HTTP API (docs/api.md).
package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"example.com/shipdesk/store"
)

// Server answers the API's calls from a store.
type Server struct {
	store  *store.Store
	now    func() time.Time
	secret []byte
	seen   *seenKeys
}

// New returns a server over s. secret signs the test webhook.
func New(s *store.Store, now func() time.Time, secret []byte) *Server {
	return &Server{store: s, now: now, secret: secret, seen: newSeenKeys()}
}

// ServeHTTP sends each call to its handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(path) < 2 || path[0] != "v1" {
		writeError(w, codeNotFound, "no such call")
		return
	}
	switch path[1] {
	case "orders":
		s.serveOrders(w, r, path[2:])
	case "reports":
		s.serveReports(w, r, path[2:])
	case "webhooks":
		s.serveWebhooks(w, r, path[2:])
	default:
		writeError(w, codeNotFound, "no such call")
	}
}

func (s *Server) serveOrders(w http.ResponseWriter, r *http.Request, path []string) {
	call := r.Method + " "
	if len(path) > 0 {
		call += "{id}"
	}
	if len(path) > 1 {
		call += "/" + strings.Join(path[1:], "/")
	}
	switch call {
	case "POST ":
		s.once(w, r, s.createOrder)
	case "GET ":
		s.listOrders(w, r)
	case "GET {id}":
		s.getOrder(w, path[0])
	case "POST {id}/status":
		s.moveOrder(w, r, path[0])
	case "POST {id}/refunds":
		s.once(w, r, func(w http.ResponseWriter, r *http.Request) { s.createRefund(w, r, path[0]) })
	case "GET {id}/refunds":
		s.listRefunds(w, path[0])
	case "POST {id}/shipments":
		s.once(w, r, func(w http.ResponseWriter, r *http.Request) { s.createShipment(w, r, path[0]) })
	case "GET {id}/shipments":
		s.listShipments(w, path[0])
	case "GET {id}/audit":
		s.orderAudit(w, path[0])
	case "GET {id}/balance":
		s.orderBalance(w, path[0])
	default:
		writeError(w, codeNotFound, "no such call")
	}
}

// writeJSON answers with v.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// readJSON reads a request's body into v, or answers with an error.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, codeInvalid, "the body is not what this call takes: "+err.Error())
		return false
	}
	return true
}
