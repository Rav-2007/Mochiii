package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mochiii/daemon/mcp"
	"mochiii/protocol"
)

// withSwarmHooks gives every swarm turn of the test fake writers and readers.
func withSwarmHooks(t *testing.T, h swarmHooks) {
	t.Helper()
	old := swarmHooksFor
	swarmHooksFor = func(swarmEnv) swarmHooks { return h }
	t.Cleanup(func() { swarmHooksFor = old })
}

// swarmRequestClient dials, handshakes with caps and sends req.
func swarmRequestClient(t *testing.T, addr protocol.Address, req protocol.PromptRequest, caps []string) (*json.Encoder, *json.Decoder, net.Conn) {
	t.Helper()
	conn, err := protocol.Dial(addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second)) // a wiring bug fails, not hangs
	enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
	if err := enc.Encode(protocol.HandshakeRequest{ProtocolVersion: protocol.ProtocolVersion, ClientName: "swarm-test", Capabilities: caps}); err != nil {
		t.Fatal(err)
	}
	var hs protocol.HandshakeResponse
	if err := dec.Decode(&hs); err != nil || !hs.Ok {
		t.Fatalf("handshake: %v %+v", err, hs)
	}
	req.ProtocolVersion = protocol.ProtocolVersion
	if err := enc.Encode(req); err != nil {
		t.Fatal(err)
	}
	return enc, dec, conn
}

func swarmGoal(goal string) protocol.PromptRequest {
	req := protocol.PromptRequest{Prompt: goal}
	req.Swarm = true
	return req
}

var swarmCaps = []string{protocol.CapToolApproval, protocol.CapSwarm}

// A WHOLE SWARM TURN OVER THE REAL SOCKET: the master's plan is put to the
// client as a plan card it answers on the same connection; the master's own
// swarm calls ask nothing; its steps are its own on the board; statuses
// stream as the swarm changes; and the last status, saying done, comes before
// the turn's Done.
func TestASwarmTurnOverTheRealSocket(t *testing.T) {
	stateIn(t)
	withSwarmHooks(t, newFakeHooks())
	base, _, _ := agentUpstream(t,
		billedSSE(swarmCall(t, "1", map[string]any{"action": "plan", "units": twoUnits}), 0.01),
		billedSSE(swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}), 0.01),
		billedSSE(swarmCall(t, "3", map[string]any{"action": "wait"}), 0.01),
		billedSSE(swarmCall(t, "4", map[string]any{"action": "spawn_writer", "unit": "w-a"}), 0.01),
		billedSSE(swarmCall(t, "5", map[string]any{"action": "finish"}), 0.01),
		billedSSE(textSSE("Both done."), 0.01),
	)
	addr, auditPath, _ := agentSocketServer(t, base, MCPConfig{Enabled: true})
	tick := swarmStatusTick
	swarmStatusTick = 10 * time.Millisecond
	t.Cleanup(func() { swarmStatusTick = tick })
	req := swarmGoal("add the status endpoint")
	req.TaskBudget = &protocol.TaskBudget{USD: 3, Calls: 900}
	enc, dec, conn := swarmRequestClient(t, addr, req, swarmCaps)

	var (
		cards    []protocol.ToolApprovalRequest
		statuses []protocol.SwarmStatus
		acts     []protocol.ToolActivity
		text     strings.Builder
		done     protocol.TokenResponse
	)
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("reading the turn: %v (cards %d, statuses %d)", err, len(cards), len(statuses))
		}
		if q := msg.ToolApproval; q != nil {
			if q.SwarmPlan == nil {
				t.Fatalf("a question that is not the plan card was asked: %s__%s", q.Server, q.Tool)
			}
			// NOTHING IS WRITTEN WHILE THE CARD IS OPEN, though the status
			// comes every 10 ms: the terminal reads nothing while its panel is
			// up, and what is written past it meets the write deadline.
			_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			var past protocol.TokenResponse
			if err := dec.Decode(&past); err == nil {
				t.Fatalf("written while the plan card was open: %+v", past)
			}
			dec = json.NewDecoder(conn) // the timed-out read left the old decoder failed
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			cards = append(cards, *q)
			_ = enc.Encode(protocol.ToolApprovalResponse{ProtocolVersion: protocol.ProtocolVersion, Approval: true,
				CallID: q.CallID, ArgumentsSHA256: q.ArgumentsSHA256, Decision: protocol.ApprovalApprove})
		}
		if msg.SwarmStatus != nil {
			statuses = append(statuses, *msg.SwarmStatus)
		}
		if msg.ToolActivity != nil {
			acts = append(acts, *msg.ToolActivity)
		}
		text.WriteString(msg.Token)
		if msg.Done {
			done = msg
			break
		}
	}
	if done.Error != "" || !strings.Contains(text.String(), "Both done.") {
		t.Fatalf("the turn ended with error %q, text %q", done.Error, text.String())
	}

	if len(cards) != 1 {
		t.Fatalf("%d plan card(s), want 1", len(cards))
	}
	card := cards[0]
	if len(card.SwarmPlan.Units) != 2 || card.SwarmPlan.Units[1].Deps[0] != "c1" || card.SwarmPlan.Goal != "add the status endpoint" ||
		card.SwarmPlan.Budget.USD != 3 || card.SwarmPlan.Budget.Calls != 900 || card.SwarmPlan.Grant != protocol.SwarmGrantLine {
		t.Errorf("the plan card does not show the plan: %+v", card.SwarmPlan)
	}
	if card.Auto == nil || card.Auto.Asks == "" || card.Agent != "master" || card.ArgumentsSHA256 != argumentsDigest(card.Arguments) {
		t.Errorf("the card is not the person's to answer, named and bound: auto %+v, agent %q", card.Auto, card.Agent)
	}

	if len(statuses) < 3 {
		t.Fatalf("only %d status(es) streamed", len(statuses))
	}
	sawWaiting := false
	for _, st := range statuses {
		sawWaiting = sawWaiting || st.Phase == protocol.SwarmPhaseWaiting
	}
	if !sawWaiting {
		t.Error("no status said the plan card was waiting")
	}
	last := statuses[len(statuses)-1]
	if last.Phase != protocol.SwarmPhaseDone || last.ID == "" || last.Goal != "add the status endpoint" || len(last.Units) != 2 ||
		last.Budget.Calls != 900 || last.Spent.Calls != 12 { // the master's 6, and each fake writer's 3
		t.Errorf("the last status is not the swarm as it ended: %+v", last)
	}
	states := map[string]string{}
	for _, c := range last.Children {
		states[c.ID] = c.Kind + "/" + c.State
	}
	if states["master"] != "master/done" || states["w1"] != "writer/done" || states["w2"] != "writer/done" || last.Children[0].ID != "master" {
		t.Errorf("children as they ended: %v", states)
	}

	masterSteps := 0
	for _, a := range acts {
		if a.Tool == swarmToolName {
			masterSteps++
			if a.Agent != "master" || !strings.HasPrefix(a.CallID, "master:") {
				t.Errorf("a master's step is not its own: agent %q, id %q", a.Agent, a.CallID)
			}
		}
	}
	if masterSteps == 0 {
		t.Error("no step of the master's reached the client")
	}

	audit, _ := os.ReadFile(auditPath)
	if !bytes.Contains(audit, []byte(auditSwarmGrant)) {
		t.Errorf("the master's swarm calls are not audited as the swarm's:\n%s", audit)
	}
}

// A SWARM WITH NO WORKERS DOES NOT START: until the writers exist (S4) it is
// refused before its turn, saying so, and no model is called.
func TestASwarmWithNoWorkersSaysSo(t *testing.T) {
	stateIn(t)
	old := swarmHooksFor
	swarmHooksFor = nil // a build without workers
	t.Cleanup(func() { swarmHooksFor = old })
	base, calls, _ := agentUpstream(t, textSSE("unscripted"))
	addr, _, _ := agentSocketServer(t, base, MCPConfig{Enabled: true})
	_, dec, _ := swarmRequestClient(t, addr, swarmGoal("split the parser"), swarmCaps)
	var msg protocol.TokenResponse
	if err := dec.Decode(&msg); err != nil {
		t.Fatal(err)
	}
	if !msg.Done || !strings.Contains(msg.Error, "no swarm workers yet") {
		t.Errorf("got %+v", msg)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d model call(s) for a swarm that could not start", n)
	}
}

// A SWARM THAT CANNOT BE RESUMED IS REFUSED with the saved record's reason,
// before its turn: every unit done, or no saved swarm at all.
func TestASwarmThatCannotBeResumedSaysWhy(t *testing.T) {
	stateIn(t)
	withSwarmHooks(t, newFakeHooks())
	base, calls, _ := agentUpstream(t, textSSE("unscripted"))
	addr, _, srv := agentSocketServer(t, base, MCPConfig{Enabled: true})
	resume := protocol.PromptRequest{Prompt: "/swarm resume"}
	resume.SwarmAction, resume.SwarmID = protocol.SwarmActionResume, protocol.SwarmLatest
	ask := func() string {
		_, dec, _ := swarmRequestClient(t, addr, resume, swarmCaps)
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		return msg.Error
	}
	if got := ask(); !strings.Contains(got, "no saved swarm") {
		t.Errorf("with none saved: %q", got)
	}

	// One whose every unit is done, as its record says.
	root, _ := srv.realWorkspaceRoot()
	id := newTaskID(time.Now())
	dir, err := swarmDir(root, id)
	if err != nil {
		t.Fatal(err)
	}
	l := swarmLedger{Version: swarmLedgerVersion, ID: id, Workspace: root, Goal: "g", State: swarmStateFinished,
		Units: []swarmUnit{{ID: "u1"}}, Status: map[string]unitStatus{"u1": unitDone}, Created: time.Now(), Updated: time.Now()}
	raw, _ := json.Marshal(l)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ask(); !strings.Contains(got, "nothing to resume") {
		t.Errorf("a finished swarm: %q", got)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d model call(s) for refused resumes", n)
	}
}

// THE SWARM'S OWN ERROR IS SAID AS ITS ANSWER, not as a provider's failure,
// which is all the error path can say (modelerror.go).
func TestASwarmsOwnErrorIsSaidAsItIs(t *testing.T) {
	stateIn(t)
	withSwarmHooks(t, newFakeHooks())
	s, turn := swarmServer(t)
	s.workspace = filepath.Join(t.TempDir(), "gone") // no workspace: runSwarm cannot record the swarm
	bus := newSwarmConn(func(protocol.TokenResponse) error { return nil }, json.NewEncoder(&bytes.Buffer{}), discardLogger())
	res, err := s.runSwarmTurn(context.Background(), bus, allowAll{}, nil, swarmGoal("split the parser"), time.Now(),
		turn.registry, "m", nil, turn.routing, renewingStream{}, nil, nil)
	if err != nil {
		t.Fatalf("the swarm's own error came out as the turn's: %v", err)
	}
	if !strings.HasPrefix(res.FinalText, "The swarm stopped: ") {
		t.Errorf("answer %q", res.FinalText)
	}
}

// A SWARM REQUEST THAT CANNOT RUN IS REFUSED before anything is routed,
// searched or billed, saying why.
func TestASwarmRequestThatCannotRunIsRefused(t *testing.T) {
	withSwarmHooks(t, newFakeHooks())
	s := &Server{cfg: &Config{MCP: MCPConfig{Enabled: true}}, logger: discardLogger()}
	agent := protocol.HandshakeRequest{Capabilities: swarmCaps}
	compact := protocol.HandshakeRequest{Capabilities: append([]string{protocol.CapCompactAgent}, swarmCaps...)}
	withAction := func(action, id, child string) protocol.PromptRequest {
		r := protocol.PromptRequest{Prompt: "/swarm " + action}
		r.SwarmAction, r.SwarmID, r.SwarmChild = action, id, child
		return r
	}
	goal := swarmGoal("split the parser")
	both := goal
	both.SwarmAction = protocol.SwarmActionResume
	task := goal
	task.Task = protocol.TaskLatest
	mode := goal
	mode.Mode = "debug"
	for _, tc := range []struct {
		name string
		req  protocol.PromptRequest
		hs   protocol.HandshakeRequest
		want string
	}{
		{"a goal", goal, agent, ""},
		{"a resume", withAction(protocol.SwarmActionResume, protocol.SwarmLatest, ""), agent, ""},
		{"a log", withAction(protocol.SwarmActionLog, "20261223-120000-abcd", "w2"), agent, ""},
		{"no capability", goal, protocol.HandshakeRequest{Capabilities: []string{protocol.CapToolApproval}}, "swarm capability"},
		{"a goal and an action", both, agent, "not both"},
		{"a long task's fields", task, agent, "not one"},
		{"a long task's mode", mode, agent, "not one"},
		{"an unknown action", withAction("explode", "", ""), agent, "unknown swarm action"},
		{"not an ID", withAction(protocol.SwarmActionReview, "../../etc", ""), agent, "not a swarm ID"},
		{"not a child", withAction(protocol.SwarmActionLog, "", "w2; rm -rf"), agent, "not a swarm child"},
		{"no goal", swarmGoal("   "), agent, "work to split"},
		{"a greeting", swarmGoal("hello!"), agent, "work to split"},
		{"a compact agent's goal", goal, compact, "compact agent"},
		{"a compact agent's resume", withAction(protocol.SwarmActionResume, protocol.SwarmLatest, ""), compact, "compact agent"},
		{"a compact agent's log", withAction(protocol.SwarmActionLog, "20261223-120000-abcd", "w2"), compact, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.swarmRequestRefused(context.Background(), tc.req, tc.hs)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("refused %q, want %q", got, tc.want)
			}
		})
	}
	off := &Server{cfg: &Config{MCP: MCPConfig{}}, logger: discardLogger()}
	if got := off.swarmRequestRefused(context.Background(), goal, agent); !strings.Contains(got, "agent mode") {
		t.Errorf("without agent mode: %q", got)
	}
	headless := withConnFlags(context.Background(), protocol.HandshakeRequest{Capabilities: append([]string{protocol.CapUnattended}, swarmCaps...)})
	if got := s.swarmRequestRefused(headless, goal, agent); got != "" { // swarmheadless.go
		t.Errorf("headless: %q", got)
	}
	limited := withConnFlags(context.Background(), protocol.HandshakeRequest{Capabilities: append([]string{protocol.CapUnattended,
		protocol.CapMaxCallsPrefix + "40"}, swarmCaps...)})
	if got := s.swarmRequestRefused(limited, goal, agent); !strings.Contains(got, "its budget") {
		t.Errorf("headless with the connection's limits: %q", got)
	}
	if s.serveSwarmAction(context.Background(), json.NewEncoder(&bytes.Buffer{}), protocol.PromptRequest{Prompt: "hi"}, agent) {
		t.Error("an ordinary prompt was taken for a swarm's")
	}
	swarmHooksFor = nil // no workers in this build
	if got := s.swarmRequestRefused(context.Background(), goal, agent); !strings.Contains(got, "no swarm workers yet") {
		t.Errorf("without workers, a goal: %q", got)
	}
	if got := s.swarmRequestRefused(context.Background(), withAction(protocol.SwarmActionLog, "", "w1"), agent); got != "" {
		t.Errorf("without workers, a log: %q", got)
	}
}

// OVER THE SOCKET a refused swarm request ends the turn with its reason, and
// calls no model.
func TestARefusedSwarmRequestCallsNoModel(t *testing.T) {
	base, calls, _ := agentUpstream(t, textSSE("unscripted"))
	addr, _, _ := agentSocketServer(t, base, MCPConfig{Enabled: true})
	_, dec, _ := swarmRequestClient(t, addr, swarmGoal("split the parser"), []string{protocol.CapToolApproval})
	var msg protocol.TokenResponse
	if err := dec.Decode(&msg); err != nil {
		t.Fatal(err)
	}
	if !msg.Done || !strings.Contains(msg.Error, "swarm capability") {
		t.Errorf("got %+v", msg)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d model call(s) for a refused request", n)
	}
}

// WHAT A SAVED SWARM ANSWERS without a model: log picks out the lines that
// name a child (master gets all), review and diff say nothing is merged yet.
func TestASavedSwarmsRecordAnswers(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.Local)
	l := &swarmLedger{ID: "20261223-090000-abcd", Goal: "split the parser", State: swarmStateFinished,
		Units:  []swarmUnit{{ID: "u1"}, {ID: "u2"}},
		Status: map[string]unitStatus{"u1": unitDone, "u2": unitFailed},
		Decisions: []swarmDecision{{At: at, What: "started: split the parser"}, {At: at, What: "w1 started on u1 (try 1)"},
			{At: at, What: "told w12: keep it small"}, {At: at, What: "w1 ended"}}}
	log := func(child string) string {
		r := protocol.PromptRequest{}
		r.SwarmAction, r.SwarmChild = protocol.SwarmActionLog, child
		return swarmRecordText(l, r)
	}
	if got := log("w1"); !strings.Contains(got, "09:00:00  w1 started on u1") || !strings.Contains(got, "w1 ended") || strings.Contains(got, "w12") {
		t.Errorf("w1's log:\n%s", got)
	}
	if got := log("master"); strings.Count(got, "09:00:00") != 4 {
		t.Errorf("the master's log is not the whole record:\n%s", got)
	}
	if got := log("r1"); !strings.Contains(got, "Nothing in its record names r1") {
		t.Errorf("an unnamed child:\n%s", got)
	}
	r := protocol.PromptRequest{}
	r.SwarmAction = protocol.SwarmActionDiff
	if got := swarmRecordText(l, r); !strings.Contains(got, "1 of 2 unit(s) done") || !strings.Contains(got, "no diff") {
		t.Errorf("diff:\n%s", got)
	}
}

// THE BUDGET: the default when none is asked, what is asked within the
// ceilings, never past them.
func TestASwarmsBudget(t *testing.T) {
	if b := swarmBudgetFor(nil); b.USD != swarmDefaultUSD || b.Calls != swarmDefaultCalls {
		t.Errorf("default %+v", b)
	}
	if b := swarmBudgetFor(&protocol.TaskBudget{USD: 3, Calls: 900, Minutes: 30}); b.USD != 3 || b.Calls != 900 {
		t.Errorf("asked %+v", b)
	}
	if b := swarmBudgetFor(&protocol.TaskBudget{USD: 1e6, Calls: 1e9}); b.USD != swarmMaxUSD || b.Calls != swarmMaxCalls {
		t.Errorf("past the ceilings %+v", b)
	}
}

// THE STATUS SAYS WHAT THE SNAPSHOT SAYS, in the protocol's words: the
// spend summed over the pools, the card's wait, an ended child's time kept,
// idle only for a child at work, and how each ended.
func TestTheSwarmStatusSaysWhatTheSnapshotSays(t *testing.T) {
	start := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	now := start.Add(100 * time.Second)
	q := newSwarmQuestions(newSwarmConn(func(protocol.TokenResponse) error { return nil }, nil, discardLogger()), nil, nil)
	p := newSwarmStatusSender(nil, q, swarmAmount{USD: 2, Calls: 600}, start)
	p.now = func() time.Time { return now }
	snap := swarmSnapshot{ID: "s1", Goal: "g", Phase: swarmPhaseRunning,
		Units: []swarmUnitView{{ID: "u1", Status: "done", Child: "w1", Tries: 1}, {ID: "u2", Status: "failed", Child: "w2", Tries: 2}},
		Children: []swarmChildView{
			{ID: "master", Kind: "master", State: "running", Started: start, LeaseAge: 5 * time.Second, Calls: 4},
			{ID: "w1", Kind: "writer", State: "running", Unit: "u1", Started: start.Add(10 * time.Second), LeaseAge: 70 * time.Second},
			{ID: "w2", Kind: "writer", State: "running", Unit: "u2", Started: start.Add(20 * time.Second), Waiting: true, LeaseAge: 90 * time.Second},
		},
		Pools: []swarmPoolView{{Name: "master", Spent: swarmAmount{USD: 0.1, Calls: 4}}, {Name: "writers", Spent: swarmAmount{USD: 0.3, Calls: 9}}},
	}
	st := p.status(snap)
	if st.Phase != protocol.SwarmPhaseRunning || st.Seconds != 100 || st.Spent.Calls != 13 || st.Budget.Calls != 600 {
		t.Errorf("whole: %+v", st)
	}
	if st.Children[1].Seconds != 90 || st.Children[1].StartedAt != 10 || st.Children[1].Idle != 70 || st.Children[2].Idle != 0 {
		t.Errorf("children at work: %+v", st.Children)
	}
	if st.Units[1].Attempts != 2 || st.Units[1].Child != "w2" {
		t.Errorf("units: %+v", st.Units)
	}

	p.card.Store(true)
	if st := p.status(snap); st.Phase != protocol.SwarmPhaseWaiting {
		t.Errorf("with the card open the phase is %q", st.Phase)
	}
	snap.Phase = swarmPhaseStopped
	if st := p.status(snap); st.Phase != protocol.SwarmPhaseStopped {
		t.Errorf("an ended swarm says %q while a card is open", st.Phase)
	}

	// Later, both writers have ended and been reclaimed.
	now = now.Add(time.Hour)
	// The snapshot keeps how each ended (92910db), and when.
	snap.Children[1].State, snap.Children[1].Ended = string(stateDone), start.Add(100*time.Second)
	snap.Children[2].State, snap.Children[2].Ended = string(stateFailed), start.Add(50*time.Second)
	for i := 1; i < 3; i++ {
		snap.Children[i].Reclaimed, snap.Children[i].LeaseAge = true, 0
	}
	st = p.status(snap)
	if st.Children[1].State != protocol.SwarmChildDone || st.Children[2].State != protocol.SwarmChildFailed {
		t.Errorf("how they ended: %s, %s", st.Children[1].State, st.Children[2].State)
	}
	if st.Children[1].Seconds != 90 || st.Children[1].Idle != 0 {
		t.Errorf("an ended child's time moved on: %+v", st.Children[1])
	}
	if st.Children[2].Seconds != 30 { // from its end, not from when it was last seen running (80)
		t.Errorf("a child's time is to its end: %+v", st.Children[2])
	}
}

// THE SENDER: nothing before the run exists; a burst of changes is a few
// statuses, not one each; the last status goes out when it ends.
func TestTheStatusSenderCoalescesAndEndsWithTheLast(t *testing.T) {
	var mu sync.Mutex
	var sent []protocol.SwarmStatus
	bus := newSwarmConn(func(r protocol.TokenResponse) error {
		mu.Lock()
		defer mu.Unlock()
		if r.SwarmStatus != nil {
			sent = append(sent, *r.SwarmStatus)
		}
		return nil
	}, nil, discardLogger())
	q := newSwarmQuestions(bus, nil, nil)
	p := newSwarmStatusSender(bus, q, swarmAmount{Calls: 600, USD: 2}, time.Now())
	p.begin(time.Hour)
	p.changed()
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	if len(sent) != 0 {
		t.Errorf("%d status(es) before the run existed", len(sent))
	}
	mu.Unlock()

	r, _ := testRun(t)
	stopChild := make(chan struct{})
	defer close(stopChild)
	if err := r.sup.spawn("i1", childIntegrator, func(ctx context.Context) error {
		select {
		case <-stopChild:
		case <-ctx.Done():
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p.onRun(r)
	for range 1000 {
		p.changed()
	}
	p.end()
	mu.Lock()
	defer mu.Unlock()
	if len(sent) == 0 || len(sent) > 100 {
		t.Fatalf("%d status(es) for 1000 changes", len(sent))
	}
	// The bus holds more for a swarm with more children running (swarmbus.go).
	bus.mu.Lock()
	live := bus.live
	bus.mu.Unlock()
	if live != 1 {
		t.Errorf("the bus was told %d child(ren) live, want 1 (i1)", live)
	}
	if sent[len(sent)-1].Phase == "" {
		t.Errorf("the last status is empty: %+v", sent[len(sent)-1])
	}

	// Nothing kicked it, and the tick is an hour away: end still sends.
	sent = nil
	quiet := newSwarmStatusSender(bus, q, swarmAmount{Calls: 600, USD: 2}, time.Now())
	quiet.begin(time.Hour)
	quiet.run.Store(r)
	mu.Unlock()
	quiet.end()
	mu.Lock()
	if len(sent) != 1 {
		t.Errorf("%d status(es) from end with no change before it, want 1", len(sent))
	}
}

// cardApprover answers every question with d and keeps what it was asked.
type cardApprover struct {
	d     approvalDecision
	asked []protocol.ToolApprovalRequest
}

func (a *cardApprover) Ask(_ context.Context, req protocol.ToolApprovalRequest) approvalDecision {
	a.asked = append(a.asked, req)
	return a.d
}

// THE PLAN CARD'S ANSWER: a yes starts the plan and gives the grant, for this
// swarm; a no with a change has the master plan again, and gives no grant; a
// plain no ends it.
func TestThePlanCardsAnswerAndTheGrant(t *testing.T) {
	for _, tc := range []struct {
		name   string
		d      approvalDecision
		ok     bool
		change bool
		grant  bool
	}{
		{"yes", approvalDecision{Decision: protocol.ApprovalApprove}, true, false, true},
		{"a change", approvalDecision{Decision: protocol.ApprovalDeny, Revise: "split u2"}, false, true, false},
		{"no", approvalDecision{Decision: protocol.ApprovalDeny}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := &cardApprover{d: tc.d}
			bus := newSwarmConn(func(protocol.TokenResponse) error { return nil }, nil, discardLogger())
			q := newSwarmQuestions(bus, inner, nil)
			r, _ := testRun(t)
			turn := &swarmTurn{q: q, total: swarmAmount{USD: 2, Calls: 600}, goal: "g",
				status: newSwarmStatusSender(bus, q, swarmAmount{USD: 2, Calls: 600}, time.Now())}
			turn.status.run.Store(r)
			ok, err := turn.confirmPlan(context.Background(), twoUnits)
			var change swarmPlanChange
			if ok != tc.ok || errors.As(err, &change) != tc.change {
				t.Fatalf("confirmPlan = %v, %v", ok, err)
			}
			if got := q.grant.Load() != nil; got != tc.grant {
				t.Errorf("grant given: %v, want %v", got, tc.grant)
			}
			req := inner.asked[0]
			if req.SwarmPlan == nil || req.Auto == nil || req.Auto.Asks != swarmPlanAsks || req.Agent != "master" ||
				req.ArgumentsSHA256 != argumentsDigest(req.Arguments) || !strings.Contains(req.Arguments, `"api/types.go"`) {
				t.Errorf("the card asked: %+v", req)
			}
			if turn.status.card.Load() {
				t.Error("the card is still marked open")
			}
		})
	}
}

// THE MASTER'S APPROVER: its own swarm calls answer themselves; a plan card
// and every other call go to the person.
func TestTheMastersSwarmCallsAskNothing(t *testing.T) {
	inner := &cardApprover{d: approvalDecision{Decision: protocol.ApprovalDeny}}
	a := swarmMasterApprover{inner: inner}
	if d := a.Ask(context.Background(), protocol.ToolApprovalRequest{Server: mcp.BuiltinServerName, Tool: swarmToolName}); !d.approved() || !d.SwarmGrant {
		t.Errorf("the master's swarm call: %+v", d)
	}
	plan := protocol.ToolApprovalRequest{Server: mcp.BuiltinServerName, Tool: swarmToolName}
	plan.SwarmPlan = &protocol.SwarmPlan{}
	for _, req := range []protocol.ToolApprovalRequest{plan,
		{Server: mcp.BuiltinServerName, Tool: "read_file"}, {Server: "other", Tool: swarmToolName}} {
		if d := a.Ask(context.Background(), req); d.approved() {
			t.Errorf("%s__%s (plan %v) was answered without asking", req.Server, req.Tool, req.SwarmPlan != nil)
		}
	}
	if len(inner.asked) != 3 {
		t.Errorf("%d question(s) reached the person, want 3", len(inner.asked))
	}
}

// A SWARM RUNS AS ONE, even for a model that answers without tools: a swarm
// is the master's tool calls, and would otherwise be answered as a chat.
func TestASwarmRunsForAModelThatRefusedTools(t *testing.T) {
	stateIn(t)
	withSwarmHooks(t, newFakeHooks())
	base, _, _ := agentUpstream(t,
		swarmCall(t, "1", map[string]any{"action": "finish"}),
		textSSE("Nothing to split."),
	)
	addr, _, srv := agentSocketServer(t, base, MCPConfig{Enabled: true})
	_, apiBase := srv.credentials()
	key := dialectKey(apiBase, "test-model")
	localKnown.noTools.Store(key, true)
	t.Cleanup(func() { localKnown.noTools.Delete(key) })
	_, dec, _ := swarmRequestClient(t, addr, swarmGoal("split the parser"), swarmCaps)
	statuses := 0
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		if msg.SwarmStatus != nil {
			statuses++
		}
		if msg.Done {
			break
		}
	}
	if statuses == 0 {
		t.Error("the swarm was answered as a chat: no status came")
	}
}

// askingHooks are fake workers whose writer asks the person one question, as
// a real one asks before `gh`, through the swarm's queue.
type askingHooks struct {
	*fakeHooks
	q *swarmQuestions
}

func (h askingHooks) runWriter(ctx context.Context, child string, u swarmUnit, g *swarmShare, hint string) error {
	args := `{"command":"gh pr list"}`
	req := protocol.ToolApprovalRequest{CallID: "c1", Server: mcp.BuiltinServerName, Tool: runCommandToolName,
		Arguments: args, ArgumentsSHA256: argumentsDigest(args)}
	req.Auto = &protocol.AutoVerdict{Asks: "it uses an account of yours (gh)"}
	if d := h.q.forWorker(child).Ask(ctx, req); !d.approved() {
		return errors.New("refused")
	}
	return h.fakeHooks.runWriter(ctx, child, u, g, hint)
}

// A WORKER'S QUESTION HOLDS THE WHOLE TURN BACK: while w1 asks, the master
// carries on -- its steps, its tokens, the status -- and none of it is written
// until the person answers, since the terminal reads nothing while a question
// is up. Then all of it comes, and only w1 waited.
func TestAWorkersQuestionHoldsTheTurnBack(t *testing.T) {
	stateIn(t)
	old := swarmHooksFor
	swarmHooksFor = func(env swarmEnv) swarmHooks { return askingHooks{fakeHooks: newFakeHooks(), q: env.questions} }
	t.Cleanup(func() { swarmHooksFor = old })
	tick := swarmStatusTick
	swarmStatusTick = 10 * time.Millisecond
	t.Cleanup(func() { swarmStatusTick = tick })
	one := []swarmUnit{{ID: "c1", Title: "types", Kind: "contract", Owns: []string{"api/types.go"}, Check: "go test ./api"}}
	base, _, _ := agentUpstream(t,
		swarmCall(t, "1", map[string]any{"action": "plan", "units": one}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "wait"}),
		swarmCall(t, "4", map[string]any{"action": "finish"}),
		textSSE("Done."),
	)
	addr, _, _ := agentSocketServer(t, base, MCPConfig{Enabled: true})
	enc, dec, conn := swarmRequestClient(t, addr, swarmGoal("add the types"), swarmCaps)
	asked := false
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("reading the turn: %v", err)
		}
		if q := msg.ToolApproval; q != nil {
			if q.SwarmPlan == nil {
				asked = true
				if q.Agent != "w1" {
					t.Errorf("the worker's question is %q's", q.Agent)
				}
				// The master is running its next call now; nothing of it may
				// come until the answer.
				_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
				var past protocol.TokenResponse
				if err := dec.Decode(&past); err == nil {
					t.Fatalf("written while w1's question was open: %+v", past)
				}
				dec = json.NewDecoder(conn)
				_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			}
			_ = enc.Encode(protocol.ToolApprovalResponse{ProtocolVersion: protocol.ProtocolVersion, Approval: true,
				CallID: q.CallID, ArgumentsSHA256: q.ArgumentsSHA256, Decision: protocol.ApprovalApprove})
		}
		if msg.Done {
			if msg.Error != "" {
				t.Fatalf("the turn failed: %s", msg.Error)
			}
			break
		}
	}
	if !asked {
		t.Fatal("the worker never asked; the test proves nothing")
	}
}

// heldHooks are fake workers whose writer waits for release before it works.
type heldHooks struct {
	*fakeHooks
	release chan struct{}
}

func (h heldHooks) runWriter(ctx context.Context, child string, u swarmUnit, g *swarmShare, hint string) error {
	select {
	case <-h.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return h.fakeHooks.runWriter(ctx, child, u, g, hint)
}

// THE STATUS FOLLOWS THE SWARM, NOT THE CLOCK: with the tick an hour away, a
// change still sends one (w1 is seen running while it works), and the last
// status, saying done, is written before the turn's Done and nothing after it.
func TestTheStatusComesOnChangeAndEndsBeforeDone(t *testing.T) {
	stateIn(t)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	withSwarmHooks(t, heldHooks{fakeHooks: newFakeHooks(), release: release})
	tick := swarmStatusTick
	swarmStatusTick = time.Hour
	t.Cleanup(func() { swarmStatusTick = tick })
	one := []swarmUnit{{ID: "c1", Title: "types", Kind: "contract", Owns: []string{"api/types.go"}, Check: "go test ./api"}}
	base, _, _ := agentUpstream(t,
		swarmCall(t, "1", map[string]any{"action": "plan", "units": one}),
		swarmCall(t, "2", map[string]any{"action": "spawn_writer", "unit": "c1"}),
		swarmCall(t, "3", map[string]any{"action": "wait"}),
		swarmCall(t, "4", map[string]any{"action": "finish"}),
		textSSE("Done."),
	)
	addr, _, _ := agentSocketServer(t, base, MCPConfig{Enabled: true})
	enc, dec, conn := swarmRequestClient(t, addr, swarmGoal("add the types"), swarmCaps)
	timer := time.AfterFunc(5*time.Second, let) // a status that never comes fails, not hangs
	defer timer.Stop()
	sawRunning := false
	var last *protocol.SwarmStatus
	for {
		var msg protocol.TokenResponse
		if err := dec.Decode(&msg); err != nil {
			t.Fatalf("reading the turn: %v", err)
		}
		if q := msg.ToolApproval; q != nil {
			_ = enc.Encode(protocol.ToolApprovalResponse{ProtocolVersion: protocol.ProtocolVersion, Approval: true,
				CallID: q.CallID, ArgumentsSHA256: q.ArgumentsSHA256, Decision: protocol.ApprovalApprove})
		}
		if st := msg.SwarmStatus; st != nil {
			last = st
			for _, c := range st.Children {
				if c.ID == "w1" && c.State == protocol.SwarmChildRunning {
					select {
					case <-release:
					default:
						sawRunning = true
						let()
					}
				}
			}
		}
		if msg.Done {
			if msg.Error != "" {
				t.Fatalf("the turn failed: %s", msg.Error)
			}
			break
		}
	}
	if !sawRunning {
		t.Error("no status said w1 was running while it worked: a change sent nothing")
	}
	if last == nil || last.Phase != protocol.SwarmPhaseDone {
		t.Errorf("the last status before Done is not the ended swarm: %+v", last)
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	var past protocol.TokenResponse
	if err := dec.Decode(&past); err == nil {
		t.Errorf("written after the turn's Done: %+v", past)
	}
}
