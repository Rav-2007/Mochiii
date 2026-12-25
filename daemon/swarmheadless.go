package main

import (
	"context"
	"fmt"

	"mochiii/protocol"
)

// A SWARM WITH NO TERMINAL (S8; docs/SWARM_DESIGN.md, "Headless"):
// `mochiii --swarm "<goal>"` runs the same swarm on an unattended connection.
//
//   - No plan card: running --swarm is the person's yes to the plan and to the
//     swarm grant, as pressing enter on the card is in the terminal. Every plan
//     the master makes is taken, and the first gives the grant.
//   - Never asked: a question the grant does not cover still goes to the
//     client, which refuses it as a headless run refuses every question its
//     flags do not allow -- only that worker is told no; the others go on.
//   - --allow still decides: the grant does not cover what a headless run's
//     flags decide -- a command, the network, a third-party server
//     (leftToTheFlags) -- so each goes to the client, which answers from
//     --allow at once. Without that, a swarm would run commands that a run
//     without --allow run never does.
//   - Its limit is its budget: --max-usd and --max-calls are the swarm's
//     budget, not the connection's limits, which a swarm request is refused
//     with (swarmRequestRefused).
//   - Checks the sandbox runs: an unattended writer is never offered
//     run_command (unattendedWithholds), so a unit is done only by a check
//     sandbox_exec runs, and a plan naming any other is refused with why
//     (unattendedCheckRefusal).
//
// Every event already carries its worker's name (ToolActivity.Agent), and the
// swarm's status streams as it changes: stream-json passes both on.

// planCardFor is the swarm's plan card; for an unattended connection, none:
// takePlanUnattended.
func planCardFor(ctx context.Context, t *swarmTurn) func(context.Context, []swarmUnit) (bool, error) {
	if connFlagsOf(ctx).unattended {
		return t.takePlanUnattended
	}
	return t.confirmPlan
}

// takePlanUnattended takes every plan, and the first gives the swarm grant, as
// the first yes on a plan card does (confirmPlan): without it every worker's
// call -- each edit proposed, each finish_task -- would go to a client whose
// flags say nothing of them, and be refused.
func (t *swarmTurn) takePlanUnattended(context.Context, []swarmUnit) (bool, error) {
	if t.q.grant.Load() == nil {
		id := ""
		if r := t.status.run.Load(); r != nil {
			id = r.snapshot().ID
		}
		t.q.setGrant(&swarmGrant{swarm: id, unattended: true})
	}
	return true, nil
}

// swarmUnattendedChecks is told to an unattended swarm's master.
const swarmUnattendedChecks = "This swarm runs unattended: its writers run commands only with sandbox_exec, one " +
	"program and its arguments, no shell. Give every unit a check sandbox_exec runs (such as go test ./pkg/... or " +
	"npm test); a plan naming any other check is refused."

// unattendedCheckRefusal is the swarm's check refusal: nil for a swarm a
// person watches, whose writers may run any check with run_command; for an
// unattended one, why sandbox_exec would not run a unit's check, or "".
func unattendedCheckRefusal(ctx context.Context, s *Server) func(check string) string {
	if !connFlagsOf(ctx).unattended {
		return nil
	}
	return func(check string) string {
		words, why := execWords(check)
		if why == "" && len(words) == 0 {
			return "it has no check, and an unattended unit is done only when its check passes in the sandbox"
		}
		if why == "" {
			why = s.execCommandRefusal(words)
		}
		if why == "" {
			return ""
		}
		return fmt.Sprintf("its check `%s` cannot run unattended, where writers run commands only with "+
			"sandbox_exec: %s", check, why)
	}
}

// checksRefused is why a plan's units cannot be done unattended, or "".
func (r *swarmRun) checksRefused(units []swarmUnit) string {
	if r.checkRefusal == nil {
		return ""
	}
	for _, u := range units {
		if why := r.checkRefusal(u.Check); why != "" {
			return fmt.Sprintf("unit %s: %s", u.ID, why)
		}
	}
	return ""
}

// leftToTheFlags reports whether req is a call a headless run's --allow
// decides (clients/tui/headless.go, answerFor): a command, the network, a
// third-party server. An unattended swarm's grant answers none of them.
func leftToTheFlags(req protocol.ToolApprovalRequest) bool {
	return req.ExecutesCode || req.LaunchesSubprocess || req.ReachesNetwork || req.Lane != protocol.LaneFirstParty
}
