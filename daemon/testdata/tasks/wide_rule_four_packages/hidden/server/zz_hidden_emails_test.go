package server

import (
	"testing"

	"example.com/shipdesk/model"
)

func TestHiddenOrdersOfEmail(t *testing.T) {
	orders := []model.Order{{ID: "o1", Email: "a@example.com"}, {ID: "o2", Email: "B@example.com"}, {ID: "o3", Email: " A@EXAMPLE.com"}}
	got := ordersOfEmail(orders, " A@Example.com ")
	if len(got) != 2 || got[0].ID != "o1" || got[1].ID != "o3" {
		t.Errorf("the orders of \" A@Example.com \" are %v, want o1 and o3", got)
	}
	if got := ordersOfEmail(orders, "c@example.com"); len(got) != 0 {
		t.Errorf("an address with no orders found %v", got)
	}
}
