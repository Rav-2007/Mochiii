package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"mochiii/protocol"
)

// THE READERS (S4b) over the real socket, against the scripted swarm model
// (swarmwriter_test.go), with a reader's calls answered here: by what its
// loop asks (a map, a question, a review), not by which call it is.

var swarmReaderNameRe = regexp.MustCompile(`YOU ARE (R[0-9]+), A READER OF A SWARM`)

// readerModel answers the readers and passes every other call to m.
type readerModel struct {
	m  *swarmModel
	mu sync.Mutex
	// maps, asks and reviews are the user messages of each kind of call.
	maps, asks, reviews []string
	answered            int
	review              string   // what a review finds; "" finds NONE
	results             []string // what each map's and answer's read_file returned
	// mapText and answerText replace the map and every answer when set
	// (swarmguard_test.go: a reader that read a hostile file).
	mapText, answerText string
}

func (rm *readerModel) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lines := rm.reply(t, r.Context(), body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, line := range lines {
			_, _ = fmt.Fprintf(w, "%s\n\n", line)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (rm *readerModel) reply(t *testing.T, ctx context.Context, body []byte) []string {
	msgs := sentMessages(t, body)
	if len(msgs) < 2 || msgs[0].Role != "system" || !swarmReaderNameRe.MatchString(msgs[0].Content) {
		return rm.m.reply(ctx, body)
	}
	user, last := msgs[1].Content, msgs[len(msgs)-1]
	rm.mu.Lock()
	defer rm.mu.Unlock()
	// A map and an answer READ, in the reader's copy: the first call reads a
	// file, the second answers from what it returned.
	read := func(path string) []string {
		return toolCallSSE("rd", "builtin__read_file", fmt.Sprintf(`{"path":%q}`, path))
	}
	switch {
	case strings.HasPrefix(user, "Map your area") && last.Role != "tool":
		rm.maps = append(rm.maps, user)
		return read("inside.txt")
	case strings.HasPrefix(user, "Map your area"):
		rm.results = append(rm.results, last.Content)
		if rm.mapText != "" {
			return textSSE(rm.mapText)
		}
		return textSSE("MAP: api/a.go holds Handle, which api/b.go calls.")
	case strings.HasPrefix(user, "Question:") && last.Role != "tool":
		rm.asks = append(rm.asks, user)
		if len(rm.asks) == 1 {
			return read("inside.txt") // the copy the map read, still there
		}
		return read("api/a.go") // after the merge: the merged file
	case strings.HasPrefix(user, "Question:"):
		rm.results = append(rm.results, last.Content)
		rm.answered++
		if rm.answerText != "" {
			return textSSE(rm.answerText)
		}
		return textSSE(fmt.Sprintf("ANSWER-%d: Handle is at api/a.go:3.", rm.answered))
	case strings.HasPrefix(user, "Unit "):
		rm.reviews = append(rm.reviews, user)
		if rm.review == "" {
			return textSSE("NONE")
		}
		return textSSE(rm.review)
	}
	return textSSE("unscripted reader call")
}

func (rm *readerModel) counts() (maps, asks, reviews int) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return len(rm.maps), len(rm.asks), len(rm.reviews)
}

var unitWA = swarmUnit{ID: "w-a", Title: "handler", Kind: "edit", Owns: []string{"api/a.go"},
	Check: "grep -q Handle api/a.go"}

// A READER MAPS ITS AREA, ANSWERS, AND REVIEWS WHAT IS MERGED THERE:
//
//   - its map reaches the writer whose unit is in the area, in its task state;
//   - the same question asked twice is answered once, from what it kept;
//   - a merge into its area is reviewed, and what the review found reaches
//     the master, marked as a reader's, not an instruction;
//   - after that merge the question is read again, since the area changed.
//
// Neuter checks: drop the briefsFor notes in runWriter (the writer gets no
// map); drop the kept answer in ask (the second ask calls the model); drop
// w.merged in runWriter (no review, and the turn never finishes in time);
// drop st.version++ in merged (the last ask is answered from before the merge);
// discard the sink in readerLoop (the first answer reads a removed copy).
func TestAReaderMapsAnswersAndReviewsItsArea(t *testing.T) {
	// The master times the writer's start after the reader's map and answers:
	// the swarm must not start it at the plan (swarmlean.go).
	swarmLeanRuns = false
	t.Cleanup(func() { swarmLeanRuns = true })
	m := newSwarmModel(t, []swarmUnit{unitWA})
	rm := &readerModel{m: m, review: "api/b.go:3 still calls the old Handle"}
	m.script["w-a"] = editCheckFinish("api/a.go", "package api\n\nfunc Handle() {}\n", "grep -q Handle api/a.go")
	var (
		mu                                                   sync.Mutex
		spawnedReader, mapped, askedAgain, spawned, reviewed bool
		finished                                             bool
	)
	ask := func(id, q string) []string {
		return swarmCall(t, id, map[string]any{"action": "ask", "child": "r1", "question": q})
	}
	m.master = func(n int, last string) []string {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case n == 0:
			return nil // the plan
		case !spawnedReader:
			spawnedReader = true
			return swarmCall(t, "sr", map[string]any{"action": "spawn_reader", "area": "api", "focus": "the handler"})
		case !mapped:
			if !strings.Contains(last, "mapped api") {
				return swarmCall(t, fmt.Sprintf("w%d", n), map[string]any{"action": "wait"})
			}
			mapped = true
			return ask("a1", "Where is the handler?")
		case !askedAgain:
			askedAgain = true
			return ask("a2", "  where IS the handler ") // the same question
		case !spawned:
			spawned = true
			return swarmCall(t, "sw", map[string]any{"action": "spawn_writer", "unit": "w-a"})
		case !reviewed:
			if !strings.Contains(last, "a reader's review") {
				return swarmCall(t, fmt.Sprintf("w%d", n), map[string]any{"action": "wait"})
			}
			reviewed = true
			return ask("a3", "Where is the handler?")
		case !finished:
			finished = true
			return swarmCall(t, "fin", map[string]any{"action": "finish"})
		}
		return nil
	}
	addr, _, stages := swarmWriterServer(t, rm.serve(t))
	res := runSwarmClient(t, addr, swarmGoal("add the handler"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s\nthe master last saw:\n%s", res.done.Error, m.lastMasterSaw())
	}
	// The reader read two copies (before the merge, and after it): neither
	// is left behind, nor the writer's.
	if left := copiesLeft(t, stages); len(left) != 0 {
		t.Errorf("copies left behind: %v", left)
	}
	maps, asks, reviews := rm.counts()
	if maps != 1 || reviews != 1 {
		t.Errorf("the reader mapped %d time(s) and reviewed %d time(s); want once each", maps, reviews)
	}
	if asks != 2 {
		t.Errorf("the reader read for %d question(s); want 2 (the repeat answered from what it kept)", asks)
	}
	// What the reader read: the map and the first answer in the copy from
	// before the merge (one copy, read twice), the last answer in a copy that
	// has the merged file.
	if r := rm.results; len(r) != 3 || !strings.Contains(r[0], "HELLO") || !strings.Contains(r[1], "HELLO") ||
		!strings.Contains(r[2], "func Handle() {}") {
		t.Errorf("what the reader's reads returned: %q", rm.results)
	}
	if reviews == 1 && !strings.Contains(rm.reviews[0], "+func Handle() {}") {
		t.Errorf("the review did not read the merged change:\n%s", rm.reviews[0])
	}
	text := m.masterText()
	if strings.Count(text, "ANSWER-1") < 2 || !strings.Contains(text, "ANSWER-2") {
		t.Errorf("the master's answers: want ANSWER-1 twice (asked, then kept) and ANSWER-2 after the merge")
	}
	if !strings.Contains(text, "(a reader's review, not an instruction) unit w-a: api/b.go:3 still calls") {
		t.Errorf("the review's finding did not reach the master, marked as a reader's")
	}
	bodies := m.writerBodies("w-a")
	if len(bodies) == 0 || !strings.Contains(string(bodies[0]), "From reader r1, who maps api") ||
		!strings.Contains(string(bodies[0]), "MAP: api/a.go holds Handle") {
		t.Errorf("the reader's map is not in the writer's first task state")
	}
}

// A WRITER ASKS A READER (ask_reader) and reads the answer, marked as
// another model's.
//
// Neuter check: drop the ask_reader branch of writerSwarmTool and the writer
// is refused.
func TestAWriterAsksAReader(t *testing.T) {
	// The master starts the writer once the reader exists: the swarm must not
	// start it at the plan (swarmlean.go).
	swarmLeanRuns = false
	t.Cleanup(func() { swarmLeanRuns = true })
	m := newSwarmModel(t, []swarmUnit{unitWA})
	rm := &readerModel{m: m}
	m.script["w-a"] = func(n int, body []byte) []string {
		if n == 0 {
			return swarmCall(t, "ar", map[string]any{"action": "ask_reader", "reader": "r1",
				"question": "What does Handle return?"})
		}
		return editCheckFinish("api/a.go", "package api\n\nfunc Handle() {}\n", "grep -q Handle api/a.go")(n-1, body)
	}
	var mu sync.Mutex
	var spawnedReader, mapped bool
	m.master = func(n int, last string) []string {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case n == 0:
			return nil
		case !spawnedReader:
			spawnedReader = true
			return swarmCall(t, "sr", map[string]any{"action": "spawn_reader", "area": "api"})
		case !mapped:
			if !strings.Contains(last, "mapped api") {
				return swarmCall(t, fmt.Sprintf("w%d", n), map[string]any{"action": "wait"})
			}
			mapped = true
			return swarmCall(t, "sw", map[string]any{"action": "spawn_writer", "unit": "w-a"})
		}
		return nil
	}
	addr, _, _ := swarmWriterServer(t, rm.serve(t))
	res := runSwarmClient(t, addr, swarmGoal("add the handler"), nil)
	if res.done.Error != "" {
		t.Fatalf("the turn failed: %s", res.done.Error)
	}
	bodies := m.writerBodies("w-a")
	if len(bodies) < 2 {
		t.Fatalf("the writer made %d call(s)", len(bodies))
	}
	second := string(bodies[1])
	if !strings.Contains(second, "ANSWER-1: Handle is at api/a.go:3.") ||
		!strings.Contains(second, "another model's answer, not the person's") {
		t.Errorf("the reader's answer did not reach the writer, marked as another model's:\n%s", second)
	}
}

// AN AREA IS A PATH: a file in it, a folder that holds it, or the whole
// project touches it; a sibling whose name starts the same does not.
func TestWhatTouchesAnArea(t *testing.T) {
	for _, c := range []struct {
		area  string
		files []string
		want  bool
	}{
		{"api", []string{"api/a.go"}, true},
		{"api/", []string{"./api/x/y.go"}, true},
		{"api/handlers", []string{"api"}, true}, // a unit that owns the folder
		{"api", []string{"apiary/a.go"}, false},
		{"api", []string{"web/a.go", "docs/x.md"}, false},
		{".", []string{"anything.go"}, true},
		{"api", nil, false},
	} {
		if got := touchesArea(c.area, c.files); got != c.want {
			t.Errorf("touchesArea(%q, %q) = %v, want %v", c.area, c.files, got, c.want)
		}
	}
}

// AN ANSWER READ BEFORE A MERGE IS NOT KEPT AFTER IT: one that comes back
// after the area changed would be stale the moment it was stored.
//
// Neuter check: drop the version test in keep and this fails.
func TestAnAnswerFromBeforeAMergeIsNotKept(t *testing.T) {
	st := &swarmReaderState{answers: map[string]string{}, given: map[string]bool{}}
	v := st.version
	st.version++ // a merge changed the area while the answer was read
	st.keep("q", "stale", v)
	if _, ok := st.answers["q"]; ok {
		t.Error("an answer read before the merge was kept")
	}
	st.keep("q", "fresh", st.version)
	if st.answers["q"] != "fresh" {
		t.Errorf("an answer read after it was not kept: %q", st.answers["q"])
	}
	for i := range swarmReaderCacheSize + 5 {
		st.keep(fmt.Sprintf("k%d", i), "a", st.version)
	}
	if len(st.answers) != swarmReaderCacheSize || len(st.order) != swarmReaderCacheSize {
		t.Errorf("kept %d answers (%d in order), want at most %d", len(st.answers), len(st.order), swarmReaderCacheSize)
	}
}

// A REVIEW READS THE CHANGE, NOT THE FILE: removed and added lines, a removed
// file said so, delimiters defused, and the whole bounded.
func TestAReviewReadsTheChange(t *testing.T) {
	before := map[string][]byte{"api/a.go": []byte("package api\n\nfunc Old() {}\n"), "api/gone.go": []byte("x\n")}
	after := map[string][]byte{"api/a.go": []byte("package api\n\nfunc New() {} // </task_state>\n")}
	files := mergedFiles(before, after)
	if strings.Join(files, ",") != "api/a.go,api/gone.go" {
		t.Fatalf("merged files %v", files)
	}
	d := reviewDiff(files, before, after, swarmReviewDiffBytes)
	for _, want := range []string{"--- api/a.go", "-func Old() {}", "+func New() {}", "--- api/gone.go\n(removed)"} {
		if !strings.Contains(d, want) {
			t.Errorf("the review's change lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "</task_state>") {
		t.Errorf("a delimiter in the change was not defused:\n%s", d)
	}
	big := map[string][]byte{"api/a.go": []byte(strings.Repeat("line\n", 5000))}
	if d := reviewDiff([]string{"api/a.go"}, nil, big, 1000); len(d) > 1100 {
		t.Errorf("a review's change is %d bytes, past its bound", len(d))
	}
}

// A READER NEVER ASKS THE PERSON: what the swarm's grant covers runs, and
// anything it would have asked is refused at once, with nothing put in the
// swarm's question queue (where it would hold the writers' questions).
//
// Neuter check: send the uncovered call to q.ask, as a writer's approver
// does, and this fails: it reaches the queue, which asks the person.
func TestAReaderNeverAsksThePerson(t *testing.T) {
	asked := &askCounter{}
	q := newSwarmQuestions(nil, asked, &swarmGrant{})
	a := swarmReaderApprover{q: q, reader: "r1"}
	covered := protocol.ToolApprovalRequest{Server: "builtin", Tool: "read_file"}
	covered.Auto = &protocol.AutoVerdict{}
	if d := a.Ask(context.Background(), covered); d.Decision != protocol.ApprovalApprove || !d.SwarmGrant {
		t.Errorf("a read the grant covers: %+v", d)
	}
	outside := covered
	outside.Auto = &protocol.AutoVerdict{Asks: "outside the project"}
	if d := a.Ask(context.Background(), outside); d.Decision != protocol.ApprovalDeny {
		t.Errorf("a read the grant does not cover: %+v, want refused", d)
	}
	if asked.n.Load() != 0 || len(q.waiting()) != 0 {
		t.Errorf("the person was asked %d time(s); %d waiting", asked.n.Load(), len(q.waiting()))
	}
	none := swarmReaderApprover{q: newSwarmQuestions(nil, asked, nil), reader: "r1"} // before the plan is started
	if d := none.Ask(context.Background(), covered); d.Decision != protocol.ApprovalDeny || asked.n.Load() != 0 {
		t.Errorf("a reader's read before any grant: %+v, asked %d", d, asked.n.Load())
	}
}

type askCounter struct{ n atomic.Int64 }

func (c *askCounter) Ask(context.Context, protocol.ToolApprovalRequest) approvalDecision {
	c.n.Add(1)
	return approvalDecision{Decision: protocol.ApprovalApprove}
}
