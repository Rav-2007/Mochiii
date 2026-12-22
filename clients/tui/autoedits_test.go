package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// THE OWNER'S SCREENSHOT: with auto-approve on, "edits: 8 applied" named the
// files and showed none of what went in or came out. Each edit's lines are in
// the chat now, before the summary, drawn as the review card draws them.
//
// Neuter check: drop recordAutoEdit from autoApplyEdits and no line of the
// edit is in the chat.
func TestAutoAppliedEditsShowTheirLines(t *testing.T) {
	root := realTempDir(t)
	writeTempFile(t, root, "foo.go", "package main\n\nfunc old() {}\n")
	m := newTestModelWithRoot(root)
	m = typeText(m, "fix")
	m, _ = pressEnter(m)
	m.autoApprove = true
	next, _ := m.Update(tokenMsg(editBlockText("foo.go", "func old() {}", "func new_() {}")))
	next, _ = next.(chatModel).Update(streamDoneMsg{})
	m = next.(chatModel)

	edit, summary := -1, -1
	for i, tt := range m.turns {
		switch {
		case tt.role == roleAutoEdit:
			edit = i
		case tt.role == roleSystem && strings.Contains(tt.text, "auto-applied: foo.go"):
			summary = i
		}
	}
	if edit < 0 || summary < 0 || edit > summary {
		t.Fatalf("the edit's lines (turn %d) are not in the chat before its summary (turn %d)", edit, summary)
	}
	drawn := ansi.Strip(renderTurnBlock(m.turns[edit], 80))
	for _, want := range []string{"Updated foo.go · 1 line replaced with 1", "- func old() {}", "+ func new_() {}"} {
		if !strings.Contains(drawn, want) {
			t.Errorf("the edit is drawn without %q:\n%s", want, drawn)
		}
	}
	if got := buildHistory(m.turns); len(got) != 2 { // the question and its answer, nothing of this client's own
		t.Errorf("the drawing reached what is sent to the model: %+v", got)
	}
}

// A new file of many lines is drawn up to autoEditRows of them, and says how
// many more there are.
func TestALongAutoEditIsCut(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= autoEditRows+15; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	tt := turn{role: roleAutoEdit, text: fmt.Sprintf(`{"path":"big.txt","search":"","replace":%q,"start":1,"creates":true}`, b.String())}
	drawn := ansi.Strip(renderTurnBlock(tt, 80))
	if !strings.Contains(drawn, fmt.Sprintf("Created big.txt · %d lines", autoEditRows+15)) ||
		!strings.Contains(drawn, fmt.Sprintf("line %d", autoEditRows)) ||
		strings.Contains(drawn, fmt.Sprintf("line %d\n", autoEditRows+1)) ||
		!strings.Contains(drawn, "15 more lines") {
		t.Errorf("a long new file is drawn as:\n%s", drawn)
	}
}

// EACH KIND OF EDIT HAS ITS OWN COLOUR (owner, 2026-12-22): a file made is
// green, a file changed amber, lines only taken out red.
//
// Neuter check: draw all three with one style and the colours are the same.
func TestEachKindOfAutoEditHasItsOwnColour(t *testing.T) {
	for _, c := range []struct {
		json, word string
		ink        lipgloss.Style
	}{
		{`{"path":"a.py","search":"","replace":"x = 1\n","start":1,"creates":true}`, "Created", autoEditCreateStyle},
		{`{"path":"a.py","search":"x = 1\n","replace":"x = 2\n","start":3}`, "Updated", autoEditUpdateStyle},
		{`{"path":"a.py","search":"x = 1\n","replace":"","start":3}`, "Removed", autoEditRemoveStyle},
	} {
		drawn := renderTurnBlock(turn{role: roleAutoEdit, text: c.json}, 80)
		if want := c.ink.Render(autoMarkOn + " " + c.word); !strings.Contains(drawn, want) {
			t.Errorf("%s is not drawn in its colour:\n%q", c.word, drawn)
		}
	}
	if autoEditCreateStyle.GetForeground() == autoEditUpdateStyle.GetForeground() ||
		autoEditUpdateStyle.GetForeground() == autoEditRemoveStyle.GetForeground() ||
		autoEditCreateStyle.GetForeground() == autoEditRemoveStyle.GetForeground() {
		t.Error("two kinds of edit share a colour")
	}
}

// THE WORKING-COPY NOTICE IS NOT IN THE CHAT (owner, 2026-12-22: "remove this
// content"). It stays where /context reads it.
//
// Neuter check: put DegradedWorkingCopy back in handleDegraded's list and the
// notice is a turn of the chat.
func TestTheWorkingCopyNoticeIsNotInTheChat(t *testing.T) {
	m := newTestChatModel(t)
	m.streamCh = make(chan tea.Msg, 1)
	before := len(m.turns)
	detail := "this project is larger than 50000 files or 500 MB, so this turn works without a private working copy"
	next, _ := m.handleDegraded(degradedMsg{items: []protocol.Degradation{{Component: protocol.DegradedWorkingCopy, Detail: detail}}})
	m = next.(chatModel)
	if len(m.turns) != before {
		t.Errorf("the working-copy notice is in the chat: %+v", m.turns[len(m.turns)-1])
	}
	if len(m.lastDegraded) != 1 || m.lastDegraded[0].Component != protocol.DegradedWorkingCopy {
		t.Errorf("the notice is gone from /context too: %+v", m.lastDegraded)
	}
}

// WHAT A TOOL CHANGED OUTSIDE REVIEW IS DRAWN AS AN EDIT IS (owner, 2026-12-22:
// "it must show the content where the agent update, create, delete, alter"):
// a delete's lines in red, a move's two paths, a command's changes with the
// lines that changed -- under the call's line, once it has succeeded.
//
// Neuter check: drop recordFileChanges from noteActivity and no change is in
// the chat.
func TestToolFileChangesAreDrawnUnderTheirCall(t *testing.T) {
	m := newTestModel()
	call := protocol.ToolActivity{CallID: "c1", Server: "builtin", Tool: "run_command", Target: "sed -i ...",
		Changes: []protocol.FileChange{
			{Kind: protocol.FileChanged, Path: "app.js", Start: 12, Before: "let a = 1;\n", After: "let a = 2;\n"},
			{Kind: protocol.FileDeleted, Path: "old.css", Start: 1, Before: "body {\n  color: red;\n}\n"},
			{Kind: protocol.FileCreated, Path: "notes.txt", Start: 1, After: "hi\n"},
		}}
	running := call
	running.Phase = protocol.ToolPhaseRunning
	m.noteActivity(running)
	if n := countRole(m.turns, roleAutoEdit); n != 0 {
		t.Fatalf("changes drawn before the call ended: %d", n)
	}
	done := call
	done.Phase = protocol.ToolPhaseSucceeded
	m.noteActivity(done)
	var drawn []string
	for _, tt := range m.turns {
		if tt.role == roleAutoEdit {
			drawn = append(drawn, ansi.Strip(renderTurnBlock(tt, 80)))
		}
	}
	if len(drawn) != 3 {
		t.Fatalf("%d changes drawn, want 3", len(drawn))
	}
	for i, want := range [][]string{
		{"Updated app.js · 1 line replaced with 1 · by a command", "12 - let a = 1;", "12 + let a = 2;"},
		{"Deleted old.css · 3 lines taken out · by a command", "1 - body {", "3 - }"},
		{"Created notes.txt · 1 line · by a command", "1 + hi"},
	} {
		for _, w := range want {
			if !strings.Contains(drawn[i], w) {
				t.Errorf("change %d is drawn without %q:\n%s", i, w, drawn[i])
			}
		}
	}
	if got := buildHistory(m.turns); len(got) != 0 {
		t.Errorf("the drawing reached what is sent to the model: %+v", got)
	}
}

// A move is its two paths; a folder's delete its note; a deleted line's
// place in the file is its number.
func TestAMoveAndAFolderDeleteAreDrawn(t *testing.T) {
	for _, c := range []struct {
		change protocol.FileChange
		want   string
	}{
		{protocol.FileChange{Kind: protocol.FileMoved, Path: "a.txt", To: "docs/a.txt"}, "Moved a.txt → docs/a.txt"},
		{protocol.FileChange{Kind: protocol.FileDeleted, Path: "assets", Note: "a folder of 4 files"}, "Deleted assets\n  (a folder of 4 files)"},
		{protocol.FileChange{Kind: protocol.FileChanged, Path: "x.go", Start: 7, Before: "// gone\n"}, "Removed x.go · 1 line taken out"},
		{protocol.FileChange{Kind: protocol.FileChanged, Path: "x.go", Start: 7, After: "// new\n"}, "Added x.go · 1 line put in"},
	} {
		raw, _ := json.Marshal(fileChangeEdit(c.change, ""))
		drawn := ansi.Strip(renderTurnBlock(turn{role: roleAutoEdit, text: string(raw)}, 80))
		if !strings.Contains(drawn, c.want) {
			t.Errorf("%+v is drawn as:\n%s", c.change, drawn)
		}
	}
}

func countRole(turns []turn, role turnRole) int {
	n := 0
	for _, t := range turns {
		if t.role == role {
			n++
		}
	}
	return n
}
