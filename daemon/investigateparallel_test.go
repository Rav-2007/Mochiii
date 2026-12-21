package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mochiii/protocol"
)

// helperModel is a model that answers several requests at the same time: the
// main agent's from a script, a helper's by the question it was given.
type helperModel struct {
	t    *testing.T
	main [][]string
	// helper answers one request of the helper asked question; step is how
	// many tool results it already holds.
	helper func(w http.ResponseWriter, r *http.Request, question string, step int) []string

	mu              sync.Mutex
	mainBodies      []string
	requests        int
	running, atOnce int
	url             string
}

var askedQuestion = regexp.MustCompile(`"Question: ([^"]*)"`)

func newHelperModel(t *testing.T, helper func(http.ResponseWriter, *http.Request, string, int) []string, main ...[]string) *helperModel {
	t.Helper()
	was := modelOnThisMachine // every test's model is on loopback
	modelOnThisMachine = func(string) bool { return false }
	t.Cleanup(func() { modelOnThisMachine = was })
	m := &helperModel{t: t, main: main, helper: helper}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *helperModel) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	asked := askedQuestion.FindStringSubmatch(body)
	m.mu.Lock()
	m.requests++
	var lines []string
	if asked == nil {
		n := len(m.mainBodies)
		m.mainBodies = append(m.mainBodies, body)
		lines = textSSE("unscripted")
		if n < len(m.main) {
			lines = m.main[n]
		}
		m.mu.Unlock()
	} else {
		m.running++
		m.atOnce = max(m.atOnce, m.running)
		m.mu.Unlock()
		lines = m.helper(w, r, asked[1], strings.Count(body, `"role":"tool"`))
		m.mu.Lock()
		m.running--
		m.mu.Unlock()
		if lines == nil { // it wrote its own reply
			return
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, l := range lines {
		_, _ = io.WriteString(w, l+"\n\n")
	}
}

func (m *helperModel) seen() (requests, atOnce int, mainBodies []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests, m.atOnce, append([]string(nil), m.mainBodies...)
}

func helperPolicies(helpers int) MCPConfig {
	cfg := taskPolicies()
	for _, tool := range append([]string{"investigate"}, roleParallelInvestigator.Tools...) {
		cfg.Builtin.Tools[tool] = PolicyAllow
	}
	cfg.Budget.Task = &MCPTaskBudgetConfig{ParallelHelpers: helpers}
	return cfg
}

var (
	askThree = toolCallSSE("m1", "builtin__investigate", `{"questions":["QA","QB","QC"]}`)
	finishIt = toolCallSSE("m2", "builtin__finish_task", `{"status":"blocked","summary":"Done looking."}`)
)

func runHelperTask(t *testing.T, m *helperModel, cfg MCPConfig, budget *protocol.TaskBudget, files map[string]string) []protocol.TokenResponse {
	t.Helper()
	sockAddr, _, srv := agentSocketServer(t, m.url, cfg)
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(srv.workspace, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return taskRequest(t, sockAddr, protocol.PromptRequest{Prompt: "look into it", Mode: modeTask, TaskBudget: budget})
}

// THE HELPERS RUN AT THE SAME TIME, and the main agent reads their answers in
// the order it asked. No helper is answered until all three have asked, so one
// after another can never pass; then they finish last first.
//
// Neuter check: call wg.Wait() inside the loop that starts the helpers.
func TestHelpersRunAtOnceAndAnswerInOrder(t *testing.T) {
	var mu sync.Mutex
	waiting, all := 0, make(chan struct{})
	m := newHelperModel(t, func(_ http.ResponseWriter, _ *http.Request, q string, _ int) []string {
		mu.Lock()
		if waiting++; waiting == 3 {
			close(all)
		}
		mu.Unlock()
		select {
		case <-all:
		case <-time.After(10 * time.Second):
			return textSSE("NEVER-TOGETHER")
		}
		time.Sleep(map[string]time.Duration{"QA": 200, "QB": 100, "QC": 0}[q] * time.Millisecond)
		return textSSE("ANSWER-" + q)
	}, askThree, finishIt)
	msgs := runHelperTask(t, m, helperPolicies(3), nil, nil)

	_, atOnce, bodies := m.seen()
	if atOnce != 3 {
		t.Errorf("%d helper(s) ran at once, want 3", atOnce)
	}
	if len(bodies) != 2 {
		t.Fatalf("%d main calls, want 2", len(bodies))
	}
	a, b, c := strings.Index(bodies[1], "ANSWER-QA"), strings.Index(bodies[1], "ANSWER-QB"), strings.Index(bodies[1], "ANSWER-QC")
	if a < 0 || b < a || c < b {
		t.Errorf("the answers came back at %d, %d, %d, want all three in the order asked", a, b, c)
	}
	if strings.Contains(strings.Join(tokensOf(msgs), ""), "ANSWER-Q") {
		t.Error("a helper's text was streamed to the user")
	}
	steps := 0
	for _, tok := range msgs {
		if act := tok.ToolActivity; act != nil && act.Phase == protocol.ToolPhaseStep && strings.HasPrefix(act.Detail, "helper ") {
			steps++
		}
	}
	if steps != 3 {
		t.Errorf("%d helper lines shown, want 3", steps)
	}
}

// A HELPER NEVER ASKS THE USER. A tool that starts a program is not its to
// call, and a path outside the project is refused rather than asked about; the
// client here would have said yes to either.
//
// Neuter checks: pass the task's approver to the helpers' runAgentLoop; or
// give roleParallelInvestigator git_history.
func TestAHelperNeverAsksTheUser(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("OUTSIDE-TEXT"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := newHelperModel(t, func(_ http.ResponseWriter, _ *http.Request, q string, step int) []string {
		switch {
		case step > 0:
			return textSSE("ANSWER-" + q)
		case q == "QA":
			return toolCallSSE("c", "builtin__read_file", fmt.Sprintf(`{"path":%q}`, outside))
		case q == "QB":
			return toolCallSSE("c", "builtin__git_history", `{"command":"log"}`)
		}
		return toolCallSSE("c", "builtin__read_file", `{"path":"inside.txt"}`)
	}, askThree, finishIt)
	cfg := helperPolicies(3)
	cfg.Builtin.Tools["git_history"] = PolicyAsk
	msgs := runHelperTask(t, m, cfg, nil, nil)

	denied := map[string]bool{}
	for _, tok := range msgs {
		if tok.ToolApproval != nil {
			t.Errorf("the user was asked about %s", tok.ToolApproval.Tool)
		}
		if act := tok.ToolActivity; act != nil && act.Phase == protocol.ToolPhaseDenied {
			denied[act.Tool] = true
		}
	}
	if !denied["read_file"] || !denied["git_history"] {
		t.Errorf("refused %v, want the outside read and git_history", denied)
	}
	_, _, bodies := m.seen()
	for _, want := range []string{"ANSWER-QA", "ANSWER-QB", "ANSWER-QC"} {
		if !strings.Contains(bodies[len(bodies)-1], want) {
			t.Errorf("the main agent did not get %s", want)
		}
	}
}

// A USER WHO IS ASKED ABOUT READS STILL IS: the questions are then answered one
// at a time, by the investigator that can ask.
//
// Neuter check: make helperToolThatAsks return "".
func TestAReadToolThatAsksRunsTheQuestionsOneAtATime(t *testing.T) {
	m := newHelperModel(t, func(_ http.ResponseWriter, _ *http.Request, q string, step int) []string {
		if step > 0 {
			return textSSE("ANSWER-" + q)
		}
		time.Sleep(50 * time.Millisecond)
		return toolCallSSE("c"+q, "builtin__grep", `{"pattern":"HELLO"}`)
	}, askThree, finishIt)
	cfg := helperPolicies(3)
	cfg.Builtin.Tools["grep"] = PolicyAsk
	msgs := runHelperTask(t, m, cfg, nil, nil)

	asked := 0
	for _, tok := range msgs {
		if tok.ToolApproval != nil {
			asked++
		}
	}
	_, atOnce, bodies := m.seen()
	if asked != 1 || atOnce != 1 { // once: the client answers "for this turn"
		t.Errorf("asked %d time(s) with %d at once, want 1 and 1", asked, atOnce)
	}
	if last := bodies[len(bodies)-1]; !strings.Contains(last, "ANSWER-QA") || !strings.Contains(last, "ANSWER-QC") {
		t.Error("the main agent did not get the answers")
	}
}

// THE HELPERS CANNOT SPEND PAST THE TASK'S CALLS, however they interleave:
// helpers that would look things up for ever, and 14 calls in all. With too
// few left to divide, they take turns.
//
// Neuter check: give each helper investigateCalls instead of helperCalls.
func TestHelpersStayInsideTheTasksCalls(t *testing.T) {
	forever := func(_ http.ResponseWriter, _ *http.Request, q string, step int) []string {
		time.Sleep(20 * time.Millisecond) // long enough to overlap
		return toolCallSSE(fmt.Sprint("c", step), "builtin__grep", fmt.Sprintf(`{"pattern":"%s-%d"}`, q, step))
	}
	m := newHelperModel(t, forever, askThree, textSSE("Report: out of budget."))
	runHelperTask(t, m, helperPolicies(3), &protocol.TaskBudget{Calls: 14}, nil)
	if n, atOnce, _ := m.seen(); n > 14 || atOnce < 2 {
		t.Errorf("%d model calls with %d at once, want at most 14 and more than one at once", n, atOnce)
	}

	run := &taskRun{budget: taskBudget{calls: 150}, start: time.Now()}
	for _, tc := range []struct{ used, helpers, want int }{{1, 3, investigateCalls}, {136, 3, 3}, {139, 3, 2}, {140, 3, 0}, {150, 3, 0}} {
		run.doneCalls = tc.used
		if got := run.helperCalls(tc.helpers); got != tc.want {
			t.Errorf("with %d of 150 calls used, %d each for %d helpers, want %d", tc.used, got, tc.helpers, tc.want)
		}
	}
}

// ONE HELPER'S FAILURE IS ITS OWN: the others' answers arrive, and its question
// says it was not answered. Only when none was is the call a failure.
//
// Neuter check: return a tool error when any answer has one.
func TestOneFailedHelperKeepsTheOthersAnswers(t *testing.T) {
	m := newHelperModel(t, func(w http.ResponseWriter, _ *http.Request, q string, _ int) []string {
		if q == "QB" {
			http.Error(w, `{"error":{"message":"bad request"}}`, http.StatusBadRequest)
			return nil
		}
		return textSSE("ANSWER-" + q)
	}, askThree, finishIt)
	runHelperTask(t, m, helperPolicies(3), nil, nil)
	_, _, bodies := m.seen()
	last := bodies[len(bodies)-1]
	for _, want := range []string{"ANSWER-QA", "2. QB", "[not answered: ", "ANSWER-QC"} {
		if !strings.Contains(last, want) {
			t.Errorf("the main agent's result lacks %q", want)
		}
	}

	s := &Server{cfg: &Config{MCP: helperPolicies(3)}, apiBase: m.url}
	for _, tc := range []struct {
		second helperAnswer
		failed bool
	}{{helperAnswer{text: "found"}, false}, {helperAnswer{err: io.ErrUnexpectedEOF}, true}} {
		p := &proposalSink{task: &taskRun{investigateAll: func(context.Context, []string) []helperAnswer {
			return []helperAnswer{{err: io.ErrUnexpectedEOF}, tc.second}
		}}}
		if res, err := s.builtinInvestigateAll(context.Background(), []string{"a", "b"}, p); err != nil || res.IsError != tc.failed {
			t.Errorf("with the second answer %+v the call failed = %v (%v), want %v", tc.second, res.IsError, err, tc.failed)
		}
	}
}

// parallelRun drives the helpers without a client, for what a client cannot
// cause: a crash, and a stop at a chosen moment.
func parallelRun(t *testing.T, ctx context.Context, m *helperModel, onActivity func(protocol.ToolActivity), onProvider func(string)) []helperAnswer {
	t.Helper()
	s := loopServer(t, m.url, helperPolicies(3))
	registry, _ := s.buildRegistry(context.Background(), s.logger, &proposalSink{}, modeTask)
	t.Cleanup(func() { _ = registry.Close() })
	run := &taskRun{ledger: &taskLedger{ID: "t", Mode: modeTask, State: protocol.TaskStateRunning},
		budget: resolveTaskBudget(nil, nil), start: time.Now(), deadline: time.Now().Add(time.Minute)}
	return s.newParallelInvestigator(run, time.Now(), registry, "m", "S", providerRouting{}, onActivity, onProvider)(ctx, []string{"QA", "QB", "QC"})
}

// A HELPER THAT CRASHES takes neither the daemon nor the other answers with it.
//
// Neuter check: drop the recover() and the test binary dies.
func TestACrashedHelperIsContained(t *testing.T) {
	m := newHelperModel(t, func(_ http.ResponseWriter, _ *http.Request, q string, step int) []string {
		if step > 0 {
			return textSSE("ANSWER-" + q)
		}
		return toolCallSSE("c", "builtin__grep", `{"pattern":"x"}`)
	})
	got := parallelRun(t, context.Background(), m, func(a protocol.ToolActivity) {
		if strings.HasPrefix(a.CallID, "h2:") {
			panic("helper 2")
		}
	}, nil)
	if got[1].err == nil || got[0].text != "ANSWER-QA" || got[2].text != "ANSWER-QC" {
		t.Errorf("answers = %+v, want the second failed and the others kept", got)
	}
}

// ONE HELPER WRITES TO THE CLIENT AT A TIME: its connection has one encoder and
// no lock of its own. Every write here takes long enough to be walked in on.
// (The race detector alone does not see it: the daemon's log has a lock, which
// orders the helpers by accident.)
//
// Neuter checks: drop the lock in helperFanout.activity; or the one around
// onProvider.
func TestHelpersWriteToTheClientOneAtATime(t *testing.T) {
	m := newHelperModel(t, func(_ http.ResponseWriter, _ *http.Request, q string, step int) []string {
		named := `data: {"provider":"Host-` + q + `","choices":[]}`
		if step > 2 {
			return append([]string{named}, textSSE("ANSWER-"+q)...)
		}
		return append([]string{named}, toolCallSSE(fmt.Sprint("c", step), "builtin__grep", fmt.Sprintf(`{"pattern":"%s%d"}`, q, step))...)
	})
	var writing, together, providers atomic.Int64
	write := func() {
		if writing.Add(1) > 1 {
			together.Add(1)
		}
		time.Sleep(3 * time.Millisecond)
		writing.Add(-1)
	}
	parallelRun(t, context.Background(), m, func(protocol.ToolActivity) { write() },
		func(string) { providers.Add(1); write() })
	if together.Load() != 0 || providers.Load() < 3 {
		t.Errorf("%d write(s) began during another, with %d provider names; want none, and some names", together.Load(), providers.Load())
	}
}

// A STOP ENDS EVERY HELPER, and the task does not go on until they have ended.
//
// Neuter check: run the helpers on context.Background().
func TestAStopEndsEveryHelper(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	asked := 0
	m := newHelperModel(t, func(_ http.ResponseWriter, r *http.Request, _ string, _ int) []string {
		mu.Lock()
		if asked++; asked == 3 {
			cancel()
		}
		mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
		return textSSE("too late")
	})
	start := time.Now()
	for i, a := range parallelRun(t, ctx, m, nil, nil) {
		if a.err == nil {
			t.Errorf("helper %d answered after the stop: %q", i+1, a.text)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the helpers took %v to stop", took)
	}
}

// EACH HELPER'S CALLS HAVE THEIR OWN ROWS, though the model called every one of
// them "call_0"; and three rate limits at once are said three times.
//
// Neuter check: leave the id alone in helperFanout.activity.
func TestHelpersCallsDoNotShareARow(t *testing.T) {
	var mu sync.Mutex
	limited := map[string]bool{}
	m := newHelperModel(t, func(w http.ResponseWriter, _ *http.Request, q string, step int) []string {
		mu.Lock()
		first := !limited[q]
		limited[q] = true
		mu.Unlock()
		if first {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
			return nil
		}
		if step > 0 {
			return textSSE("ANSWER-" + q)
		}
		return toolCallSSE("call_0", "builtin__grep", fmt.Sprintf(`{"pattern":"%s"}`, q))
	}, askThree, finishIt)
	msgs := runHelperTask(t, m, helperPolicies(3), nil, nil)
	rows, waits := map[string]bool{}, 0
	for _, tok := range msgs {
		if act := tok.ToolActivity; act != nil && act.Tool == "grep" {
			rows[act.CallID] = true
		} else if act != nil && act.Tool == protocol.ToolWaiting {
			waits++
		}
	}
	if len(rows) != 3 || !rows["h1:call_0"] || waits < 3 {
		t.Errorf("rows %v and %d waits, want one row for each helper and 3 waits", rows, waits)
	}
}

// OFF IS OFF: without the setting, and with a model on this machine, the tool
// is the one it always was, to the byte, and a list of questions is refused.
//
// Neuter check: return 2 from parallelHelpers when the setting is missing.
func TestWithoutTheSettingInvestigateIsUnchanged(t *testing.T) {
	// As main sent it before there was a setting (schema() drops a space after a comma).
	const was = `{ "type":"object","properties":{"question":{"type":"string","description":"One specific question,e.g. where is the retry budget set,and who reads it?"}},"required":["question"],"additionalProperties":false }`
	s := &Server{cfg: &Config{MCP: helperPolicies(0)}, apiBase: "https://provider.example/v1", apiKey: "k"}
	check := func(when string) {
		t.Helper()
		tool := s.investigateTool(&proposalSink{}).Tool
		if string(tool.Schema) != was ||
			!strings.HasPrefix(tool.Description, "Answer one question about the code with a short read-only sub-search") {
			t.Errorf("%s: the tool changed: %s %s", when, tool.Description, tool.Schema)
		}
		res, _ := s.builtinInvestigate(context.Background(), json.RawMessage(`{"questions":["a","b"]}`), &proposalSink{})
		if !res.IsError || !strings.Contains(res.Content, "give the question") {
			t.Errorf("%s: a list of questions was taken: %+v", when, res)
		}
	}
	check("no setting")
	s.cfg.MCP.Budget.Task.ParallelHelpers = 1
	check("set to 1")
	s.cfg.MCP.Budget.Task = nil
	check("no task section")
	s.cfg.MCP.Budget.Task = &MCPTaskBudgetConfig{ParallelHelpers: 3}
	s.apiBase = "http://localhost:11434/v1"
	check("a model on this machine")

	s.apiBase = "https://provider.example/v1"
	if tool := s.investigateTool(&proposalSink{}).Tool; !strings.Contains(string(tool.Schema), `"maxItems":3`) {
		t.Errorf("set to 3, the tool takes no list: %s", tool.Schema)
	}
	cfg := &Config{MCP: helperPolicies(9)}
	cfg.clampMCPRanges()
	if n := cfg.MCP.Budget.Task.ParallelHelpers; n != maxParallelHelpers {
		t.Errorf("9 helpers became %d, want %d", n, maxParallelHelpers)
	}
}
