package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// THE HYPOTHESIS RACE (S7; docs/SWARM_DESIGN.md, "Hypothesis race").
//
// A race unit is a fault with more than one plausible cause. Its writer runs
// two or three attempts at once, each in its own copy, each told one
// hypothesis, each with its part of the unit's share.
//
//   - The winner is the first attempt whose check passes (the writer's finish
//     gate: the unit's check, after its last edit). Attempts that pass within
//     the same second as the first are compared, and the smaller diff wins.
//   - The others are stopped: their programs ended and their copies removed.
//     What they found is kept as notes, for the master and a retry.
//   - If none passes, nothing is merged, and the report gives each attempt's
//     end and last check.
//   - The unit's share pays for all of them; what the winner did not spend
//     goes back when the writer ends, as any writer's does.

// swarmRaceMaxAttempts is the most attempts a race runs.
const swarmRaceMaxAttempts = 3

// swarmRaceTie is how long after the first pass another counts as passing at
// the same time.
var swarmRaceTie = time.Second

// raceGoal is what a race's attempt is told beside its unit, in every segment.
func raceGoal(spec attemptSpec) string {
	if spec.label == "" {
		return ""
	}
	return fmt.Sprintf("\nThis unit is a race: %d attempts work it at once, each in its own copy, each from a different "+
		"hypothesis about the cause. You are attempt %s. Your hypothesis: %s\nWork from it. The first attempt whose check "+
		"passes wins and is merged; the others are stopped. If your hypothesis proves wrong, say what you found and "+
		"finish blocked.\n", spec.of, spec.label, spec.hypothesis)
}

// raceSuffix keeps a race's attempts' records apart.
func raceSuffix(spec attemptSpec) string {
	if spec.label == "" {
		return ""
	}
	return "-" + spec.label
}

// raceHypotheses is a race unit's distinct hypotheses, at most
// swarmRaceMaxAttempts.
func raceHypotheses(u swarmUnit) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range u.Hypotheses {
		k := strings.ToLower(strings.Join(strings.Fields(h), " "))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(h))
		if len(out) == swarmRaceMaxAttempts {
			break
		}
	}
	return out
}

// raceInbox gives every attempt each note for the writer: they are taken
// from the writer's inbox once and read by each attempt from its own place.
type raceInbox struct {
	mu             sync.Mutex
	take           func() (master, person []string)
	master, person []string
}

func (b *raceInbox) reader() func() (master, person []string) {
	mi, pi := 0, 0
	return func() ([]string, []string) {
		b.mu.Lock()
		defer b.mu.Unlock()
		m, p := b.take()
		b.master, b.person = append(b.master, m...), append(b.person, p...)
		outM, outP := append([]string(nil), b.master[mi:]...), append([]string(nil), b.person[pi:]...)
		mi, pi = len(b.master), len(b.person)
		return outM, outP
	}
}

// runRace runs race unit u's attempts, merges the winner's work, and keeps
// what the others found.
func (w *swarmWorkers) runRace(ctx context.Context, r *swarmRun, integ *swarmIntegration, child string, u swarmUnit,
	grant *swarmShare, hint string) error {
	hyps := raceHypotheses(u)
	if len(hyps) < 2 {
		return fmt.Errorf("race unit %s needs at least two different hypotheses", u.ID)
	}
	limit := grant.limit.divide(len(hyps))
	inbox := &raceInbox{take: w.writerInbox(child)}
	var attempts []*attempt
	defer func() {
		for _, a := range attempts {
			a.close()
		}
	}()
	for i, h := range hyps {
		a, err := w.startAttempt(r, integ, child, u, attemptSpec{label: string(rune('a' + i)), hypothesis: h, of: len(hyps),
			limit: limit, hint: hint, inbox: inbox.reader()})
		if err != nil {
			return err
		}
		attempts = append(attempts, a)
	}

	type result struct {
		i   int
		err error
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, len(attempts))
	for i, a := range attempts {
		go func() { results <- result{i, a.work(rctx)} }()
	}
	ends := make([]error, len(attempts))
	var passed []int
	var tie <-chan time.Time
	got := 0
collect:
	for got < len(attempts) {
		select {
		case res := <-results:
			got++
			ends[res.i] = res.err
			if res.err == nil {
				passed = append(passed, res.i)
				if tie == nil {
					tie = time.After(swarmRaceTie)
				}
			}
		case <-tie:
			break collect
		}
	}
	cancel() // the rest are stopped: a pass after the window is too late
	for ; got < len(attempts); got++ {
		res := <-results
		ends[res.i] = errors.Join(errRaceLost, res.err)
	}
	if err := ctx.Err(); err != nil {
		return err // the swarm ended: nothing won
	}

	winner := -1
	if len(passed) > 0 {
		winner = passed[0]
		best := -1
		for _, i := range passed {
			weight, err := attemptDiffWeight(attempts[i], u)
			if err != nil {
				return err
			}
			if best < 0 || weight < best {
				winner, best = i, weight
			}
		}
	}
	for i, a := range attempts {
		if i == winner {
			continue
		}
		for _, p := range a.procs.all() {
			p.stop()
		}
		w.keepRaceFinding(r, child, u, a, ends[i])
	}
	if winner < 0 {
		var why []string
		for i, a := range attempts {
			why = append(why, fmt.Sprintf("attempt %s (%s): %v; %s", a.spec.label, truncateRunes(a.spec.hypothesis, 120),
				ends[i], lastCheckSaid(a)))
		}
		return fmt.Errorf("no attempt of race %s passed its check, so nothing is merged: %s", u.ID, strings.Join(why, " | "))
	}
	a := attempts[winner]
	var stopped []string
	for i, o := range attempts {
		if i != winner {
			stopped = append(stopped, o.spec.label)
		}
	}
	r.note(fmt.Sprintf("race %s: attempt %s won (%s); stopped %s", u.ID, a.spec.label, a.spec.hypothesis, strings.Join(stopped, ", ")))
	r.sup.emit(swarmEvent{Kind: "race", Child: child, Detail: truncateForClient(fmt.Sprintf(
		"unit %s: attempt %s won -- its check passed first (hypothesis: %s); attempts %s stopped, what they found kept as notes",
		u.ID, a.spec.label, a.spec.hypothesis, strings.Join(stopped, ", ")), swarmEventMaxBytes)})
	return w.mergeUnit(ctx, r, integ, child, u, a)
}

// errRaceLost marks an attempt stopped because another won.
var errRaceLost = errors.New("stopped: another attempt won")

// keepRaceFinding keeps what a stopped or failed attempt found, as a note on
// the unit's files.
func (w *swarmWorkers) keepRaceFinding(r *swarmRun, child string, u swarmUnit, a *attempt, end error) {
	l := a.run.ledger
	found := strings.TrimSpace(l.Summary)
	if found == "" {
		found = strings.TrimSpace(l.Handoff)
	}
	for _, f := range l.Findings {
		found = strings.TrimSpace(found + " " + f.Claim)
	}
	if found == "" {
		found = "nothing recorded"
	}
	why := "stopped"
	if end != nil && !errors.Is(end, errRaceLost) {
		why = "ended without passing"
	}
	text := truncateForClient(fmt.Sprintf("race %s, attempt %s (hypothesis: %s) %s; %s. It found: %s",
		u.ID, a.spec.label, truncateRunes(a.spec.hypothesis, 160), why, lastCheckSaid(a), found), swarmNoteMaxBytes)
	if err := r.postNote(child, noteFinding, r.ownsOf(u.ID), text); err != nil {
		r.note("race " + u.ID + ": a finding was not kept: " + err.Error())
	}
}

// lastCheckSaid is how an attempt's last run of its unit's check went.
func lastCheckSaid(a *attempt) string {
	c := a.sink.lastCheck()
	switch {
	case c == nil:
		return "its check never ran"
	case c.passed:
		return fmt.Sprintf("its last check `%s` passed", truncateRunes(c.command, 120))
	}
	return fmt.Sprintf("its last check `%s` failed", truncateRunes(c.command, 120))
}

// attemptDiffWeight is how much an attempt changed in u's files: lines
// added and removed.
func attemptDiffWeight(a *attempt, u swarmUnit) (int, error) {
	now, err := ownedFiles(a.copy, ownedSet(u.Owns))
	if err != nil {
		return 0, err
	}
	weight := 0
	for rel, b := range now {
		weight += linesChanged(string(a.ancestor[rel]), string(b))
	}
	for rel, b := range a.ancestor {
		if _, ok := now[rel]; !ok {
			weight += linesChanged(string(b), "")
		}
	}
	return weight, nil
}

// linesChanged counts the lines in one text and not the other, as multisets.
func linesChanged(old, new string) int {
	count := map[string]int{}
	for _, l := range strings.Split(old, "\n") {
		count[l]++
	}
	n := 0
	for _, l := range strings.Split(new, "\n") {
		if count[l] > 0 {
			count[l]--
		} else {
			n++
		}
	}
	for _, c := range count {
		n += c
	}
	return n
}

// swarmRaceAsked is told to the master when the person asked for a race.
const swarmRaceAsked = "The person asked for a race (/swarm race): plan the goal as one race unit, with two or three " +
	"different hypotheses about the cause, each worked at once in its own copy. The first attempt whose check passes wins."

// raceMissing says why a plan the person asked to be a race is not one: ""
// when a race unit is planned, or was before.
func (r *swarmRun) raceMissing(adding []swarmUnit) string {
	if !r.race {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, u := range append(append([]swarmUnit(nil), r.units...), adding...) {
		if u.Kind == "race" {
			return ""
		}
	}
	return "the person asked for a race: plan one race unit with two or three different hypotheses"
}
