package server

import (
	"net/http"
	"testing"
)

func TestHiddenListShipments(t *testing.T) {
	s := newTestServer()
	o := hiddenPaidOrder(t, s)
	code, got := do(t, s, "GET", "/v1/orders/"+o.ID+"/shipments", "")
	if list, ok := got["shipments"].([]any); code != http.StatusOK || !ok || len(list) != 0 {
		t.Fatalf("an order with no shipments: %d %v, want 200 and an empty list", code, got)
	}
	for _, tr := range []string{"1Z1", "1Z2"} {
		if _, err := s.store.AddShipment(o.ID, "ups", tr); err != nil {
			t.Fatal(err)
		}
	}
	code, got = do(t, s, "GET", "/v1/orders/"+o.ID+"/shipments", "")
	list, _ := got["shipments"].([]any)
	if code != http.StatusOK || len(list) != 2 {
		t.Fatalf("two shipments: %d %v", code, got)
	}
	if first, _ := list[0].(map[string]any); first["tracking"] != "1Z1" || first["carrier"] != "ups" {
		t.Errorf("the first shipment is %v, want ups 1Z1, oldest first", list[0])
	}
	if code, _ := do(t, s, "GET", "/v1/orders/nope/shipments", ""); code != http.StatusNotFound {
		t.Errorf("an order that does not exist: %d, want 404", code)
	}
}
