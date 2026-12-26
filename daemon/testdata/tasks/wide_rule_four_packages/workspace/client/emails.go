package client

// EmailsMatch says whether a and b are the same address (docs/emails.md).
func EmailsMatch(a, b string) bool {
	return a == b
}
