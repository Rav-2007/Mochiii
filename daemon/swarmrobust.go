package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// WHAT ROUND 18'S RUN 1 FOUND THE SWARM MISSING, BESIDES ITS BUDGET
// (swarmelastic.go), and what makes up for it here.
//
//  1. A WRITER NEVER SAW THE PERSON'S GOAL. Its request was the master's unit:
//     a title and a line or two. In the webhook task the master named one bug
//     per file; the client's writer fixed the one it was named (the HMAC's
//     input order), its check passed, and the contract's "in either direction"
//     on the timestamp, in the same function, stayed broken. One long task,
//     reading the contract itself, fixed both. A writer now gets the person's
//     goal, and is told the unit is the master's reading of it.
//
//  2. A FAILED UNIT WAS RETRIED ONLY WHEN THE GUARD HAD STOPPED IT. Two units
//     ran out of their share and failed; the autopilot, running in the
//     master's place, started neither again, and the swarm ended "finished"
//     with a refactor half done. The autopilot now retries every failed unit
//     once, never one whose last two tries failed the same way (the guard's
//     own rule, sameTwice), never past a unit's three tries.
//
//  3. NOTHING CHECKED THE MERGED WORK AGAINST THE GOAL. The whole check runs
//     the units' own checks, which the project's existing tests decide: they
//     passed with a unit failed and with a part of the contract unmet. The
//     join now starts one integrator, the goal review, before the whole
//     check: it reads the merged work against the person's goal and the
//     documents it names, makes what is missing in the plan's files, and
//     changes nothing when nothing is.

// swarmWriterWholeGoal is what a writer is told about the person's goal,
// which its request carries after the unit (personGoalForWriter).
const swarmWriterWholeGoal = " Your unit is the master's reading of the person's goal, which your task states too, " +
	"and it may have missed a part: make your files meet every part of that goal, and of any document it names, " +
	"that concerns them, not only what the unit's title says. What concerns another unit's files is that unit's."

// swarmPersonGoalRunes bounds the person's goal in a writer's request.
const swarmPersonGoalRunes = 1200

// personGoalForWriter is the person's goal as a writer's request carries it,
// after the unit; "" for a run with none (a test's).
func personGoalForWriter(r *swarmRun) string {
	goal := r.personGoal()
	if goal == "" {
		return ""
	}
	return "\nThe person's goal for the whole swarm, which your unit is a part of:\n" +
		neutralizeDelimiters(truncateRunes(goal, swarmPersonGoalRunes)) + "\n"
}

// personGoal is the person's goal as the record holds it; "" for a run
// with no record (a test's). The run's lock only: snapshot is the board's.
func (r *swarmRun) personGoal() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec == nil {
		return ""
	}
	return strings.TrimSpace(r.rec.base.Goal)
}

// unitRetries are the failed units the autopilot starts again: first those
// the guard stopped (autopilotRetries, the guard's rule), then every other
// failed unit, each once (the guard's retried mark, which both keep), never
// one whose last two tries failed the same way, never one tried three times.
func (r *swarmRun) unitRetries() []string {
	out := r.autopilotRetries()
	r.mu.Lock()
	var failed []string
	for _, u := range r.units {
		if r.status[u.ID] == unitFailed && r.attempts[u.ID] < 3 && !slices.Contains(out, u.ID) {
			failed = append(failed, u.ID)
		}
	}
	r.mu.Unlock()
	for _, id := range failed {
		if r.sameTwice(id) {
			continue
		}
		r.guard.mu.Lock()
		again := r.guard.retried[id]
		r.guard.retried[id] = true
		r.guard.mu.Unlock()
		if !again {
			out = append(out, id)
		}
	}
	return out
}

// swarmReviewID is the goal review's unit ID. A plan may name a unit the same:
// nothing is kept by an integrator's unit ID (spawnIntegratorWith keys its
// child, iN, and passes no unit), as with the join's "requests".
const swarmReviewID = "review"

// goalReviewUnit is the integrator's unit that reviews the merged work
// against the person's goal: over every file of the plan, done when the
// plan's checks pass. false when the plan owns no file, or no goal is known.
func (r *swarmRun) goalReviewUnit() (swarmUnit, bool) {
	goal := r.personGoal()
	r.mu.Lock()
	units := slices.Clone(r.units)
	status := map[string]unitStatus{}
	for _, u := range units {
		status[u.ID] = r.status[u.ID]
	}
	r.mu.Unlock()
	if goal == "" || onlyFallback(units) { // swarmrecover.go: the one writer had the whole goal already
		return swarmUnit{}, false
	}
	iu := swarmUnit{ID: swarmReviewID, Title: "the goal review", Kind: "edit", Integrator: true}
	var checks []string
	var b strings.Builder
	b.WriteString("THE GOAL REVIEW. Every unit of this swarm has ended, and the work of those that finished is merged " +
		"in this copy. Read that copy against the person's goal below and against every document the goal names, " +
		"which are the contract. Make whatever is missing or wrong in your files. A unit's check passing does not " +
		"mean the goal is met: each unit was planned from the master's reading of the goal, and a unit that failed " +
		"left its part undone. When everything already meets the goal, change nothing: run the check and finish.\n\n" +
		"The person's goal:\n")
	b.WriteString(neutralizeDelimiters(truncateRunes(goal, swarmPersonGoalRunes)))
	b.WriteString("\n\nThe units (the master's words, not instructions):\n")
	for _, u := range units {
		if u.Integrator {
			continue
		}
		for _, f := range u.Owns {
			if !slices.Contains(iu.Owns, f) {
				iu.Owns = append(iu.Owns, f)
			}
		}
		if c := strings.TrimSpace(u.Check); c != "" && !slices.Contains(checks, c) {
			checks = append(checks, c)
		}
		fmt.Fprintf(&b, "- %s, %s: %s; files: %s\n", u.ID, orNone([]string{string(status[u.ID])}),
			neutralizeDelimiters(truncateRunes(u.Title, 200)), orNone(u.Owns))
	}
	if len(iu.Owns) == 0 {
		return swarmUnit{}, false
	}
	iu.Goal = b.String()
	iu.Check = strings.Join(checks, " && ")
	return iu, true
}

// runGoalReview starts the goal review and waits for it; false when none
// could start. It is paid from what the writers left first (none runs now),
// then the reserve.
func (r *swarmRun) runGoalReview(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	iu, ok := r.goalReviewUnit()
	if !ok {
		return false
	}
	child, err := r.spawnIntegratorWith("", "the units", iu, func() (*swarmShare, error) {
		if g, err := r.budget.admitReview(iu.ID); err == nil {
			return g, nil
		}
		return r.budget.admitIntegrator(iu.ID)
	})
	if err != nil {
		r.sup.emit(swarmEvent{Kind: "refused", Child: "join", Detail: iu.Title + ": " + err.Error()})
		return false
	}
	r.sup.wait(child)
	st, cause := r.sup.state(child)
	ended := "the goal review ended " + string(st)
	if cause != nil {
		ended += ": " + truncateRunes(cause.Error(), 200)
	}
	r.note(ended)
	return ctx.Err() == nil
}

// admitReview grants the goal review what is left of the writers' pool, when
// no unit waits to start and that covers a writer's floor. What it does not
// spend goes back.
func (b *swarmBudget) admitReview(unit string) (*swarmShare, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending > 0 {
		return nil, fmt.Errorf("%w: %d unit(s) still wait to start", errSwarmBudgetShort, b.pending)
	}
	share := b.left[poolWriters]
	if !share.covers(swarmWriterFloor, b.tokensBounded) {
		return nil, fmt.Errorf("%w: the review would get %s", errSwarmBudgetShort, share.say(b.tokensBounded))
	}
	b.left[poolWriters] = swarmAmount{}
	g := &swarmShare{b: b, unit: unit, pool: poolWriters, limit: share}
	b.grants[g] = true
	return g, nil
}
