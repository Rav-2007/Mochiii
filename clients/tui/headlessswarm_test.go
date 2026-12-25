package tui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// `mochiii --swarm "<goal>"` (headlessswarm.go).

var swarmFeatures = []string{protocol.FeatureUnattended, protocol.FeatureUnattendedLimits,
	protocol.FeatureUnattendedSpend, protocol.FeatureSwarmUnattended}

// --swarm IS CHECKED LIKE EVERY FLAG: a swarm needs --allow run, since its
// units are done only by checks run in the sandbox, and it takes none of the
// flags that make a run something else.
func TestTheSwarmFlagIsChecked(t *testing.T) {
	o, err := parseHeadlessFlags(headlessFlags{swarm: "add a field", allow: "run,edit", maxUSD: 3, maxCalls: 40})
	if err != nil || !o.swarm || o.mode() != "" {
		t.Fatalf("parsed %+v (err %v)", o, err)
	}
	if !(headlessFlags{swarm: "x"}).any() {
		t.Error("--swarm did not make the run headless")
	}
	for name, bad := range map[string]headlessFlags{
		"no --allow run": {swarm: "x", allow: "edit"},
		"--task":         {swarm: "x", allow: "run", task: "fix"},
		"--plan":         {swarm: "x", allow: "run", plan: true},
		"--skill":        {swarm: "x", allow: "run", skill: "review"},
		"--max-tokens":   {swarm: "x", allow: "run", maxTokens: 1000},
		"--save":         {swarm: "x", allow: "run", save: "chat"},
	} {
		if _, err := parseHeadlessFlags(bad); err == nil {
			t.Errorf("%s: %+v was accepted", name, bad)
		}
	}
	if _, err := headlessSwarmGoal("a question", headlessFlags{swarm: "a goal"}); err == nil {
		t.Error("-p beside --swarm was accepted: which is the goal?")
	}
	if goal, err := headlessSwarmGoal("", headlessFlags{swarm: "a goal"}); err != nil || goal != "a goal" {
		t.Errorf("the goal is %q (err %v)", goal, err)
	}
}

// A SWARM'S LIMIT IS ITS BUDGET: it declares CapSwarm and none of the
// connection's limits (a daemon refuses a swarm with them), and sends
// --max-usd and --max-calls as the swarm's budget. Any other run is as it was.
func TestASwarmDeclaresItsBudgetNotLimits(t *testing.T) {
	o, err := parseHeadlessFlags(headlessFlags{swarm: "x", allow: "run", maxUSD: 3, maxCalls: 40, timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	caps := o.capabilities()
	if !slices.Contains(caps, protocol.CapSwarm) {
		t.Errorf("a swarm does not declare %s: %v", protocol.CapSwarm, caps)
	}
	for _, c := range caps {
		for _, limit := range []string{protocol.CapMaxCallsPrefix, protocol.CapTimeoutMSPrefix, protocol.CapMaxUSDMicrosPrefix} {
			if strings.HasPrefix(c, limit) {
				t.Errorf("a swarm declares the connection limit %s", c)
			}
		}
	}
	if b := headlessSwarmBudget(o); b == nil || b.USD != 3 || b.Calls != 40 {
		t.Errorf("the swarm's budget is %+v, want $3 and 40 calls", b)
	}
	plain, _ := parseHeadlessFlags(headlessFlags{allow: "run", maxCalls: 40})
	if pc := plain.capabilities(); slices.Contains(pc, protocol.CapSwarm) || !slices.Contains(pc, protocol.CapMaxCallsPrefix+"40") {
		t.Errorf("a plain run's capabilities changed: %v", pc)
	}
	if headlessSwarmBudget(plain) != nil {
		t.Error("a plain run sends a swarm's budget")
	}
}

// aSwarmThatRuns is a swarm as the daemon streams it: running, one worker's
// command asked about and run, its end in phase, and the merged edit.
func aSwarmThatRuns(phase string, answers chan protocol.ToolApprovalResponse) headlessScript {
	units := func(status string) []protocol.SwarmUnit {
		return []protocol.SwarmUnit{{ID: "a1", Title: "one", Status: status, Child: "w1"}}
	}
	return func(t *testing.T, dec *json.Decoder, enc *json.Encoder) {
		_ = enc.Encode(protocol.TokenResponse{TokenExtras: protocol.TokenExtras{SwarmStatus: &protocol.SwarmStatus{ID: "s1",
			Phase: protocol.SwarmPhaseRunning, Units: units(protocol.SwarmUnitRunning), Budget: protocol.SwarmAmount{USD: 3, Calls: 40}}}})
		_ = enc.Encode(protocol.TokenResponse{ToolApproval: &protocol.ToolApprovalRequest{CallID: "w1:c", Tool: "sandbox_exec",
			Lane: protocol.LaneFirstParty, Confined: true, ArgumentsSHA256: "abc", ApprovalExtras: protocol.ApprovalExtras{Agent: "w1"}}})
		var a protocol.ToolApprovalResponse
		if dec.Decode(&a) != nil {
			return
		}
		answers <- a
		for _, p := range []string{protocol.ToolPhaseRunning, protocol.ToolPhaseRunning, protocol.ToolPhaseSucceeded} {
			_ = enc.Encode(protocol.TokenResponse{ToolActivity: &protocol.ToolActivity{CallID: "w1:c", Tool: "sandbox_exec",
				Phase: p, Target: "make one", Agent: "w1"}})
		}
		// Past --max-calls 1 now: the swarm goes on only if the client did not
		// hang up, so a client counting a swarm's tool calls never sees Done.
		_ = enc.Encode(protocol.TokenResponse{ToolApproval: &protocol.ToolApprovalRequest{CallID: "w1:d", Tool: "sandbox_exec",
			Lane: protocol.LaneFirstParty, Confined: true, ArgumentsSHA256: "abd", ApprovalExtras: protocol.ApprovalExtras{Agent: "w1"}}})
		if dec.Decode(&a) != nil {
			return
		}
		_ = enc.Encode(protocol.TokenResponse{TokenExtras: protocol.TokenExtras{SwarmStatus: &protocol.SwarmStatus{ID: "s1",
			Phase: phase, Units: units(protocol.SwarmUnitMerged)}}})
		_ = enc.Encode(protocol.TokenResponse{Done: true,
			EditProposals: []protocol.EditBlockWire{{FilePath: "a.txt", Search: "helo", Replace: "hello"}}})
	}
}

// A SWARM, END TO END: the goal sent as a swarm with its budget, the worker's
// command answered from --allow, each event named for its worker, the last
// status in the result, and exit 0 only because the swarm's phase is done.
// --max-calls is the swarm's budget, so the client never hangs up on a count
// of tool calls past it.
func TestAHeadlessSwarmRunsToItsEnd(t *testing.T) {
	answers := make(chan protocol.ToolApprovalResponse, 1)
	_, reqs := headlessDaemon(t, swarmFeatures, aSwarmThatRuns(protocol.SwarmPhaseDone, answers))
	o, err := parseHeadlessFlags(headlessFlags{swarm: "x", allow: "run", maxUSD: 3, maxCalls: 1, output: "json"})
	if err != nil {
		t.Fatal(err)
	}
	code, res, all := runInto(t, realTempDir(t), o)
	if code != exitDone || res.Stop != "done" {
		t.Fatalf("exit %d, stop %q: %s", code, res.Stop, all)
	}
	req := <-reqs
	if !req.Swarm || req.Prompt != "fix the typo" || req.Mode != "" || req.TaskBudget == nil || req.TaskBudget.Calls != 1 {
		t.Errorf("the request is not the swarm's: swarm=%v prompt=%q mode=%q budget=%+v", req.Swarm, req.Prompt, req.Mode, req.TaskBudget)
	}
	if a := <-answers; !a.Approval {
		t.Error("the worker's confined command was refused with --allow run")
	}
	if res.Swarm == nil || res.Swarm.Phase != protocol.SwarmPhaseDone {
		t.Errorf("the result's swarm is %+v", res.Swarm)
	}
	if len(res.Tools) == 0 || res.Tools[0].Agent != "w1" {
		t.Errorf("the tools do not name their worker: %+v", res.Tools)
	}
}

// ONLY A SWARM WHOSE WHOLE CHECK PASSED EXITS 0: a failed or stopped one is
// incomplete (exit 5), whatever the turn's own end said.
func TestAFailedSwarmDoesNotExitDone(t *testing.T) {
	for _, phase := range []string{protocol.SwarmPhaseFailed, protocol.SwarmPhaseStopped} {
		answers := make(chan protocol.ToolApprovalResponse, 1)
		headlessDaemon(t, swarmFeatures, aSwarmThatRuns(phase, answers))
		o, _ := parseHeadlessFlags(headlessFlags{swarm: "x", allow: "run", output: "json"})
		code, res, all := runInto(t, realTempDir(t), o)
		if code != exitLimit || res.Stop != "incomplete:swarm_"+phase {
			t.Errorf("phase %s: exit %d, stop %q: %s", phase, code, res.Stop, all)
		}
	}
	if stop, code := headlessSwarmExit("done", nil, true, exitDone); code != exitLimit || stop != "incomplete:swarm_no_status" {
		t.Errorf("a swarm that sent no status: %q, exit %d", stop, code)
	}
	if stop, code := headlessSwarmExit("done", nil, false, exitDone); code != exitDone || stop != "done" {
		t.Errorf("a plain run's end changed: %q, exit %d", stop, code)
	}
}

// stream-json CARRIES THE SWARM: each status as its own line, and each tool
// event's worker; text output says each unit's progress and each tool line's
// worker on stderr.
func TestASwarmStreamsItsStatusAndWorkers(t *testing.T) {
	answers := make(chan protocol.ToolApprovalResponse, 1)
	headlessDaemon(t, swarmFeatures, aSwarmThatRuns(protocol.SwarmPhaseDone, answers))
	o, _ := parseHeadlessFlags(headlessFlags{swarm: "x", allow: "run", output: "stream-json"})
	_, _, all := runInto(t, realTempDir(t), o)
	var swarms, agents int
	for _, line := range strings.Split(strings.TrimSpace(all), "\n") {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) != nil {
			t.Fatalf("stdout holds a line that is no JSON: %q", line)
		}
		switch {
		case ev["type"] == "swarm":
			swarms++
		case ev["type"] == "tool" && ev["agent"] == "w1":
			agents++
		}
	}
	if swarms != 2 || agents == 0 {
		t.Errorf("%d swarm line(s), %d tool line(s) naming w1:\n%s", swarms, agents, all)
	}

	answers = make(chan protocol.ToolApprovalResponse, 1)
	headlessDaemon(t, swarmFeatures, aSwarmThatRuns(protocol.SwarmPhaseDone, answers))
	o, _ = parseHeadlessFlags(headlessFlags{swarm: "x", allow: "run"})
	_, _, all = runInto(t, realTempDir(t), o)
	for _, want := range []string{"swarm running: 1 unit(s), budget $3.00, 40 calls", "unit a1 running (w1): one",
		"unit a1 merged: one", "swarm done", "w1 "} {
		if !strings.Contains(all, want) {
			t.Errorf("text output lacks %q:\n%s", want, all)
		}
	}
}

// AN OLDER DAEMON IS NEVER SENT A SWARM: one without FeatureSwarmUnattended
// would answer the goal as a question, or refuse it.
func TestAnOlderDaemonIsSentNoSwarm(t *testing.T) {
	answers := make(chan protocol.ToolApprovalResponse, 1)
	_, reqs := headlessDaemon(t, swarmFeatures[:3], aSwarmThatRuns(protocol.SwarmPhaseDone, answers))
	o, _ := parseHeadlessFlags(headlessFlags{swarm: "x", allow: "run", output: "json"})
	code, res, _ := runInto(t, realTempDir(t), o)
	if code != exitError || !strings.Contains(res.Error, "cannot run a swarm unattended") {
		t.Errorf("exit %d, error %q", code, res.Error)
	}
	select {
	case r := <-reqs:
		t.Errorf("the goal was sent: %+v", r)
	case <-time.After(100 * time.Millisecond):
	}
}
