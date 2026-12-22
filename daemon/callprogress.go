package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"mochiii/protocol"
)

// A TOOL CALL BEING WRITTEN IS SAID AS IT IS WRITTEN (owner, 2026-12-22, a
// "create a website" question in the terminal: "it isn't even showing
// anything, what it is doing, just showing thinking").
//
// A model that writes a file writes it as the arguments of one tool call,
// streamed a few characters at a time for as long as the file takes -- a login
// page can take minutes. None of it reaches the person until the call is whole,
// so for those minutes the terminal said "Preparing the response" and nothing
// more. Now, while the arguments come in, the turn is told at most once a
// second which file is being written and how much of it there is so far.
//
// A MOMENT, NOT AN EVENT, like protocol.ToolWaiting: the terminal shows the
// latest one where "preparing" is and keeps none of them. Only the terminal is
// told -- another client would draw every one as a step of its own.

// callProgressKey carries a turn's way of saying it.
type callProgressKey struct{}

// callProgressEvery is the least time between two reports of one stream, and
// callProgressFrom the size of arguments worth reporting: a short call is
// whole before anyone could read the line.
const (
	callProgressEvery = time.Second
	callProgressFrom  = 1 << 10
)

// withCallProgress returns ctx carrying say, when the turn's client is the
// terminal; ctx unchanged otherwise.
func withCallProgress(ctx context.Context, say func(protocol.ToolActivity)) context.Context {
	if say == nil || !mcpPlacesFor(ctx).terminal {
		return ctx
	}
	return context.WithValue(ctx, callProgressKey{}, say)
}

// callProgress reports one stream's tool calls as they are written.
type callProgress struct {
	say  func(protocol.ToolActivity)
	last time.Time
}

// newCallProgress is the reporter for a stream under ctx: one that says nothing
// when ctx carries no way of saying it.
func newCallProgress(ctx context.Context) *callProgress {
	say, _ := ctx.Value(callProgressKey{}).(func(protocol.ToolActivity))
	return &callProgress{say: say}
}

// ingest feeds chunk to a, then says how far the newest call has come, if it
// is time to.
func (p *callProgress) ingest(a *toolCallAccumulator, chunk chatCompletionChunk) {
	a.ingest(chunk)
	if p.say == nil || len(a.order) == 0 || time.Since(p.last) < callProgressEvery {
		return
	}
	call := a.calls[a.order[len(a.order)-1]]
	if call == nil || !call.sawName || call.args.Len() < callProgressFrom {
		return
	}
	p.last = time.Now()
	p.say(protocol.ToolActivity{Phase: protocol.ToolPhaseStep, Tool: protocol.ToolWriting,
		Detail: callProgressText(call.name, call.args.String())})
}

// argPath is the "path" of a call's arguments, read from their start before
// they are whole: the first string value under that key.
var argPath = regexp.MustCompile(`"path"\s*:\s*"((?:[^"\\]|\\.){1,300})"`)

// callProgressText is what is said of a call so far: the file it writes, when
// its arguments have named one yet, and their size.
func callProgressText(name, args string) string {
	size := fmt.Sprintf("%.1f KB", float64(len(args))/1024)
	if m := argPath.FindStringSubmatch(args); m != nil {
		if path := strings.TrimSpace(strings.ReplaceAll(m[1], `\/`, `/`)); path != "" {
			return "writing " + path + " · " + size
		}
	}
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = name[i+2:]
	}
	return "preparing " + name + " · " + size
}
