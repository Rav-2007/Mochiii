package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"mochiii/protocol"
)

// A SWARM CUT OFF COMES BACK WITH ONE YES (docs/SWARM_DESIGN.md, "Resuming").
//
// THE OWNER'S RULE, 2026-12-30: "One resume is enough in the swarm, not every
// yes to each agent in the orchestration." Until then a resumed swarm had no
// grant (it lives in memory, swarmbus.go), and nothing gave it one: its plan was
// already in the ledger, so no plan card came, and every edit and command of
// every worker was put to the person.
//
// TYPING /swarm resume IS THE YES. It is given to a swarm that has units, and
// units enter a ledger only after a yes to them (swarmmaster.go,
// swarmpropose.go, swarmrecover.go), so what is granted is the plan the person
// approved. It is the same grant and no wider: credentials, accounts, sends,
// deletes and any new plan still ask (swarmGrant.covers). A swarm cut off
// before its plan was approved has no units and gets no grant: its plan card
// comes as it always does.
//
// Nothing about permission is saved. The ledger says what was planned, never
// that it may run; the grant comes from the command.

// resumeGranted gives a resumed swarm its grant, and says in one line what the
// yes covers. Called before any reader or writer starts (swarmStart.OnRun).
func (t *swarmTurn) resumeGranted(ctx context.Context, r *swarmRun) {
	snap := r.snapshot()
	if len(snap.Units) == 0 {
		return
	}
	t.q.setGrant(&swarmGrant{swarm: snap.ID, unattended: connFlagsOf(ctx).unattended})
	spent, left := r.budget.totals()
	_ = t.q.conn.send(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, ToolActivity: &protocol.ToolActivity{
		Phase: protocol.ToolPhaseStep, Detail: "swarm",
		Tool: resumeLine(snap.Units, left.USD, spent.USD+left.USD) + ". " + protocol.SwarmGrantLine}})
}

// resumeLine is what a resume is about to do: "resuming: 1 done (kept) · 2 to
// do: the API, the tests · $0.31 of $0.50 left".
func resumeLine(units []swarmUnitView, left, total float64) string {
	done := 0
	var todo, failed []string
	for _, u := range units {
		name := u.Title
		if name == "" {
			name = u.ID
		}
		name = truncateRunes(strings.Join(strings.Fields(name), " "), 40)
		switch u.Status {
		case string(unitDone):
			done++
		case string(unitFailed):
			failed = append(failed, name)
		default:
			todo = append(todo, name)
		}
	}
	parts := []string{fmt.Sprintf("%d done (kept)", done)}
	named := func(names []string, what string) {
		if len(names) == 0 {
			return
		}
		const most = 4
		shown := strings.Join(names[:min(len(names), most)], ", ")
		if more := len(names) - most; more > 0 {
			shown += fmt.Sprintf(" and %d more", more)
		}
		parts = append(parts, fmt.Sprintf("%d %s: %s", len(names), what, shown))
	}
	named(todo, "to do")
	named(failed, "failed before")
	return "resuming: " + strings.Join(parts, " · ") + fmt.Sprintf(" · $%.2f of $%.2f left", max(left, 0), total)
}

// ONE RUN OF A SWARM AT A TIME. A second resume of a swarm that is still running
// in another terminal would start every unfinished unit again beside it, and the
// two would write one ledger over each other.

// swarmStoppingWait is how long a resume waits for the run before it to end: a
// terminal that was killed leaves its swarm stopping for a moment.
var swarmStoppingWait = 10 * time.Second

// swarmRunsNow reports whether swarm id is running in this workspace, and
// whether that run is already stopping.
func swarmRunsNow(root, id string) (running, stopping bool) {
	rs, ok := runningSwarmIn(root)
	if !ok || rs.run.rec == nil || rs.run.rec.base.ID != id {
		return false, false
	}
	return true, rs.run.sup.ctx.Err() != nil
}

// swarmFree says why swarm id cannot be resumed now, or nil.
func swarmFree(ctx context.Context, root, id string) error {
	deadline := time.Now().Add(swarmStoppingWait)
	for {
		running, stopping := swarmRunsNow(root, id)
		switch {
		case !running:
			return nil
		case !stopping:
			return fmt.Errorf("swarm %s is running now, in another terminal. /swarm stop all ends its workers", id)
		case time.Now().After(deadline):
			return fmt.Errorf("swarm %s is still stopping; try again in a moment", id)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// swarmStandsAs is how a review reports where a saved swarm stands: one cut off
// with its daemon still says running in its ledger (taskStandsAs, for a task).
func swarmStandsAs(root string, l *swarmLedger) string {
	if running, _ := swarmRunsNow(root, l.ID); l.State == swarmStateRunning && !running {
		return "interrupted"
	}
	return l.State
}

// swarmInterruptedStop is how a run that Mochiii's own shutdown cut is recorded,
// where a client that went away leaves its context's reason.
const swarmInterruptedStop = "interrupted: Mochiii stopped while the swarm ran"

// recordOutcome records how a run ended, telling a shutdown from a person.
func (s *Server) recordOutcome(ctx context.Context, r *swarmRun, err error) {
	state, detail := r.outcome(ctx, err)
	if state == swarmStateStopped && s.shutdownContext().Err() != nil {
		detail = swarmInterruptedStop
	}
	r.recordEnd(state, detail)
}

// swarmOffer is the workspace's latest swarm when it was cut off and has not
// been offered since; nil otherwise, and for a client that did not ask. The
// rules are taskOffer's: the latest only, a line and not a question, once per
// interruption, seven days at most, and never a failed handshake.
func (s *Server) swarmOffer(hs protocol.HandshakeRequest, now time.Time) *protocol.SwarmOffer {
	if !hs.HasCapability(protocol.CapSwarmOffer) {
		return nil
	}
	realRoot := s.realRootOrEmpty()
	if realRoot == "" {
		return nil
	}
	l, err := loadSwarmLedger(realRoot, protocol.SwarmLatest)
	if err != nil {
		if !errors.Is(err, errNoSwarms) {
			s.logger.Printf("swarm offer: %v", err)
		}
		return nil
	}
	if l.State != swarmStateRunning && l.State != swarmStateStopped {
		return nil // it ended by itself, and its user saw how
	}
	// A ledger that says running, of a swarm this daemon does not run, was cut
	// off with the daemon that ran it (taskoffer.go says why that can be trusted).
	if running, _ := swarmRunsNow(realRoot, l.ID); running || l.resumable() != nil || now.Sub(l.Updated) > taskOfferMaxAge {
		return nil
	}
	dir, err := swarmDir(realRoot, l.ID)
	if err != nil {
		return nil
	}
	stamp := l.Updated.UTC().Format(time.RFC3339Nano)
	if offeredAt(dir) == stamp {
		return nil
	}
	if err := writeTaskFile(dir, taskOfferedFile, []byte(stamp+"\n")); err != nil {
		s.logger.Printf("swarm offer: recording the offer of swarm %s failed: %v", l.ID, err)
	}
	o := &protocol.SwarmOffer{ID: l.ID, Goal: truncateRunes(l.Goal, 120), Updated: l.Updated, Units: len(l.Units),
		Interrupted: l.State == swarmStateRunning || l.Detail == swarmInterruptedStop}
	for _, u := range l.Units {
		if l.Status[u.ID] == unitDone {
			o.Done++
		}
	}
	return o
}

// offeredAt is the save a task's or a swarm's folder was last offered at; ""
// when it never was.
func offeredAt(dir string) string {
	data, size, err := readBoundedFile(filepath.Join(dir, taskOfferedFile), 128)
	if err != nil || size > 128 {
		return ""
	}
	return strings.TrimSpace(string(data))
}
