package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mochiii/protocol"
)

// WHAT A TOOL CHANGED OUTSIDE REVIEW COMES WITH ITS LINES (filechanges.go).

// A delete says what it took out, read before the file went.
//
// Neuter check: drop `Changes: []protocol.FileChange{gone}` from builtinDelete
// and there is no change to show.
func TestADeleteSaysTheLinesItTookOut(t *testing.T) {
	_, project := homeAndProject(t)
	s := &Server{cfg: &Config{}, workspace: project, logger: quietLogger()}
	_ = os.WriteFile(filepath.Join(project, "old.css"), []byte("body {\n  color: red;\n}\n"), 0o644)

	res := fileOp(t, s, nil, deleteToolName, map[string]string{"path": "old.css"})
	if res.IsError || len(res.Changes) != 1 {
		t.Fatalf("delete: %+v", res)
	}
	c := res.Changes[0]
	if c.Kind != protocol.FileDeleted || c.Path != "old.css" || c.Start != 1 || c.Before != "body {\n  color: red;\n}\n" {
		t.Errorf("the delete's change: %+v", c)
	}

	_ = os.MkdirAll(filepath.Join(project, "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(project, "assets", "a.txt"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(project, "assets", "b.txt"), []byte("b"), 0o644)
	res = fileOp(t, s, nil, deleteToolName, map[string]string{"path": "assets"})
	if len(res.Changes) != 1 || res.Changes[0].Note != "a folder of 2 files" || res.Changes[0].Before != "" {
		t.Errorf("a folder's delete: %+v", res.Changes)
	}
}

// A move names both paths; a restore says what came back.
func TestAMoveAndARestoreSayWhatChanged(t *testing.T) {
	_, project := homeAndProject(t)
	s := &Server{cfg: &Config{}, workspace: project, logger: quietLogger()}
	_ = os.WriteFile(filepath.Join(project, "a.txt"), []byte("one\n"), 0o644)

	res := fileOp(t, s, nil, moveToolName, map[string]string{"from": "a.txt", "to": "b.txt"})
	if len(res.Changes) != 1 || res.Changes[0] != (protocol.FileChange{Kind: protocol.FileMoved, Path: "a.txt", To: "b.txt"}) {
		t.Errorf("the move's change: %+v", res.Changes)
	}
	del := fileOp(t, s, nil, deleteToolName, map[string]string{"path": "b.txt"})
	back := fileOp(t, s, nil, restoreToolName, map[string]string{"id": trashIDOf(t, del.Content)})
	if len(back.Changes) != 1 || back.Changes[0].Kind != protocol.FileCreated || back.Changes[0].After != "one\n" {
		t.Errorf("the restore's change: %+v", back.Changes)
	}
}

// A command run in the real project: each file it created, changed or deleted,
// a change as the lines that changed and not the whole file.
//
// Neuter check: drop `res.Changes = commandChanges(...)` from runInProject and
// none is reported.
func TestACommandInTheProjectSaysWhatItChanged(t *testing.T) {
	var long strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&long, "line %d\n", i)
	}
	s, _, _ := posixRunPlace(t, map[string]string{"keep.txt": long.String(), "gone.txt": "bye\n"})
	sink := &proposalSink{} // no copy: it runs in the real project
	// The new text comes from outside the project, by `cat`: `sed -i` takes a
	// backup suffix on macOS and fails there, and the rest of the line with it.
	src := filepath.Join(t.TempDir(), "keep.new")
	_ = os.WriteFile(src, []byte(strings.Replace(long.String(), "line 15\n", "LINE 15\n", 1)), 0o644)
	res := runIn(t, s, sink, map[string]any{"command": "cat '" + src + "' > keep.txt && rm gone.txt && printf 'hi\\n' > made.txt"})
	if res.IsError {
		t.Fatalf("run: %+v", res)
	}
	got := map[string]protocol.FileChange{}
	for _, c := range res.Changes {
		got[c.Kind+" "+c.Path] = c
	}
	if c := got["changed keep.txt"]; c.Start == 0 || !strings.Contains(c.Before, "line 15\n") ||
		!strings.Contains(c.After, "LINE 15\n") || strings.Contains(c.Before, "line 1\n") {
		t.Errorf("the change to keep.txt: %+v", c)
	}
	if c := got["deleted gone.txt"]; c.Before != "bye\n" {
		t.Errorf("the delete of gone.txt: %+v", c)
	}
	if c := got["created made.txt"]; c.After != "hi\n" {
		t.Errorf("the new made.txt: %+v", c)
	}
	if len(res.Changes) != 3 {
		t.Errorf("changes: %+v", res.Changes)
	}
	if strings.Contains(res.Content, "LINE 15") {
		t.Error("the lines reached the model's result")
	}
}

// A file named like credentials is named, and its lines are not shown.
func TestACredentialsFilesLinesAreNotShown(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "id_rsa")
	_ = os.WriteFile(path, []byte("-----BEGIN-----\n"), 0o600)
	if text, note := changeText(path); text != "" || !strings.Contains(note, "credentials") {
		t.Errorf("changeText(id_rsa) = %q, %q", text, note)
	}
}

// A long file is cut, and says how long it was.
func TestALongChangeIsCut(t *testing.T) {
	var b strings.Builder
	for i := 0; i < changeMaxLines+5; i++ {
		b.WriteString("x\n")
	}
	got, n := cutLines(b.String())
	if n != changeMaxLines+5 || strings.Count(got, "\n") != changeMaxLines {
		t.Errorf("cutLines: %d lines kept, said %d", strings.Count(got, "\n"), n)
	}
}
