package worker

import "testing"

func TestHiddenRemindedAlready(t *testing.T) {
	sent := []string{"A@example.com", "b@example.com "}
	if !remindedAlready(sent, " a@EXAMPLE.com") || !remindedAlready(sent, "B@example.com") {
		t.Error("an address reminded already, typed another way, was not found")
	}
	if remindedAlready(sent, "c@example.com") {
		t.Error("an address never reminded was found")
	}
}
