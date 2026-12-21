package errcode

import "testing"

func TestHiddenRetryable(t *testing.T) {
	for code, want := range map[string]bool{"invalid_request": false, "unauthorized": false, "not_found": false,
		"conflict": false, "already_refunded": false, "rate_limited": true, "internal": false, "unavailable": true,
		"timeout": true, "store_busy": true, "": false, "brand_new": false} {
		if Retryable(code) != want {
			t.Errorf("Retryable(%q) = %v", code, !want)
		}
	}
}
