package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mochiii/protocol"
)

// THE SWARM'S CONNECTION (swarmbus.go), over a real net.Pipe. A pipe has no
// buffer: a write blocks until the other end reads, so a daemon that writes
// while the client is not reading -- the terminal with an approval panel up --
// is caught by the write deadline, exactly as on the real socket once its
// buffer is full.

// overlapWriter counts writes that began while another was still running. The
// race detector cannot be relied on for this: a lock elsewhere can order the
// goroutines without making the writes themselves exclusive (the parallel
// helpers' lesson, 2026-12-19).
type overlapWriter struct {
	w        io.Writer
	inFlight atomic.Int32
	overlaps atomic.Int32
}

func (o *overlapWriter) Write(p []byte) (int, error) {
	if o.inFlight.Add(1) > 1 {
		o.overlaps.Add(1)
	}
	defer o.inFlight.Add(-1)
	time.Sleep(20 * time.Microsecond) // widen the window a second writer would need
	return o.w.Write(p)
}

// openQuestionCounter records how many questions were open at once.
type openQuestionCounter struct {
	inner    approver
	open     atomic.Int32
	mostOpen atomic.Int32
}

func (c *openQuestionCounter) Ask(ctx context.Context, req protocol.ToolApprovalRequest) approvalDecision {
	n := c.open.Add(1)
	defer c.open.Add(-1)
	for {
		most := c.mostOpen.Load()
		if n <= most || c.mostOpen.CompareAndSwap(most, n) {
			break
		}
	}
	return c.inner.Ask(ctx, req)
}

type swarmRig struct {
	conn     *swarmConn
	q        *swarmQuestions
	counting *openQuestionCounter
	ctx      context.Context // the turn's: cancelled by a failed write
	wire     *overlapWriter
	client   net.Conn
}

// newSwarmRig wires a swarm's connection to one end of a pipe. writeIdle is the
// connection's write deadline. The approver waits for an answer with no read
// deadline, as in production.
func newSwarmRig(t *testing.T, writeIdle time.Duration, grant *swarmGrant) *swarmRig {
	t.Helper()
	clientEnd, daemonEnd := net.Pipe()
	t.Cleanup(func() { _ = clientEnd.Close(); _ = daemonEnd.Close() })
	lc := &limitedConn{Conn: daemonEnd, remaining: 1 << 20, idleTimeout: writeIdle}
	wire := &overlapWriter{w: lc}
	enc := json.NewEncoder(wire)
	ctx, tw := newTurnWriter(context.Background(), enc)
	t.Cleanup(tw.done)
	logger := log.New(io.Discard, "", 0)
	conn := newSwarmConn(tw.write, enc, logger)
	counting := &openQuestionCounter{inner: &connApprover{enc: conn.questionEncoder(), dec: json.NewDecoder(lc), lc: lc, logger: logger}}
	return &swarmRig{conn: conn, q: newSwarmQuestions(conn, counting, grant), counting: counting, ctx: ctx, wire: wire, client: clientEnd}
}

// swarmClient is the client half: like the terminal, it reads nothing while a
// question of its own is up, and answers after delay.
type swarmClient struct {
	mu     sync.Mutex
	seen   []protocol.TokenResponse
	asked  chan protocol.ToolApprovalRequest
	delay  func(protocol.ToolApprovalRequest) time.Duration
	decide func(protocol.ToolApprovalRequest) string
}

// fixed is a client that takes d over every answer.
func fixed(d time.Duration) func(protocol.ToolApprovalRequest) time.Duration {
	return func(protocol.ToolApprovalRequest) time.Duration { return d }
}

func startSwarmClient(conn net.Conn, delay func(protocol.ToolApprovalRequest) time.Duration, decide func(protocol.ToolApprovalRequest) string) *swarmClient {
	c := &swarmClient{asked: make(chan protocol.ToolApprovalRequest, 64), delay: delay, decide: decide}
	go func() {
		dec, enc := json.NewDecoder(conn), json.NewEncoder(conn)
		for {
			var msg protocol.TokenResponse
			if dec.Decode(&msg) != nil {
				return
			}
			c.mu.Lock()
			c.seen = append(c.seen, msg)
			c.mu.Unlock()
			q := msg.ToolApproval
			if q == nil {
				continue
			}
			c.asked <- *q
			time.Sleep(c.delay(*q))
			decision := c.decide(*q)
			_ = enc.Encode(protocol.ToolApprovalResponse{
				ProtocolVersion: protocol.ProtocolVersion,
				Approval:        decision != protocol.ApprovalDeny,
				CallID:          q.CallID,
				ArgumentsSHA256: q.ArgumentsSHA256,
				Decision:        decision,
			})
		}
	}()
	return c
}

func (c *swarmClient) messages() []protocol.TokenResponse {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

func answerYes(protocol.ToolApprovalRequest) string { return protocol.ApprovalApprove }

// askingReq is a question auto-approve leaves to the person, so no grant
// answers it.
func askingReq(callID, args string) protocol.ToolApprovalRequest {
	req := approvalRequest(callID, args)
	req.Auto = &protocol.AutoVerdict{Asks: autoAsksKey}
	return req
}

func activity(callID, phase string) protocol.ToolActivity {
	return protocol.ToolActivity{CallID: callID, Server: "builtin", Tool: "read_file", Phase: phase}
}

// C1, KEPT: eight workers asking at the same moment put their questions one at
// a time, each named for its worker, and each worker gets the answer to its own
// question and no other. The client says yes to even workers and no to odd
// ones, so an answer that reached the wrong worker shows.
func TestSwarmQuestionsGoOneAtATimeAndEachWorkerGetsItsOwnAnswer(t *testing.T) {
	rig := newSwarmRig(t, 2*time.Second, nil)
	client := startSwarmClient(rig.client, fixed(5*time.Millisecond), func(q protocol.ToolApprovalRequest) string {
		if q.Agent == "" {
			return protocol.ApprovalDeny // a question that names no worker; the checks below say so
		}
		if n := q.Agent[len(q.Agent)-1] - '0'; n%2 == 0 {
			return protocol.ApprovalApprove
		}
		return protocol.ApprovalDeny
	})

	const workers = 8
	got := make([]approvalDecision, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("w%d", i)
			<-start
			// Every worker's first call is "call_0", as some models number them.
			got[i] = rig.q.forWorker(name).Ask(rig.ctx, askingReq("call_0", fmt.Sprintf(`{"worker":%q}`, name)))
		}()
	}
	close(start)
	wg.Wait()

	if most := rig.counting.mostOpen.Load(); most != 1 {
		t.Fatalf("%d questions were open at once; the channel carries one", most)
	}
	for i, d := range got {
		even := i%2 == 0
		if even && !d.approved() {
			t.Errorf("w%d was told no (%+v); its question was answered yes", i, d)
		}
		if !even && (d.approved() || d.Cause != denyByUser) {
			t.Errorf("w%d: %+v; its question was answered no, by the person", i, d)
		}
	}
	ids := map[string]bool{}
	for _, msg := range client.messages() {
		q := msg.ToolApproval
		if q == nil {
			continue
		}
		if !strings.HasPrefix(q.CallID, q.Agent+".") || !strings.HasSuffix(q.CallID, ":call_0") {
			t.Errorf("question id %q does not name its worker %q", q.CallID, q.Agent)
		}
		if ids[q.CallID] {
			t.Errorf("two questions share the id %q", q.CallID)
		}
		ids[q.CallID] = true
	}
	if len(ids) != workers {
		t.Errorf("the client was asked %d questions, want %d", len(ids), workers)
	}
	if rig.ctx.Err() != nil {
		t.Errorf("the turn ended: %v", rig.ctx.Err())
	}
}

// THE TERMINAL DOES NOT READ WHILE ITS QUESTION IS UP. A question held open for
// five times the write deadline, while three workers keep reporting, must not
// end the turn, and what they reported must arrive, in order, once it is
// answered.
func TestSwarmHoldsWhatWorkersSayWhileAQuestionIsOpen(t *testing.T) {
	const writeDeadline = 300 * time.Millisecond
	rig := newSwarmRig(t, writeDeadline, nil)
	client := startSwarmClient(rig.client, fixed(5*writeDeadline), answerYes)

	asked := make(chan approvalDecision, 1)
	go func() { asked <- rig.q.forWorker("w1").Ask(rig.ctx, askingReq("call_0", `{"path":"a.go"}`)) }()
	<-client.asked // the question is up, and the client has stopped reading

	var wg sync.WaitGroup
	for _, worker := range []string{"w2", "w3", "w4"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report := rig.conn.activityFor(worker)
			for i := range 50 {
				report(activity(fmt.Sprintf("call_%d", i), protocol.ToolPhaseSucceeded))
			}
		}()
	}
	wg.Wait()

	if d := <-asked; !d.approved() {
		t.Fatalf("the question was answered yes, got %+v", d)
	}
	if rig.ctx.Err() != nil {
		t.Fatalf("the turn ended while the question was open: %v", rig.ctx.Err())
	}
	waitFor(t, func() bool { return countActivity(client.messages()) == 150 })

	msgs := client.messages()
	if msgs[0].ToolApproval == nil {
		t.Fatalf("the first message was not the question: %+v", msgs[0])
	}
	next := map[string]int{}
	for _, msg := range msgs[1:] {
		a := msg.ToolActivity
		if a == nil {
			continue
		}
		want := fmt.Sprintf("%s:call_%d", a.Agent, next[a.Agent])
		if a.CallID != want {
			t.Errorf("held activity out of order or unnamed: got %q, want %q", a.CallID, want)
		}
		next[a.Agent]++
	}
}

// What was held while one question was open goes out before the next question
// is written: otherwise it would be written while that one is up.
func TestSwarmHeldEventsGoOutBeforeTheNextQuestion(t *testing.T) {
	rig := newSwarmRig(t, 2*time.Second, nil)
	client := startSwarmClient(rig.client, fixed(300*time.Millisecond), answerYes)

	first := make(chan approvalDecision, 1)
	go func() { first <- rig.q.forWorker("w1").Ask(rig.ctx, askingReq("call_0", `{"n":1}`)) }()
	<-client.asked
	second := make(chan approvalDecision, 1)
	go func() { second <- rig.q.forWorker("w2").Ask(rig.ctx, askingReq("call_0", `{"n":2}`)) }()
	waitFor(t, func() bool { return len(rig.q.waiting()) == 2 })
	if got := rig.q.waiting(); !slices.Equal(got, []string{"w1", "w2"}) {
		t.Errorf("waiting = %v, want [w1 w2]", got)
	}
	rig.conn.activityFor("w3")(activity("call_9", protocol.ToolPhaseRunning))

	if d := <-first; !d.approved() {
		t.Fatalf("first: %+v", d)
	}
	if d := <-second; !d.approved() {
		t.Fatalf("second: %+v", d)
	}
	held, secondQuestion := -1, -1
	for i, msg := range client.messages() {
		if msg.ToolActivity != nil && msg.ToolActivity.Agent == "w3" {
			held = i
		}
		if msg.ToolApproval != nil && msg.ToolApproval.Agent == "w2" {
			secondQuestion = i
		}
	}
	if held < 0 || secondQuestion < 0 || held > secondQuestion {
		t.Fatalf("w3's held activity at %d, w2's question at %d: the activity must come first", held, secondQuestion)
	}
}

// THE SWARM GRANT answers what auto-approve's rule would answer, and nothing
// else: a call whose verdict asks, or that carries no verdict, goes to the
// person, and without a grant everything does.
func TestSwarmGrantAnswersOnlyWhatAutoApproveWould(t *testing.T) {
	grant := &swarmGrant{swarm: "s1"}
	cases := []struct {
		name      string
		grant     *swarmGrant
		auto      *protocol.AutoVerdict
		wantAsked bool
	}{
		{"a call auto-approve answers", grant, &protocol.AutoVerdict{}, false},
		{"a call auto-approve leaves to the person", grant, &protocol.AutoVerdict{Asks: autoAsksDestroys}, true},
		{"a call with no verdict", grant, nil, true},
		{"no grant", nil, &protocol.AutoVerdict{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newSwarmRig(t, 2*time.Second, tc.grant)
			client := startSwarmClient(rig.client, fixed(0), answerYes)
			req := approvalRequest("call_0", `{"command":"go test ./..."}`)
			req.Auto = tc.auto

			d := rig.q.forWorker("w1").Ask(rig.ctx, req)
			if !d.approved() {
				t.Fatalf("not approved: %+v", d)
			}
			if d.SwarmGrant == tc.wantAsked {
				t.Errorf("SwarmGrant = %v; the grant must answer exactly the calls the person is not asked", d.SwarmGrant)
			}
			time.Sleep(50 * time.Millisecond)
			if asked := len(client.messages()) > 0; asked != tc.wantAsked {
				t.Errorf("the person was asked: %v, want %v", asked, tc.wantAsked)
			}
			source, _ := auditSourceFor(d)
			if want := map[bool]string{false: auditSwarmGrant, true: auditUserApprove}[tc.wantAsked]; source != want {
				t.Errorf("audit source %q, want %q", source, want)
			}
		})
	}
}

// A HEADLESS SWARM refuses what an unattended run may never do -- a command in
// the real project, a read outside it -- before the grant is consulted, and the
// log still says the grant answered the rest.
func TestUnattendedSwarmRefusesBeforeTheGrant(t *testing.T) {
	rig := newSwarmRig(t, 2*time.Second, &swarmGrant{swarm: "s1"})
	client := startSwarmClient(rig.client, fixed(0), answerYes)
	ctx := withConnFlags(rig.ctx, protocol.HandshakeRequest{Capabilities: []string{protocol.CapUnattended}})
	appr := forUnattended(ctx, rig.q.forWorker("w1"))

	inPlace := approvalRequest("call_0", `{"command":"git commit -m x"}`)
	inPlace.Auto, inPlace.InPlace = &protocol.AutoVerdict{}, true
	if d := appr.Ask(ctx, inPlace); d.approved() || d.SwarmGrant {
		t.Fatalf("an unattended swarm ran a command in the real project: %+v", d)
	}
	outside := approvalRequest("call_1", `{"path":"~/notes.txt"}`)
	outside.Auto, outside.OutsidePath = &protocol.AutoVerdict{}, "~/notes.txt"
	if d := appr.Ask(ctx, outside); d.approved() {
		t.Fatalf("an unattended swarm read outside the project: %+v", d)
	}

	plain := approvalRequest("call_2", `{"command":"go test ./..."}`)
	plain.Auto = &protocol.AutoVerdict{}
	d := appr.Ask(ctx, plain)
	if !d.approved() || !d.SwarmGrant {
		t.Fatalf("the grant did not answer an ordinary call: %+v", d)
	}
	if source, _ := auditSourceFor(d); source != auditSwarmGrant {
		t.Errorf("audit source %q, want %q", source, auditSwarmGrant)
	}
	if len(client.messages()) != 0 {
		t.Errorf("an unattended swarm put a question to the client")
	}
}

// ONE WRITER: four workers reporting and two asking, all at once, never write
// two messages at the same moment.
func TestSwarmNeverWritesTwoMessagesAtOnce(t *testing.T) {
	rig := newSwarmRig(t, 2*time.Second, nil)
	startSwarmClient(rig.client, fixed(time.Millisecond), answerYes)

	var wg sync.WaitGroup
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report := rig.conn.activityFor(fmt.Sprintf("w%d", w))
			for i := range 200 {
				report(activity(fmt.Sprintf("call_%d", i), protocol.ToolPhaseRunning))
			}
		}()
	}
	var refused atomic.Int32
	for w := 4; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			appr := rig.q.forWorker(fmt.Sprintf("w%d", w))
			for i := range 3 {
				if d := appr.Ask(rig.ctx, askingReq(fmt.Sprintf("call_%d", i), fmt.Sprintf(`{"i":%d}`, i))); !d.approved() {
					refused.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	if n := rig.wire.overlaps.Load(); n != 0 {
		t.Fatalf("%d writes began while another was still running", n)
	}
	if n := refused.Load(); n != 0 {
		t.Errorf("%d questions were refused; every one was answered yes", n)
	}
	if rig.ctx.Err() != nil {
		t.Errorf("the turn ended: %v", rig.ctx.Err())
	}
}

// WHAT IS HELD IS COALESCED AND BOUNDED: a call's later steps replace its
// earlier ones, and past the bound the oldest unfinished step goes first,
// then the oldest event, and the person is told how many went.
func TestSwarmHeldEventsCoalesceAndStayBounded(t *testing.T) {
	var written []protocol.TokenResponse
	conn := newSwarmConn(func(r protocol.TokenResponse) error {
		written = append(written, r)
		return nil
	}, nil, log.New(io.Discard, "", 0))
	send := func(callID, phase string) {
		a := activity(callID, phase)
		_ = conn.send(protocol.TokenResponse{ToolActivity: &a})
	}

	conn.asking = true
	send("w1:c1", protocol.ToolPhaseRequested)
	send("w1:c1", protocol.ToolPhaseRunning)
	send("w1:c1", protocol.ToolPhaseSucceeded)
	if len(conn.held) != 1 || conn.held[0].ToolActivity.Phase != protocol.ToolPhaseSucceeded {
		t.Fatalf("a call's steps were not coalesced to its last: %+v", conn.held)
	}

	conn.held, conn.heldAt = nil, map[string]int{}
	// The unfinished step is NOT the oldest, so dropping the oldest would be
	// wrong here.
	send("w1:done0", protocol.ToolPhaseSucceeded)
	send("w1:unfinished", protocol.ToolPhaseRunning)
	for i := 2; i < heldEventsBase; i++ {
		send(fmt.Sprintf("w1:done%d", i), protocol.ToolPhaseSucceeded)
	}
	send("w1:one-more", protocol.ToolPhaseSucceeded)
	if len(conn.held) != heldEventsBase || conn.dropped != 1 {
		t.Fatalf("held %d (dropped %d), want %d (dropped 1)", len(conn.held), conn.dropped, heldEventsBase)
	}
	if first, second := conn.held[0].ToolActivity.CallID, conn.held[1].ToolActivity.CallID; first != "w1:done0" || second != "w1:done2" {
		t.Errorf("dropped a finished step before the unfinished one: held starts %q, %q", first, second)
	}
	send("w1:and-another", protocol.ToolPhaseSucceeded)
	if conn.held[0].ToolActivity.CallID != "w1:done2" || conn.dropped != 2 {
		t.Errorf("with nothing unfinished the oldest goes: first held is %q (dropped %d)", conn.held[0].ToolActivity.CallID, conn.dropped)
	}
	// A later step of a held call still finds its row after the drops.
	send("w1:done5", protocol.ToolPhaseFailed)
	if len(conn.held) != heldEventsBase {
		t.Errorf("a coalesced step took a new row: held %d", len(conn.held))
	}

	conn.answered()
	if len(written) != heldEventsBase+1 {
		t.Fatalf("wrote %d messages, want %d held and one notice", len(written), heldEventsBase)
	}
	notice := written[len(written)-1].ToolActivity
	if notice == nil || notice.Phase != protocol.ToolPhaseStep || !strings.Contains(notice.Tool, "2 update(s)") {
		t.Errorf("the notice does not say how many were dropped: %+v", notice)
	}
	if conn.asking || len(conn.held) != 0 || conn.dropped != 0 {
		t.Errorf("the question was not closed out: asking %v, held %d, dropped %d", conn.asking, len(conn.held), conn.dropped)
	}
}

// THE BOUND GROWS WITH THE SWARM: 250 more held events for each live child,
// never past heldEventsMost; and when children end while a question is open,
// what is held comes back under the smaller bound, the drops counted.
func TestSwarmHeldEventsBoundGrowsWithTheLiveChildren(t *testing.T) {
	conn := newSwarmConn(func(protocol.TokenResponse) error { return nil }, nil, log.New(io.Discard, "", 0))
	fill := func(n int) {
		for i := range n {
			a := activity(fmt.Sprintf("w1:c%d", i), protocol.ToolPhaseSucceeded)
			_ = conn.send(protocol.TokenResponse{ToolActivity: &a})
		}
	}
	conn.asking = true
	for _, tc := range []struct{ live, want int }{{-3, 2000}, {0, 2000}, {4, 3000}, {16, 6000}, {100, 6000}} {
		conn.held, conn.heldAt, conn.dropped = nil, map[string]int{}, 0
		conn.setLive(tc.live)
		fill(tc.want + 10)
		if len(conn.held) != tc.want || conn.dropped != 10 {
			t.Errorf("%d live children: held %d (dropped %d), want %d (dropped 10)", tc.live, len(conn.held), conn.dropped, tc.want)
		}
	}
	conn.setLive(4) // children ended: the next event brings what is held under 3000
	fill(1)
	if len(conn.held) != 2999+1 || conn.dropped != 10+3001 {
		t.Errorf("after children ended: held %d (dropped %d), want 3000 (dropped %d)", len(conn.held), conn.dropped, 10+3001)
	}
}

// A worker that waits in the queue is waiting for the person too, and gets that
// time back; a worker stopped while waiting leaves the queue unasked.
func TestSwarmQueueTimeIsGivenBackAndAStoppedWorkerLeaves(t *testing.T) {
	rig := newSwarmRig(t, 2*time.Second, nil)
	// The person takes long over w1's question and none over w2's: what w2 is
	// given back is the time it spent queued behind w1.
	client := startSwarmClient(rig.client, func(q protocol.ToolApprovalRequest) time.Duration {
		if q.Agent == "w1" {
			return 600 * time.Millisecond
		}
		return 0
	}, answerYes)

	first := make(chan approvalDecision, 1)
	go func() { first <- rig.q.forWorker("w1").Ask(rig.ctx, askingReq("call_0", `{"n":1}`)) }()
	<-client.asked

	stopped, stop := context.WithCancel(rig.ctx)
	gone := make(chan approvalDecision, 1)
	go func() { gone <- rig.q.forWorker("w3").Ask(stopped, askingReq("call_0", `{"n":3}`)) }()
	second := make(chan approvalDecision, 1)
	go func() { second <- rig.q.forWorker("w2").Ask(rig.ctx, askingReq("call_0", `{"n":2}`)) }()
	waitFor(t, func() bool { return len(rig.q.waiting()) == 3 })
	stop()
	if d := <-gone; d.approved() || d.Cause != denyByNoChannel {
		t.Fatalf("a stopped worker's question: %+v", d)
	}
	if slices.Contains(rig.q.waiting(), "w3") {
		t.Errorf("a stopped worker is still listed as waiting: %v", rig.q.waiting())
	}

	<-first
	d := <-second
	if !d.approved() {
		t.Fatalf("second: %+v", d)
	}
	if d.Waited < 400*time.Millisecond {
		t.Errorf("w2 waited behind w1's question but was given back %v", d.Waited)
	}
	for _, msg := range client.messages() {
		if q := msg.ToolApproval; q != nil && q.Agent == "w3" {
			t.Errorf("a worker stopped in the queue was still asked about")
		}
	}
}

func countActivity(msgs []protocol.TokenResponse) int {
	n := 0
	for _, msg := range msgs {
		if msg.ToolActivity != nil {
			n++
		}
	}
	return n
}

// waitFor polls cond for up to five seconds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A YES SENT TWICE IS NOT A YES TO THE NEXT QUESTION. A client that answers
// twice (a double-fired key) leaves the second answer on the wire. The same
// worker then asks the same call again -- same model call id, same arguments --
// and the person says no. The stale yes must be read past, not taken as this
// question's answer: each question's id is its own (swarmQuestions.ask).
func TestSwarmStaleAnswerIsNotTakenForTheNextQuestion(t *testing.T) {
	rig := newSwarmRig(t, 2*time.Second, nil)
	go func() {
		dec := json.NewDecoder(rig.client)
		n := 0
		for {
			var msg protocol.TokenResponse
			if dec.Decode(&msg) != nil {
				return
			}
			q := msg.ToolApproval
			if q == nil {
				continue
			}
			n++
			reply := func(decision string) []byte {
				raw, _ := json.Marshal(protocol.ToolApprovalResponse{
					ProtocolVersion: protocol.ProtocolVersion, Approval: decision != protocol.ApprovalDeny,
					CallID: q.CallID, ArgumentsSHA256: q.ArgumentsSHA256, Decision: decision,
				})
				return append(raw, '\n')
			}
			if n == 1 {
				// The yes, twice, in one write.
				_, _ = rig.client.Write(append(reply(protocol.ApprovalApprove), reply(protocol.ApprovalApprove)...))
				continue
			}
			_, _ = rig.client.Write(reply(protocol.ApprovalDeny))
		}
	}()
	appr := rig.q.forWorker("w1")
	req := askingReq("call_0", `{"command":"make deploy"}`)
	if d := appr.Ask(rig.ctx, req); !d.approved() {
		t.Fatalf("first question: %+v", d)
	}
	if d := appr.Ask(rig.ctx, req); d.approved() || d.Cause != denyByUser {
		t.Fatalf("the second question was answered by the first one's duplicate yes: %+v", d)
	}
}
