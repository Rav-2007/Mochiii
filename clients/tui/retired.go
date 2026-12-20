package tui

import "strings"

// retiredProvider reports whether raw is /provider, with anything or nothing
// after it. It was /connect under a second name until 2026-12-19, when the owner
// removed it. WHAT FOLLOWED IT COULD BE A KEY, so the old habit is answered here
// and is neither sent to the model as a question nor kept in the up-arrow
// recall. A command of the user's own by that name comes first.
func retiredProvider(raw string) bool {
	fields := strings.Fields(raw)
	return len(fields) > 0 && strings.EqualFold(fields[0], "/provider") && lookupSlash("provider") == nil
}

const retiredProviderNote = "/provider is now /connect: choose a provider, paste its key, choose a model. " +
	"Nothing you typed after it was sent or kept."
