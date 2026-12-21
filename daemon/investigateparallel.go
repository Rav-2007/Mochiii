package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"mochiii/daemon/mcp"
	"mochiii/protocol"
)

// PARALLEL HELPERS (docs/PARALLEL_HELPERS_DESIGN.md): investigate with a list
// of questions, each answered by its own read-only sub-run, at the same time.
// Off unless mcp.budget.task.parallel_helpers is 2 or 3.
//
// A HELPER NEVER ASKS THE USER ANYTHING. The consent channel carries one
// question at a time, and a client with a question open does not read the
// connection: a second helper's activity written meanwhile would back up until
// the write deadline ended the turn. So the helpers hold only tools that are
// allowed without asking, and no approver at all -- a call that would have
// asked (a path outside the project) is refused. When the user's own settings
// make one of those tools ask, the questions are answered one after another by
// the ordinary investigator, which can ask.
//
// WHAT THE HELPERS SHARE IS BEHIND ONE LOCK, helperFanout.mu: the client's
// connection, whose encoder has no lock of its own because until now one
// goroutine wrote to it, and the task's budget. The goroutine that asked waits
// for all of them, so nothing else touches either meanwhile.

const (
	// maxParallelHelpers is the most helpers one call may start.
	maxParallelHelpers = 3
	// minParallelHelperCalls is the fewest look-ups worth starting a helper
	// for, beside the call that writes its answer.
	minParallelHelperCalls = 2
)

// roleParallelInvestigator is roleInvestigator without the two tools that
// start a program, which always ask.
var roleParallelInvestigator = agentRole{
	Name:    "parallel investigator",
	Display: "Helper",
	Tools:   []string{"read_file", "list_directory", "search_code", "grep", "repo_map"},
}

// parallelInvestigatorNote follows investigatorDirective for a parallel helper.
const parallelInvestigatorNote = " Other helpers are answering other questions at the same time: answer only " +
	"yours. Nothing here can ask the user, so a path outside the project is refused; if you need one, say which."

// modelOnThisMachine is isLoopbackBase, as a variable because every test's
// model is a server on loopback.
var modelOnThisMachine = isLoopbackBase

// parallelHelpers is how many questions one investigate call may have answered
// at once: 1 when the setting is off, and for a model on this machine, where
// the helpers would only take turns on the same processor.
func (s *Server) parallelHelpers() int {
	if s.cfg == nil || s.cfg.MCP.Budget.Task == nil {
		return 1
	}
	n := min(s.cfg.MCP.Budget.Task.ParallelHelpers, maxParallelHelpers)
	if n < 2 {
		return 1
	}
	if _, apiBase := s.credentials(); modelOnThisMachine(apiBase) {
		return 1
	}
	return n
}

// helperToolThatAsks names a helper tool the user's settings ask about, or "".
func (s *Server) helperToolThatAsks() string {
	for _, tool := range roleParallelInvestigator.Tools {
		if tool == "search_code" && !s.searchByMeaning() {
			continue // not offered at all (builtinTools)
		}
		if s.cfg.MCP.Builtin.policyFor(tool) == PolicyAsk {
			return tool
		}
	}
	return ""
}

// newInvestigators returns both ways a long task's questions are answered.
func (s *Server) newInvestigators(run *taskRun, turnStart time.Time, registry *mcp.Registry, model string,
	system string, routing providerRouting, appr approver, grants map[string]bool, onActivity func(protocol.ToolActivity),
	onProvider func(string)) (func(context.Context, string) (string, error), func(context.Context, []string) []helperAnswer) {
	return s.newInvestigator(run, turnStart, registry, model, system, routing, appr, grants, onActivity, onProvider),
		s.newParallelInvestigator(run, turnStart, registry, model, system, routing, onActivity, onProvider)
}

// helperAnswer is one question's outcome.
type helperAnswer struct {
	text string
	err  error
}

// helperFanout is one investigate call's helpers while they run.
type helperFanout struct {
	mu    sync.Mutex
	run   *taskRun
	calls []int // each helper's model calls so far
	wraps int   // answers asked for at a limit, which a loop's own count leaves out
}

// check is the run's budget, asked by one helper with its own calls so far.
func (f *helperFanout) check(i, n int) *protocol.IncompleteInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[i] = n
	f.run.nested = 1 + f.wraps // the main segment's call that asked (newInvestigator)
	for _, c := range f.calls {
		f.run.nested += c
	}
	return f.run.check(f.run.segCalls)
}

func (f *helperFanout) wrapUp(*protocol.IncompleteInfo) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wraps++
	return investigatorWrapUpNote
}

// activity is onActivity for helper i. Its calls are numbered as its own: some
// models call every step's first tool "call_0", and the chat keeps one row per
// id, so two helpers' calls would have shared one.
func (f *helperFanout) activity(i int, onActivity func(protocol.ToolActivity)) func(protocol.ToolActivity) {
	return func(a protocol.ToolActivity) {
		if onActivity == nil {
			return
		}
		if a.CallID != "" {
			a.CallID = fmt.Sprintf("h%d:%s", i+1, a.CallID)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		onActivity(a)
	}
}

// notices puts the two notices a model call finds in its context -- waiting
// out a rate limit, and the backup having answered -- behind the lock too.
func (f *helperFanout) notices(ctx context.Context, onActivity func(protocol.ToolActivity)) context.Context {
	ctx = withRetryNotice(ctx, func(wait time.Duration) { onActivity(rateLimitWait(wait)) })
	if turn, ok := ctx.Value(fallbackNoticeKey{}).(*fallbackNotice); ok {
		ctx = withFallbackNotice(ctx, func(d protocol.Degradation) {
			f.mu.Lock()
			defer f.mu.Unlock()
			turn.say(d)
		})
	}
	return ctx
}

// helperCalls is how many look-ups each of n helpers may make, or 0 when the
// run has too few calls left to start them. DIVIDED BEFORE THEY START, so
// together they cannot pass the run's budget however their calls interleave:
// two are kept back, the call that asked and the main segment's handoff.
func (r *taskRun) helperCalls(n int) int {
	left := r.budget.calls - r.spent().Calls - 2
	each := min(investigateCalls, left/n-1) // and one to write its answer
	if each < minParallelHelperCalls {
		return 0
	}
	return each
}

// newParallelInvestigator returns the sub-runs behind a list of questions.
func (s *Server) newParallelInvestigator(run *taskRun, turnStart time.Time, registry *mcp.Registry, model string,
	system string, routing providerRouting, onActivity func(protocol.ToolActivity),
	onProvider func(string)) func(context.Context, []string) []helperAnswer {
	return func(ctx context.Context, questions []string) []helperAnswer {
		answers := make([]helperAnswer, len(questions))
		each := run.helperCalls(len(questions))
		asks := s.helperToolThatAsks()
		if len(questions) < 2 || each == 0 || asks != "" {
			if asks != "" {
				s.logger.Printf("task %s: %s asks first, so %d questions are answered one at a time", run.ledger.ID, asks, len(questions))
			}
			for i, q := range questions {
				if answers[i].err = ctx.Err(); answers[i].err == nil {
					answers[i].text, answers[i].err = run.investigate(ctx, q)
				}
			}
			return answers
		}

		s.logger.Printf("task %s: %d helpers at once, up to %d look-ups each", run.ledger.ID, len(questions), each)
		f := &helperFanout{run: run, calls: make([]int, len(questions))}
		for i, q := range questions {
			if onActivity != nil {
				onActivity(protocol.ToolActivity{Phase: protocol.ToolPhaseStep, Tool: boundTarget(q),
					Detail: fmt.Sprintf("helper %d/%d", i+1, len(questions))})
			}
		}
		var wg sync.WaitGroup
		for i, q := range questions {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// recover() is per goroutine: handleConn's does not reach here,
				// and a panic would take the whole daemon down.
				defer func() {
					if r := recover(); r != nil {
						s.logger.Printf("task %s: helper %d PANICKED and was contained: %v", run.ledger.ID, i+1, r)
						answers[i] = helperAnswer{err: errors.New("it failed inside Mochiii")}
					}
				}()
				report := f.activity(i, onActivity)
				res, err := s.runAgentLoop(f.notices(ctx, report), turnStart, registry, model, run.ledger.Mode,
					helperMessages(system+"\n\n"+investigatorDirective+parallelInvestigatorNote, q), routing,
					nil, // NO APPROVER: askApproval reads nil as "nobody to ask", which is a no
					func(string) error { return nil }, report,
					func(provider string) {
						if onProvider != nil {
							f.mu.Lock()
							defer f.mu.Unlock()
							onProvider(provider)
						}
					}, nil, nil, &roleParallelInvestigator,
					&turnLedger{grants: map[string]bool{}, shrunk: true, segment: &segmentBudget{
						calls: each, deadline: run.deadline, wrapUp: f.wrapUp,
						check: func(n int) *protocol.IncompleteInfo { return f.check(i, n) },
					}})
				f.mu.Lock()
				if f.calls[i] = max(f.calls[i], res.Iterations); err != nil && res.Iterations == 0 {
					f.calls[i]++ // the call that failed, which the loop reports without a count
				}
				f.mu.Unlock()
				answers[i].text, answers[i].err = helperReply(res, err)
			}()
		}
		wg.Wait()
		for _, c := range f.calls {
			run.doneCalls += c
		}
		run.doneCalls += f.wraps
		run.nested = 0
		return answers
	}
}

// builtinInvestigateAll answers a list of questions. One that could not be
// answered says so beside the others' answers; only when none was is the call
// itself a failure.
func (s *Server) builtinInvestigateAll(ctx context.Context, questions []string, p *proposalSink) (mcp.Result, error) {
	if most := s.parallelHelpers(); len(questions) > most {
		return toolError("ask at most %d questions at once", most)
	}
	for i, q := range questions {
		if questions[i] = strings.TrimSpace(q); questions[i] == "" {
			return toolError("question %d is empty", i+1)
		}
		if len([]rune(questions[i])) > investigateMaxAskLen {
			return toolError("question %d is too long: at most %d characters each", i+1, investigateMaxAskLen)
		}
	}
	if p == nil || p.task == nil || p.task.investigateAll == nil {
		return toolError("investigate runs only inside a long task")
	}
	answers := p.task.investigateAll(ctx, questions)
	if ctx.Err() != nil {
		return mcp.Result{}, ctx.Err()
	}
	var b strings.Builder
	failed := 0
	for i, a := range answers {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%d. %s\n", i+1, questions[i])
		if a.err != nil {
			failed++
			fmt.Fprintf(&b, "[not answered: %v]", a.err)
			continue
		}
		b.WriteString(a.text)
	}
	return mcp.Result{Content: b.String(), IsError: failed == len(answers)}, nil
}

// investigateManyTool is investigateTool where helpers may run side by side.
func (s *Server) investigateManyTool(most int, handler mcp.Handler) mcp.Builtin {
	return mcp.Builtin{
		Tool: mcp.Tool{
			Name: "investigate",
			Description: fmt.Sprintf("Answer 1 to %d questions about the code with short read-only sub-searches that run "+
				"at the same time, and get back only the answers (at most 15 lines each, with file:line), not "+
				"everything read to find them. Use it when finding things out would mean reading many files you will "+
				"not need again. When the work has separate parts -- say the client, the server and the tests -- ask "+
				"about them together in one call. Questions asked together must not depend on each other's answers.", most),
			Schema: schema(fmt.Sprintf(`{
				"type":"object",
				"properties":{"questions":{"type":"array","minItems":1,"maxItems":%d,"items":{"type":"string"},"description":"Specific questions, e.g. where is the retry budget set, and who reads it?"}},
				"required":["questions"],
				"additionalProperties":false
			}`, most)),
			ReadOnlyHint: true,
		},
		Handler: handler,
	}
}
