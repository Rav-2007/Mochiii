package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// homeLike is a folder too large to copy whole, holding one project: what a
// turn started in a home folder sees. The whole folder is 7 files, the limit
// 3, my-app 2.
func homeLike(t *testing.T) (*Server, string, *proposalSink, string) {
	t.Helper()
	s, real := stageProject(t, map[string]string{
		"my-app/package.json": "{}\n",
		"my-app/src/App.js":   "const title = 'old';\n",
		"other/notes.txt":     "remember the milk\n",
		"other/second.txt":    "a second note\n",
		"Big/a.txt":           "a\n",
		"Big/b.txt":           "b\n",
		"todo.txt":            "first\n",
	})
	prev := stageMaxFiles
	stageMaxFiles = 3
	t.Cleanup(func() { stageMaxFiles = prev })
	in := []chatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "go"}}
	sink, msgs := s.newTurnSink("auto", nil, in)
	t.Cleanup(sink.discard)
	return s, real, sink, msgs[0].Content
}

// THE PROJECT WORKED ON IS COPIED, NOT THE FOLDER (stagescope.go): an edit in
// my-app lands in a copy of my-app alone, the model can read it back, the
// real file is untouched, and the review offers it -- with no "too large"
// message, because nothing was given up.
func TestAFolderTooLargeToCopyCopiesTheProjectWorkedOn(t *testing.T) {
	s, real, sink, sys := homeLike(t)
	if !strings.Contains(sys, "WORKING COPY OF THE PROJECT YOU WORK ON") || strings.Contains(sys, "NO WORKING COPY") {
		t.Fatalf("the turn was not told it copies the project it works on:\n%s", sys)
	}
	if out, failed := propose(t, s, sink, "my-app/src/App.js", "'old'", "'new'"); failed || !strings.Contains(out, "working copy") {
		t.Fatalf("the edit did not land in the copy: %s", out)
	}
	if got := fileText(t, filepath.Join(real, "my-app", "src", "App.js")); !strings.Contains(got, "'old'") {
		t.Errorf("the real file changed before review: %q", got)
	}
	if got := readTool(t, s, sink, "my-app/src/App.js"); !strings.Contains(got, "'new'") {
		t.Errorf("read_file did not show the edit: %q", got)
	}
	// What the copy does not hold is read from the real folder.
	if got := readTool(t, s, sink, "other/notes.txt"); !strings.Contains(got, "milk") {
		t.Errorf("a file outside the copied project could not be read: %q", got)
	}
	for _, absent := range []string{"other", "Big", "todo.txt"} {
		if _, err := os.Lstat(filepath.Join(sink.stage.root, absent)); err == nil {
			t.Errorf("%s was copied, though no work reached it", absent)
		}
	}
	blocks, info, degraded := sink.finish()
	if info == nil || len(blocks) != 1 || blocks[0].FilePath != "my-app/src/App.js" {
		t.Errorf("the review does not offer the edit: blocks=%+v info=%+v", blocks, info)
	}
	if len(degraded) != 0 {
		t.Errorf("the user was told something was given up: %+v", degraded)
	}
}

// A command in the project runs in its copy and sees the edits; a command in
// no project runs in the real folder, as on a turn with no copy.
func TestAPartialCopyRunsCommandsInTheProjectTheyWorkOn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("these commands are POSIX shell")
	}
	t.Setenv("SHELL", "/bin/sh")
	s, real, sink, _ := homeLike(t)
	if out, failed := propose(t, s, sink, "my-app/src/App.js", "'old'", "'new'"); failed {
		t.Fatal(out)
	}
	for _, args := range []map[string]any{
		{"command": "cat src/App.js", "cwd": "my-app"},
		{"command": "cd my-app && cat src/App.js"},
		{"command": "cd " + filepath.Join(real, "my-app") + " && cat src/App.js"},
	} {
		if res := runIn(t, s, sink, args); !strings.Contains(res.Content, "'new'") || !strings.Contains(res.Content, "working copy") {
			t.Errorf("%v did not run in the copy of my-app: %q", args, res.Content)
		}
	}
	res := runIn(t, s, sink, map[string]any{"command": "cat other/notes.txt todo.txt"})
	if !strings.Contains(res.Content, "milk") || !strings.Contains(res.Content, "first") || strings.Contains(res.Content, "ran in this turn's working copy") {
		t.Errorf("a command in no project did not run in the real folder: %q", res.Content)
	}
}

// A project too large for the copy is not copied: its edits are proposals,
// as on a turn with no copy, and it is not measured again.
func TestAProjectTooLargeForTheCopyGetsProposals(t *testing.T) {
	s, real, sink, _ := homeLike(t)
	stageMaxFiles = 1 // my-app holds 2
	out, failed := propose(t, s, sink, "my-app/src/App.js", "'old'", "'new'")
	if failed || !strings.Contains(out, "Proposed") {
		t.Fatalf("an edit in a project too large to copy was not a proposal: %s", out)
	}
	if _, err := os.Lstat(filepath.Join(sink.stage.root, "my-app", "src", "App.js")); err == nil {
		t.Error("part of the project too large to copy was copied")
	}
	if _, refused := sink.stage.scope.refused["my-app"]; !refused {
		t.Error("the refusal was not remembered")
	}
	if got := fileText(t, filepath.Join(real, "my-app", "src", "App.js")); !strings.Contains(got, "'old'") {
		t.Errorf("a proposal wrote the real file: %q", got)
	}
}

// A file in no project is copied alone, and a folder taken in later never
// overwrites what an edit already changed in it.
func TestALooseFileIsCopiedAloneAndKeptWhenItsFolderIsTakenIn(t *testing.T) {
	s, real, sink, _ := homeLike(t)
	if out, failed := propose(t, s, sink, "other/notes.txt", "milk", "bread"); failed {
		t.Fatal(out)
	}
	if _, err := os.Lstat(filepath.Join(sink.stage.root, "Big")); err == nil {
		t.Error("a folder no edit reached was copied")
	}
	// The copy holds other/ but only notes.txt of it: the rest reads from the real folder.
	if got := readTool(t, s, sink, "other/second.txt"); !strings.Contains(got, "second note") {
		t.Errorf("a file beside the one copied alone could not be read: %q", got)
	}
	// The agent makes other/ a project, and a command there takes it in.
	if out, failed := propose(t, s, sink, "other/package.json", "", "{}\n"); failed {
		t.Fatal(out)
	}
	if !sink.stage.takesCommand("other", "ls") {
		t.Fatal("a command in a project the agent made was not taken into the copy")
	}
	if got := fileText(t, filepath.Join(sink.stage.root, "other", "notes.txt")); !strings.Contains(got, "bread") {
		t.Errorf("taking in the folder overwrote the edit: %q", got)
	}
	if got := fileText(t, filepath.Join(real, "other", "notes.txt")); !strings.Contains(got, "milk") {
		t.Errorf("the real file changed: %q", got)
	}
}

// A search from the root sees the real folder; one inside a copied project
// sees the edits.
func TestSearchesOutsideTheCopySeeTheRealFolder(t *testing.T) {
	s, _, sink, _ := homeLike(t)
	if out, failed := propose(t, s, sink, "my-app/src/App.js", "'old'", "'new'"); failed {
		t.Fatal(out)
	}
	ctx := sink.readCtx(context.Background())
	if out, _ := grepIn(t, s, ctx, map[string]any{"pattern": "milk"}); !strings.Contains(out, "other/notes.txt") {
		t.Errorf("grep from the root did not search the real folder: %s", out)
	}
	if out, _ := grepIn(t, s, ctx, map[string]any{"pattern": "title", "path": "my-app"}); !strings.Contains(out, "'new'") {
		t.Errorf("grep inside the copied project did not see the edit: %s", out)
	}
}

func TestLeadingCdReadsBothShells(t *testing.T) {
	for _, c := range []struct{ line, goos, want string }{
		{"cd my-app && npm test", "linux", "my-app"},
		{"cd -P 'my app' && ls", "linux", "my app"},
		{"npm test", "linux", ""},
		{`cd /d "C:\Users\AKASH S\my-app" && npm start`, "windows", `C:\Users\AKASH S\my-app`},
		{`cd my-app & npm test`, "windows", "my-app"},
		{`CD C:\work\site`, "windows", `C:\work\site`},
		{`npm test`, "windows", ""},
	} {
		if got := leadingCd(c.line, c.goos); got != c.want {
			t.Errorf("leadingCd(%q, %s) = %q, want %q", c.line, c.goos, got, c.want)
		}
	}
}

// A FORK OF A PARTIAL COPY IS AS PARTIAL (stagefork.go): a swarm worker's copy
// of a home-folder turn's copy holds the same projects, runs commands in the
// same one, and is not taken for the whole folder; what it takes in later is
// its own.
func TestAForkOfAPartialCopyIsPartial(t *testing.T) {
	s, _, sink, _ := homeLike(t)
	if out, failed := propose(t, s, sink, "my-app/src/App.js", "'old'", "'new'"); failed {
		t.Fatal(out)
	}
	base := sink.stage
	fork, err := forkFrom(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fork.close)
	if fork.whole() != nil {
		t.Error("the fork of a partial copy was taken for a copy of the whole folder")
	}
	if got, want := fork.execRoot(), filepath.Join(fork.root, "my-app"); got != want {
		t.Errorf("the fork runs commands in %s, not in its copy of my-app (%s)", got, want)
	}
	if !fork.cover("other/notes.txt", false) || !fork.covers("other/notes.txt") {
		t.Fatal("the fork could not take in another project")
	}
	if base.covers("other/notes.txt") {
		t.Error("what the fork took in became the base's too")
	}
}
