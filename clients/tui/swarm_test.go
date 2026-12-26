package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// /swarm and its subcommands, on the wire. A goal that begins with a
// subcommand's word is a goal, as /task's is.
func TestTheSwarmCommandsReachTheWire(t *testing.T) {
	const id = "20261223-120000-abcd"
	for _, c := range []struct {
		raw, goal, action, id, child, prompt string
	}{
		{"/swarm add retries to every fetcher", "add retries to every fetcher", "", "", "", "add retries to every fetcher"},
		{"/swarm resume", "", protocol.SwarmActionResume, protocol.SwarmLatest, "", "/swarm resume"},
		{"/swarm review " + id, "", protocol.SwarmActionReview, id, "", "/swarm review " + id},
		{"/swarm diff", "", protocol.SwarmActionDiff, protocol.SwarmLatest, "", "/swarm diff"},
		{"/swarm log w2", "", protocol.SwarmActionLog, protocol.SwarmLatest, "w2", "/swarm log w2"},
		{"/swarm log MASTER", "", protocol.SwarmActionLog, protocol.SwarmLatest, "master", "/swarm log MASTER"},
		// Goals that begin with a subcommand's word.
		{"/swarm review the auth module for bugs", "review the auth module for bugs", "", "", "", "review the auth module for bugs"},
		{"/swarm log the slow requests", "log the slow requests", "", "", "", "log the slow requests"},
		{"/swarm budget the quarterly report generator", "budget the quarterly report generator", "", "", "",
			"budget the quarterly report generator"},
	} {
		t.Run(c.raw, func(t *testing.T) {
			_, req := typedRequest(t, newTestModel(), c.raw)
			// The goal goes once, as the prompt the daemon scrubs; Swarm only
			// says it is a swarm's.
			if req.Swarm != (c.goal != "") || req.SwarmAction != c.action || req.SwarmID != c.id || req.SwarmChild != c.child ||
				req.Prompt != c.prompt {
				t.Errorf("wire = swarm %v, action %q, id %q, child %q, prompt %q; want goal %q, %q, %q, %q, %q",
					req.Swarm, req.SwarmAction, req.SwarmID, req.SwarmChild, req.Prompt, c.goal, c.action, c.id, c.child, c.prompt)
			}
			if req.Mode != "" || req.Task != "" || req.TaskAction != "" {
				t.Errorf("a swarm request carried a long task's fields: mode %q, task %q, action %q", req.Mode, req.Task, req.TaskAction)
			}
		})
	}
}

// The budget set with /swarm budget goes with the next swarm, and only with a
// swarm that runs: a review spends nothing.
func TestTheSwarmBudgetGoesWithTheNextSwarm(t *testing.T) {
	m := newTestModel()
	m.swarm.budget = &protocol.TaskBudget{Calls: 300, USD: 1.5}
	_, req := typedRequest(t, m, "/swarm split the parser")
	if req.TaskBudget == nil || req.TaskBudget.Calls != 300 || req.TaskBudget.USD != 1.5 {
		t.Errorf("the swarm's budget did not go with it: %+v", req.TaskBudget)
	}
	_, req = typedRequest(t, m, "/swarm review")
	if req.TaskBudget != nil {
		t.Errorf("a review carried a budget: %+v", req.TaskBudget)
	}
}

// What /swarm answers by itself, sending nothing.
func TestTheSwarmCommandsAnsweredHere(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{"/swarm", "usage: /swarm <goal>"},
		{"/swarm log", "usage: /swarm log <child>"},
		{"/swarm budget $2 300 calls", "swarm budget for the next swarm"},
		{"/swarm budget 45m $2", "it has no time limit"}, // refused, not dropped
		{"/swarm budget", "the daemon's default, $2.00 and 600 model calls"},
		{"/swarm budget 1 hour", "swarm budget:"}, // a budget mistyped is not a goal
	} {
		t.Run(c.raw, func(t *testing.T) {
			m, cmd := pressEnter(typeText(newTestModel(), c.raw))
			if cmd != nil {
				go runCmdTree(cmd)
			}
			if m.turnInFlight() {
				t.Fatalf("%q started a turn", c.raw)
			}
			last := m.turns[len(m.turns)-1]
			if !strings.Contains(last.text, c.want) {
				t.Errorf("%q answered %q, want it to contain %q", c.raw, last.text, c.want)
			}
		})
	}
	m := newTestModel()
	m.swarm.status = &protocol.SwarmStatus{ID: "20261223-120000-abcd", Phase: protocol.SwarmPhaseStopped,
		Units: []protocol.SwarmUnit{{ID: "w1", Title: "api", Status: protocol.SwarmUnitMerged}}}
	m, _ = pressEnter(typeText(m, "/swarm"))
	if got := m.turns[len(m.turns)-1].text; !strings.Contains(got, "swarm 20261223-120000-abcd · stopped") ||
		!strings.Contains(got, "✓ w1 · api") {
		t.Errorf("/swarm with a swarm to show answered %q", got)
	}
}

// swarmTurn is a model in the middle of a swarm's turn.
func swarmTurn() chatModel {
	m := newTestModel()
	m.state = stateStreaming
	m.streamCh = make(chan tea.Msg, 4)
	m.swarm.active = true
	m.swarm.stream = m.streamCh
	return m
}

// A SWARM CHILD'S STEPS GO TO THE BOARD, NOT INTO THE CHAT; the steps of a
// turn that is not a swarm's, and of the turn itself, go into the chat.
func TestASwarmChildsStepsGoToTheBoardNotTheChat(t *testing.T) {
	m := swarmTurn()
	before := len(m.turns)
	step := func(m chatModel, agent, call string, phase string) chatModel {
		next, _ := m.update(toolActivityMsg{protocol.ToolActivity{CallID: call, Tool: "read_file", Phase: phase,
			Target: "api/status.go", Agent: agent}})
		return next.(chatModel)
	}
	m = step(m, "w1", "w1:c1", protocol.ToolPhaseRunning)
	m = step(m, "w1", "w1:c1", protocol.ToolPhaseSucceeded)
	if len(m.turns) != before {
		t.Fatalf("a worker's steps were written into the chat: %d turns, was %d", len(m.turns), before)
	}
	if got := m.swarm.steps["w1"]; len(got) != 1 || got[0].state == activityRunning {
		t.Errorf("w1's call is %d rows on the board (%+v), want one, finished", len(got), got)
	}
	m = step(m, "", "c9", protocol.ToolPhaseRunning)
	if len(m.turns) == before {
		t.Error("a step of the turn itself did not reach the chat")
	}

	m = newTestModel()
	m.state, m.streamCh = stateStreaming, make(chan tea.Msg, 4) // a turn that is not a swarm's
	before = len(m.turns)
	m = step(m, "w1", "w1:c1", protocol.ToolPhaseRunning)
	if len(m.turns) == before {
		t.Error("outside a swarm, a step that names an agent was dropped")
	}
}

func swarmStatus(phase string) protocol.SwarmStatus {
	return protocol.SwarmStatus{ID: "20261223-120000-abcd", Goal: "split the api", Phase: phase, Seconds: 60,
		Spent: protocol.SwarmAmount{USD: 0.5}, Budget: protocol.SwarmAmount{USD: 2},
		Units: []protocol.SwarmUnit{
			{ID: "u1", Title: "status endpoint", Owns: []string{"api/status.go"}, Check: "go test ./api/...", Status: protocol.SwarmUnitMerged, Child: "w1"},
			{ID: "u2", Title: "webhook", Owns: []string{"api/hook.go"}, Deps: []string{"u1"}, Status: protocol.SwarmUnitFailed, Child: "w2"},
		},
		Children: []protocol.SwarmChild{
			{ID: "w2", Kind: protocol.SwarmKindWriter, State: protocol.SwarmChildFailed, Unit: "u2", Seconds: 40, StartedAt: 20, Detail: "no progress within the lease"},
			{ID: "master", Kind: protocol.SwarmKindMaster, State: protocol.SwarmChildDone, Seconds: 60},
			{ID: "w1", Kind: protocol.SwarmKindWriter, State: protocol.SwarmChildDone, Unit: "u1", Seconds: 50, Check: "passed"},
		},
	}
}

// The plan goes into the chat once when the swarm starts (whoever answered
// the card), and the end card once when it ends.
func TestTheSwarmStatusWritesThePlanAndTheEndCard(t *testing.T) {
	m := swarmTurn()
	feed := func(m chatModel, st protocol.SwarmStatus) chatModel {
		next, _ := m.update(swarmStatusMsg{status: st})
		return next.(chatModel)
	}
	before := len(m.turns)
	planning := swarmStatus(protocol.SwarmPhasePlanning)
	m = feed(m, planning)
	m = feed(m, swarmStatus(protocol.SwarmPhaseWaiting))
	if len(m.turns) != before {
		t.Fatalf("the plan was written before the swarm started: %q", m.turns[len(m.turns)-1].text)
	}
	m = feed(m, swarmStatus(protocol.SwarmPhaseRunning))
	m = feed(m, swarmStatus(protocol.SwarmPhaseRunning))
	if len(m.turns) != before+1 || !strings.Contains(m.turns[before].text, "u2 · webhook  owns api/hook.go  after u1") {
		t.Fatalf("the plan record: %d turns, last %q", len(m.turns)-before, m.turns[len(m.turns)-1].text)
	}
	m = feed(m, swarmStatus(protocol.SwarmPhaseFailed))
	m = feed(m, swarmStatus(protocol.SwarmPhaseFailed))
	if len(m.turns) != before+2 {
		t.Fatalf("%d end cards, want one", len(m.turns)-before-1)
	}
	end := m.turns[before+1].text
	for _, want := range []string{"Swarm 20261223-120000-abcd failed in", "1 of 2 units finished", "✗ u2 webhook",
		"no progress within the lease", "speedup: 1.5×"} {
		if !strings.Contains(end, want) {
			t.Errorf("the end card lacks %q:\n%s", want, end)
		}
	}
}

// The end card's speedup is the writers' time over the wall clock, and its
// timeline puts each writer where it ran.
func TestTheSwarmTimelineShowsWhenEachWriterWorked(t *testing.T) {
	st := protocol.SwarmStatus{Seconds: 100, Children: []protocol.SwarmChild{
		{ID: "master", Kind: protocol.SwarmKindMaster, Seconds: 100},
		{ID: "r1", Kind: protocol.SwarmKindReader, Seconds: 100},
		{ID: "w1", Kind: protocol.SwarmKindWriter, StartedAt: 0, Seconds: 50},
		{ID: "w2", Kind: protocol.SwarmKindWriter, StartedAt: 50, Seconds: 50},
		{ID: "i1", Kind: protocol.SwarmKindIntegrator, StartedAt: 90, Seconds: 10},
	}}
	got := swarmTimeline(st)
	if !strings.Contains(got, "speedup: 1.1× (the writers' ") {
		t.Errorf("speedup counts the master or readers, or miscounts: %q", got)
	}
	lines := strings.Split(got, "\n")
	if len(lines) < 4 || lines[1] != "  w1   "+strings.Repeat("▇", 20) || lines[2] != "  w2   "+strings.Repeat(" ", 20)+strings.Repeat("▇", 20) {
		t.Errorf("timeline rows:\n%s", got)
	}
	if swarmTimeline(protocol.SwarmStatus{Seconds: 0}) != "" {
		t.Error("a timeline drawn for a swarm that never ran")
	}
}

// THE BOARD: each agent a row in a tree, the master first, the questions
// waiting named, and each running agent's latest step.
func TestTheBoardShowsEachAgentAsATree(t *testing.T) {
	st := protocol.SwarmStatus{ID: "s", Phase: protocol.SwarmPhaseRunning, Waiting: []string{"w3"},
		Spent: protocol.SwarmAmount{USD: 0.42}, Budget: protocol.SwarmAmount{USD: 2},
		Units: []protocol.SwarmUnit{{ID: "u1", Title: "status", Status: protocol.SwarmUnitMerged},
			{ID: "u2", Title: "webhook", Status: protocol.SwarmUnitRunning}, {ID: "u3", Title: "migrate", Status: protocol.SwarmUnitRunning}},
		Children: []protocol.SwarmChild{
			{ID: "w1", Kind: protocol.SwarmKindWriter, State: protocol.SwarmChildDone, Unit: "u1", Seconds: 100, Check: "passed"},
			{ID: "w2", Kind: protocol.SwarmKindWriter, State: protocol.SwarmChildRunning, Unit: "u2", Seconds: 121, Calls: 14},
			{ID: "w3", Kind: protocol.SwarmKindWriter, State: protocol.SwarmChildRunning, Unit: "u3"},
			{ID: "r1", Kind: protocol.SwarmKindReader, State: protocol.SwarmChildRunning, Unit: "api/", Idle: 75},
			{ID: "master", Kind: protocol.SwarmKindMaster, State: protocol.SwarmChildRunning},
		},
		Diff: &protocol.SwarmDiffStat{Files: 6, Added: 120, Removed: 14},
	}
	steps := map[string][]activityView{"w2": {{state: activityDone, verb: "Read", target: "api/hook.go"}}}
	board := ansi.Strip(drawSwarmBoard(st, steps, swarmBoardKey{width: 120}))
	for _, want := range []string{"Swarm · running · 1 of 3 units done", "$0.42 of $2.00 · 1 question waiting (w3)",
		"w1 status", "check passed", "w2 webhook  Read api/hook.go · 2m 01s · 14 calls", "? w3 migrate  waiting for your answer",
		"r1 api/", "no progress for 1m 15s", "merged so far: 6 files, +120 −14"} {
		if !strings.Contains(board, want) {
			t.Errorf("the board lacks %q:\n%s", want, board)
		}
	}
	master, r1, w1, last := strings.Index(board, "master directing"), strings.Index(board, "├ "), strings.Index(board, "w1 status"), strings.Index(board, "└ ")
	if master < 0 || r1 < master || w1 < r1 || last < w1 || strings.Count(board, "└ ") != 1 {
		t.Errorf("not a tree with the master first and readers before writers:\n%s", board)
	}
	if !strings.Contains(board[strings.Index(board, "├ "):], "r1") {
		t.Errorf("the reader is not the first branch:\n%s", board)
	}
}

// The board is drawn only while a swarm's turn runs.
func TestTheBoardIsDrawnOnlyWhileASwarmRuns(t *testing.T) {
	// The first status of a swarm's turn ties the board to that turn.
	fresh := swarmTurn()
	fresh.swarm.stream = nil
	next, _ := fresh.handleSwarmStatus(swarmStatusMsg{status: swarmStatus(protocol.SwarmPhaseRunning)})
	if fresh = next.(chatModel); fresh.swarm.stream != fresh.streamCh || fresh.swarmTail() == "" {
		t.Fatal("the swarm's first status did not tie the board to its turn")
	}
	m := swarmTurn()
	st := swarmStatus(protocol.SwarmPhaseRunning)
	m.swarm.status = &st
	if m.swarmTail() == "" {
		t.Fatal("no board while a swarm runs")
	}
	for name, change := range map[string]func(*chatModel){
		"ended":     func(m *chatModel) { ended := swarmStatus(protocol.SwarmPhaseDone); m.swarm.status = &ended },
		"turn over": func(m *chatModel) { m.state = stateIdle },
		"not swarm": func(m *chatModel) { m.swarm.active = false },
		"no status": func(m *chatModel) { m.swarm.status = nil },
		// A swarm stopped with esc leaves its last status saying running; the
		// next, ordinary turn has a stream of its own.
		"another turn": func(m *chatModel) { m.streamCh = make(chan tea.Msg, 4) },
	} {
		mm := swarmTurn()
		mm.swarm.status = &st
		change(&mm)
		if got := mm.swarmTail(); got != "" {
			t.Errorf("%s: a board was drawn: %q", name, got)
		}
	}
}

// THE PLAN CARD asks to start the swarm and shows the plan and the grant; a
// worker's question says whose it is; and neither lets a name repaint the
// screen.
func TestThePlanCardAndNamedQuestions(t *testing.T) {
	plan := protocol.ToolApprovalRequest{CallID: "plan", Tool: "swarm", ApprovalExtras: protocol.ApprovalExtras{
		SwarmPlan: &protocol.SwarmPlan{Budget: protocol.SwarmAmount{USD: 2, Calls: 600},
			Units: []protocol.SwarmUnit{{ID: "u1", Title: "status", Owns: []string{"api/status.go"}, Check: "go test ./api/..."},
				{ID: "u2\x1b[2J", Title: "hook", Deps: []string{"u1"}}}}}}
	card := renderApprovalPanel(plan, 100)
	if strings.Contains(card, "\x1b[2J") {
		t.Error("a unit's name reached the screen unsanitised")
	}
	card = ansi.Strip(card)
	for _, want := range []string{"Start this swarm? 2 units, $2.00 · 600 calls", "u1 · status  owns api/status.go  check: go test ./api/...",
		"after u1", protocol.SwarmGrantLine} {
		if !strings.Contains(card, want) {
			t.Errorf("the plan card lacks %q:\n%s", want, card)
		}
	}

	q := protocol.ToolApprovalRequest{CallID: "w3.1:c1", Server: "builtin", Tool: "run_command", Arguments: `{"command":"gh pr list"}`,
		ApprovalExtras: protocol.ApprovalExtras{Agent: "w3\x1b]0;x\x07"}}
	panel := renderApprovalPanel(q, 100)
	if strings.Contains(panel, "\x1b]0;") {
		t.Error("an agent's name reached the screen unsanitised")
	}
	if !strings.Contains(ansi.Strip(panel), "w3") || !strings.Contains(ansi.Strip(panel), " asks: ") {
		t.Errorf("a worker's question does not say whose it is:\n%s", ansi.Strip(panel))
	}
	q.Agent = ""
	if strings.Contains(ansi.Strip(renderApprovalPanel(q, 100)), " asks: ") {
		t.Error("a question outside a swarm was given a worker's name")
	}
}

func TestValidSwarmChild(t *testing.T) {
	for s, want := range map[string]bool{"master": true, "w1": true, "r3": true, "i12": true, "w0": false, "x1": false,
		"w": false, "w1a": false, "w12345": false, "": false, "the": false} {
		if got := validSwarmChild(s); got != want {
			t.Errorf("validSwarmChild(%q) = %v, want %v", s, got, want)
		}
	}
}
