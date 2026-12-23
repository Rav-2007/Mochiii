package main

import (
	"context"
	"fmt"

	"mochiii/protocol"
)

// WHERE THE SUPERVISOR MEETS THE LANES AND THE QUESTIONS (swarmlanes.go,
// swarmbus.go): what keeps a child's lease honest, and what the master hears
// of the lanes.
//
// A LEASE RENEWS ON EVERY SIGN OF LIFE, not only when a call starts: one model
// call may stream for up to requestTimeout, and a lease of swarmLeaseTTL that
// renewed only at the call's start would stop a healthy long think as stuck.
// So the streaming callbacks a child's loop is given (its tokens, its
// reasoning, its tool activity) each renew it -- renewingStream.
//
// A QUESTION TO THE PERSON IS A WAIT, like a lane: the child that asked is not
// making progress, and must not be stopped for it. leaseApprover freezes the
// lease for as long as the question is open.

// renewingStream wraps a child's streaming callbacks so each one renews its
// lease. A nil callback stays nil.
type renewingStream struct {
	onToken     func(string) error
	onReasoning func(string)
	onActivity  func(protocol.ToolActivity)
}

func (s *swarmSupervisor) renewing(id string, cb renewingStream) renewingStream {
	out := renewingStream{}
	if cb.onToken != nil {
		out.onToken = func(t string) error { s.renew(id); return cb.onToken(t) }
	} else {
		out.onToken = func(string) error { s.renew(id); return nil }
	}
	if cb.onReasoning != nil {
		out.onReasoning = func(t string) { s.renew(id); cb.onReasoning(t) }
	} else {
		out.onReasoning = func(string) { s.renew(id) }
	}
	if cb.onActivity != nil {
		out.onActivity = func(a protocol.ToolActivity) { s.renew(id); cb.onActivity(a) }
	} else {
		out.onActivity = func(protocol.ToolActivity) { s.renew(id) }
	}
	return out
}

// leaseApprover is a child's approver whose questions freeze its lease.
type leaseApprover struct {
	inner approver
	sup   *swarmSupervisor
	id    string
}

func (a leaseApprover) Ask(ctx context.Context, req protocol.ToolApprovalRequest) approvalDecision {
	done := a.sup.waiting(a.id)
	defer done()
	return a.inner.Ask(ctx, req)
}

// laneHeard turns a change of a provider lane's width into an event for the
// master. A trip is never dropped as progress; the provider's address is not
// in it (laneEvent: a line a client shows names no provider).
func (r *swarmRun) laneHeard(ev laneEvent) {
	kind := "lane"
	if ev.Kind == laneTrip {
		kind = "breaker"
	}
	detail := fmt.Sprintf("provider lane %d→%d", ev.From, ev.To)
	if ev.Reason != "" {
		detail += ": " + ev.Reason
	}
	r.sup.emit(swarmEvent{Kind: kind, Child: "swarm", Detail: detail})
}
