package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"example.com/shipdesk/store"
)

func fixed() time.Time { return time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC) }

func newTestServer() *Server { return New(store.New(fixed), fixed, []byte("secret")) }

// do makes one call and reads its answer.
func do(t *testing.T, s *Server, method, path, body string, header ...string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v in %q", method, path, err, w.Body)
	}
	return w.Code, out
}

const mug = `{"customer_id":"c1","email":"a@example.com","lines":[{"sku":"mug","quantity":1,"unit_cents":950}]}`

func TestCreateAndGetOrder(t *testing.T) {
	s := newTestServer()
	code, o := do(t, s, "POST", "/v1/orders", mug)
	if code != http.StatusCreated || o["status"] != "new" {
		t.Fatalf("create = %d %v", code, o)
	}
	if code, got := do(t, s, "GET", "/v1/orders/ord_0001", ""); code != 200 || got["customer_id"] != "c1" {
		t.Errorf("get = %d %v", code, got)
	}
}

func TestTheSameKeyCreatesOneOrder(t *testing.T) {
	s := newTestServer()
	do(t, s, "POST", "/v1/orders", mug, "Idempotency-Key", "k1")
	_, again := do(t, s, "POST", "/v1/orders", mug, "Idempotency-Key", "k1")
	if again["id"] != "ord_0001" {
		t.Errorf("the second answer is %v", again["id"])
	}
}

func TestAnOrderShipsWhenItIsPacked(t *testing.T) {
	s := newTestServer()
	do(t, s, "POST", "/v1/orders", mug)
	parcel := `{"carrier":"dhl","tracking":"AB1"}`
	if code, _ := do(t, s, "POST", "/v1/orders/ord_0001/shipments", parcel); code != http.StatusConflict {
		t.Errorf("shipping an unpaid order = %d", code)
	}
	for _, st := range []string{"paid", "packed"} {
		if code, out := do(t, s, "POST", "/v1/orders/ord_0001/status", `{"status":"`+st+`"}`); code != 200 {
			t.Fatalf("to %s = %d %v", st, code, out)
		}
	}
	if code, _ := do(t, s, "POST", "/v1/orders/ord_0001/shipments", parcel); code != http.StatusCreated {
		t.Errorf("shipping a packed order = %d", code)
	}
}

func TestListOrdersOnOnePage(t *testing.T) {
	s := newTestServer()
	do(t, s, "POST", "/v1/orders", mug)
	do(t, s, "POST", "/v1/orders", mug)
	_, page := do(t, s, "GET", "/v1/orders?limit=5", "")
	if items := page["items"].([]any); len(items) != 2 || page["next"] != "" {
		t.Errorf("page = %v", page)
	}
}

func TestErrorsCarryTheirCode(t *testing.T) {
	code, out := do(t, newTestServer(), "GET", "/v1/orders/nope", "")
	body := out["error"].(map[string]any)
	if code != http.StatusNotFound || body["code"] != "not_found" || body["retryable"] != false {
		t.Errorf("= %d %v", code, out)
	}
}

func TestTheTestWebhookIsSigned(t *testing.T) {
	_, out := do(t, newTestServer(), "POST", "/v1/webhooks/test", `{"type":"ping"}`)
	if out["Shipdesk-Timestamp"] == "" || out["Shipdesk-Signature"] == "" {
		t.Errorf("headers = %v", out)
	}
}

func TestSummaryCountsByStatus(t *testing.T) {
	s := newTestServer()
	do(t, s, "POST", "/v1/orders", mug)
	_, out := do(t, s, "GET", "/v1/reports/summary", "")
	first := out["rows"].([]any)[0].(map[string]any)
	if first["status"] != "new" || first["count"] != 1.0 || first["cents"] != 950.0 {
		t.Errorf("first row = %v", first)
	}
}
