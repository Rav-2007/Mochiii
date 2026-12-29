package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mochiii/editapply"
)

// HOW A SWARM RECOVERS WHEN ITS MASTER STUMBLES (Round 18, round18-robust Run
// 1, 2026-12-29). The daemon's own log, not the swarm's record, showed it:
//
//   - THREE_SYMPTOMS: the master's plan was refused five times -- a check
//     written `cd <the project> && go test ./client/...`, a check sent as an
//     object, units of kind "writer", a "full suite" unit owning no file --
//     and it gave up and answered in text. The swarm ended "0 of 0 units".
//   - RULE_FOUR_PACKAGES: the master read 27 files, the loop's repeat guard
//     stopped it, and it answered with edit blocks, which the turn applied as
//     any answer's: unchecked, outside every unit.
//   - THE JOIN'S INTEGRATORS could not finish unattended: the goal review's
//     check was the units' checks joined with &&, which sandbox_exec, having
//     no shell, refuses. Four reviews ran to their budget, 23 to 60 calls each.
//   - EVERY TURN SAID incomplete:agent_budget: the master's loop stopped on
//     repeats, and that was passed on as the turn's stop even when every unit
//     was done.
//
// So: a plan's harmless slips are taken as meant and said (intakeUnits,
// normalizeSwarmArgs); a master that ends with no plan is asked once more,
// told why and shown a unit (planNudge); one that still has none hands the
// goal to one writer (planFallback); an integrator's joined check becomes
// commands to run one at a time where no shell runs it (runnableCheck); the
// master's answer is a report, never edits (swarmAnswer); and the turn says
// how the swarm ended (swarmComplete).

// swarmFallbackID is the unit the daemon plans when the master planned none.
const swarmFallbackID = "whole-goal"

// swarmCheckKeys are the names a check's command comes under when a model
// sends the check as an object.
var swarmCheckKeys = []string{"command", "cmd", "run", "check"}

// normalizeSwarmArgs takes the shapes models send for a plan's units as meant:
// a check as an object or a one-element list, a list field as one string, one
// unit instead of a list. Anything it does not recognise is left for the
// unmarshal to refuse as before.
func normalizeSwarmArgs(raw json.RawMessage) json.RawMessage {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return raw
	}
	unitsRaw, ok := top["units"]
	if !ok {
		return raw
	}
	var units []map[string]json.RawMessage
	if json.Unmarshal(unitsRaw, &units) != nil {
		var one map[string]json.RawMessage
		if json.Unmarshal(unitsRaw, &one) != nil {
			return raw
		}
		units = []map[string]json.RawMessage{one}
	}
	for _, u := range units {
		if c, ok := u["check"]; ok {
			if s, ok := checkText(c); ok {
				u["check"], _ = json.Marshal(s)
			}
		}
		for _, k := range []string{"owns", "reads", "deps", "hypotheses"} {
			var s string
			if v, ok := u[k]; ok && json.Unmarshal(v, &s) == nil {
				list := []string{}
				if strings.TrimSpace(s) != "" {
					list = append(list, s)
				}
				u[k], _ = json.Marshal(list)
			}
		}
	}
	var err error
	if top["units"], err = json.Marshal(units); err != nil {
		return raw
	}
	out, err := json.Marshal(top)
	if err != nil {
		return raw
	}
	return out
}

// checkText is a check sent as an object ({"command": ..., "dir": ...}) or a
// list of commands, as one command line; false when it is a string already
// or none of these.
func checkText(c json.RawMessage) (string, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(c, &obj) == nil {
		cmd := ""
		for _, k := range swarmCheckKeys {
			if json.Unmarshal(obj[k], &cmd) == nil && strings.TrimSpace(cmd) != "" {
				break
			}
		}
		if strings.TrimSpace(cmd) == "" {
			return "", false
		}
		var dir string
		for _, k := range []string{"dir", "cwd"} {
			if json.Unmarshal(obj[k], &dir) == nil && strings.TrimSpace(dir) != "" {
				break
			}
		}
		if d := strings.TrimSpace(dir); d != "" && d != "." && d != "./" {
			return "cd " + d + " && " + strings.TrimSpace(cmd), true // intakeUnits says what to do instead
		}
		return strings.TrimSpace(cmd), true
	}
	var list []string
	if json.Unmarshal(c, &list) == nil && len(list) > 0 {
		return strings.Join(list, " && "), true
	}
	return "", false
}

// swarmKinds are the kinds a plan's unit may have.
var swarmKinds = []string{"contract", "edit", "research", "race"}

// intakeUnits takes a plan's harmless slips as meant, and says each:
//
//   - a check that first goes into the project (`cd . &&`, `cd <the project
//     root> &&`) loses the cd: a check runs at the root of its copy;
//   - a kind that is none of the four is edit for a unit that owns files or
//     names a check, research for one that does neither;
//   - a unit that would change files (contract, edit, race) but owns none and
//     only checks (a "full suite" unit) is dropped when units own files: the whole check at the end runs
//     every unit's check, and the dropped unit's check is returned for it
//     (extra), to be kept once the plan is accepted (keepExtraChecks).
//
// A check that goes into a subfolder is refused, with what to write instead.
func (r *swarmRun) intakeUnits(units []swarmUnit) (out []swarmUnit, notes, extra []string, err error) {
	root := r.workspaceRoot()
	out = make([]swarmUnit, 0, len(units))
	var refused []string
	for _, u := range units {
		if c, changed, why := rootCheck(u.Check, root); why != "" {
			refused = append(refused, fmt.Sprintf("unit %s: %s", u.ID, why))
		} else if changed {
			notes = append(notes, fmt.Sprintf("unit %s's check runs at the project root, so its cd was dropped: `%s`", u.ID, c))
			u.Check = c
		}
		k := strings.ToLower(strings.TrimSpace(u.Kind))
		switch {
		case slices.Contains(swarmKinds, k):
			u.Kind = k
		case !u.Integrator:
			u.Kind = "research"
			if len(u.Owns) > 0 || strings.TrimSpace(u.Check) != "" { // files, or a check: work, or a check of it
				u.Kind = "edit"
			}
			notes = append(notes, fmt.Sprintf("unit %s's kind %q was taken as %s", u.ID, truncateRunes(k, 40), u.Kind))
		}
		out = append(out, u)
	}
	if len(refused) > 0 {
		return nil, nil, nil, fmt.Errorf("%s", strings.Join(refused, "; "))
	}
	owning := r.unitsOwning()
	for _, u := range out {
		if len(u.Owns) > 0 {
			owning++
		}
	}
	var dropped []string
	if owning > 0 {
		kept := out[:0]
		for _, u := range out {
			if u.Kind != "research" && !u.Integrator && len(u.Owns) == 0 && strings.TrimSpace(u.Check) != "" {
				dropped = append(dropped, u.ID)
				extra = append(extra, strings.TrimSpace(u.Check))
				notes = append(notes, fmt.Sprintf("unit %s was dropped: it owns no file and only runs `%s`, which "+
					"the whole check at the end runs", u.ID, strings.TrimSpace(u.Check)))
				continue
			}
			kept = append(kept, u)
		}
		out = kept
		for i := range out {
			out[i].Deps = slices.DeleteFunc(slices.Clone(out[i].Deps), func(d string) bool { return slices.Contains(dropped, d) })
		}
	}
	return out, notes, extra, nil
}

// unitsOwning is how many units already planned own files.
func (r *swarmRun) unitsOwning() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, u := range r.units {
		if len(u.Owns) > 0 && !u.Integrator {
			n++
		}
	}
	return n
}

// rootCheck is check without a first cd into the project root; changed when
// it had one. why says what to write instead of a cd anywhere else.
func rootCheck(check, root string) (string, bool, string) {
	c := strings.TrimSpace(check)
	if !strings.HasPrefix(c, "cd ") {
		return c, false, ""
	}
	dir, after, ok := cutFirst(strings.TrimSpace(strings.TrimPrefix(c, "cd ")), "&&", ";")
	if !ok {
		return c, false, ""
	}
	dir = strings.Trim(strings.TrimSpace(dir), `"'`)
	after = strings.TrimSpace(after)
	rel := projectRel(dir, root)
	if rel == "." && after != "" {
		return after, true, ""
	}
	why := fmt.Sprintf("its check starts with `cd %s`: a unit's check runs at the project root, as one command", dir)
	if rel != "" && rel != "." {
		why += fmt.Sprintf(", so name the folder in the command instead (for example go test ./%s/... rather than "+
			"cd %s && go test ./...)", rel, dir)
	}
	return c, false, why
}

// projectRel is dir as a path inside the project at root, "." for the root
// itself, "" for a folder outside it (or root unknown, for an absolute dir).
func projectRel(dir, root string) string {
	d := filepath.Clean(filepath.FromSlash(dir))
	if !filepath.IsAbs(d) {
		if r := filepath.ToSlash(d); r != ".." && !strings.HasPrefix(r, "../") {
			return r
		}
		return ""
	}
	if root == "" {
		return ""
	}
	for _, pair := range [][2]string{{filepath.Clean(root), d}, {linksFollowed(root), linksFollowed(d)}} {
		if pair[0] == "" || pair[1] == "" {
			continue
		}
		if r, err := filepath.Rel(pair[0], pair[1]); err == nil {
			if r = filepath.ToSlash(r); r != ".." && !strings.HasPrefix(r, "../") {
				return r
			}
		}
	}
	return ""
}

// linksFollowed is p with its links followed, "" when it cannot be.
func linksFollowed(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	return r
}

// cutFirst cuts s at the first of seps.
func cutFirst(s string, seps ...string) (before, after string, found bool) {
	at, width := -1, 0
	for _, sep := range seps {
		if i := strings.Index(s, sep); i >= 0 && (at < 0 || i < at) {
			at, width = i, len(sep)
		}
	}
	if at < 0 {
		return s, "", false
	}
	return s[:at], s[at+width:], true
}

// workspaceRoot is the project the swarm works on, as its record holds it; ""
// for a run with no record (a test's).
func (r *swarmRun) workspaceRoot() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec == nil {
		return ""
	}
	return r.rec.base.Workspace
}

// keepExtraChecks keeps an accepted plan's dropped units' checks for the
// whole check at the end. Where checks run unattended (no shell), a joined
// check is kept as its commands, each one the sandbox runs; a command it
// would refuse is left out, and said.
func (r *swarmRun) keepExtraChecks(extra []string) []string {
	var keep, notes []string
	for _, c := range extra {
		parts := []string{c}
		if r.checkRefusal != nil && r.checkRefusal(c) != "" {
			parts = parts[:0]
			for _, p := range strings.Split(c, "&&") {
				if p = strings.TrimSpace(p); p == "" {
					continue
				}
				if r.checkRefusal(p) != "" {
					notes = append(notes, fmt.Sprintf("`%s` cannot run unattended, so the whole check at the end "+
						"leaves it out", truncateRunes(p, 120)))
					continue
				}
				parts = append(parts, p)
			}
		}
		for _, p := range parts {
			if !slices.Contains(keep, p) {
				keep = append(keep, p)
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range keep {
		if !slices.Contains(r.extraChecks, c) {
			r.extraChecks = append(r.extraChecks, c)
		}
	}
	return notes
}

// extraChecksOf are the checks of the units intakeUnits dropped.
func (r *swarmRun) extraChecksOf() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.extraChecks)
}

// noteRefusedPlan keeps why the master's last plan was refused, for the nudge.
func (r *swarmRun) noteRefusedPlan(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastPlanRefusal = truncateRunes(err.Error(), 600)
}

// swarmUnitExample is the one unit a nudge shows the master.
const swarmUnitExample = `{"action":"plan","units":[{"id":"fix-client","title":"retry once in the client",` +
	`"goal":"what this unit must make true","kind":"edit","owns":["client/client.go"],` +
	`"check":"go test ./client/..."}]}`

// planNudge is what the master is told when its loop ended with no plan
// accepted: "" when the swarm is finishing or has units.
func (r *swarmRun) planNudge() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished || len(r.units) > 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("NO PLAN WAS ACCEPTED, SO NOTHING HAS BEEN DONE. In a swarm only writers change files: an answer " +
		"of yours is not applied, and reading more does not move the goal. Call the swarm tool with action plan now, " +
		"with what you have learned.")
	if r.lastPlanRefusal != "" {
		b.WriteString("\n\nYour last plan was refused: " + neutralizeDelimiters(r.lastPlanRefusal))
	}
	b.WriteString("\n\nA unit looks like this: " + swarmUnitExample + "\nkind is contract, edit, research or race; " +
		"each unit that changes files owns them, and no two units own the same file. Do not plan a unit only to run " +
		"the tests: the whole check at the end runs every unit's check.")
	if r.checkRefusal != nil {
		b.WriteString(" Each check is one command run at the project root: no cd, no &&.")
	}
	return b.String()
}

// swarmNudgeCalls and swarmNudgeCallRunes bound the calls a nudge lists.
const (
	swarmNudgeCalls     = 40
	swarmNudgeCallRunes = 160
)

// swarmCallsSoFar lists the calls the master's first loop made, once each, so
// the nudged loop plans from the paths it found rather than reading them all
// again. Its results are not kept; "" when it made none.
func swarmCallsSoFar(sigs []string) string {
	var seen []string
	for _, s := range sigs {
		s = truncateRunes(strings.TrimSpace(s), swarmNudgeCallRunes)
		if s != "" && !slices.Contains(seen, s) {
			seen = append(seen, s)
		}
	}
	if len(seen) == 0 {
		return ""
	}
	more := ""
	if len(seen) > swarmNudgeCalls {
		more = fmt.Sprintf("\n(and %d more)", len(seen)-swarmNudgeCalls)
		seen = seen[:swarmNudgeCalls]
	}
	return "\n\nThe calls you made before (their results are not repeated here; plan from the paths they name):\n- " +
		neutralizeDelimiters(strings.Join(seen, "\n- ")) + more
}

// masterSaid is the master's first answer as the nudged loop is shown it:
// bounded, its delimiters neutralised, never empty (a provider may refuse an
// empty assistant message).
func masterSaid(final string) string {
	if t := strings.TrimSpace(final); t != "" {
		return neutralizeDelimiters(truncateRunes(t, swarmPersonGoalRunes))
	}
	return "(I ended without an answer and without a plan.)"
}

// planFallback plans one unit of the daemon's own when the master planned
// none: the person's goal, owning the project's top-level files and folders,
// with no pinned check (the writer finishes by a long task's own rules). The
// person sees it as any plan, on its card, where a swarm shows one. false when
// there is no goal or no project to own, or the person said no.
func (r *swarmRun) planFallback(ctx context.Context) bool {
	goal, root := r.personGoal(), r.workspaceRoot()
	if goal == "" || root == "" {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	var owns []string
	for _, e := range entries {
		if n := e.Name(); n != ".git" && cleanOwned(n) != "" {
			owns = append(owns, n)
		}
	}
	if len(owns) == 0 {
		return false
	}
	u := swarmUnit{ID: swarmFallbackID, Title: "the whole goal, as one writer (the master planned no unit)", Kind: "edit",
		Goal: truncateRunes(goal, swarmPersonGoalRunes) + "\n\nYou own every file and folder at the project's top " +
			"level: a new file goes inside one of its folders.", Owns: owns}
	if r.confirmPlan != nil {
		if ok, err := r.confirmPlan(ctx, []swarmUnit{u}); err != nil || !ok {
			r.note("no plan was accepted, and the goal as one writer was not confirmed")
			return false
		}
	}
	r.mu.Lock()
	if r.finished || len(r.units) > 0 {
		r.mu.Unlock()
		return false
	}
	r.units = append(r.units, u)
	r.status[u.ID] = unitPlanned
	r.budget.setPending(r.countLocked(unitPlanned))
	l := r.noteLocked("no plan was accepted; the goal runs as one writer (unit " + swarmFallbackID + ")")
	r.mu.Unlock()
	r.persistRecord(l)
	r.sup.emit(swarmEvent{Kind: "autopilot", Child: "master", Detail: "no plan was accepted; the goal runs as one writer"})
	return true
}

// onlyFallback reports whether the plan is the daemon's one fallback unit.
func onlyFallback(units []swarmUnit) bool {
	return len(units) == 1 && units[0].ID == swarmFallbackID
}

// runnableCheck is iu as an integrator can finish it: where checks run
// unattended (sandbox_exec, no shell), a joined check it cannot run is moved
// into the goal, one command per line, and the unit pins none -- the whole
// check after it runs each. Elsewhere, and for a check it can run, iu as is.
func (r *swarmRun) runnableCheck(iu swarmUnit) swarmUnit {
	c := strings.TrimSpace(iu.Check)
	if r.checkRefusal == nil || c == "" || r.checkRefusal(c) == "" {
		return iu
	}
	var cmds []string
	for _, part := range strings.Split(c, "&&") {
		if p := strings.TrimSpace(part); p != "" {
			cmds = append(cmds, "`"+p+"`")
		}
	}
	iu.Goal += "\n\nBefore you finish, run each of these checks, each as its own command, and make them pass: " +
		strings.Join(cmds, ", ") + "."
	iu.Check = ""
	return iu
}

// swarmAnswer is the master's answer as the turn gives it: a report. Edit
// blocks in it are not applied -- a swarm's changes come from its writers,
// checked and merged -- and the answer says so.
func swarmAnswer(final string, r *swarmRun) string {
	if r == nil || final == "" {
		return final
	}
	p := editapply.ParseEditPayload(final)
	if len(p.Blocks) == 0 && len(p.Rejected) == 0 {
		return final
	}
	return "The swarm's master wrote edits in its answer. A swarm's changes come only from its writers, checked " +
		"and merged, so those edits were not applied. " + r.tally() + "."
}

// swarmTurnEnd is the master's result as the turn ends with it: its answer a
// report (swarmAnswer), and its stop the swarm's -- none when the whole plan
// was done, whatever stopped the master's own loop (the repeat guard, its
// pool), and otherwise said with how the units stand.
func swarmTurnEnd(res agentResult, r *swarmRun) agentResult {
	if r == nil {
		return res
	}
	res.FinalText = swarmAnswer(res.FinalText, r)
	switch {
	case r.swarmComplete():
		res.Incomplete = nil
	case res.Incomplete != nil:
		inc := *res.Incomplete
		inc.Detail = "the swarm ended with " + r.tally()
		res.Incomplete = &inc
	}
	return res
}

// tally is how the swarm's units stand, in one line.
func (r *swarmRun) tally() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("%d of %d unit(s) done, %d failed", r.countLocked(unitDone), len(r.units), r.countLocked(unitFailed))
}

// swarmComplete reports whether the swarm did its whole plan: units planned,
// every one done, and the whole check passed or had nothing to run.
func (r *swarmRun) swarmComplete() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.units) == 0 || r.countLocked(unitDone) != len(r.units) {
		return false
	}
	return r.endCheck == nil || r.endCheck.Passed
}
