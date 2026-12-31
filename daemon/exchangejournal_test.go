package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// AN EXCHANGE CUT OFF KEEPS WHAT IT HAD (exchangejournal.go, exchangesettle.go).

const (
	cutQuestion = "greet the world, my key is AKIAIOSFODNN7EXAMPLE"
	cutEdit     = `{"path":"inside.txt","search":"HELLO","replace":"HELLO WORLD"}`
)

// cutServer is a daemon whose model files one edit, says "Half an answer" and then
// goes on saying " more" until it is stopped; with finish, it ends the answer.
func cutServer(t *testing.T, finish bool) (protocol.Address, *Server) {
	t.Helper()
	first := true
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(lines ...string) {
			for _, l := range lines {
				_, _ = fmt.Fprintf(w, "%s\n\n", l)
			}
			w.(http.Flusher).Flush()
		}
		if first {
			first = false
			send(toolCallSSE("c1", "builtin__propose_edit", cutEdit)...)
			return
		}
		if finish {
			send(textSSE("Whole answer")...)
			return
		}
		send(`data: {"choices":[{"delta":{"content":"Half an answer"}}]}`)
		for r.Context().Err() == nil {
			time.Sleep(20 * time.Millisecond)
			send(`data: {"choices":[{"delta":{"content":" more"}}]}`)
		}
	}))
	t.Cleanup(upstream.Close)
	mem, _ := openTestMemoryStore(t)
	addr, _, srv := agentSocketServerConfigured(t, upstream.URL, taskPolicies(), discardLogger(), "", func(s *Server) { s.memory = mem })
	return addr, srv
}

// askAsWindow sends req as window's terminal and returns the connection.
func askAsWindow(t *testing.T, addr protocol.Address, window string, req protocol.PromptRequest, caps ...string) (*json.Decoder, net.Conn) {
	t.Helper()
	conn, err := protocol.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
	if err := enc.Encode(protocol.HandshakeRequest{ProtocolVersion: protocol.ProtocolVersion, ClientName: nameTUI, WindowID: window,
		Capabilities: append(caps, protocol.CapToolApproval)}); err != nil {
		t.Fatal(err)
	}
	var hs protocol.HandshakeResponse
	if err := dec.Decode(&hs); err != nil || !hs.Ok {
		t.Fatalf("handshake %+v: %v", hs, err)
	}
	req.ProtocolVersion = protocol.ProtocolVersion
	if err := enc.Encode(req); err != nil {
		t.Fatal(err)
	}
	return dec, conn
}

// readUntil reads the answer until its text holds want, or its Done.
func readUntil(t *testing.T, dec *json.Decoder, want string) (string, protocol.TokenResponse) {
	t.Helper()
	text := ""
	for {
		var tok protocol.TokenResponse
		if err := dec.Decode(&tok); err != nil {
			t.Fatalf("after %q: %v", text, err)
		}
		text += tok.Token
		if tok.Done || want != "" && strings.Contains(text, want) {
			return text, tok
		}
	}
}

func windowChat(t *testing.T, srv *Server, window string) []storedTurn {
	t.Helper()
	turns, err := srv.memory.LoadAllTurns(context.Background(), windowScope(srv, window))
	if err != nil {
		t.Fatal(err)
	}
	return turns
}

func windowScope(srv *Server, window string) chatScope {
	return chatScope{Workspace: srv.workspace, Surface: SurfaceTerminal, Window: window}
}

func leftOnDisk(srv *Server, window string) []string {
	var names []string
	entries, _ := os.ReadDir(srv.exchangesDir(window))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") { // one still being written
			names = append(names, e.Name())
		}
	}
	return names
}

func askKept(t *testing.T, srv *Server, window string) protocol.HistoryResponse {
	t.Helper()
	return askHistoryWin(t, srv, window, protocol.HistoryRequest{Action: protocol.HistoryCurrent,
		HistoryRequestExtras: protocol.HistoryRequestExtras{Unreviewed: true}})
}

// restarted is the daemon that starts after srv died: the same project, store and
// state, and none of srv's running exchanges.
func restarted(srv *Server) *Server {
	return &Server{logger: srv.logger, workspace: srv.workspace, memory: srv.memory, cfg: srv.cfg, counters: &counters{}}
}

// THE DAEMON DIES IN THE MIDDLE OF AN ANSWER: the next one puts the question, the
// text so far and the tools used in the chat, once and marked as interrupted, with
// the time it happened; the key in the question is not on the disk; and the edit
// waits for its review, until the terminal says that is over.
//
// Neuter check: drop w.journal.saw (nothing is kept), or the removal in
// keepInterrupted (kept twice).
func TestATurnTheDaemonDiedInIsKept(t *testing.T) {
	addr, srv := cutServer(t, false)
	openTestWindow(t, srv, winA)
	dec, _ := askAsWindow(t, addr, winA, protocol.PromptRequest{Prompt: cutQuestion})
	readUntil(t, dec, "Half an answer")
	waitUntil(t, "the text reached the disk", func() bool {
		data, _ := os.ReadFile(filepath.Join(srv.exchangesDir(winA), exchangeFile(srv, winA)))
		if strings.Contains(string(data), "AKIAIOSFODNN7EXAMPLE") {
			t.Fatal("the key is on the disk")
		}
		return strings.Contains(string(data), "Half an answer")
	})
	if got := windowChat(t, srv, winA); len(got) != 0 {
		t.Fatalf("a running exchange is in the chat already: %+v", got)
	}
	if own := askHistoryWin(t, srv, winA, protocol.HistoryRequest{Action: protocol.HistoryCurrent}); len(own.Turns) != 0 {
		t.Fatalf("a running exchange was settled by its own daemon: %+v", own.Turns)
	}

	next := restarted(srv)
	resp := askKept(t, next, winA)
	if len(resp.Turns) != 2 || !strings.HasPrefix(resp.Turns[0].Content, "greet the world") {
		t.Fatalf("the chat after the restart: %+v", resp.Turns)
	}
	answer := resp.Turns[1].Content
	for _, want := range []string{"Half an answer", "builtin__propose_edit", "was interrupted"} {
		if !strings.Contains(answer, want) {
			t.Errorf("the kept answer has no %q: %q", want, answer)
		}
	}
	if incompleteReasonOf(answer) != protocol.IncompleteInterrupted {
		t.Errorf("the kept answer is not marked as interrupted: %q", answer)
	}
	if len(resp.Unreviewed) != 1 || resp.Unreviewed[0].Replace == "" || resp.Unreviewed[0].FilePath != "inside.txt" {
		t.Fatalf("the edit waiting for review: %+v", resp.Unreviewed)
	}
	if again := askKept(t, next, winA); len(again.Turns) != 2 || len(again.Unreviewed) != 1 {
		t.Errorf("asked again: %d turns and %d edits, want 2 and 1", len(again.Turns), len(again.Unreviewed))
	}
	askHistoryWin(t, next, winA, protocol.HistoryRequest{Action: protocol.HistoryReviewed})
	if after := askKept(t, next, winA); len(after.Unreviewed) != 0 {
		t.Errorf("reviewed, and still offered: %+v", after.Unreviewed)
	}
}

func exchangeFile(srv *Server, window string) string {
	for _, n := range leftOnDisk(srv, window) {
		if n != exchangeEditsFile {
			return n
		}
	}
	return "none"
}

// AN EXCHANGE THAT ENDS LEAVES NO FILE OF ITS OWN, and its edits only until reviewed.
//
// Neuter check: drop j.remove() from done().
func TestAFinishedTurnLeavesOnlyItsEditsUntilReviewed(t *testing.T) {
	addr, srv := cutServer(t, true)
	openTestWindow(t, srv, winA)
	dec, _ := askAsWindow(t, addr, winA, protocol.PromptRequest{Prompt: "greet the world"})
	if _, done := readUntil(t, dec, ""); done.Error != "" || len(done.EditProposals) != 1 {
		t.Fatalf("the exchange ended with %+v", done)
	}
	// Its own file goes just after the last message, which is what readUntil saw.
	waitFor(t, func() bool { left := leftOnDisk(srv, winA); return len(left) == 1 && left[0] == exchangeEditsFile })
	if got := askKept(t, restarted(srv), winA); len(got.Turns) != 2 || len(got.Unreviewed) != 1 {
		t.Errorf("a terminal that died with the review open gets %d turns and %d edits", len(got.Turns), len(got.Unreviewed))
	}
	// Applied, and the terminal died before it said so: not offered a second time.
	if err := os.WriteFile(filepath.Join(srv.workspace, "inside.txt"), []byte("HELLO WORLD"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := askKept(t, srv, winA); len(got.Unreviewed) != 0 {
		t.Errorf("an edit already made was offered again: %+v", got.Unreviewed)
	}
	askHistoryWin(t, srv, winA, protocol.HistoryRequest{Action: protocol.HistoryReviewed})
	if left := leftOnDisk(srv, winA); len(left) != 0 {
		t.Errorf("left on disk after the review: %v", left)
	}
}

// THE TERMINAL DIES AND THE DAEMON DOES NOT: the exchange is interrupted, not stopped
// by its user, and its edits wait. A user's own esc, with the window still open, is
// their stop, and keeps no edits, as before.
//
// Neuter check: make cutOff return false.
func TestATerminalThatDiedDidNotStopItsTurn(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		die          bool
		edits        int
	}{{"killed", protocol.IncompleteInterrupted, true, 1}, {"esc", protocol.IncompleteUserCancelled, false, 0}} {
		t.Run(c.name, func(t *testing.T) {
			addr, srv := cutServer(t, false)
			window := openTestWindow(t, srv, winA)
			dec, conn := askAsWindow(t, addr, winA, protocol.PromptRequest{Prompt: "greet the world"})
			readUntil(t, dec, "Half an answer")
			_ = conn.Close()
			if c.die {
				window.Release()
			}
			waitUntil(t, "the stopped exchange was saved", func() bool { return len(windowChat(t, srv, winA)) == 2 })
			if got := incompleteReasonOf(windowChat(t, srv, winA)[1].Content); got != c.reason {
				t.Errorf("marked %q, want %q", got, c.reason)
			}
			waitUntil(t, "its file went", func() bool { return exchangeFile(srv, winA) == "none" })
			if got := askKept(t, srv, winA); len(got.Unreviewed) != c.edits {
				t.Errorf("%d edit(s) wait for review, want %d", len(got.Unreviewed), c.edits)
			}
		})
	}
}

// THE SESSION IS BROUGHT BACK BEFORE THE DAEMON NOTICED: its exchange is stopped, not
// left running for nobody, and the first question of a window -- with no finished
// exchange in its chat -- is still a session to offer.
//
// Neuter check: drop endForResume from cutOffSession (nothing is offered).
func TestATurnStillRunningForADeadTerminalIsStopped(t *testing.T) {
	addr, srv := cutServer(t, false)
	window := openTestWindow(t, srv, winA)
	dec, conn := askAsWindow(t, addr, winA, protocol.PromptRequest{Prompt: "greet the world"})
	readUntil(t, dec, "Half an answer")
	window.Release()
	go func() { // the peer that never hangs up: the daemon's writes go on succeeding
		buf := make([]byte, 4096)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	o := srv.cutOffSession(context.Background(), time.Now())
	if o == nil || o.Questions != 1 || o.Last != "greet the world" || !o.Unfinished || o.Unreviewed != 1 {
		t.Fatalf("offered %+v", o)
	}
	if len(srv.exchanges.byID) != 0 {
		t.Error("the exchange is still running")
	}
}

// A CLEAN STOP OF THE DAEMON IS NOT THE USER'S STOP EITHER.
//
// Neuter check: drop the shutdownContext test from done().
func TestADaemonToldToStopLeavesItsTurnForTheNext(t *testing.T) {
	_, srv := cutServer(t, false)
	stop, cancel := context.WithCancel(context.Background())
	srv2 := restarted(srv)
	srv2.shutdownCtx = stop
	ctx := withWindow(withSurface(context.Background(), SurfaceTerminal), winA)
	j := journalFrom(srv2.withExchangeJournal(ctx, protocol.PromptRequest{Prompt: "greet the world"}))
	j.saw(protocol.TokenResponse{Token: "Half an answer"})
	cancel()
	j.done()
	if got := askKept(t, restarted(srv), winA); len(got.Turns) != 2 || !strings.Contains(got.Turns[1].Content, "Half an answer") {
		t.Errorf("after a clean stop the chat holds %+v", got.Turns)
	}
}

// ONLY AN INTERACTIVE TERMINAL'S TURN, and no edits of a plan.
func TestWhatIsNotKept(t *testing.T) {
	_, srv := cutServer(t, false)
	terminal := withWindow(withSurface(context.Background(), SurfaceTerminal), winA)
	flags := func(caps ...string) context.Context {
		return withConnFlags(terminal, protocol.HandshakeRequest{Capabilities: caps})
	}
	for name, ctx := range map[string]context.Context{
		"unattended": flags(protocol.CapUnattended), "store nothing": flags(protocol.CapNoPersist),
		"no window": withSurface(context.Background(), SurfaceTerminal),
		"editor":    withWindow(withSurface(context.Background(), SurfaceVSCode), winA),
	} {
		if j := journalFrom(srv.withExchangeJournal(ctx, protocol.PromptRequest{Prompt: "q"})); j != nil {
			t.Errorf("%s: kept", name)
		}
	}
	block := "path: inside.txt\n<<<<<<< SEARCH\nHELLO\n=======\nBYE\n>>>>>>> REPLACE\n"
	for mode, want := range map[string]int{"": 1, modePlan: 0, modeFix: 0} {
		srv := restarted(srv)
		j := journalFrom(srv.withExchangeJournal(terminal, protocol.PromptRequest{Prompt: "q " + mode, Mode: mode}))
		j.watch(&proposalSink{}, protocol.PromptRequest{Mode: mode})
		if (j.sink != nil) != (want == 1) {
			t.Errorf("mode %q: its edits are watched: %v", mode, j.sink != nil)
		}
		j.saw(protocol.TokenResponse{Token: block, ToolActivity: &protocol.ToolActivity{}})
		next := restarted(srv)
		if got := askKept(t, next, winA); len(got.Unreviewed) != want {
			t.Errorf("mode %q: %d edit(s) from the text wait for review, want %d", mode, len(got.Unreviewed), want)
		}
		askHistoryWin(t, next, winA, protocol.HistoryRequest{Action: protocol.HistoryReviewed})
	}
}

// SAVED, AND THE DAEMON DIED BEFORE THE FILE WENT: not added a second time.
//
// Neuter check: drop the comparison with the newest exchange from keepInterrupted.
func TestATurnAlreadySavedIsNotAddedTwice(t *testing.T) {
	_, srv := cutServer(t, false)
	ctx := srv.withExchangeJournal(withWindow(withSurface(context.Background(), SurfaceTerminal), winA), protocol.PromptRequest{Prompt: cutQuestion})
	srv.persistTurn(windowScope(srv, winA), cutQuestion, "the answer", nil)
	if journalFrom(ctx) == nil || exchangeFile(srv, winA) == "none" {
		t.Fatal("no exchange is kept")
	}
	if got := askKept(t, restarted(srv), winA); len(got.Turns) != 2 || got.Turns[1].Content != "the answer" {
		t.Errorf("the chat holds %+v", got.Turns)
	}
	// Asked again, word for word, it is another exchange.
	time.Sleep(time.Millisecond)
	srv.withExchangeJournal(withWindow(withSurface(context.Background(), SurfaceTerminal), winA), protocol.PromptRequest{Prompt: cutQuestion})
	if got := askKept(t, restarted(srv), winA); len(got.Turns) != 4 {
		t.Errorf("the same question asked again and cut off: %d turns, want 4", len(got.Turns))
	}
}

// A CHAT THAT IS CLEARED TAKES WHAT ITS TURNS LEFT WITH IT, and the sweep takes what
// a long-gone window left.
func TestWhatATurnLeftGoesWithItsChat(t *testing.T) {
	_, srv := cutServer(t, false)
	leave := func(window string) {
		srv.withExchangeJournal(withWindow(withSurface(context.Background(), SurfaceTerminal), window), protocol.PromptRequest{Prompt: "q"})
	}
	leave(winA)
	next := restarted(srv)
	next.resetPersistedHistory(windowScope(srv, winA))
	if left := leftOnDisk(srv, winA); len(left) != 0 {
		t.Errorf("a cleared chat left %v", left)
	}
	leave(winB)
	leave(winC)
	old := time.Now().Add(-idleWindowTTL - time.Hour)
	if err := os.Chtimes(srv.exchangesDir(winB), old, old); err != nil {
		t.Fatal(err)
	}
	next.sweepIdleWindows(time.Now(), idleWindowTTL)
	if len(leftOnDisk(srv, winB)) != 0 || len(leftOnDisk(srv, winC)) != 1 {
		t.Errorf("after the sweep: %v and %v", leftOnDisk(srv, winB), leftOnDisk(srv, winC))
	}
}

// A MODEL THAT SAYS SOMETHING AND THEN GOES QUIET: what it said is saved all the
// same, though no later message comes to save it.
//
// Neuter check: drop the timer from saw.
func TestTheLastWordsBeforeASilenceAreKept(t *testing.T) {
	_, srv := cutServer(t, false)
	ctx := srv.withExchangeJournal(withWindow(withSurface(context.Background(), SurfaceTerminal), winA), protocol.PromptRequest{Prompt: "q"})
	journalFrom(ctx).saw(protocol.TokenResponse{Token: "the last words"})
	waitUntil(t, "the text to reach the disk", func() bool {
		data, _ := os.ReadFile(filepath.Join(srv.exchangesDir(winA), exchangeFile(srv, winA)))
		return strings.Contains(string(data), "the last words")
	})
}

// A FILE TOO LARGE TO REVIEW IS NAMED, NOT READ: the copy is looked through
// during the exchange, and a command can write a file of any size in it.
func TestAFileTooLargeToReviewIsNotRead(t *testing.T) {
	real := t.TempDir()
	for _, name := range []string{"data.txt", "small.txt"} {
		if err := os.WriteFile(filepath.Join(real, name), []byte("one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st := newBase(t, real)
	// Not "two": the same length within one tick of Windows' clock is no change
	// that netChanges can see.
	if err := os.WriteFile(filepath.Join(st.root, "small.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"data.txt", "new.txt"} { // changed by a command; made by an edit tool
		if err := os.WriteFile(filepath.Join(st.root, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(filepath.Join(st.root, name), stageMaxOfferBytes+1); err != nil {
			t.Fatal(err)
		}
	}
	st.touched["new.txt"] = true
	blocks, notOffered := st.netChanges()
	if len(blocks) != 1 || blocks[0].FilePath != "small.txt" {
		t.Errorf("offered %d block(s), want small.txt's alone", len(blocks))
	}
	want := "data.txt: larger than 32 MB, not offered|new.txt: larger than 32 MB, not offered"
	if got := strings.Join(notOffered, "|"); got != want {
		t.Errorf("not offered: %q, want %q", got, want)
	}
}

// The end of an exchange releases its context, kept or not: what still waits on it
// must not outlive the answer.
//
// Neuter check: drop w.turnWriter.done() from exchangeWriter.done.
func TestAnExchangesEndReleasesItsContext(t *testing.T) {
	ctx, w := newExchangeWriter(context.Background(), json.NewEncoder(io.Discard))
	if err := w.write(protocol.TokenResponse{Token: "hi"}); err != nil || ctx.Err() != nil {
		t.Fatalf("before the end: write %v, context %v", err, ctx.Err())
	}
	w.done()
	if ctx.Err() == nil {
		t.Error("the context is still live after done")
	}
}
