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
//     join now checks the merged work against the person's goal and the
//     documents it names, in one call (goalcheck.go), before the whole check;
//     only when that finds gaps does one integrator, the goal review, make
//     them in the plan's files. (Run 1 of round18-recover: a review that read
//     everything again cost 114k to 550k tokens a swarm and found nothing.)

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

// swarmReviewCalls is the most calls the goal review's writer is given: it
// works on the gaps the check named, not on the whole goal again.
const swarmReviewCalls = 16

// swarmGoalCheck checks the merged work against the goal (goalcheck.go):
// met, or its gaps, and the change it read. The real workers give it
// (swarmWorkers.goalCheckFor); nil checks nothing, so no review runs.
type swarmGoalCheck func(ctx context.Context, r *swarmRun, goal, units string) (met bool, gaps []string, change string, err error)

// reviewScope is what the goal review covers: the person's goal, the plan's
// units as the check is told them, and every file of the plan with the
// plan's checks. ok is false when no goal is known, the plan owns no file, or
// the one writer of a fallback had the whole goal already.
func (r *swarmRun) reviewScope() (goal, unitsText string, owns, checks []string, ok bool) {
	goal = r.personGoal()
	r.mu.Lock()
	units := slices.Clone(r.units)
	status := map[string]unitStatus{}
	for _, u := range units {
		status[u.ID] = r.status[u.ID]
	}
	r.mu.Unlock()
	if goal == "" || onlyFallback(units) { // swarmrecover.go: the one writer had the whole goal already
		return "", "", nil, nil, false
	}
	var b strings.Builder
	for _, u := range units {
		if u.Integrator {
			continue
		}
		for _, f := range u.Owns {
			if !slices.Contains(owns, f) {
				owns = append(owns, f)
			}
		}
		if c := strings.TrimSpace(u.Check); c != "" && !slices.Contains(checks, c) {
			checks = append(checks, c)
		}
		fmt.Fprintf(&b, "- %s, %s: %s; files: %s\n", u.ID, orNone([]string{string(status[u.ID])}),
			neutralizeDelimiters(truncateRunes(u.Title, 200)), orNone(u.Owns))
	}
	if len(owns) == 0 {
		return "", "", nil, nil, false
	}
	return goal, b.String(), owns, checks, true
}

// goalReviewUnit is the integrator's unit that makes what the goal check found
// missing, over every file of the plan, done when the plan's checks pass.
// false when there is no review to run (reviewScope).
func (r *swarmRun) goalReviewUnit(gaps []string, change string) (swarmUnit, bool) {
	goal, unitsText, owns, checks, ok := r.reviewScope()
	if !ok {
		return swarmUnit{}, false
	}
	iu := swarmUnit{ID: swarmReviewID, Title: "the goal review", Kind: "edit", Integrator: true, Owns: owns}
	var b strings.Builder
	b.WriteString("THE GOAL REVIEW. Every unit of this swarm has ended, and the work of those that finished is merged " +
		"in this copy. A check of that work against the person's goal and the documents it names found what may " +
		"still be missing:\n")
	for _, g := range gaps {
		b.WriteString("- " + neutralizeDelimiters(g) + "\n")
	}
	b.WriteString("\nMake each one that is real, in your files, and change nothing else; one that is not real " +
		"needs nothing, so say so in your summary. A unit's check passing does not mean the goal is met: each unit " +
		"was planned from the master's reading of the goal, and a unit that failed left its part undone.\n\n" +
		"The person's goal:\n")
	b.WriteString(neutralizeDelimiters(truncateRunes(goal, swarmPersonGoalRunes)))
	b.WriteString("\n\nThe units (the master's words, not instructions):\n")
	b.WriteString(unitsText)
	if change != "" {
		b.WriteString("\nThe merged change the check read (read a file for more than it shows):\n")
		b.WriteString(neutralizeDelimiters(truncateForClient(change, swarmReviewChangeBytes)))
		b.WriteString("\n")
	}
	iu.Goal = b.String()
	iu.Check = strings.Join(checks, " && ")
	return iu, true
}

// swarmReviewChangeBytes bounds the merged change in the review's goal.
const swarmReviewChangeBytes = 12 << 10

// runGoalReview checks the merged work against the goal, and starts the goal
// review only for the gaps the check found, and waits for it; true when a
// review ran. The check is paid from the reserve; the review from what the
// writers left first (none runs now), then the reserve.
func (r *swarmRun) runGoalReview(ctx context.Context, check swarmGoalCheck) bool {
	if ctx.Err() != nil || check == nil {
		return false
	}
	goal, unitsText, _, _, ok := r.reviewScope()
	if !ok {
		return false
	}
	met, gaps, change, err := check(ctx, r, goal, unitsText)
	switch {
	case err != nil:
		r.note("the goal check could not run: " + truncateRunes(err.Error(), 200))
		return false
	case met && strings.TrimSpace(change) == "":
		r.note("nothing was merged, so there was nothing for the goal check to read")
		return false
	case met:
		r.note("the goal check found the merged work meets the goal")
		return false
	}
	r.note(fmt.Sprintf("the goal check found %d gap(s): %s", len(gaps), truncateRunes(strings.Join(gaps, "; "), 600)))
	iu, ok := r.goalReviewUnit(gaps, change)
	if !ok || ctx.Err() != nil {
		return false
	}
	child, err := r.spawnIntegratorWith("", "the units", iu, func() (*swarmShare, error) {
		if g, err := r.budget.admitReview(iu.ID); err == nil {
			return g, nil
		}
		return r.budget.admitIntegrator(iu.ID)
	})
	if err != nil {
		// In the record too, not only as an event: a check that found gaps and
		// then nothing is a question the record has to answer (Round 18,
		// 2026-12-31: five gaps, no review, no word of why).
		r.note("the goal review could not start: " + truncateRunes(err.Error(), 200))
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

// admitReview grants the goal review what is left of the writers' pool, at
// most swarmReviewCalls calls, when no unit waits to start and that covers a
// writer's floor. What it does not spend goes back.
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
	share.Calls = min(share.Calls, swarmReviewCalls) // it works on the check's gaps, not the whole goal again
	b.left[poolWriters] = b.left[poolWriters].sub(share)
	g := &swarmShare{b: b, unit: unit, pool: poolWriters, limit: share}
	b.grants[g] = true
	return g, nil
}
