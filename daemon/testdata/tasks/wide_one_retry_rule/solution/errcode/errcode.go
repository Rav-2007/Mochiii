// Package errcode knows the API's error codes (docs/errors.md).
package errcode

// Retryable reports whether sending the same thing again could help. A code
// that is not in the table is not tried again.
func Retryable(code string) bool {
	switch code {
	case "rate_limited", "unavailable", "timeout", "store_busy":
		return true
	}
	return false
}
