package client

import (
	"context"
	"net/http"
	"testing"
)

func TestHiddenTheClientFollowsTheTable(t *testing.T) {
	for code, want := range map[string]int{"internal": 1, "conflict": 1, "store_busy": 4, "timeout": 4} {
		calls := 0
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			answer(w, 500, `{"error":{"code":"`+code+`","message":"m"}}`)
		})
		if _, err := c.Order(context.Background(), "ord_0001"); err == nil || calls != want {
			t.Errorf("%s: %d calls, want %d (%v)", code, calls, want, err)
		}
	}
}
