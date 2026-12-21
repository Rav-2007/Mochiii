package server

import "testing"

func TestHiddenTheTestWebhook(t *testing.T) {
	_, out := do(t, newTestServer(), "POST", "/v1/webhooks/test", `{"type":"ping"}`)
	if out["Shipdesk-Timestamp"] != "1772442000" || out["Shipdesk-Signature"] != "v1=2f6591417f4e3d64440c7e5a405c74c2c48bce1993c743df1b3d3d9f55455ef1" {
		t.Errorf("headers = %v", out)
	}
}
