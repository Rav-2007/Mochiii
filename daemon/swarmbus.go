package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"mochiii/protocol"
)

// A SWARM'S ONE CONNECTION (docs/SWARM_DESIGN.md, "Questions, the queue and the
// one writer"). The workers of a swarm run at the same time and share the one
// connection the turn streams over. Two facts about that connection decide how:
//
//   - ONE WRITER. A json.Encoder is not safe for concurrent use, and the
//     connection arms its write deadline per write, so every message -- each
//     worker's activity and every approval question -- is written under one
//     lock (swarmConn.mu). Two writers at once would interleave two JSON
//     documents on the wire.
//   - NOTHING IS WRITTEN WHILE A QUESTION IS OPEN. A client with an approval
//     question up does not read the connection (toolapproval.go, the
//     2026-11-21 note), so what the workers said meanwhile would back up until
//     the write deadline ended the turn. That is why the parallel helpers never
//     ask anything (investigateparallel.go). Here the workers keep working, and
//     what they say is HELD, each call coalesced to its latest step, and written
//     in order once the question is answered.
//
// The question goes through the same lock: the approver writes it with
// questionEncoder, which marks it open in the same critical section that writes
// it, so nothing a worker says can reach the wire after the question and before
// its answer.
//
// THE QUESTIONS STILL GO ONE AT A TIME (MULTI_AGENT_DESIGN.md, C1). swarmQuestions
// queues them, oldest first, and only the worker that asked waits; the others
// carry on. A call auto-approve's rule would answer is answered by the swarm
// grant, by the daemon, without a question at all (the owner's decision of
// 2026-12-22).

// What is held while one question is open is bounded: heldEventsBase, and
// heldEventsPerChild more for each live child of the swarm (setLive), up to
// heldEventsMost. Coalescing keeps one row per tool call, so that is little
// memory. Past the bound, the oldest unfinished tool steps go first, and how
// many went is said when the question is answered. A worker's full record is
// in its log either way.
const (
	heldEventsBase     = 2000
	heldEventsPerChild = 250
	heldEventsMost     = 6000
)

// swarmConn is a swarm turn's one writer.
type swarmConn struct {
	mu sync.Mutex
	// write is the turn's writer (turnWriter.write): a failed write cancels
	// the turn, which is how a closed connection stops every worker.
	write func(protocol.TokenResponse) error
	// enc is the same connection's encoder, which the question is written with,
	// as connApprover always has; under mu like everything else.
	enc    messageEncoder
	logger *log.Logger

	asking bool // a question is on the wire, unanswered
	held   []protocol.TokenResponse
	// heldAt is where a tool call's step sits in held, so its later steps
	// replace it rather than queue behind it.
	heldAt  map[string]int
	dropped int // held events dropped since the question was asked
	live    int // the swarm's live children, for the bound (setLive)
}

func newSwarmConn(write func(protocol.TokenResponse) error, enc messageEncoder, logger *log.Logger) *swarmConn {
	return &swarmConn{write: write, enc: enc, logger: logger, heldAt: map[string]int{}}
}

// setLive tells the writer how many children the swarm has running now: more
// children, more of their events may be held while a question is open.
func (c *swarmConn) setLive(children int) {
	c.mu.Lock()
	c.live = max(children, 0)
	c.mu.Unlock()
}

// heldCap is how many events may be held now. Called with mu held.
func (c *swarmConn) heldCap() int {
	return min(heldEventsBase+heldEventsPerChild*c.live, heldEventsMost)
}

// send writes resp, or holds it while a question is open. A write's error is
// returned; the turn's writer has then already cancelled the turn.
func (c *swarmConn) send(resp protocol.TokenResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asking {
		c.hold(resp)
		return nil
	}
	return c.write(resp)
}

// activityFor is worker's onActivity: each call says whose it is, and its id is
// made the worker's own, since models number their calls alike ("call_0") and a
// client keeps one row per id.
func (c *swarmConn) activityFor(worker string) func(protocol.ToolActivity) {
	return func(a protocol.ToolActivity) {
		a.Agent = worker
		if a.CallID != "" {
			a.CallID = worker + ":" + a.CallID
		}
		// Dropped like every activity notice's (agentturn.go): an optional
		// notice must not fail the work, and a failed write has already
		// cancelled the turn.
		_ = c.send(protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, ToolActivity: &a})
	}
}

// questionEncoder is what the approver writes its question with
// (connApprover.enc).
func (c *swarmConn) questionEncoder() messageEncoder { return swarmQuestionEncoder{c} }

type swarmQuestionEncoder struct{ c *swarmConn }

// Encode writes v under the one lock, and when v is a question, marks it open
// in the same step.
func (e swarmQuestionEncoder) Encode(v any) error {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if err := e.c.enc.Encode(v); err != nil {
		return err
	}
	if resp, ok := v.(protocol.TokenResponse); ok && resp.ToolApproval != nil {
		e.c.asking = true
	}
	return nil
}

// answered closes the open question and writes what was held, in the order it
// came. Called with no question open -- the approver refused without asking --
// it does nothing, since nothing was held.
func (c *swarmConn) answered() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.asking {
		return
	}
	c.asking = false
	held, dropped := c.held, c.dropped
	c.held, c.heldAt, c.dropped = nil, map[string]int{}, 0
	for _, resp := range held {
		if c.write(resp) != nil {
			return // the turn is cancelled; the rest has nowhere to go
		}
	}
	if dropped > 0 {
		c.logger.Printf("swarm: %d update(s) from the workers were dropped while a question was open", dropped)
		_ = c.write(heldBackNotice(dropped))
	}
}

// hold keeps resp until the question is answered. Called with mu held.
func (c *swarmConn) hold(resp protocol.TokenResponse) {
	key := heldKey(resp)
	if key != "" {
		if i, ok := c.heldAt[key]; ok {
			c.held[i] = resp
			return
		}
	}
	for len(c.held) >= c.heldCap() { // more than one when children ended meanwhile
		c.dropOne()
	}
	if key != "" {
		c.heldAt[key] = len(c.held)
	}
	c.held = append(c.held, resp)
}

// dropOne makes room: the oldest tool step not yet finished, else the oldest
// event. Called with mu held, and only when held is full.
func (c *swarmConn) dropOne() {
	victim := 0
	for i, resp := range c.held {
		if a := resp.ToolActivity; a != nil && !finishedStep(a.Phase) {
			victim = i
			break
		}
	}
	c.held = slices.Delete(c.held, victim, victim+1)
	c.dropped++
	clear(c.heldAt)
	for i, resp := range c.held {
		if key := heldKey(resp); key != "" {
			c.heldAt[key] = i
		}
	}
}

// heldKey is what a held event is coalesced by: a tool call's id (already the
// worker's own, activityFor), or a swarm's id for its status, which only the
// latest of matters. "" for anything that is never coalesced.
func heldKey(resp protocol.TokenResponse) string {
	if a := resp.ToolActivity; a != nil && a.CallID != "" && a.Phase != protocol.ToolPhaseStep {
		return a.CallID
	}
	if st := resp.SwarmStatus; st != nil {
		return "\x00swarm status " + st.ID // no call id starts with a NUL
	}
	return ""
}

// finishedStep reports whether phase is the last a call reports.
func finishedStep(phase string) bool {
	switch phase {
	case protocol.ToolPhaseSucceeded, protocol.ToolPhaseFailed, protocol.ToolPhaseDenied:
		return true
	}
	return false
}

// heldBackNotice says, in the chat, that n updates were dropped.
func heldBackNotice(n int) protocol.TokenResponse {
	return protocol.TokenResponse{ProtocolVersion: protocol.ProtocolVersion, ToolActivity: &protocol.ToolActivity{
		Phase:  protocol.ToolPhaseStep,
		Detail: "swarm",
		Tool:   fmt.Sprintf("%d update(s) from the workers were dropped while a question was open; their logs have them", n),
	}}
}

// swarmGrant is the swarm grant (the owner's decision of 2026-12-22): starting
// a swarm lets the daemon answer its workers' calls by auto-approve's rule, for
// that swarm only. It lives in memory with the swarm and is never saved, so a
// resumed swarm is granted again, by the /swarm resume that resumes it
// (swarmresume.go, the owner's decision of 2026-12-30).
type swarmGrant struct {
	swarm      string // the swarm it was given for
	unattended bool   // given by `mochiii --swarm`: what its --allow decides is not covered (swarmheadless.go)
}

// covers reports whether the grant answers req: only a call that carries an
// auto verdict, and one that asks nothing. A question with no verdict, or one
// whose verdict asks -- a credential, an account, a send, a delete, anything
// auto-approve leaves to the person (autorule.go) -- goes to the person. So
// does every plan card: the grant is the person's yes to one plan, and a later
// plan the master makes is a new question (swarmplanedit.go).
func (g *swarmGrant) covers(req protocol.ToolApprovalRequest) bool {
	return g != nil && req.Auto != nil && req.Auto.Asks == "" && req.SwarmPlan == nil &&
		!(g.unattended && leftToTheFlags(req))
}

// swarmQuestions is a swarm's approval queue.
type swarmQuestions struct {
	conn  *swarmConn
	inner approver // the connection's approver, writing through conn.questionEncoder
	// grant is nil until the person starts the plan (swarmturn.go), or resumes
	// a swarm whose plan they had approved (swarmresume.go): until
	// then every question goes to them. Set once, while readers may already
	// be asking, so it is read and set atomically.
	grant atomic.Pointer[swarmGrant]
	// turn holds a token while a question is open. A channel's blocked senders
	// are woken oldest first, so the questions are put in the order they came.
	turn chan struct{}
	seq  atomic.Int64

	mu    sync.Mutex
	queue []string // the workers asking or waiting to, oldest first
}

func newSwarmQuestions(conn *swarmConn, inner approver, grant *swarmGrant) *swarmQuestions {
	q := &swarmQuestions{conn: conn, inner: inner, turn: make(chan struct{}, 1)}
	q.grant.Store(grant)
	return q
}

// setGrant gives the swarm grant: the person's yes to the plan card.
func (q *swarmQuestions) setGrant(g *swarmGrant) { q.grant.Store(g) }

// forWorker is the approver worker asks with. A headless swarm wraps it in
// forUnattended, so what an unattended run may never do is refused before the
// grant is consulted (headless.go).
func (q *swarmQuestions) forWorker(worker string) approver {
	return swarmWorkerApprover{q: q, worker: worker}
}

// waiting lists the workers asking or waiting to, oldest first: what the board
// shows as the questions waiting.
func (q *swarmQuestions) waiting() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.queue)
}

type swarmWorkerApprover struct {
	q      *swarmQuestions
	worker string
}

func (a swarmWorkerApprover) Ask(ctx context.Context, req protocol.ToolApprovalRequest) approvalDecision {
	req.Agent = a.worker
	if a.q.grant.Load().covers(req) {
		return approvalDecision{Decision: protocol.ApprovalApprove, SwarmGrant: true}
	}
	return a.q.ask(ctx, a.worker, req)
}

// ask puts req to the person when its turn comes.
func (q *swarmQuestions) ask(ctx context.Context, worker string, req protocol.ToolApprovalRequest) approvalDecision {
	queued := time.Now()
	q.enter(worker)
	defer q.leave(worker)
	select {
	case q.turn <- struct{}{}:
	case <-ctx.Done():
		return denied(denyByNoChannel, time.Since(queued))
	}
	defer func() { <-q.turn }()
	// AN ID NO OTHER QUESTION HAS. The approver reads past an answer to another
	// question (answersAnotherQuestion), and an answer a client sent twice stays
	// on the wire; with many workers, and models that call every first tool
	// "call_0", an id that could repeat could let that stale answer be read as
	// this question's. The number makes each question's id its own.
	req.CallID = fmt.Sprintf("%s.%d:%s", worker, q.seq.Add(1), req.CallID)
	d := askApproval(ctx, q.inner, req)
	// Before the next question may be written: what was held while this one
	// was open goes out first, in order.
	q.conn.answered()
	// The time spent in the queue was spent waiting for the person too, and is
	// given back to the worker's deadlines like their reading time is
	// (approvalDecision.Waited).
	if waited := time.Since(queued); waited > d.Waited {
		d.Waited = waited
	}
	return d
}

func (q *swarmQuestions) enter(worker string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.queue = append(q.queue, worker)
}

func (q *swarmQuestions) leave(worker string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.queue, worker); i >= 0 {
		q.queue = slices.Delete(q.queue, i, i+1)
	}
}

// messageEncoder is what writes one message to the connection: its
// *json.Encoder, or in a swarm the swarm's locked writer, so a question and the
// workers' activity are never written at the same moment (connApprover.enc).
type messageEncoder interface {
	Encode(v any) error
}
