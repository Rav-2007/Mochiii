package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"mochiii/protocol"
)

// A PLAN CARD ANSWERED WITH A CHANGE (S6). The person's no to a swarm's plan
// may say what to change (protocol.SwarmPlanAnswer.Revise, the terminal's e
// key). The master is then told to plan again with it, instead of the swarm
// ending: confirmPlan returns swarmPlanChange as its error, which the plan
// tool hands back to the master as the call's result, with nothing started
// and nothing recorded as declined.
//
// Read only from the person's own no to a plan card: a yes carries no change,
// a no from anywhere else (an expired wait, a malformed answer, the auto rule)
// carries none, and no other question has a plan to change.

// planRevision is the change a verified answer to req asks for, "" when it
// asks for none.
func planRevision(req protocol.ToolApprovalRequest, decision, cause string, raw json.RawMessage) string {
	if req.SwarmPlan == nil || decision != protocol.ApprovalDeny || cause != denyByUser {
		return ""
	}
	var a protocol.SwarmPlanAnswer
	if json.Unmarshal(raw, &a) != nil {
		return ""
	}
	return cleanPlanChange(a.Revise)
}

// cleanPlanChange is a change as the master is given it: one line, no control
// or direction-changing characters, at most protocol.SwarmReviseMax
// characters.
func cleanPlanChange(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == '\u200b' || r == '\ufeff':
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > protocol.SwarmReviseMax {
		s = string(r[:protocol.SwarmReviseMax-1]) + "…"
	}
	return s
}

// swarmPlanChange is a plan card's no that asks for a new plan.
type swarmPlanChange struct{ note string }

func (c swarmPlanChange) Error() string {
	return fmt.Sprintf("the person read this plan and wants it changed before anything starts: %q. "+
		"Nothing was started. Make a new plan that does what they asked and call plan with it.", c.note)
}

// planAnswer is what confirmPlan returns for an answer to the plan card: yes,
// a change to plan again with, or a plain no.
func planAnswer(d approvalDecision) (bool, error) {
	switch {
	case d.approved():
		return true, nil
	case d.Revise != "":
		return false, swarmPlanChange{note: d.Revise}
	}
	return false, nil
}
