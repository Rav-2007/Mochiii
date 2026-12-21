package client

import (
	"net/http"
	"testing"
	"time"
)

func TestHiddenVerifyWebhook(t *testing.T) {
	const body, sig = `{"type":"order.shipped","order_id":"ord_0001"}`, "3eaf44e87f1c98442aa728789fefa4475623a747e6ad615b5b27f4abaf7c780d"
	signed := time.Unix(1772442000, 0)
	for _, c := range []struct {
		name, body, sig string
		now             time.Time
		want            error
	}{
		{"right", body, "v1=" + sig, signed, nil},
		{"four minutes late", body, "v1=" + sig, signed.Add(4 * time.Minute), nil},
		{"four minutes early", body, "v1=" + sig, signed.Add(-4 * time.Minute), nil},
		{"six minutes late", body, "v1=" + sig, signed.Add(6 * time.Minute), ErrStale},
		{"six minutes early", body, "v1=" + sig, signed.Add(-6 * time.Minute), ErrStale},
		{"another body", "{}", "v1=" + sig, signed, ErrBadSignature},
		{"no version", body, sig, signed, ErrBadSignature},
	} {
		h := http.Header{}
		h.Set("Shipdesk-Timestamp", "1772442000")
		h.Set("Shipdesk-Signature", c.sig)
		if err := VerifyWebhook(h, []byte(c.body), []byte("s"), c.now); err != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}
