package main

import (
	"strings"
	"testing"

	"mochiii/protocol"
)

// turnText is what a turn in s's project tells the model about where its
// edits go: the system message, the reach section and the two search tools.
func turnText(t *testing.T, s *Server) (*proposalSink, string) {
	t.Helper()
	in := []chatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "go"}}
	sink, msgs := s.newTurnSink("auto", nil, in)
	t.Cleanup(sink.discard)
	all := func(string) bool { return true }
	text := msgs[0].Content + "\n" + machineReach(all, "auto", nil, sink.promisesCopy()) + "\n" +
		s.grepTool(sink).Tool.Description + "\n" + s.findFilesTool(sink).Tool.Description
	return sink, text
}

// THE TURN IS TOLD THE TRUTH (stage.go): a project too large to copy is found
// before the model is told anything, and nothing it is told claims a copy.
// Found 2026-12-22: a model in a Windows home folder told its user "all
// proposed edits are staged in this working copy" while auto-approve wrote
// them to the real files.
func TestATooLargeProjectIsNeverToldItHasAWorkingCopy(t *testing.T) {
	s, _ := stageProject(t, map[string]string{"a.txt": "one\n", "b.txt": "two\n"})
	prev := stageMaxFiles
	stageMaxFiles = 1
	t.Cleanup(func() { stageMaxFiles = prev })

	sink, text := turnText(t, s)
	if sink.promisesCopy() {
		t.Error("a project too large to copy still has a working copy source")
	}
	for _, claim := range []string{"WORKING COPY. propose_edit", "runs in this turn's working copy",
		"searches your working copy", "untouched until"} {
		if strings.Contains(text, claim) {
			t.Errorf("a turn with no working copy is told %q", claim)
		}
	}
	for _, want := range []string{"THIS TURN HAS NO WORKING COPY", "it holds more than 1 files",
		"REAL files", "Never tell the user your changes are staged", "runs in the user's real project"} {
		if !strings.Contains(text, want) {
			t.Errorf("a turn with no working copy is not told %q:\n%s", want, text)
		}
	}
	// The edit falls back to a proposal, and the user is told which limit.
	if out, isErr := propose(t, s, sink, "a.txt", "one", "ONE"); isErr {
		t.Fatalf("the edit was refused: %s", out)
	}
	blocks, info, degraded := sink.finish()
	if info != nil || len(blocks) != 1 {
		t.Errorf("fallback: blocks=%+v info=%+v", blocks, info)
	}
	if len(degraded) != 1 || degraded[0].Component != protocol.DegradedWorkingCopy ||
		!strings.Contains(degraded[0].Detail, "holds more than 1 files") ||
		!strings.Contains(degraded[0].Detail, "go to your real files when you accept them") {
		t.Errorf("the user was not told which limit: %+v", degraded)
	}
}

// And a project that fits is told exactly what it was before.
func TestAProjectThatFitsIsStillToldItsWorkingCopy(t *testing.T) {
	s, _ := stageProject(t, map[string]string{"a.txt": "one\n"})
	sink, text := turnText(t, s)
	if !sink.promisesCopy() {
		t.Fatal("an ordinary project has no working copy source")
	}
	for _, want := range []string{"YOUR EDITS TAKE EFFECT IN A WORKING COPY", "runs in this turn's working copy",
		"It searches your working copy, so it sees your own edits.", "it searches your working copy, so it sees files you created."} {
		if !strings.Contains(text, want) {
			t.Errorf("a turn with a working copy is not told %q", want)
		}
	}
	if strings.Contains(text, "NO WORKING COPY") {
		t.Error("a turn with a working copy is told it has none")
	}
	if _, _, degraded := sink.finish(); len(degraded) != 0 {
		t.Errorf("a project that fits reported %+v", degraded)
	}
}

// Started in the home folder, the user is told that is what was counted, and
// where to start instead; the bytes limit is named as the bytes limit.
func TestTheSizeMessageSaysWhatWasCounted(t *testing.T) {
	s, dir := stageProject(t, map[string]string{"a.txt": "one\n", "b.txt": "two\n"})
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	prev := stageMaxFiles
	stageMaxFiles = 1
	t.Cleanup(func() { stageMaxFiles = prev })

	sink, text := turnText(t, s)
	if !strings.Contains(text, "HOME FOLDER") || !strings.Contains(text, "start Mochiii in that project's folder") {
		t.Errorf("the model is not told the project is the home folder:\n%s", text)
	}
	_, _, degraded := sink.finish()
	if len(degraded) != 1 || !strings.Contains(degraded[0].Detail, "your home folder") ||
		!strings.Contains(degraded[0].Detail, "Start Mochiii in your project's own folder") {
		t.Errorf("the user is not told the home folder was counted: %+v", degraded)
	}

	bytes := stageSizeError{root: dir}
	if got := bytes.crossed(); got != "its files add up to more than 500 MB" {
		t.Errorf("the bytes limit reads %q", got)
	}
}

// The walk that measures leaves out what the copy leaves out: a large
// gitignored or dependency folder does not make a small project "too large".
func TestMeasuringLeavesOutWhatTheCopyLeavesOut(t *testing.T) {
	_, dir := stageProject(t, map[string]string{
		"a.txt": "one\n", ".gitignore": "build/\n",
		"build/x1": "x", "build/x2": "x", "node_modules/m/i.js": "x", "node_modules/m/j.js": "x",
		".git/HEAD": "ref", ".git/config": "x",
	})
	prev := stageMaxFiles
	stageMaxFiles = 2 // a.txt and .gitignore
	t.Cleanup(func() { stageMaxFiles = prev })
	if err := walkForCopySize(dir); err != nil {
		t.Errorf("left-out folders were counted: %v", err)
	}
	stageMaxFiles = 1
	if err := walkForCopySize(dir); err == nil {
		t.Error("two files passed a limit of one")
	}
}
