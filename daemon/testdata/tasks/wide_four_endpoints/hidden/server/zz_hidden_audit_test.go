package server

import (
	"net/http"
	"testing"
)

func TestHiddenOrderAudit(t *testing.T) {
	s := newTestServer()
	o := hiddenPaidOrder(t, s)
	code, got := do(t, s, "GET", "/v1/orders/"+o.ID+"/audit", "")
	list, _ := got["entries"].([]any)
	if code != http.StatusOK || len(list) == 0 {
		t.Fatalf("a paid order's audit: %d %v", code, got)
	}
	last, _ := list[len(list)-1].(map[string]any)
	if last["what"] != "new to paid" || last["at"] != "2026-03-02T09:00:00Z" {
		t.Errorf("the last entry is %v, want what=\"new to paid\" at=2026-03-02T09:00:00Z", last)
	}
	if code, _ := do(t, s, "GET", "/v1/orders/nope/audit", ""); code != http.StatusNotFound {
		t.Errorf("an order that does not exist: %d, want 404", code)
	}
}
