package notify

import "strings"

// Unsubscribed is the addresses that asked for no more mail.
type Unsubscribed []string

// Has says whether email asked for no more mail (docs/emails.md).
func (u Unsubscribed) Has(email string) bool {
	for _, s := range u {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(email)) {
			return true
		}
	}
	return false
}
