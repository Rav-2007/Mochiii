package server

import (
	"testing"

	"example.com/shipdesk/model"
)

// hiddenPaidOrder is a paid order of one 950-cent mug, made in the store itself.
func hiddenPaidOrder(t *testing.T, s *Server) model.Order {
	t.Helper()
	o := s.store.CreateOrder(model.Order{CustomerID: "c1", Email: "a@example.com",
		Lines: []model.Line{{SKU: "mug", Quantity: 1, UnitCents: 950}}})
	o, err := s.store.MoveOrder(o.ID, model.StatusPaid)
	if err != nil {
		t.Fatal(err)
	}
	return o
}
