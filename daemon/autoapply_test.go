package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mochiii/protocol"
)

func proposeCtx(t *testing.T, ctx context.Context, s *Server, sink *proposalSink, path, search, replace string) (string, []protocol.FileChange) {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"path": path, "search": search, "replace": replace})
	res, err := s.builtinProposeEdit(ctx, args, sink)
	if err != nil || res.IsError {
		t.Fatalf("propose_edit: %v %s", err, res.Content)
	}
	return res.Content, res.Changes
}

// AN EDIT AUTO-APPROVE ANSWERED IS WRITTEN AT ONCE (autoapply.go), on a turn
// with no working copy: the file has it before the turn goes on, the user sees
// its lines, /undo finds its backup -- and the same edit approved by a person,
// or in a /spec draft, is still a proposal.
func TestAnEditAutoApproveAnsweredIsWrittenAtOnce(t *testing.T) {
	s, real := stageProject(t, map[string]string{"src/App.js": "const title = 'old';\n"})
	sink := &proposalSink{} // no working copy
	auto := withAutoApproved(context.Background())

	out, changes := proposeCtx(t, auto, s, sink, "src/App.js", "'old'", "'new'")
	if got := fileText(t, filepath.Join(real, "src", "App.js")); !strings.Contains(got, "'new'") {
		t.Fatalf("the edit was not written: %q (%s)", got, out)
	}
	if !strings.Contains(out, "REAL files") || !strings.Contains(out, "do not tell the user it is waiting") {
		t.Errorf("the model was not told it was written: %s", out)
	}
	if len(changes) != 1 || changes[0].Kind != protocol.FileChanged || !strings.Contains(changes[0].After, "'new'") {
		t.Errorf("the user's screen gets no lines: %+v", changes)
	}
	if len(sink.blocks) != 0 {
		t.Errorf("the written edit is also waiting for review: %+v", sink.blocks)
	}
	rec, err := os.ReadFile(filepath.Join(sink.autoBackup, outsideRecordName))
	if err != nil || !strings.Contains(string(rec), "auto-approve") {
		t.Errorf("no record /undo finds the backup by: %v %s", err, rec)
	}
	if before, err := os.ReadFile(filepath.Join(sink.autoBackup, "before", "src", "App.js")); err != nil || !strings.Contains(string(before), "'old'") {
		t.Errorf("the backup does not hold the file as it was: %v %q", err, before)
	}

	// A new file, the same way.
	if _, changes := proposeCtx(t, auto, s, sink, "src/new.js", "", "export {};\n"); len(changes) != 1 || changes[0].Kind != protocol.FileCreated {
		t.Errorf("a created file is not shown as created: %+v", changes)
	}
	if _, err := os.Stat(filepath.Join(real, "src", "new.js")); err != nil {
		t.Errorf("the new file was not written: %v", err)
	}

	// A person's yes, and a /spec draft, file proposals as before.
	if out, _ := proposeCtx(t, context.Background(), s, sink, "src/App.js", "'new'", "'person'"); !strings.Contains(out, "Proposed") {
		t.Errorf("an edit a person approved was not a proposal: %s", out)
	}
	draft := &proposalSink{docMode: modeSpec}
	args, _ := json.Marshal(map[string]string{"path": "specs/a.md", "search": "", "replace": "# a\n"})
	if res, _ := s.builtinProposeEdit(auto, args, draft); res.IsError || len(draft.blocks) != 1 {
		t.Errorf("a /spec draft was written at once: %s", res.Content)
	}
	if got := fileText(t, filepath.Join(real, "src", "App.js")); strings.Contains(got, "'person'") {
		t.Errorf("a proposal was written: %q", got)
	}
}

// With a working copy the edit goes to the copy, auto-approve or not.
func TestAnAutoApprovedEditStillGoesToTheWorkingCopy(t *testing.T) {
	s, real := stageProject(t, map[string]string{"a.txt": "one\n"})
	sink := stagedSink(t, s)
	out, _ := proposeCtx(t, withAutoApproved(context.Background()), s, sink, "a.txt", "one", "ONE")
	if !strings.Contains(out, "working copy") || fileText(t, filepath.Join(real, "a.txt")) != "one\n" {
		t.Errorf("an auto-approved edit skipped the working copy: %s", out)
	}
}

// autoApprover answers every question as the client's auto-approve does.
type autoApprover struct{ auto bool }

func (a autoApprover) Ask(context.Context, protocol.ToolApprovalRequest) approvalDecision {
	return approvalDecision{Decision: protocol.ApprovalApprove, Auto: a.auto}
}

// THE LOOP MARKS THE CALL: a propose_edit auto-approve answered reaches the
// tool as such, and the file is written in the turn; a person's yes to the
// same call files a proposal.
//
// Neuter check: drop the withAutoApproved line in dispatchToolCall.
func TestTheLoopWritesAnEditAutoApproveAnswered(t *testing.T) {
	for _, auto := range []bool{true, false} {
		base, _, _ := agentUpstream(t,
			toolCallSSE("c1", "propose_edit", `{"path":"a.txt","search":"old","replace":"new"}`),
			textSSE("done"),
		)
		s := loopServer(t, base, allowReads())
		if err := os.WriteFile(filepath.Join(s.workspace, "a.txt"), []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, activity, err := runLoopWith(t, s, autoApprover{auto: auto})
		if err != nil {
			t.Fatalf("runAgentLoop: %v", err)
		}
		got := fileText(t, filepath.Join(s.workspace, "a.txt"))
		if written := got == "new\n"; written != auto {
			t.Errorf("auto=%t: the file reads %q after the turn", auto, got)
		}
		shown := false
		for _, a := range activity {
			shown = shown || len(a.Changes) > 0
		}
		if shown != auto {
			t.Errorf("auto=%t: the user's screen got the edit's lines: %t", auto, shown)
		}
	}
}
