package worker

import "strings"

// remindedAlready says whether email is among the addresses already reminded
// in this run (docs/emails.md).
func remindedAlready(sent []string, email string) bool {
	for _, s := range sent {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(email)) {
			return true
		}
	}
	return false
}
