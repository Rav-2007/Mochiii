package server

import (
	"net/http"
	"testing"
)

func TestHiddenRefundReport(t *testing.T) {
	s := newTestServer()
	code, got := do(t, s, "GET", "/v1/reports/refunds", "")
	if code != http.StatusOK || got["count"] != 0.0 || got["cents"] != 0.0 {
		t.Fatalf("no refunds yet: %d %v", code, got)
	}
	a, b := hiddenPaidOrder(t, s), hiddenPaidOrder(t, s)
	for _, r := range []struct {
		id    string
		cents int64
	}{{a.ID, 100}, {a.ID, 250}, {b.ID, 950}} {
		if _, err := s.store.Refund(r.id, r.cents, "returned"); err != nil {
			t.Fatal(err)
		}
	}
	code, got = do(t, s, "GET", "/v1/reports/refunds", "")
	if code != http.StatusOK || got["count"] != 3.0 || got["cents"] != 1300.0 {
		t.Errorf("three refunds of 1300 cents: %d %v", code, got)
	}
}
