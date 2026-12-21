package server

import (
	"net/http"

	"example.com/shipdesk/model"
)

type createOrderRequest struct {
	CustomerID string       `json:"customer_id"`
	Email      string       `json:"email"`
	Lines      []model.Line `json:"lines"`
}

func (s *Server) createOrder(w http.ResponseWriter, r *http.Request) {
	var req createOrderRequest
	if !readJSON(w, r, &req) {
		return
	}
	o := model.Order{CustomerID: req.CustomerID, Email: req.Email, Lines: req.Lines}
	if err := o.Validate(); err != nil {
		writeError(w, codeInvalid, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, s.store.CreateOrder(o))
}

func (s *Server) getOrder(w http.ResponseWriter, id string) {
	o, err := s.store.Order(id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) listOrders(w http.ResponseWriter, r *http.Request) {
	after, limit, err := pageParams(r.URL.Query())
	if err != nil {
		writeError(w, codeInvalid, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, pageOf(s.store.Orders(), after, limit))
}

func (s *Server) moveOrder(w http.ResponseWriter, r *http.Request, id string) {
	var req struct {
		Status model.Status `json:"status"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !req.Status.Known() {
		writeError(w, codeInvalid, "there is no status "+string(req.Status))
		return
	}
	o, err := s.store.MoveOrder(id, req.Status)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}
