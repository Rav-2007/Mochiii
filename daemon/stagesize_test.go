package main

import (
	"strings"
	"testing"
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

// THE TURN IS TOLD THE TRUTH (stage.go): a project too large to copy whole is
// found before the model is told anything, and nothing it is told claims the
// whole project is copied. Found 2026-12-22: a model in a Windows home folder
// told its user "all proposed edits are staged in this working copy" while
// auto-approve wrote them to the real files. Since then such a turn copies the
// projects it works on (stagescope.go), and is told exactly that.
func TestATooLargeProjectIsNeverToldItHasAWorkingCopy(t *testing.T) {
	s, _ := stageProject(t, map[string]string{"a.txt": "one\n", "b.txt": "two\n"})
	prev := stageMaxFiles
	stageMaxFiles = 1
	t.Cleanup(func() { stageMaxFiles = prev })

	sink, text := turnText(t, s)
	if sink.promisesCopy() {
		t.Error("a project too large to copy whole is promised a copy of all of it")
	}
	for _, claim := range []string{"WORKING COPY. propose_edit", "searches your working copy", "NO WORKING COPY"} {
		if strings.Contains(text, claim) {
			t.Errorf("a turn copying only the projects it works on is told %q", claim)
		}
	}
	for _, want := range []string{"WORKING COPY OF THE PROJECT YOU WORK ON", "it holds more than 1 files",
		"that project folder alone is copied", "outside the copied projects see the real files"} {
		if !strings.Contains(text, want) {
			t.Errorf("a turn copying only the projects it works on is not told %q:\n%s", want, text)
		}
	}
	// a.txt is in no project, so it is copied alone, and the review offers it.
	if out, isErr := propose(t, s, sink, "a.txt", "one", "ONE"); isErr || !strings.Contains(out, "working copy") {
		t.Fatalf("the edit did not land in the copy: %s", out)
	}
	blocks, info, degraded := sink.finish()
	if info == nil || len(blocks) != 1 || len(degraded) != 0 {
		t.Errorf("blocks=%+v info=%+v degraded=%+v", blocks, info, degraded)
	}
}

// A whole copy that could not be made after all -- the project grew past the
// limits between the measure and the copy -- is still told it has none.
func TestATurnWhoseCopyFailedIsToldItHasNone(t *testing.T) {
	note := turnCopyNote(&proposalSink{stageErr: stageSizeError{root: t.TempDir(), byFiles: true}})
	for _, want := range []string{"THIS TURN HAS NO WORKING COPY", "REAL files", "Never tell the user your changes are staged"} {
		if !strings.Contains(note, want) {
			t.Errorf("not told %q: %s", want, note)
		}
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
	if !strings.Contains(text, "HOME FOLDER") || !strings.Contains(text, "that project folder alone is copied") {
		t.Errorf("the model is not told the project is the home folder:\n%s", text)
	}
	if _, _, degraded := sink.finish(); len(degraded) != 0 {
		t.Errorf("a turn copying the projects it works on told the user something was given up: %+v", degraded)
	}
	// What the user reads if a whole copy fails after all.
	if detail := stageSizeDetail(stageSizeError{root: dir, byFiles: true}); !strings.Contains(detail, "your home folder") ||
		!strings.Contains(detail, "Start Mochiii in your project's own folder") {
		t.Errorf("the user is not told the home folder was counted: %s", detail)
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
