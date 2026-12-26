package notify

import "testing"

func TestHiddenUnsubscribedHas(t *testing.T) {
	u := Unsubscribed{"a@example.com ", " B@Example.com"}
	if !u.Has("A@EXAMPLE.COM") || !u.Has("b@example.com ") {
		t.Error("an address that unsubscribed, typed another way, was not found")
	}
	if u.Has("c@example.com") {
		t.Error("an address that never unsubscribed was found")
	}
}
