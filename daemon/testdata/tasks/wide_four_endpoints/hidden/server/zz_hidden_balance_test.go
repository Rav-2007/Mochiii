package server

import (
	"net/http"
	"testing"

	"example.com/shipdesk/model"
)

func TestHiddenOrderBalance(t *testing.T) {
	s := newTestServer()
	o := hiddenPaidOrder(t, s)
	if _, err := s.store.Refund(o.ID, 300, "dented"); err != nil {
		t.Fatal(err)
	}
	code, got := do(t, s, "GET", "/v1/orders/"+o.ID+"/balance", "")
	if code != http.StatusOK || got["paid_cents"] != 950.0 || got["refunded_cents"] != 300.0 || got["balance_cents"] != 650.0 {
		t.Fatalf("paid 950, refunded 300: %d %v", code, got)
	}
	unpaid := s.store.CreateOrder(model.Order{CustomerID: "c2", Email: "b@example.com",
		Lines: []model.Line{{SKU: "cup", Quantity: 2, UnitCents: 400}}})
	code, got = do(t, s, "GET", "/v1/orders/"+unpaid.ID+"/balance", "")
	if code != http.StatusOK || got["paid_cents"] != 0.0 || got["balance_cents"] != 0.0 {
		t.Errorf("an order not paid yet: %d %v, want paid 0, balance 0", code, got)
	}
	if code, _ := do(t, s, "GET", "/v1/orders/nope/balance", ""); code != http.StatusNotFound {
		t.Errorf("an order that does not exist: %d, want 404", code)
	}
}
