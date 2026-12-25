package client

import "testing"

func TestHiddenEmailsMatch(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"a@example.com", "a@example.com", true},
		{" A@Example.com ", "a@example.com", true},
		{"a@example.com", "A@EXAMPLE.COM\t", true},
		{"a@example.com", "b@example.com", false},
		{"a@example.com", "a@example.org", false},
	} {
		if got := EmailsMatch(c.a, c.b); got != c.same {
			t.Errorf("EmailsMatch(%q, %q) = %v, want %v", c.a, c.b, got, c.same)
		}
	}
}
