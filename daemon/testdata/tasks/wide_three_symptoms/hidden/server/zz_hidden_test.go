package server

import (
	"fmt"
	"testing"
)

func TestHiddenEveryOrderIsOnOnePage(t *testing.T) {
	for orders := 1; orders <= 7; orders++ {
		s := newTestServer()
		for i := 0; i < orders; i++ {
			do(t, s, "POST", "/v1/orders", mug)
		}
		for limit := 1; limit <= 4; limit++ {
			after, n := "", 0
			for pages := 0; pages < 10; pages++ {
				_, page := do(t, s, "GET", fmt.Sprintf("/v1/orders?limit=%d&after=%s", limit, after), "")
				items := page["items"].([]any)
				for _, it := range items {
					n++
					if id := it.(map[string]any)["id"]; id != fmt.Sprintf("ord_%04d", n) {
						t.Fatalf("%d orders, limit %d: item %d is %v", orders, limit, n, id)
					}
				}
				after = page["next"].(string)
				if after == "" {
					break
				}
				if after != items[len(items)-1].(map[string]any)["id"] {
					t.Fatalf("next is %s, not the last item's id", after)
				}
			}
			if n != orders {
				t.Errorf("%d orders, limit %d: %d were on a page", orders, limit, n)
			}
		}
	}
}
