package main

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"mochiii/protocol"
)

// A TURN THAT STOPS AT A SIZE LIMIT IS NOT A TURN THAT FAILED (owner,
// 2026-12-22, a Windows screenshot: eight files written, then "this task ran
// out of time before finishing", the prompt back and the task a third done).
//
// Two things made that stop come early and stay stopped:
//
//  1. THE CLOCK RAN WHILE NOBODY WORKED. turn_timeout_seconds bounds how long
//     the MACHINE may work, which is why the time a person spends at an
//     approval prompt is given back (dispatchToolCall). A rate-limited
//     provider is the same kind of wait -- nothing runs, nothing is billed --
//     and on a congested free provider (NVIDIA, measured: constant 429s on one
//     key) a turn could spend half its ten minutes being told to wait. Those
//     waits are now given back too: streamWithRetry's (counted through the
//     retry notice, withWaitCredit) and waitOutProvider's (patience.go).
//
//  2. NOTHING CARRIED THE WORK ON. A turn's limits are its size, chosen so one
//     question cannot run away; a task bigger than one turn is not a runaway.
//     The stop now says, in protocol.IncompleteInfo.Continuable, when a new
//     turn that says "continue" would simply carry on -- and the terminal does
//     that by itself while auto-approve is on (clients/tui/carryon.go), which
//     is the patient-user arm that measured best in Round 4 (4/6 against long
//     tasks' 3/6). A fresh turn, not a longer one: it starts from the files as
//     they now are (edits without a working copy reach the disk only when the
//     turn ends) and from a short record of what was done, so its cost does
//     not grow with everything the last turn read.

// waitCreditKey carries a turn's count of time spent waiting out a rate limit.
type waitCreditKey struct{}

// withWaitCredit returns ctx with a counter the turn's rate-limit waits add
// to. The retry notice already in ctx is still called.
func withWaitCredit(ctx context.Context) context.Context {
	credit := new(atomic.Int64)
	prev, _ := ctx.Value(retryNoticeKey{}).(func(time.Duration))
	ctx = withRetryNotice(ctx, func(wait time.Duration) {
		credit.Add(int64(wait))
		if prev != nil {
			prev(wait)
		}
	})
	return context.WithValue(ctx, waitCreditKey{}, credit)
}

// takeWaitCredit is the rate-limit waiting not yet given back, now taken.
func takeWaitCredit(ctx context.Context) time.Duration {
	credit, _ := ctx.Value(waitCreditKey{}).(*atomic.Int64)
	if credit == nil {
		return 0
	}
	return time.Duration(credit.Swap(0))
}

// stopCheck is budgetStop with the turn's provider waits given back first,
// and the stop marked when a new turn could carry it on.
//
// A long task's segment runs on its RUN's deadline, which the run keeps for
// itself; its waits are not moved here.
func (s *Server) stopCheck(ctx context.Context, turn *agentTurn, bud *budget) *protocol.IncompleteInfo {
	if wait := takeWaitCredit(ctx); wait > 0 && !bud.segment {
		bud.deadline = bud.deadline.Add(wait)
		s.logger.Printf("agent: %s spent waiting on a rate limit is given back to the turn's time", wait.Round(time.Second))
	}
	return s.carryable(turn, *bud, s.budgetStop(turn, *bud))
}

// carryable marks stop Continuable when it is one of the turn's size limits
// in an ordinary agent turn that has done work. Everything else stays as it
// was: a model repeating itself or finding nothing new would only do it again,
// a spending limit is the person's to lift, and a plan, spec or long-task
// turn carried on as an ordinary one would lose what its mode withholds.
func (s *Server) carryable(turn *agentTurn, bud budget, stop *protocol.IncompleteInfo) *protocol.IncompleteInfo {
	if stop == nil || stop.Reason != protocol.IncompleteAgentBudget || turn.calls == 0 ||
		!continuableMode(turn.mode) || bud.segment || bud.taskCheck != nil || bud.deadlineIsPhaseShare ||
		turn.repeats >= maxIdenticalRepeats || turn.stall >= stallStopAt {
		return stop
	}
	if bud.spend != nil && bud.spend() != nil {
		return stop
	}
	stop.Continuable = true
	return stop
}

// continuableMode reports an ordinary agent turn: no mode, or the approval
// modes VS Code sends ("auto", "manual"). Never plan, spec, check, build,
// instructions or a long task's.
func continuableMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", modeAuto, modeManual:
		return true
	}
	return false
}
