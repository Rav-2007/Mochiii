package main

import (
	"context"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mochiii/protocol"
)

// steer sends one steering request on its own connection, as the terminal
// does while the swarm's turn holds the first, and returns what the daemon
// said or why it refused.
func steer(t *testing.T, addr protocol.Address, action, child, text string) (said, refused string) {
	t.Helper()
	req := protocol.PromptRequest{}
	req.SwarmAction, req.SwarmChild, req.SwarmText = action, child, text
	_, dec, _ := swarmRequestClient(t, addr, req, swarmCaps)
	var b strings.Builder
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("reading the steering reply: %v", err)
		}
		b.WriteString(msg.Token)
		if msg.Done {
			return b.String(), msg.Error
		}
	}
}

// restartedRe is a restart's answer: the new writer, on its unit.
var restartedRe = regexp.MustCompile(`^restarted: (w[0-9]+) started on unit b1 `)

// turnEnds is the swarm turn's end; a turn that does not end fails the test
// rather than hanging it (runSwarmClient's own failure ends its goroutine).
func turnEnds(t *testing.T, done <-chan swarmTurnResult) swarmTurnResult {
	t.Helper()
	select {
	case res := <-done:
		return res
	case <-time.After(70 * time.Second):
		t.Fatal("the swarm's turn did not end")
	}
	return swarmTurnResult{}
}

// waitSteered polls cond, failing the test if it stays false.
func waitSteered(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// theRunningSwarm is the one swarm a test started.
func theRunningSwarm(t *testing.T) *swarmRun {
	t.Helper()
	runningSwarms.mu.Lock()
	defer runningSwarms.mu.Unlock()
	if len(runningSwarms.byRoot) != 1 {
		t.Fatalf("%d swarms running, want 1", len(runningSwarms.byRoot))
	}
	for _, rs := range runningSwarms.byRoot {
		return rs.run
	}
	return nil
}

// writerOn is the name of the writer working unit, once it has called the
// model.
func (m *swarmModel) writerOn(unit string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, u := range m.unitOf {
		if u == unit && m.calls[name] > 0 {
			return name
		}
	}
	return ""
}

func steerServer(t *testing.T, m *swarmModel) protocol.Address {
	t.Helper()
	addr, _ := steerServerWith(t, m, nil)
	return addr
}

// steerServerWith is steerServer with the settings changed by set.
func steerServerWith(t *testing.T, m *swarmModel, set func(*MCPConfig)) (protocol.Address, *Server) {
	t.Helper()
	stateIn(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	old := providerLaneOnThisMachine
	providerLaneOnThisMachine = func(string) bool { return false }
	t.Cleanup(func() { providerLaneOnThisMachine = old })
	cfg := MCPConfig{Enabled: true}
	cfg.Budget.Task = &MCPTaskBudgetConfig{SegmentCalls: 2}
	if set != nil {
		set(&cfg)
	}
	addr, _, srv := agentSocketServer(t, m.serve(t), cfg)
	return addr, srv
}

// blockFirst is a unit's writers: the first waits until it is stopped, and
// each later one works the unit (edit, check | handoff | finish).
func blockFirst(path, content, check string, firsts *atomic.Int32) func(context.Context, int, []byte) []string {
	return func(ctx context.Context, n int, _ []byte) []string {
		if n == 0 && firsts.Add(1) == 1 {
			<-ctx.Done()
			return nil
		}
		return workSteps(path, content, check)(n)
	}
}

func workSteps(path, content, check string) func(int) []string {
	return func(n int) []string {
		switch n {
		case 0:
			return toolCallSSE("e", "builtin__propose_edit", `{"path":"`+path+`","search":"","replace":"`+content+`"}`)
		case 1:
			return toolCallSSE("c", "builtin__run_command", `{"command":"`+check+`"}`)
		case 2:
			return textSSE("HANDOFF: checked; finish next.")
		case 3:
			return toolCallSSE("f", "builtin__finish_task", `{"status":"done","summary":"done"}`)
		}
		return toolCallSSE("b", "builtin__finish_task", `{"status":"blocked","summary":"unscripted"}`)
	}
}

// STEERING ACTS ON THE ONE WORKER IT NAMES: the person's words reach that
// worker's next segment as the person's; a stop ends that worker and no
// other; a restart starts its unit again in a new writer; the master and
// unknown workers are refused; and once the swarm ends there is nothing to
// steer.
func TestSteeringActsOnTheWorkerItNames(t *testing.T) {
	units := []swarmUnit{
		{ID: "a1", Title: "types", Kind: "contract", Owns: []string{"api/types.go"}, Check: "grep -q Status api/types.go"},
		{ID: "b1", Title: "docs", Kind: "edit", Owns: []string{"docs/notes.md"}, Check: "grep -q Notes docs/notes.md"},
	}
	m := newSwarmModel(t, units)
	release := make(chan struct{})
	m.scriptCtx["a1"] = func(ctx context.Context, n int, _ []byte) []string {
		switch n {
		case 0: // held until the test has steered
			select {
			case <-release:
			case <-ctx.Done():
				return nil
			}
			return toolCallSSE("l", "builtin__list_directory", `{"path":"."}`)
		case 1:
			return workSteps("api/types.go", `package api\n\ntype Status int64\n`, "")(0)
		case 2:
			return textSSE("HANDOFF: edited; check next.")
		case 3:
			return toolCallSSE("c", "builtin__run_command", `{"command":"grep -q Status api/types.go"}`)
		case 4:
			return toolCallSSE("f", "builtin__finish_task", `{"status":"done","summary":"done"}`)
		}
		return toolCallSSE("b", "builtin__finish_task", `{"status":"blocked","summary":"unscripted"}`)
	}
	var firsts atomic.Int32
	m.scriptCtx["b1"] = blockFirst("docs/notes.md", `# Notes\n`, "grep -q Notes docs/notes.md", &firsts)
	// The master leaves a failed b1 to the person: its restart, not a retry.
	m.master = func(n int, last string) []string {
		if strings.Contains(last, "unit b1: failed") {
			return swarmCall(t, "hold", map[string]any{"action": "wait"})
		}
		return nil
	}
	addr := steerServer(t, m)
	done := make(chan swarmTurnResult, 1)
	go func() { done <- runSwarmClient(t, addr, swarmGoal("add the status type and its notes"), nil) }()

	waitSteered(t, "both writers have started", func() bool { return m.writerOn("a1") != "" && m.writerOn("b1") != "" })
	a, b := m.writerOn("a1"), m.writerOn("b1")
	r := theRunningSwarm(t)

	for _, c := range []struct{ name, action, child, text, want string }{
		{"the master", protocol.SwarmActionTell, "master", "hurry", "master"},
		{"an unknown worker", protocol.SwarmActionStop, "w9", "", "no worker w9"},
		{"words left out", protocol.SwarmActionTell, a, "", "say what to tell it"},
	} {
		if said, why := steer(t, addr, c.action, c.child, c.text); why == "" || !strings.Contains(why, c.want) || said != "" {
			t.Errorf("%s: said %q, refused %q; want a refusal naming %q", c.name, said, why, c.want)
		}
	}

	if said, why := steer(t, addr, protocol.SwarmActionTell, a, "make Status an int64"); why != "" || !strings.Contains(said, "next segment") {
		t.Fatalf("tell: said %q, refused %q", said, why)
	}
	if said, why := steer(t, addr, protocol.SwarmActionStop, b, ""); why != "" || !strings.Contains(said, b+" is stopping") {
		t.Fatalf("stop: said %q, refused %q", said, why)
	}
	waitSteered(t, b+" has ended and b1 is failed", func() bool {
		st, _ := r.sup.state(b)
		return st.terminal() && r.unitSettled("b1")
	})
	if st, _ := r.sup.state(a); st.terminal() {
		t.Fatalf("stopping %s ended %s too (%s)", b, a, st)
	}
	said, why := steer(t, addr, protocol.SwarmActionRestart, b, "")
	if m := restartedRe.FindStringSubmatch(said); why != "" || m == nil || m[1] == b {
		t.Fatalf("restart: said %q, refused %q; want a new writer on b1", said, why)
	}
	close(release)

	res := turnEnds(t, done)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	got := proposedPaths(res.done)
	if !strings.Contains(got["docs/notes.md"], "Notes") || !strings.Contains(got["api/types.go"], "int64") {
		t.Errorf("the review lacks a unit: %v", got)
	}

	bodies := m.writerBodies("a1")
	if len(bodies) < 4 {
		t.Fatalf("%s made %d call(s), want a second segment", a, len(bodies))
	}
	msgs := sentMessages(t, bodies[3])
	second := msgs[len(msgs)-1].Content
	person, swarm := strings.Index(second, "What the user added"), strings.Index(second, "make Status an int64")
	if person < 0 || swarm < person {
		t.Errorf("the person's words are not in %s's next segment as the person's:\n%s", a, second)
	}
	if i := strings.Index(second, "From the swarm since the task began"); i >= 0 && i < swarm {
		t.Errorf("the person's words were shown as the swarm's:\n%s", second)
	}
	if strings.Contains(strings.Join(func() []string {
		var out []string
		for _, body := range m.writerBodies("b1") {
			out = append(out, string(body))
		}
		return out
	}(), "\n"), "make Status an int64") {
		t.Errorf("words told to %s reached b1's writers", a)
	}
	mt := m.masterText()
	for _, want := range []string{"steer: the person told it: make Status an int64", b + " steer: the person stopped it", "the person restarted unit b1"} {
		if !strings.Contains(mt, want) {
			t.Errorf("the master was not told %q:\n%s", want, m.lastMasterSaw())
		}
	}
	if said, why := steer(t, addr, protocol.SwarmActionTell, a, "too late"); !strings.Contains(why, "no swarm is running") {
		t.Errorf("after the swarm: said %q, refused %q", said, why)
	}
}

// STOP ALL stops every worker and never the master: the master goes on, sees
// its units failed, and its retries finish them.
func TestStopAllSparesTheMaster(t *testing.T) {
	units := []swarmUnit{
		{ID: "a1", Title: "one", Kind: "edit", Owns: []string{"one.txt"}, Check: "grep -q one one.txt"},
		{ID: "b1", Title: "two", Kind: "edit", Owns: []string{"two.txt"}, Check: "grep -q two two.txt"},
	}
	m := newSwarmModel(t, units)
	var fa, fb atomic.Int32
	m.scriptCtx["a1"] = blockFirst("one.txt", `one\n`, "grep -q one one.txt", &fa)
	m.scriptCtx["b1"] = blockFirst("two.txt", `two\n`, "grep -q two two.txt", &fb)
	addr := steerServer(t, m)
	done := make(chan swarmTurnResult, 1)
	go func() { done <- runSwarmClient(t, addr, swarmGoal("write both files"), nil) }()

	waitSteered(t, "both writers have started", func() bool { return m.writerOn("a1") != "" && m.writerOn("b1") != "" })
	a, b := m.writerOn("a1"), m.writerOn("b1")
	said, why := steer(t, addr, protocol.SwarmActionStop, protocol.SwarmChildAll, "")
	if why != "" || !strings.Contains(said, a) || !strings.Contains(said, b) || strings.Contains(said, "master") {
		t.Fatalf("stop all: said %q, refused %q", said, why)
	}
	res := turnEnds(t, done)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	got := proposedPaths(res.done)
	if !strings.Contains(got["one.txt"], "one") || !strings.Contains(got["two.txt"], "two") {
		t.Errorf("the master did not go on to finish the units: %v", got)
	}
	if !strings.Contains(m.masterText(), "the person stopped every worker") {
		t.Errorf("the master was not told of the stop:\n%s", m.lastMasterSaw())
	}
}

// A steering request is refused before it reaches a swarm when its worker
// is not a worker's name, and when nothing runs.
func TestSteeringIsRefusedWithoutASwarm(t *testing.T) {
	m := newSwarmModel(t, nil)
	addr := steerServer(t, m)
	for _, c := range []struct{ action, child, want string }{
		{protocol.SwarmActionTell, "w1", "no swarm is running"},
		{protocol.SwarmActionRestart, "all", `"all" is not a swarm worker`},
		{protocol.SwarmActionStop, "../etc", `"../etc" is not a swarm worker`},
	} {
		if said, why := steer(t, addr, c.action, c.child, "x"); why == "" || !strings.Contains(why, c.want) {
			t.Errorf("%s %s: said %q, refused %q", c.action, c.child, said, why)
		}
	}
}

// RESTARTING A WORKER THAT IS STILL RUNNING stops it first, then starts its
// unit again in a new writer.
func TestRestartingARunningWorkerStopsItFirst(t *testing.T) {
	units := []swarmUnit{{ID: "a1", Title: "one", Kind: "edit", Owns: []string{"one.txt"}, Check: "grep -q one one.txt"}}
	m := newSwarmModel(t, units)
	var first atomic.Int32
	var firstStopped atomic.Bool
	m.scriptCtx["a1"] = func(ctx context.Context, n int, _ []byte) []string {
		if n == 0 && first.Add(1) == 1 {
			<-ctx.Done()
			firstStopped.Store(true)
			return nil
		}
		return workSteps("one.txt", `one\n`, "grep -q one one.txt")(n)
	}
	m.master = func(n int, last string) []string {
		if strings.Contains(last, "unit a1: failed") {
			return swarmCall(t, "hold", map[string]any{"action": "wait"}) // the person's restart, not a retry
		}
		return nil
	}
	addr := steerServer(t, m)
	done := make(chan swarmTurnResult, 1)
	go func() { done <- runSwarmClient(t, addr, swarmGoal("write one"), nil) }()
	waitSteered(t, "the writer has started", func() bool { return m.writerOn("a1") != "" })
	a := m.writerOn("a1")
	said, why := steer(t, addr, protocol.SwarmActionRestart, a, "")
	if mm := regexp.MustCompile(`^restarted: (w[0-9]+) started on unit a1 `).FindStringSubmatch(said); why != "" || mm == nil || mm[1] == a {
		t.Fatalf("restart: said %q, refused %q", said, why)
	}
	if !firstStopped.Load() {
		t.Error("the running writer was not stopped before its unit started again")
	}
	res := turnEnds(t, done)
	if got := proposedPaths(res.done)["one.txt"]; !strings.Contains(got, "one") {
		t.Errorf("the restarted unit's work is not in the review: %q", got)
	}
}
