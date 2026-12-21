package client

import (
	"context"
	"net/http"
	"testing"
)

func TestHiddenOneKeyForEveryTry(t *testing.T) {
	var keys []string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if keys = append(keys, r.Header.Get("Idempotency-Key")); len(keys) < 3 {
			answer(w, 503, "")
			return
		}
		answer(w, 201, `{"id":"ord_0001"}`)
	})
	for i := 0; i < 2; i++ {
		if _, err := c.CreateOrder(context.Background(), NewOrder{CustomerID: "c1"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(keys) != 4 || keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] || keys[2] == keys[3] {
		t.Errorf("keys = %q: one call has one key, and two calls have two", keys)
	}
}
