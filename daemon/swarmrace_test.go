package main

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mochiii/protocol"
)

var raceAttemptRe = regexp.MustCompile(`You are attempt ([abc])\. Your hypothesis: ([^\n]+)`)

// raceScript routes a race unit's calls by attempt: each attempt of each
// writer has its own count of calls, whatever the writer's name shares.
type raceScript struct {
	mu    sync.Mutex
	calls map[string]int
	hyps  map[string]string // attempt label → the hypothesis it was told
	steps map[string]func(ctx context.Context, n int) []string
}

func newRaceScript() *raceScript {
	return &raceScript{calls: map[string]int{}, hyps: map[string]string{}, steps: map[string]func(context.Context, int) []string{}}
}

func (s *raceScript) serve(t *testing.T) func(context.Context, int, []byte) []string {
	return func(ctx context.Context, _ int, body []byte) []string {
		msgs := sentMessages(t, body)
		var label, hyp, name string
		for _, m := range msgs {
			if a := raceAttemptRe.FindStringSubmatch(m.Content); a != nil && label == "" {
				label, hyp = a[1], a[2]
			}
			if w := swarmWriterNameRe.FindStringSubmatch(m.Content); w != nil && name == "" {
				name = w[1]
			}
		}
		if label == "" {
			t.Errorf("a race unit's call names no attempt")
			return toolCallSSE("b", "builtin__finish_task", `{"status":"blocked","summary":"no attempt"}`)
		}
		s.mu.Lock()
		key := name + "/" + label
		n := s.calls[key]
		s.calls[key]++
		s.hyps[label] = hyp
		step := s.steps[label]
		s.mu.Unlock()
		return step(ctx, n)
	}
}

func raceUnit() swarmUnit {
	return swarmUnit{ID: "r1", Title: "the wrong total", Kind: "race", Owns: []string{"calc/calc.go"},
		Goal: "the total is wrong", Check: "grep -q fixed calc/calc.go",
		Hypotheses: []string{"the sum overflows", "the loop is off by one"}}
}

// racePasses is an attempt that writes content and passes its check.
func racePasses(content string) func(context.Context, int) []string {
	return func(_ context.Context, n int) []string {
		return workSteps("calc/calc.go", content, "grep -q fixed calc/calc.go")(n)
	}
}

// AN ATTEMPT THAT PASSES SECOND IS STOPPED: the first attempt whose check
// passes wins and only its work is merged; the other is stopped mid-call, and
// what it found is kept as a note the master is told of. Each attempt was
// told its own hypothesis.
func TestARaceAttemptThatPassesSecondIsStopped(t *testing.T) {
	m := newSwarmModel(t, []swarmUnit{raceUnit()})
	rs := newRaceScript()
	var bStopped atomic.Bool
	rs.steps["a"] = racePasses(`package calc\n\n// fixed by a\n`)
	rs.steps["b"] = func(ctx context.Context, n int) []string {
		if n == 0 { // would pass, later than a
			select {
			case <-ctx.Done():
				bStopped.Store(true)
				return nil
			case <-time.After(20 * time.Second):
			}
		}
		return racePasses(`package calc\n\n// fixed by b\n`)(ctx, n)
	}
	m.scriptCtx["r1"] = rs.serve(t)
	addr := steerServer(t, m)
	res := runSwarmClient(t, addr, swarmGoal("find why the total is wrong"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	if got := proposedPaths(res.done)["calc/calc.go"]; !strings.Contains(got, "fixed by a") {
		t.Errorf("the winner's work is not what was merged: %q", got)
	}
	if !bStopped.Load() {
		t.Error("the attempt that would have passed second was not stopped")
	}
	if rs.hyps["a"] == rs.hyps["b"] || rs.hyps["a"] == "" {
		t.Errorf("the attempts were not each told their own hypothesis: %v", rs.hyps)
	}
	mt := m.masterText()
	for _, want := range []string{"race: unit r1: attempt a won", "attempts b stopped",
		"note: finding on calc/calc.go: race r1, attempt b (hypothesis: " + rs.hyps["b"] + ") stopped"} {
		if !strings.Contains(mt, want) {
			t.Errorf("the master was not told %q:\n%s", want, m.lastMasterSaw())
		}
	}
}

// ATTEMPTS THAT PASS AT THE SAME TIME: the smaller diff wins.
func TestARaceTieGoesToTheSmallerDiff(t *testing.T) {
	old := swarmRaceTie
	swarmRaceTie = 3 * time.Second
	t.Cleanup(func() { swarmRaceTie = old })
	m := newSwarmModel(t, []swarmUnit{raceUnit()})
	rs := newRaceScript()
	rs.steps["a"] = racePasses(`package calc\n\n// fixed by a\n\nfunc a1() {}\nfunc a2() {}\nfunc a3() {}\n`)
	rs.steps["b"] = racePasses(`package calc\n// fixed by b\n`)
	m.scriptCtx["r1"] = rs.serve(t)
	addr := steerServer(t, m)
	res := runSwarmClient(t, addr, swarmGoal("find why the total is wrong"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	if got := proposedPaths(res.done)["calc/calc.go"]; !strings.Contains(got, "fixed by b") {
		t.Errorf("the larger diff won a tie: %q", got)
	}
}

// WHEN NO ATTEMPT PASSES nothing is merged, and the master is told each
// attempt's end and last check.
func TestARaceNobodyWinsMergesNothing(t *testing.T) {
	m := newSwarmModel(t, []swarmUnit{raceUnit()})
	rs := newRaceScript()
	blocked := func(_ context.Context, n int) []string {
		if n == 0 {
			return toolCallSSE("c", "builtin__run_command", `{"command":"grep -q fixed calc/calc.go"}`)
		}
		return toolCallSSE("b", "builtin__finish_task", `{"status":"blocked","summary":"the hypothesis was wrong"}`)
	}
	rs.steps["a"], rs.steps["b"] = blocked, blocked
	m.scriptCtx["r1"] = rs.serve(t)
	addr := steerServer(t, m)
	res := runSwarmClient(t, addr, swarmGoal("find why the total is wrong"), nil)
	if got, ok := proposedPaths(res.done)["calc/calc.go"]; ok {
		t.Errorf("a race nobody won merged %q", got)
	}
	mt := m.masterText()
	for _, want := range []string{"no attempt of race r1 passed its check, so nothing is merged",
		"attempt a (the sum overflows): blocked: the hypothesis was wrong; its last check `grep -q fixed calc/calc.go` failed",
		"attempt b (the loop is off by one)"} {
		if !strings.Contains(mt, want) {
			t.Errorf("the master was not told %q:\n%s", want, m.lastMasterSaw())
		}
	}
}

// A race's attempts are its distinct hypotheses, at most three; a plan with
// more is refused, and every attempt reads every note for the writer.
func TestARacesAttemptsAndTheirNotes(t *testing.T) {
	u := raceUnit()
	u.Hypotheses = []string{"A cause", "a  CAUSE", "b", "c", "d"}
	if got := raceHypotheses(u); strings.Join(got, "|") != "A cause|b|c" {
		t.Errorf("hypotheses = %q", got)
	}
	if err := validateUnits(nil, []swarmUnit{u}); err == nil || !strings.Contains(err.Error(), "at most 3 attempts") {
		t.Errorf("a race of four: %v", err)
	}
	var pending [][]string
	inbox := &raceInbox{take: func() ([]string, []string) {
		if len(pending) == 0 {
			return nil, nil
		}
		next := pending[0]
		pending = pending[1:]
		return next, []string{"person: " + next[0]}
	}}
	a, b := inbox.reader(), inbox.reader()
	pending = [][]string{{"one"}}
	am, ap := a()
	pending = [][]string{{"two"}}
	bm, bp := b()
	am2, _ := a()
	if strings.Join(am, ",") != "one" || strings.Join(bm, ",") != "one,two" || strings.Join(am2, ",") != "two" ||
		len(ap) != 1 || len(bp) != 2 {
		t.Errorf("a=%v %v then %v, b=%v %v: each attempt must read each note once", am, ap, am2, bm, bp)
	}
}

// /SWARM RACE: the master is told the person asked for a race, and a plan
// without a race unit is refused until it has one; a race flag on anything
// but a new goal, or with races off, is refused before a swarm starts.
func TestTheRaceThePersonAskedFor(t *testing.T) {
	m := newSwarmModel(t, []swarmUnit{raceUnit()})
	edit := []swarmUnit{{ID: "e1", Title: "fix", Kind: "edit", Owns: []string{"calc/calc.go"}, Check: "grep -q fixed calc/calc.go"}}
	m.master = func(n int, last string) []string {
		if n == 0 {
			return swarmCall(t, "m0", map[string]any{"action": "plan", "units": edit})
		}
		if n == 1 {
			return swarmCall(t, "m1", map[string]any{"action": "plan", "units": []swarmUnit{raceUnit()}})
		}
		return nil
	}
	rs := newRaceScript()
	rs.steps["a"] = racePasses(`package calc\n\n// fixed by a\n`)
	rs.steps["b"] = racePasses(`package calc\n\n// fixed by b, at more length\n\nfunc more() {}\n`)
	m.scriptCtx["r1"] = rs.serve(t)
	addr := steerServer(t, m)
	req := swarmGoal("the total is wrong")
	req.SwarmRace = true
	res := runSwarmClient(t, addr, req, nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	m.mu.Lock()
	first := sentMessages(t, m.mbodies[0])
	second := sentMessages(t, m.mbodies[1])
	m.mu.Unlock()
	if !strings.Contains(first[1].Content, "The person asked for a race (/swarm race)") {
		t.Errorf("the master was not told of the race:\n%s", first[1].Content)
	}
	if got := second[len(second)-1].Content; !strings.Contains(got, "plan refused: the person asked for a race") {
		t.Errorf("a plan with no race unit was taken: %s", got)
	}
	if got := proposedPaths(res.done)["calc/calc.go"]; !strings.Contains(got, "fixed by") {
		t.Errorf("the race's winner was not merged: %q", got)
	}

	no := false
	m2 := newSwarmModel(t, nil)
	addr2, _ := steerServerWith(t, m2, func(c *MCPConfig) { c.Swarm.Race = &no })
	for _, c := range []struct {
		name string
		req  func() protocol.PromptRequest
		want string
	}{
		{"races off", func() protocol.PromptRequest { r := swarmGoal("x"); r.SwarmRace = true; return r }, "mcp.swarm.race"},
		{"on an action", func() protocol.PromptRequest {
			r := protocol.PromptRequest{}
			r.SwarmAction, r.SwarmID, r.SwarmRace = protocol.SwarmActionResume, protocol.SwarmLatest, true
			return r
		}, "a race is a new swarm's"},
	} {
		got := runSwarmClient(t, addr2, c.req(), nil)
		if !strings.Contains(got.done.Error, c.want) {
			t.Errorf("%s: %q, want a refusal naming %q", c.name, got.done.Error, c.want)
		}
	}
}
