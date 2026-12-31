package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"mochiii/daemon/mcp"
	"mochiii/protocol"
)

// /SWARM FROM A CLIENT (S6). A swarm is asked for on an ordinary prompt
// request (protocol.PromptExtras): Swarm says the prompt is a goal to split,
// SwarmAction acts on a saved swarm. Here:
//
//   - serveSwarmAction answers what calls no model -- review, diff, log -- and
//     refuses a swarm request that cannot run, before anything is routed or
//     searched. It sits beside serveTaskAction in server.go, on its line.
//   - a swarm turn runs in runAgentTurn, which writes everything through one
//     bus when the request is a swarm's (agentturn.go): the master's tokens,
//     every child's steps, the status, and each question, so none is written
//     over another and a question being answered holds the rest back.
//   - the plan card is a question (ApprovalExtras.SwarmPlan) the person must
//     answer themselves: auto-approve and the swarm grant never do. Its yes is
//     the swarm grant; a no that carries a change has the master plan again
//     (swarmplanedit.go).
//   - the master's own swarm tool answers without asking: it plans, starts and
//     asks readers, waits and finishes -- nothing that touches the machine --
//     and its plan action asks the person itself, with the card. The person
//     typing /swarm asked for exactly this. The audit says swarm_grant.

// A swarm's budget when the request names none, and the most one may ask for.
// Four writers and three readers, where a long task is one agent: four times a
// long task's calls, at the same dollar ceiling.
const (
	swarmDefaultUSD   = 2.00
	swarmDefaultCalls = 600
	swarmMaxUSD       = maxTaskUSD
	swarmMaxCalls     = 4 * maxTaskCalls
)

// swarmPlanAsks is why auto-approve leaves the plan card to the person.
const swarmPlanAsks = "a swarm's plan is yours to start: its yes is the grant every worker runs under"

// swarmChildName is what /swarm log may name: master, or a child's id.
var swarmChildName = regexp.MustCompile(`^(master|[rwi][0-9]{1,3})$`)

// swarmBudgetFor is the budget a new swarm gets: the default, or what the
// request asks, never past the ceilings.
func swarmBudgetFor(req *protocol.TaskBudget) swarmAmount {
	b := swarmAmount{USD: swarmDefaultUSD, Calls: swarmDefaultCalls}
	if req != nil {
		if req.USD > 0 {
			b.USD = min(req.USD, swarmMaxUSD)
		}
		if req.Calls > 0 {
			b.Calls = min(req.Calls, swarmMaxCalls)
		}
	}
	return b
}

// isSwarmRequest reports whether req is a swarm's.
func isSwarmRequest(req protocol.PromptRequest) bool {
	return req.Swarm || req.SwarmAction != ""
}

// swarmRequestRefused says why req cannot run as a swarm, "" when it can.
func (s *Server) swarmRequestRefused(ctx context.Context, req protocol.PromptRequest, hs protocol.HandshakeRequest) string {
	switch req.SwarmAction {
	case "", protocol.SwarmActionResume, protocol.SwarmActionReview, protocol.SwarmActionDiff, protocol.SwarmActionLog:
	case protocol.SwarmActionTell, protocol.SwarmActionStop, protocol.SwarmActionRestart: // swarmsteer.go
		if c := strings.ToLower(req.SwarmChild); !swarmChildName.MatchString(c) && !(req.SwarmAction == protocol.SwarmActionStop && c == protocol.SwarmChildAll) {
			return fmt.Sprintf("%q is not a swarm worker (w2, r1)", req.SwarmChild)
		}
	default:
		return fmt.Sprintf("unknown swarm action %q (want resume, review, diff, log, tell, stop or restart)", req.SwarmAction)
	}
	switch {
	case !hs.HasCapability(protocol.CapSwarm):
		return "a swarm request needs a client that declared the swarm capability"
	case req.Swarm && req.SwarmAction != "":
		return "a swarm request is a goal or an action on a saved swarm, not both"
	case req.SwarmRace && !req.Swarm:
		return "a race is a new swarm's: /swarm race <goal>"
	case req.SwarmRace && s.swarmExtrasOff().race:
		return extraOff("the hypothesis race", "race")
	case req.Task != "" || req.TaskAction != "" || isLongTaskMode(req.Mode):
		return "a swarm request carries no long task: a swarm is not one"
	case req.SwarmID != "" && req.SwarmID != protocol.SwarmLatest && !validTaskID(req.SwarmID):
		return fmt.Sprintf("%q is not a swarm ID", req.SwarmID)
	case req.SwarmAction == protocol.SwarmActionLog && !swarmChildName.MatchString(req.SwarmChild):
		return fmt.Sprintf("%q is not a swarm child (master, r1, w2, ...)", req.SwarmChild)
	case !s.agentModeEngaged(hs):
		return "swarms need agent mode (tools); start the daemon with models.agent.json, as ./run-tui.sh does"
	case (req.Swarm || req.SwarmAction == protocol.SwarmActionResume) && hs.HasCapability(protocol.CapCompactAgent):
		// The compact agent's five tools have no swarm tool and none of a
		// writer's commands: its master would answer in chat and plan nothing.
		return "swarms need the full agent; this model on this computer runs as the compact agent (five tools), " +
			"which cannot plan or work a swarm's units. /agent check tries it again"
	case connFlagsOf(ctx).limits != nil && (req.Swarm || req.SwarmAction == protocol.SwarmActionResume): // swarmheadless.go
		return "an unattended swarm's limit is its budget (mochiii --swarm --max-usd, --max-calls), not the connection's limits"
	case req.Swarm && (strings.TrimSpace(req.Prompt) == "" || isGreetingOnly(req.Prompt)):
		return "a swarm needs work to split: /swarm <goal>"
	case (req.Swarm || req.SwarmAction == protocol.SwarmActionResume) && swarmHooksFor == nil:
		return "this build of Mochiii has no swarm workers yet, so a swarm cannot run; review, diff and log still read saved swarms"
	}
	return ""
}

// serveSwarmAction answers a swarm request that calls no model, or refuses
// one that cannot run, and reports whether it did. A swarm to start or
// resume goes on to the turn.
func (s *Server) serveSwarmAction(ctx context.Context, enc *json.Encoder, req protocol.PromptRequest, hs protocol.HandshakeRequest) bool {
	if !isSwarmRequest(req) {
		return false
	}
	fail := func(msg string) bool {
		traceRefused(ctx, ClassInvalidRequest)
		_ = enc.Encode(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, Done: true,
			Error: "swarm: " + msg, ErrorClass: string(ClassInvalidRequest)})
		return true
	}
	if why := s.swarmRequestRefused(ctx, req, hs); why != "" {
		s.logger.Printf("rejecting prompt: swarm: %s", why)
		return fail(why)
	}
	if req.SwarmAction == "" {
		return false // a new swarm: its turn
	}
	if isSwarmSteer(req.SwarmAction) {
		said, err := s.steerSwarm(req)
		if err != nil {
			return fail(err.Error())
		}
		_ = enc.Encode(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, Token: said})
		_ = enc.Encode(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, Done: true})
		return true
	}
	realRoot, err := s.realWorkspaceRoot()
	if err != nil {
		return fail(err.Error())
	}
	id := req.SwarmID
	if id == "" {
		id = protocol.SwarmLatest
	}
	l, err := loadSwarmLedger(realRoot, id)
	if errors.Is(err, errNoSwarms) {
		return fail("there is no saved swarm in this workspace")
	}
	if err != nil {
		return fail(err.Error())
	}
	if req.SwarmAction == protocol.SwarmActionResume {
		// Checked here, where its reason can be said: an error out of the
		// turn reaches the person only as a provider's failure (modelerror.go).
		if err := l.resumable(); err != nil {
			return fail(err.Error())
		}
		if err := swarmFree(ctx, realRoot, l.ID); err != nil { // swarmresume.go: one run of it at a time
			return fail(err.Error())
		}
		return false
	}
	l.State = swarmStandsAs(realRoot, l) // swarmresume.go: "running" only while it is
	text := swarmRecordText(l, req)
	if req.SwarmAction == protocol.SwarmActionDiff {
		text = swarmDiffText(realRoot, l, text) // swarmjoin.go: the integration copy as it stands
	}
	_ = enc.Encode(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, Token: text})
	_ = enc.Encode(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, Done: true})
	return true
}

// swarmRecordText is a saved swarm's answer to review, diff or log.
func swarmRecordText(l *swarmLedger, req protocol.PromptRequest) string {
	head := fmt.Sprintf("Swarm %s (%s): %s\n", l.ID, l.State, l.Goal)
	switch req.SwarmAction {
	case protocol.SwarmActionReview, protocol.SwarmActionDiff:
		done := 0
		for _, u := range l.Units {
			if l.Status[u.ID] == unitDone {
				done++
			}
		}
		return head + fmt.Sprintf("%d of %d unit(s) done. Nothing has been merged into one change yet, so there is no %s to show.",
			done, len(l.Units), req.SwarmAction)
	}
	var lines []string
	for _, d := range l.Decisions {
		if req.SwarmChild == "master" || mentionsChild(d.What, req.SwarmChild) {
			lines = append(lines, d.At.Local().Format("15:04:05")+"  "+d.What)
		}
	}
	if len(lines) == 0 {
		return head + "Nothing in its record names " + req.SwarmChild + "."
	}
	const most = 60
	if len(lines) > most {
		lines = append([]string{fmt.Sprintf("(%d earlier line(s) left out)", len(lines)-most)}, lines[len(lines)-most:]...)
	}
	return head + strings.Join(lines, "\n")
}

// mentionsChild reports whether what names child as a word ("w2 started",
// "told w2:", "retry u1" does not name w1).
func mentionsChild(what, child string) bool {
	for _, w := range strings.FieldsFunc(what, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		if w == child {
			return true
		}
	}
	return false
}

// swarmEnv is what a swarm's writers and readers are built from (S4, S4b):
// the bus they write through, the queue they ask in, and the turn they work
// in.
type swarmEnv struct {
	bus        *swarmConn
	questions  *swarmQuestions
	s          *Server
	turnStart  time.Time
	model      string
	routing    providerRouting
	system     string // the turn's system message, which each writer's opens with
	onProvider func(string)
	onDegraded func(protocol.Degradation)
	clientPID  int // what a writer leaves running stops when this app quits (bgprocess.go)
}

// swarmHooksFor builds a swarm's writers and readers (swarmwriter.go). Tests
// put fakes here; nil refuses every swarm before its turn, saying so.
var swarmHooksFor = newSwarmWorkers

// swarmLaneWidth is how many of a swarm's children may call the provider at
// once: the master, the readers, the writers and an integrator. A model on
// this computer gets one (swarmlanes.go).
const swarmLaneWidth = 1 + swarmMaxReaders + swarmMaxWriters + 1

// turnQuestionEncoder is what a turn's approver writes its questions with:
// the swarm's bus in a swarm's turn, the connection otherwise.
func turnQuestionEncoder(bus *swarmConn, enc *json.Encoder) messageEncoder {
	if bus != nil {
		return bus.questionEncoder()
	}
	return enc
}

// swarmMasterApprover is the master's approver: its own swarm tool answers
// without asking, every other call is asked as a worker's is.
type swarmMasterApprover struct{ inner approver }

func (a swarmMasterApprover) Ask(ctx context.Context, req protocol.ToolApprovalRequest) approvalDecision {
	if req.Server == mcp.BuiltinServerName && req.Tool == swarmToolName && req.SwarmPlan == nil {
		return approvalDecision{Decision: protocol.ApprovalApprove, SwarmGrant: true}
	}
	return askApproval(ctx, a.inner, req)
}

// swarmToolName is the master's tool (swarmmaster.go).
const swarmToolName = "swarm"

// swarmTurn is one swarm's turn.
type swarmTurn struct {
	s      *Server
	q      *swarmQuestions
	status *swarmStatusSender
	total  swarmAmount
	goal   string
	cards  atomic.Int64
}

// runSwarmTurn runs a swarm in a turn: a new one from the request's goal, or a
// saved one resumed. bus is the turn's writer and appr its approver, writing
// through bus.
func (s *Server) runSwarmTurn(ctx context.Context, bus *swarmConn, appr approver, proposals *proposalSink, req protocol.PromptRequest,
	turnStart time.Time, registry *mcp.Registry, model string, messages []chatMessage, routing providerRouting,
	stream renewingStream, onProvider func(string), onDegraded func(protocol.Degradation)) (agentResult, error) {
	q := newSwarmQuestions(bus, appr, nil)
	goal, _ := scrub(req.Prompt, s.noScrub())
	t := &swarmTurn{s: s, q: q, total: swarmBudgetFor(req.TaskBudget), goal: goal}
	system := ""
	if len(messages) > 0 && messages[0].Role == "system" {
		system = messages[0].Content
	}
	var hooks swarmHooks
	if swarmHooksFor != nil {
		env := swarmEnv{bus: bus, questions: q, s: s, turnStart: turnStart, model: model, routing: routing, system: system,
			onProvider: onProvider, onDegraded: onDegraded}
		if proposals != nil {
			env.clientPID = proposals.clientPID
		}
		hooks = swarmHooksFor(env)
	}
	turnHooks, _ := hooks.(swarmTurnHooks)
	if turnHooks != nil {
		defer turnHooks.closeWorkers() // the integration copy, unless the review below took it
	}
	unregister := func() {} // swarmsteer.go: set once the run exists
	defer func() { unregister() }()
	t.status = newSwarmStatusSender(bus, q, t.total, turnStart)
	t.status.begin(swarmStatusTick)
	defer t.status.end() // the last status goes out before the turn's Done

	// THE SWARM'S LANES (swarmlanes.go): its children share the provider, the
	// machine's builds and the real project's one command at a time. A change
	// of a provider lane's width is told to the master.
	var bound atomic.Pointer[swarmRun]
	ctx = withSwarmLanes(ctx, newSwarmLanes(swarmLaneWidth, s.logger, func(ev laneEvent) {
		if r := bound.Load(); r != nil {
			r.laneHeard(ev)
		}
	}))
	// The master's steps are its own on the board, like every child's.
	onActivity := stream.onActivity
	stream.onActivity = func(a protocol.ToolActivity) {
		a.Agent = "master"
		if a.CallID != "" {
			a.CallID = "master:" + a.CallID
		}
		if onActivity != nil {
			onActivity(a)
		}
	}
	st := swarmStart{
		Goal:   goal,
		Budget: t.total,
		Hooks:  hooks,
		Turn: swarmMasterTurn{turnStart: turnStart, registry: registry, model: model, mode: req.Mode, system: system,
			routing: routing, appr: swarmMasterApprover{inner: q.forWorker("master")}, stream: stream,
			onProvider: onProvider, onDegraded: onDegraded},
		ConfirmPlan: planCardFor(ctx, t), // swarmheadless.go: none for an unattended swarm
		OnChange:    t.status.changed,
		OnRun: func(r *swarmRun) {
			t.total = r.budget.total                          // a resumed swarm's is its saved one, not this request's
			r.off, r.race = s.swarmExtrasOff(), req.SwarmRace // before any child runs
			r.checkRefusal = unattendedCheckRefusal(ctx, s)   // swarmheadless.go
			r.unattended = connFlagsOf(ctx).unattended        // swarmguard.go: no unit added during the run
			if !r.unattended {
				r.confirmAdded = t.confirmAdded
			}
			bound.Store(r)
			if turnHooks != nil {
				turnHooks.bind(r)
			}
			if root, err := s.realWorkspaceRoot(); err == nil { // swarmsteer.go: a second connection steers it
				workers, _ := hooks.(*swarmWorkers)
				unregister = registerRunningSwarm(root, r, workers)
			}
			if req.SwarmAction == protocol.SwarmActionResume { // swarmresume.go: the command is the yes
				t.resumeGranted(ctx, r)
			}
			t.status.onRun(r)
		},
	}
	if req.SwarmAction == protocol.SwarmActionResume {
		st.Goal, st.Resume = "", req.SwarmID
		if st.Resume == "" {
			st.Resume = protocol.SwarmLatest
		}
	}
	r, res, err := s.runSwarm(ctx, st)
	// THE SWARM'S WORK IS REVIEWED AS ONE DIFF: the integration copy is the
	// turn's working copy, which the turn's end offers as any turn's, with
	// the whole check's result (swarmjoin.go) as its check.
	if turnHooks != nil && proposals != nil && ctx.Err() == nil {
		if merged := turnHooks.handOver(); merged != nil {
			proposals.discard()
			proposals.stage, proposals.stageErr = merged, nil
			if proposals.stageFrom == "" {
				proposals.stageFrom = merged.real
			}
			if c := r.endCheckResult(); c != nil {
				proposals.checked, proposals.checkPassed, proposals.checkOutput = c.Checked, c.Passed, c.Output
			}
		}
	}
	if r != nil && err == nil && ctx.Err() == nil {
		res = swarmTurnEnd(res, r) // swarmrecover.go: the master's answer is a report; the stop is the swarm's
	}
	if r != nil { // swarmguard.go: what changed the goal during the run, for the person reading the review
		if added := addedReview(r.addedUnits()); added != "" {
			res.FinalText = strings.TrimSpace(res.FinalText + "\n\n" + added)
		}
	}
	var me *ModelError
	switch {
	case err == nil, ctx.Err() != nil, errors.As(err, &me):
		return res, err // a model's failure, or the person stopping it, as any turn's
	}
	// The swarm's own refusal: said as the turn's answer, because the error
	// path would call it a provider's failure (modelerror.go).
	s.logger.Printf("swarm: %v", err)
	res.FinalText = strings.TrimSpace(res.FinalText + "\n\nThe swarm stopped: " + truncateForClient(err.Error(), 500))
	return res, nil
}

// confirmAdded asks the client about one unit writer by proposed during the
// run (swarmguard.go askAdded). The card is a plan card of one unit, marked
// Added: auto-approve may answer it (Auto carries no reason to ask), and a
// client in auto-approve mode leaves it to the person instead, since nobody
// will review the diff (clients/tui/swarm.go). asked is whether a person
// answered.
func (t *swarmTurn) confirmAdded(ctx context.Context, u swarmUnit, by, why string) (ok, asked bool, err error) {
	plan := protocol.SwarmPlan{Goal: t.goal, Budget: wireAmount(t.total), Grant: protocol.SwarmGrantLine,
		Units: []protocol.SwarmUnit{{ID: u.ID, Title: u.Title, Owns: u.Owns, Deps: u.Deps, Check: u.Check}},
		Added: &protocol.SwarmAdded{By: by, Why: why}}
	args, err := json.Marshal([]swarmUnit{u})
	if err != nil {
		return false, false, err
	}
	req := protocol.ToolApprovalRequest{
		CallID:          fmt.Sprintf("added-%d", t.cards.Add(1)),
		Server:          mcp.BuiltinServerName,
		Tool:            swarmToolName,
		Arguments:       string(args),
		ArgumentsSHA256: argumentsDigest(string(args)),
		Lane:            protocol.LaneFirstParty,
		Confined:        true,
	}
	req.SwarmPlan = &plan
	req.Auto = &protocol.AutoVerdict{}
	t.status.cardOpen(true)
	d := askApproval(ctx, t.q.forWorker(by), req)
	t.status.cardOpen(false)
	return d.approved(), d.approved() && !d.Auto, nil
}

// confirmPlan shows the person a plan the master made and returns their
// answer (swarmStart.ConfirmPlan). The first yes is the swarm grant.
func (t *swarmTurn) confirmPlan(ctx context.Context, units []swarmUnit) (bool, error) {
	plan := protocol.SwarmPlan{Goal: t.goal, Budget: wireAmount(t.total), Grant: protocol.SwarmGrantLine}
	id := ""
	if r := t.status.run.Load(); r != nil {
		snap := r.snapshot()
		id = snap.ID
		if plan.Goal == "" {
			plan.Goal = snap.Goal // a resumed swarm's
		}
	}
	for _, u := range units {
		plan.Units = append(plan.Units, protocol.SwarmUnit{ID: u.ID, Title: u.Title, Owns: u.Owns, Deps: u.Deps, Check: u.Check})
	}
	// The card is bound to the plan's bytes, as every question is to its
	// arguments: the units, each as the master wrote it.
	args, err := json.Marshal(units)
	if err != nil {
		return false, err
	}
	req := protocol.ToolApprovalRequest{
		CallID:          fmt.Sprintf("plan-%d", t.cards.Add(1)),
		Server:          mcp.BuiltinServerName,
		Tool:            swarmToolName,
		Arguments:       string(args),
		ArgumentsSHA256: argumentsDigest(string(args)),
		Lane:            protocol.LaneFirstParty,
		Confined:        true,
	}
	req.SwarmPlan = &plan
	req.Auto = &protocol.AutoVerdict{Asks: swarmPlanAsks}
	t.status.cardOpen(true)
	d := askApproval(ctx, t.q.forWorker("master"), req)
	t.status.cardOpen(false)
	ok, err := planAnswer(d)
	if ok && t.q.grant.Load() == nil {
		t.q.setGrant(&swarmGrant{swarm: id})
	}
	return ok, err
}
