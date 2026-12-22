package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"mochiii/protocol"
)

// writtenCallSSE is one tool call whose arguments arrive in small pieces, as a
// model writing a file sends them.
func writtenCallSSE(id, name, args string) []string {
	var out []string
	for i := 0; i < len(args); i += 100 {
		piece, _ := json.Marshal(args[i:min(i+100, len(args))])
		head := ""
		if i == 0 {
			head = fmt.Sprintf(`"id":%q,"type":"function",`, id)
		}
		fn := fmt.Sprintf(`"arguments":%s`, piece)
		if i == 0 {
			fn = fmt.Sprintf(`"name":%q,`, name) + fn
		}
		out = append(out, fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,%s"function":{%s}}]}}]}`, head, fn))
	}
	return append(out, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`, `data: [DONE]`)
}

// runWritingLoop drives one turn whose model writes a login page, from a
// client named client, and returns what the turn said.
func runWritingLoop(t *testing.T, client string) []protocol.ToolActivity {
	t.Helper()
	page := "<html>" + strings.Repeat("<p>login</p>", 400) + "</html>"
	args, _ := json.Marshal(map[string]string{"path": "site/login.html", "search": "", "replace": page})
	base, _, _ := agentUpstream(t, writtenCallSSE("c1", "builtin__propose_edit", string(args)), textSSE("done"))
	s := loopServer(t, base, MCPConfig{Enabled: true})
	registry, _ := s.buildRegistry(context.Background(), s.logger, &proposalSink{}, "")
	t.Cleanup(func() { _ = registry.Close() })
	ctx := withClientName(context.Background(), protocol.HandshakeRequest{ClientName: client})
	var said []protocol.ToolActivity
	if _, err := s.runAgentLoop(ctx, time.Now(), registry, "m", "auto",
		[]chatMessage{{Role: "system", Content: "SYSTEM"}, {Role: "user", Content: "make a login page"}}, providerRouting{}, nil,
		func(string) error { return nil }, func(a protocol.ToolActivity) { said = append(said, a) },
		nil, nil, func(protocol.Degradation) {}, nil, nil); err != nil {
		t.Fatalf("runAgentLoop: %v", err)
	}
	return said
}

// THE OWNER'S "IT ISN'T EVEN SHOWING ANYTHING" (2026-12-22): a file the model
// writes is the arguments of one call, and nothing of it was said until it was
// whole. Now the terminal is told which file, and how much so far.
//
// Neuter check: drop withCallProgress from the agent loop's model call and
// nothing is said while the call is written.
func TestACallBeingWrittenIsSaidToTheTerminal(t *testing.T) {
	said := runWritingLoop(t, terminalClientName)
	for _, a := range said {
		if a.Phase == protocol.ToolPhaseStep && a.Tool == protocol.ToolWriting {
			if !strings.HasPrefix(a.Detail, "writing site/login.html · ") || !strings.HasSuffix(a.Detail, " KB") {
				t.Errorf("the call being written is said as %q", a.Detail)
			}
			return
		}
	}
	t.Fatalf("nothing was said while the page was written: %+v", said)
}

// Another client is not told: it would draw each word as a step of its own.
//
// Neuter check: drop the terminal check in withCallProgress and it is told.
func TestACallBeingWrittenIsNotSaidToAnotherClient(t *testing.T) {
	for _, a := range runWritingLoop(t, "mochiii-vscode") {
		if a.Tool == protocol.ToolWriting {
			t.Fatalf("a client other than the terminal was told: %+v", a)
		}
	}
}

// A short call is whole before the line could be read, and a report comes at
// most once a second.
func TestCallProgressIsForLongCallsAndAtMostOnceASecond(t *testing.T) {
	var said []string
	p := &callProgress{say: func(a protocol.ToolActivity) { said = append(said, a.Detail) }}
	a := newToolCallAccumulator()
	chunk := func(args string, first bool) chatCompletionChunk {
		var c chatCompletionChunk
		frag := fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":%q}}]}}]}`, args)
		if first {
			frag = fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"builtin__propose_edit","arguments":%q}}]}}]}`, args)
		}
		if err := json.Unmarshal([]byte(frag), &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	p.ingest(a, chunk(`{"path":"a.py","replace":"`, true))
	if len(said) != 0 {
		t.Fatalf("a short call was reported: %v", said)
	}
	p.ingest(a, chunk(strings.Repeat("x", 2000), false))
	p.ingest(a, chunk(strings.Repeat("y", 2000), false))
	if len(said) != 1 || !strings.HasPrefix(said[0], "writing a.py · ") {
		t.Fatalf("two pieces within a second were reported as %v", said)
	}
	p.last = time.Now().Add(-2 * callProgressEvery)
	p.ingest(a, chunk("z", false))
	if len(said) != 2 {
		t.Fatalf("a piece a second later was not reported: %v", said)
	}
}

func TestCallProgressText(t *testing.T) {
	for _, c := range []struct{ name, args, want string }{
		{"builtin__propose_edit", `{"path":"web/login.html","search":"","replace":"<ht`, "writing web/login.html · "},
		{"builtin__propose_edit", `{"path": "a\/b.css" , "replace":"`, "writing a/b.css · "},
		{"builtin__propose_edit", `{"search":"x","replace":"<ht`, "preparing propose_edit · "},
		{"run_command", `{"command":"echo`, "preparing run_command · "},
	} {
		if got := callProgressText(c.name, c.args); !strings.HasPrefix(got, c.want) {
			t.Errorf("callProgressText(%q, %q) = %q, want it to start %q", c.name, c.args, got, c.want)
		}
	}
}
