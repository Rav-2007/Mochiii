package server

import (
	"net/http"
	"testing"
	"time"

	"example.com/shipdesk/store"
)

func TestHiddenOnHold(t *testing.T) {
	now := fixed()
	clock := func() time.Time { return now }
	s := New(store.New(clock), clock, []byte("secret"))
	move := func(id, to string) int {
		code, _ := do(t, s, "POST", "/v1/orders/"+id+"/status", `{"status":"`+to+`"}`)
		return code
	}
	do(t, s, "POST", "/v1/orders", mug)
	if code := move("ord_0001", "on_hold"); code != http.StatusConflict {
		t.Errorf("new to on_hold = %d, want 409", code)
	}
	move("ord_0001", "paid")
	_, before := do(t, s, "GET", "/v1/orders/ord_0001", "")
	if code := move("ord_0001", "on_hold"); code != 200 {
		t.Fatalf("paid to on_hold = %d", code)
	}
	_, out := do(t, s, "GET", "/v1/reports/summary", "")
	held := false
	for _, r := range out["rows"].([]any) {
		row := r.(map[string]any)
		held = held || row["status"] == "on_hold" && row["count"] == 1.0
	}
	if !held {
		t.Errorf("the summary does not count the order on hold: %v", out)
	}
	if code := move("ord_0001", "packed"); code != http.StatusConflict {
		t.Errorf("on_hold to packed = %d, want 409", code)
	}
	now = now.Add(48 * time.Hour)
	if code := move("ord_0001", "paid"); code != 200 {
		t.Fatalf("on_hold to paid = %d", code)
	}
	if _, after := do(t, s, "GET", "/v1/orders/ord_0001", ""); after["paid_at"] != before["paid_at"] {
		t.Errorf("taking it off hold changed when it was paid: %v, was %v", after["paid_at"], before["paid_at"])
	}
	move("ord_0001", "packed")
	if code := move("ord_0001", "on_hold"); code != 200 {
		t.Errorf("packed to on_hold = %d", code)
	}
	if code := move("ord_0001", "cancelled"); code != 200 {
		t.Errorf("on_hold to cancelled = %d", code)
	}
}
