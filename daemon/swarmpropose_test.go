package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// A PROPOSED UNIT IS CHECKED BY THE DAEMON, never a model: files no unit owns
// are accepted; another unit's files, a part of the proposer's own entry, the
// proposer's own files it has changed, an integrator, a race and a plan past
// twelve units are refused; and the proposer's unchanged entry is handed over,
// so its unit owns it no more.
func TestAProposedUnitIsCheckedByTheDaemon(t *testing.T) {
	r, _ := testRun(t)
	units := []swarmUnit{
		{ID: "c1", Title: "types", Kind: "contract", Owns: []string{"api/types.go", "api/extra.go"}, Check: "go test ./api"},
		{ID: "e1", Title: "handlers", Kind: "edit", Owns: []string{"api/h"}, Check: "go test ./api/h"},
	}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.childUnit["w1"], r.childUnit["w2"] = "c1", "e1"
	r.mu.Unlock()
	unchanged := func(changed ...string) func(string) (bool, error) {
		return func(e string) (bool, error) {
			for _, c := range changed {
				if c == e {
					return false, nil
				}
			}
			return true, nil
		}
	}
	unit := func(owns ...string) swarmUnit {
		return swarmUnit{Title: "docs", Goal: "write the docs", Owns: owns, Check: "test -s docs/api.md"}
	}

	handed, err := r.proposeUnit("w2", unit("docs/api.md"), "the handlers need documenting", unchanged())
	if err != nil || len(handed) != 0 {
		t.Fatalf("a unit of files no one owns: handed %v, %v", handed, err)
	}
	if got := r.ownsOf("p1"); len(got) != 1 || got[0] != "docs/api.md" {
		t.Errorf("the proposed unit is not in the plan as p1: owns %v", got)
	}
	if !regexp.MustCompile(`ready to start: [^\n]*\bp1\b`).MatchString(r.board()) {
		t.Errorf("the accepted unit cannot start:\n%s", r.board())
	}

	for _, c := range []struct {
		name, from string
		u          swarmUnit
		why        string
		changed    []string
		want       string
	}{
		{"another unit's file", "w2", unit("api/types.go"), "x", nil, "overlaps"},
		{"a part of its own entry", "w2", unit("api/h/routes.go"), "x", nil, "whole entry"},
		{"its own file, changed", "w1", unit("api/extra.go"), "x", []string{"api/extra.go"}, "you have changed api/extra.go"},
		{"every file of its unit", "w2", unit("api/h"), "x", nil, "every file of your unit"},
		{"no reason", "w2", unit("docs/b.md"), " ", nil, "say why"},
		{"an integrator", "w2", func() swarmUnit { u := unit("docs/b.md"); u.Integrator = true; return u }(), "x", nil, "integrator"},
		{"a race", "w2", func() swarmUnit {
			u := unit("docs/b.md")
			u.Kind, u.Hypotheses = "race", []string{"a", "b"}
			return u
		}(), "x", nil, "master's to plan"},
		{"no check", "w2", func() swarmUnit { u := unit("docs/b.md"); u.Check = ""; return u }(), "x", nil, "no check"},
		{"a missing dependency", "w2", func() swarmUnit { u := unit("docs/b.md"); u.Deps = []string{"zz"}; return u }(), "x", nil, "zz"},
	} {
		if _, err := r.proposeUnit(c.from, c.u, c.why, unchanged(c.changed...)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want a refusal naming %q", c.name, err, c.want)
		}
	}

	handed, err = r.proposeUnit("w1", unit("api/extra.go"), "extra.go is its own piece of work", unchanged())
	if err != nil || len(handed) != 1 || handed[0] != "api/extra.go" {
		t.Fatalf("an unchanged entry of its own: handed %v, %v", handed, err)
	}
	if got := r.ownsOf("c1"); len(got) != 1 || got[0] != "api/types.go" {
		t.Errorf("the proposer's unit still owns what it handed over: %v", got)
	}
	r.mu.Lock()
	n := len(r.units)
	r.mu.Unlock()
	for i := n; i < swarmMaxUnits; i++ { // the master's plan: proposals stop at swarmMaxAddedUnits (swarmguard.go)
		u := unit(fmt.Sprintf("docs/%d.md", i))
		u.ID, u.Kind = fmt.Sprintf("d%d", i), "edit"
		if _, err := r.plan(context.Background(), []swarmUnit{u}); err != nil {
			t.Fatalf("unit %d of %d: %v", i+1, swarmMaxUnits, err)
		}
	}
	if _, err := r.proposeUnit("w2", unit("docs/last.md"), "one too many", unchanged()); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("a thirteenth unit: %v", err)
	}
	mt := strings.Join(func() []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		var out []string
		for _, d := range r.decisions {
			out = append(out, d.What)
		}
		return out
	}(), "\n")
	if !strings.Contains(mt, "w1 proposed unit p2 (docs), accepted: extra.go is its own piece of work; handed over from unit c1: api/extra.go") {
		t.Errorf("the record does not say what was accepted and handed over:\n%s", mt)
	}
}

// A proposal is refused when the writers' budget has no share left for one
// more unit, and once the swarm is finishing.
func TestAProposedUnitNeedsItsShare(t *testing.T) {
	sup := newSwarmSupervisor(context.Background())
	t.Cleanup(func() { sup.shutdown(nil) })
	r := newSwarmRun(sup, newSwarmBudget(swarmAmount{Calls: 30, USD: 0.05}), newFakeHooks())
	units := []swarmUnit{{ID: "e1", Title: "a", Kind: "edit", Owns: []string{"a.go"}, Check: "true"}}
	if _, err := act(t, r, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.childUnit["w1"] = "e1"
	r.mu.Unlock()
	u := swarmUnit{Title: "b", Goal: "b", Owns: []string{"b.go"}, Check: "true"}
	ok := func(string) (bool, error) { return true, nil }
	if _, err := r.proposeUnit("w1", u, "needed", ok); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("with no share left: %v", err)
	}
	r2, _ := testRun(t)
	if _, err := act(t, r2, map[string]any{"action": "plan", "units": units}); err != nil {
		t.Fatal(err)
	}
	if _, err := act(t, r2, map[string]any{"action": "finish"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r2.proposeUnit("w1", u, "needed", ok); err == nil || !strings.Contains(err.Error(), "finishing") {
		t.Errorf("once finishing: %v", err)
	}
}

// A PROPOSED UNIT RUNS, END TO END: a writer hands over an unchanged file of
// its own as a new unit, and can no longer edit it; another's proposal of a
// file a unit owns is refused; the new unit's writer does the work; and the
// proposer, merged after it, does not undo it.
func TestAProposedUnitJoinsAndRuns(t *testing.T) {
	units := []swarmUnit{
		{ID: "a1", Title: "types", Kind: "contract", Owns: []string{"api/types.go", "api/extra.go"}, Check: "grep -q Status api/types.go"},
		{ID: "b1", Title: "docs", Kind: "edit", Owns: []string{"docs/notes.md"}, Check: "grep -q Notes docs/notes.md"},
	}
	m := newSwarmModel(t, units)
	var mu sync.Mutex
	var results []string // what each scripted tool call came back as, by unit, once each
	seen := map[string]bool{}
	saw := func(unit string, body []byte) {
		mu.Lock()
		defer mu.Unlock()
		for _, msg := range sentMessages(t, body) {
			if line := unit + ": " + msg.Content; msg.Role == "tool" && !seen[line] {
				seen[line] = true
				results = append(results, line)
			}
		}
	}
	p1Done := make(chan struct{})
	var once sync.Once
	proposal := `{"action":"propose_unit","why":"extra.go is its own piece of work",` +
		`"unit":{"title":"extra","goal":"write the extra type","owns":["api/extra.go"],"check":"grep -q Extra api/extra.go"}}`
	m.script["a1"] = func(n int, body []byte) []string {
		saw("a1", body)
		switch n {
		case 0:
			return toolCallSSE("p", "builtin__swarm", proposal)
		case 1:
			return toolCallSSE("x", "builtin__propose_edit", `{"path":"api/extra.go","search":"","replace":"package api\n"}`)
		case 2:
			return textSSE("HANDOFF: handed extra.go over; types next.")
		case 3:
			return toolCallSSE("e", "builtin__propose_edit", `{"path":"api/types.go","search":"","replace":"package api\n\ntype Status int\n"}`)
		case 4:
			return toolCallSSE("c", "builtin__run_command", `{"command":"grep -q Status api/types.go"}`)
		case 5:
			return textSSE("HANDOFF: checked; finish next.")
		case 6: // merged after p1, so its merge must not undo p1's file
			select {
			case <-p1Done:
			case <-time.After(20 * time.Second):
			}
			time.Sleep(300 * time.Millisecond)
			return toolCallSSE("f", "builtin__finish_task", `{"status":"done","summary":"done"}`)
		}
		return toolCallSSE("b", "builtin__finish_task", `{"status":"blocked","summary":"unscripted"}`)
	}
	m.script["b1"] = func(n int, body []byte) []string {
		saw("b1", body)
		switch n {
		case 0:
			return toolCallSSE("p", "builtin__swarm", `{"action":"propose_unit","why":"more","unit":{"title":"steal",`+
				`"goal":"take the types","owns":["api/types.go"],"check":"true"}}`)
		case 1:
			return workSteps("docs/notes.md", `# Notes\n`, "")(0)
		case 2:
			return textSSE("HANDOFF: edited; check next.")
		}
		return workSteps("", "", "grep -q Notes docs/notes.md")(n - 2) // check, finish
	}
	m.script["p1"] = func(n int, body []byte) []string {
		if n == 3 {
			defer once.Do(func() { close(p1Done) })
		}
		return workSteps("api/extra.go", `package api\n\ntype Extra int\n`, "grep -q Extra api/extra.go")(n)
	}
	addr := steerServer(t, m)
	res := runSwarmClient(t, addr, swarmGoal("add the types and their notes"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	got := proposedPaths(res.done)
	if !strings.Contains(got["api/extra.go"], "type Extra int") {
		t.Errorf("the proposed unit's work is not in the review (the proposer's merge undid it?): %q", got["api/extra.go"])
	}
	if !strings.Contains(got["api/types.go"], "Status") || !strings.Contains(got["docs/notes.md"], "Notes") {
		t.Errorf("the planned units' work is missing: %v", got)
	}
	mu.Lock()
	all := strings.Join(results, "\n")
	mu.Unlock()
	for _, want := range []string{
		"a1: Accepted: the unit joins the plan",
		"It now owns api/extra.go",
		"b1: Not added: refused:",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no tool result says %q:\n%s", want, all)
		}
	}
	if i := strings.Index(all, "It now owns api/extra.go"); i >= 0 && !strings.Contains(all[i:], "not_owned") &&
		!strings.Contains(all[i:], "does not own") {
		t.Errorf("the proposer could still edit what it handed over:\n%s", all)
	}
	if !strings.Contains(m.masterText(), "proposed: unit p1 (extra)") {
		t.Errorf("the master was not told of the proposal:\n%s", m.lastMasterSaw())
	}
}

// A race's attempt proposes no unit: a hand-over from one of several copies
// of the same unit has no single owner to take it from.
func TestARaceAttemptProposesNoUnit(t *testing.T) {
	r, _ := testRun(t)
	if _, err := act(t, r, map[string]any{"action": "plan", "units": []swarmUnit{raceUnit()}}); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.childUnit["w1"] = "r1"
	r.mu.Unlock()
	u := swarmUnit{Title: "b", Goal: "b", Owns: []string{"b.go"}, Check: "true"}
	if _, err := r.proposeUnit("w1", u, "needed", func(string) (bool, error) { return true, nil }); err == nil ||
		!strings.Contains(err.Error(), "race's attempt proposes no unit") {
		t.Errorf("a race's attempt proposed a unit: %v", err)
	}
}
