package client

import "strings"

// EmailsMatch says whether a and b are the same address (docs/emails.md).
func EmailsMatch(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}
