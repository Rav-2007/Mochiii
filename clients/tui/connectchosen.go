package tui

import (
	"fmt"
	"strings"

	"mochiii/protocol"
)

// THE USER'S OWN CHOICE OUTRANKS THE KEY'S DEFAULT (2026-10-25). After a new key
// the daemon goes on routing to the model picked with /model -- its log says
// "reason=user-selected tier" -- so "Ready — prompts go to <the key's default>"
// was false: the owner read "prompts go to minimaxai/minimax-m3.1-flash" while
// every prompt went to nvidia/nemotron-3-ultra-550b-a55b, as the line under the
// prompt said.
//
// In a file of its own, so that connect.go keeps its lines where they were:
// the retrieval eval reads the repository in 40-line windows.

// modelLineFor is connectModelLine for a report shown while chosen -- the model
// picked with /model, or "" -- is in force.
func modelLineFor(r protocol.ConnectResponse, chosen string) string {
	model, chosen := sanitizeText(r.Model), sanitizeText(chosen)
	if model == "" || chosen == "" || chosen == model {
		return connectModelLine(r)
	}
	answered := "answered a test request on"
	if !r.ModelTested {
		answered = "got NO answer to a test request to"
	}
	return fmt.Sprintf("\n\nPrompts still go to %s, the model you chose: /model switches. "+
		"This key %s %s; %d models are available: /model lists them.", chosen, answered, model, r.ModelCount)
}

// connectedText is the report of a key that works: one fact to a row, under the
// provider. The provider's own words (Detail) are left out when all they say is
// that this model answered, which the model's row says (2026-12-19: the owner's
// screen said it twice, in six lines of one grey).
func connectedText(r protocol.ConnectResponse, chosen string) string {
	rows := []string{"✓ Connected to " + providerLabel(r.APIBase) + "."}
	detail, model := sanitizeText(r.Detail), sanitizeText(r.Model)
	if detail != "" && !(r.ModelTested && model != "" && strings.Contains(detail, "answered a test request to "+model)) {
		rows = append(rows, capitalize(detail))
	}
	if r.InUse {
		rows = append(rows, fmt.Sprintf("Key %s is in use now — no restart needed.", r.MaskedKey))
	} else {
		rows[0] = strings.TrimPrefix(rows[0], "✓ ") // it works, and it is not what is used
		rows = append(rows, fmt.Sprintf("Key %s is stored, but it is NOT what this daemon is sending.", r.MaskedKey))
	}
	if line := strings.TrimSpace(modelLineFor(r, chosen)); line != "" {
		says, offers, two := strings.Cut(line, ". ") // a model's id has no space after a dot
		if !two {
			rows = append(rows, line)
		} else {
			rows = append(rows, says+".", offers)
		}
	}
	return strings.Join(rows, "\n  ")
}
