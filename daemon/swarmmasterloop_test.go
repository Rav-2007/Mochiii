package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"mochiii/protocol"
)

// THE MASTER'S OWN LOOP, AGAINST A SCRIPTED MODEL (swarmmaster.go runSwarmMaster).

func swarmCall(t *testing.T, id string, args map[string]any) []string {
	t.Helper()
	raw, _ := json.Marshal(args)
	return toolCallSSE(id, "builtin__swarm", string(raw))
}

func runMaster(t *testing.T, responses ...[]string) (*swarmRun, *fakeHooks, agentResult, string, []protocol.ToolActivity) {
	t.Helper()
	r, h := testRun(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, auto, acts, _, err := runMasterOn(t, ctx, r, "", responses...)
	if err != nil {
		t.Fatalf("runSwarmMaster: %v", err)
	}
	return r, h, res, auto, acts
}

// runMasterOn runs the master of r against the scripted responses, with resume
// as a resumed swarm's record, and returns what the model was sent.
func runMasterOn(t *testing.T, ctx context.Context, r *swarmRun, resume string, responses ...[]string) (agentResult, string, []protocol.ToolActivity, [][]byte, error) {
	t.Helper()
	return runMasterFrom(t, ctx, r, resume, time.Now(), responses...)
}

// runMasterFrom is runMasterOn for a turn that started at turnStart.
func runMasterFrom(t *testing.T, ctx context.Context, r *swarmRun, resume string, turnStart time.Time, responses ...[]string) (agentResult, string, []protocol.ToolActivity, [][]byte, error) {
	t.Helper()
	// agentUpstream's capture, under a lock: a stopped loop's last request can
	// still be arriving when this returns.
	var mu sync.Mutex
	var bodies [][]byte
	base := rawSSEServerFunc(t, func(body []byte) []string {
		mu.Lock()
		defer mu.Unlock()
		n := len(bodies)
		bodies = append(bodies, body)
		if n >= len(responses) {
			return textSSE("unscripted")
		}
		return responses[n]
	})
	s := loopServer(t, base, MCPConfig{Enabled: true})
	registry, _ := s.buildRegistry(context.Background(), s.logger, &proposalSink{}, "")
	t.Cleanup(func() { _ = registry.Close() })
	var acts []protocol.ToolActivity
	res, auto, err := s.runSwarmMaster(ctx, r, swarmMasterTurn{turnStart: turnStart, registry: registry, model: "m",
		mode: "auto", system: "SYSTEM", goal: "add the status endpoint", appr: allowAll{}, resume: resume,
		stream: renewingStream{onActivity: func(a protocol.ToolActivity) { mu.Lock(); acts = append(acts, a); mu.Unlock() }}})
	mu.Lock()
	defer mu.Unlock()
	return res, auto, append([]protocol.ToolActivity(nil), acts...), append([][]byte(nil), bodies...), err
}

type allowAll struct{}

func (allowAll) Ask(context.Context, protocol.ToolApprovalRequest) approvalDecision {
	return approvalDecision{Decision: protocol.ApprovalApprove}
}

var twoUnits = []swarmUnit{
	{ID: "c1", Title: "types", Kind: "contract", Owns: []string{"api/types.go"}, Check: "go test ./api"},
	{ID: "w-a", Title: "handler", Kind: "edit", Owns: []string{"api/a"}, Deps: []string{"c1"}, Check: "go test ./api/a"},
}

// THE MASTER PLANS, DELEGATES AND FINISHES: every unit is done by a writer,
// the master never writes, and no autopilot is needed.
func TestTheMasterPlansDelegatesAndFinishes(t *testing.T) {
	r, h, res, auto, acts := runMaster(t,
		swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "wait"}),
		swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}),
		swarmCall(t, "5", map[string]any{"action": "finish"}),
		textSSE("Both units are done."),
	)
	if auto != "" {
		t.Errorf("the autopilot took over: %s", auto)
		for _, a := range acts {
			t.Logf("act %s %s %q", a.Tool, a.Phase, a.Detail)
		}
	}
	if r.statusOf("c1") != unitDone || r.statusOf("w-a") != unitDone {
		t.Errorf("c1 %s, w-a %s", r.statusOf("c1"), r.statusOf("w-a"))
	}
	if got := h.startedUnits(); strings.Join(got, ",") != "c1,w-a" {
		t.Errorf("started %v", got)
	}
	if !strings.Contains(res.FinalText, "Both units are done") {
		t.Errorf("final text %q", res.FinalText)
	}
}

// THE MASTER IS NOT HELD TO AN ORDINARY TURN'S SIZE: its steps are its pool's
// calls and its time is the swarm's. A swarm of two units took the master more
// than the turn's 8 steps (mcp.budget.max_iterations), and it stopped with
// units still running; and a swarm outlasts the turn's 10 minutes.
//
// Neuter check: drop ledger.ownLimits in runSwarmMaster and both fail, the
// autopilot taking over from a master that ran out of turn.
func TestTheMasterOutlastsAnOrdinaryTurnsSteps(t *testing.T) {
	steps := [][]string{
		swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "wait"}),
	}
	for i := range 8 { // more than the turn's 8 steps on their own
		steps = append(steps, swarmCall(t, fmt.Sprintf("t%d", i), map[string]any{"action": "tell", "child": "c1",
			"text": fmt.Sprintf("note %d", i)}))
	}
	steps = append(steps,
		swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}),
		swarmCall(t, "5", map[string]any{"action": "finish"}),
		textSSE("Both units are done."))
	r, h, res, auto, _ := runMaster(t, steps...)
	if auto != "" {
		t.Errorf("the autopilot took over: %s", auto)
	}
	if got := h.startedUnits(); strings.Join(got, ",") != "c1,w-a" {
		t.Errorf("started %v", got)
	}
	if r.statusOf("w-a") != unitDone || !strings.Contains(res.FinalText, "Both units are done") {
		t.Errorf("w-a %s, final text %q", r.statusOf("w-a"), res.FinalText)
	}
}

func TestTheMasterOutlastsAnOrdinaryTurnsTime(t *testing.T) {
	r, h := testRun(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The turn began longer ago than turn_timeout_seconds (600 by default).
	_, auto, _, _, err := runMasterFrom(t, ctx, r, "", time.Now().Add(-11*time.Minute),
		swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "wait"}),
		swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}),
		swarmCall(t, "5", map[string]any{"action": "finish"}),
		textSSE("Both units are done."))
	if err != nil {
		t.Fatalf("runSwarmMaster: %v", err)
	}
	if auto != "" {
		t.Errorf("the autopilot took over: %s", auto)
	}
	if got := h.startedUnits(); strings.Join(got, ",") != "c1,w-a" {
		t.Errorf("started %v", got)
	}
}

// THE MASTER STOPS WITHOUT FINISHING: the autopilot runs the rest of its plan.
//
// Neuter check: drop the runAutopilot call in runSwarmMaster and no unit runs.
func TestTheAutopilotTakesOverFromAMasterThatStops(t *testing.T) {
	r, h, _, auto, _ := runMaster(t,
		swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}),
		textSSE("I planned it."), // and stops, without starting or finishing anything
	)
	if !strings.Contains(auto, "without finishing") {
		t.Errorf("autopilot reason %q", auto)
	}
	if r.statusOf("c1") != unitDone || r.statusOf("w-a") != unitDone || len(h.startedUnits()) != 2 {
		t.Errorf("c1 %s, w-a %s, started %v", r.statusOf("c1"), r.statusOf("w-a"), h.startedUnits())
	}
}

// THE MASTER CANNOT WRITE: an edit it asks for is refused by its role, and
// nothing is written.
func TestTheMastersEditIsRefused(t *testing.T) {
	_, h, _, _, acts := runMaster(t,
		toolCallSSE("1", "builtin__propose_edit", `{"path":"a.go","search":"","replace":"package a\n"}`),
		toolCallSSE("2", "builtin__run_command", `{"command":"touch x"}`),
		swarmCall(t, "3", map[string]any{"action": "finish"}),
		textSSE("ok"),
	)
	denied := map[string]bool{}
	for _, a := range acts {
		if a.Phase == protocol.ToolPhaseDenied {
			denied[a.Tool] = true
		}
	}
	if !denied["propose_edit"] || !denied["run_command"] {
		t.Errorf("denied %v; activity %+v", denied, acts)
	}
	if len(h.startedUnits()) != 0 {
		t.Error("a writer ran")
	}
}

// THE MASTER'S LIMITS ARE ITS OWN: a loop of another role started in the
// master's context (a reader answering inside one of its calls) keeps its
// turn's ceilings.
//
// Neuter check: drop the l.role != role test in ownLimitsFor and this fails.
func TestTheMastersLimitsBindOnlyTheMaster(t *testing.T) {
	ctx := withOwnLimits(context.Background(), &loopLimits{role: &roleSwarmMaster, calls: 60,
		deadline: time.Now().Add(time.Hour)})
	turn := budget{maxIterations: 8, maxTurnIterations: 24, deadline: time.Now().Add(10 * time.Minute)}
	if got := ownLimitsFor(ctx, &roleSwarmMaster).apply(turn); got.maxIterations != 60 || got.maxTurnIterations != 60 {
		t.Errorf("the master's loop: %d/%d steps, want 60", got.maxIterations, got.maxTurnIterations)
	}
	if got := ownLimitsFor(ctx, &roleResearcher).apply(turn); got.maxIterations != 8 || !got.deadline.Equal(turn.deadline) {
		t.Errorf("another role's loop was given the master's limits: %+v", got)
	}
	if got := ownLimitsFor(ctx, nil).apply(turn); got.maxIterations != 8 {
		t.Errorf("a loop with no role was given the master's limits: %d steps", got.maxIterations)
	}
}
