package worker

// remindedAlready says whether email is among the addresses already reminded
// in this run (docs/emails.md).
func remindedAlready(sent []string, email string) bool {
	for _, s := range sent {
		if s == email {
			return true
		}
	}
	return false
}
