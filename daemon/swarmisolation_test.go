package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"mochiii/editapply"
)

// WHAT KEEPS A SWARM'S WORKERS APART (swarmisolation.go).

// ownedSink is a worker's turn: a working copy in which an edit may change
// only owns.
func ownedSink(t *testing.T, s *Server, owns ...string) (*proposalSink, *stagedWorkspace) {
	t.Helper()
	sink := stagedSink(t, s)
	st, err := sink.workingCopy()
	if err != nil || st == nil {
		t.Fatalf("no working copy: %v", err)
	}
	o, err := newOwnership("w2", owns)
	if err != nil {
		t.Fatal(err)
	}
	st.owns = o
	return sink, st
}

// A WORKER EDITS ONLY ITS OWN FILES, however the path is spelled, through a
// link, or written in its answer; and the refusal says what to do instead.
func TestAWorkerEditsOnlyTheFilesItOwns(t *testing.T) {
	s, real := stageProject(t, map[string]string{
		"pkg/auth/a.go":  "package auth\n\nvar A = 1\n",
		"pkg/other/b.go": "package other\n\nvar B = 1\n",
		"README.md":      "# r\n",
	})
	sink, st := ownedSink(t, s, "pkg/auth", "README.md")

	for _, ok := range []struct{ path, search, replace string }{
		{"pkg/auth/a.go", "var A = 1", "var A = 2"},
		{"pkg/auth/new.go", "", "package auth\n"},
		{"README.md", "# r", "# readme"},
	} {
		if out, failed := propose(t, s, sink, ok.path, ok.search, ok.replace); failed {
			t.Errorf("an edit of its own %s was refused: %s", ok.path, out)
		}
	}

	refused := func(path, search, replace string) {
		t.Helper()
		out, failed := propose(t, s, sink, path, search, replace)
		if !failed || !strings.Contains(out, editFailNotOwned) || !strings.Contains(out, "request_change") {
			t.Errorf("an edit of %s, not its own, was not refused as another's: %s", path, out)
		}
	}
	for _, path := range []string{
		"pkg/other/b.go",
		"./pkg/auth/../other/b.go",
		filepath.Join(real, "pkg", "other", "b.go"),
		filepath.Join(st.root, "pkg", "other", "b.go"),
	} {
		refused(path, "var B = 1", "var B = 2")
	}
	refused("top.go", "", "package x\n")             // a new file outside its own
	refused("pkg/authz/c.go", "", "package authz\n") // a folder that only starts like its own
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join("..", "other", "b.go"), filepath.Join(st.root, "pkg", "auth", "link.go")); err != nil {
			t.Fatal(err)
		}
		refused("pkg/auth/link.go", "var B = 1", "var B = 3")
	}

	rest := sink.absorbText([]editapply.EditBlock{{FilePath: "pkg/other/b.go", Search: "var B = 1", Replace: "var B = 4"}})
	if len(rest) != 0 || !strings.Contains(strings.Join(sink.textNotes, "\n"), "pkg/other/b.go") {
		t.Errorf("an edit of another's file written in the answer was not held back and named: rest %v, notes %q", rest, sink.textNotes)
	}
	if got := fileText(t, filepath.Join(st.root, "pkg", "other", "b.go")); got != "package other\n\nvar B = 1\n" {
		t.Errorf("another's file changed in the worker's copy: %q", got)
	}
	for _, rel := range []string{"top.go", filepath.Join("pkg", "authz", "c.go")} {
		if pathExists(filepath.Join(st.root, rel)) {
			t.Errorf("a refused new file was made: %s", rel)
		}
	}
}

// A copy with no owner -- every ordinary turn's -- edits anything.
func TestACopyWithNoOwnerEditsAnything(t *testing.T) {
	s, _ := stageProject(t, map[string]string{"a.go": "package a\n\nvar A = 1\n"})
	sink := stagedSink(t, s)
	if out, failed := propose(t, s, sink, "a.go", "var A = 1", "var A = 2"); failed {
		t.Errorf("an ordinary turn's edit was refused: %s", out)
	}
	var none *ownership
	if !none.covers("anything/at/all.go") {
		t.Error("a nil ownership refuses a file")
	}
}

// What a unit may own is checked when it is made.
func TestOwnedPathsAreCheckedWhenTheUnitIsMade(t *testing.T) {
	for _, bad := range [][]string{nil, {}, {""}, {"  "}, {"."}, {"./"}, {"/etc/passwd"}, {".."}, {"../x"},
		{"a/../../x"}, {"ok.go", ""}} {
		if o, err := newOwnership("w1", bad); err == nil {
			t.Errorf("newOwnership(%q) = %v, want refused", bad, o.entries)
		}
	}
	if runtime.GOOS == "windows" {
		if _, err := newOwnership("w1", []string{`C:\x`}); err == nil {
			t.Error(`newOwnership(C:\x) was not refused`)
		}
	}
	o, err := newOwnership("w1", []string{"pkg/auth/", `pkg\api`, "./README.md", "docs/../NOTES.md"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(o.entries, ","), "pkg/auth,pkg/api,README.md,NOTES.md"; got != want {
		t.Errorf("entries %q, want %q", got, want)
	}
}

// A folder covers what is under it, not what merely starts with its name;
// case is ignored only where the file system ignores it.
func TestOwnershipCoversFoldersNotPrefixes(t *testing.T) {
	o, err := newOwnership("w1", []string{"pkg/auth", "main.go"})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"pkg/auth", "pkg/auth/a.go", "pkg/auth/deep/x.go", "main.go",
		filepath.Join("pkg", "auth", "b.go"), "pkg/auth/./c.go"} {
		if !o.covers(rel) {
			t.Errorf("%s is not covered", rel)
		}
	}
	for _, rel := range []string{"pkg/authz/a.go", "pkg/aut", "main.go.bak", "other/main.go", "pkg", ".", "pkg/auth/../x.go"} {
		if o.covers(rel) {
			t.Errorf("%s is covered", rel)
		}
	}
	prev := ownedPathsFold
	t.Cleanup(func() { ownedPathsFold = prev })
	ownedPathsFold = true
	if !o.covers("PKG/Auth/a.go") || !o.covers("Main.go") {
		t.Error("where case is ignored, PKG/Auth/a.go and Main.go are the owned files, and were not covered")
	}
	ownedPathsFold = false
	if o.covers("PKG/Auth/a.go") || o.covers("Main.go") {
		t.Error("where case matters, PKG/Auth/a.go and Main.go are other files, and were covered")
	}
}

// EACH WORKER HAS ITS OWN TMPDIR AND PORT, in every command it runs; outside a
// swarm a command has the daemon's; and the folder goes with the worker.
func TestEachWorkerHasItsOwnTmpdirAndPort(t *testing.T) {
	s, _, _ := posixRunPlace(t, map[string]string{"a.txt": "a\n"})
	t.Setenv("TMPDIR", "/tmp/the-daemons-own")
	t.Setenv("PORT", "")
	ports := newPortPicker()
	var envs []*swarmWorkerEnv
	for range 2 {
		sink := stagedSink(t, s)
		st, err := sink.workingCopy()
		if err != nil || st == nil {
			t.Fatalf("no working copy: %v", err)
		}
		env, err := newSwarmWorkerEnv(st, ports)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(env.close)
		envs = append(envs, env)
		ctx := withSwarmWorkerEnv(context.Background(), env)
		out, failed := runCommandUnder(t, ctx, s, sink, `echo "[$TMPDIR] [$PORT]"; echo x > "$TMPDIR/scratch"`)
		if want := "[" + env.tmp + "] [" + strconv.Itoa(env.port) + "]"; failed || !strings.Contains(out, want) || strings.Contains(env.tmp, st.root) {
			t.Errorf("the worker's command did not see %s: %s", want, out)
		}
		if !pathExists(filepath.Join(env.tmp, "scratch")) {
			t.Error("the worker's command could not write in its TMPDIR")
		}
		if out, _ := runCommandUnder(t, context.Background(), s, sink, `echo "[$TMPDIR] [$PORT]"`); !strings.Contains(out, "[/tmp/the-daemons-own] []") {
			t.Errorf("outside a swarm a command saw another environment: %s", out)
		}
	}
	if envs[0].tmp == envs[1].tmp || envs[0].port == envs[1].port {
		t.Errorf("two workers share a TMPDIR or a PORT: %s %d, %s %d", envs[0].tmp, envs[0].port, envs[1].tmp, envs[1].port)
	}
	envs[0].close()
	if pathExists(envs[0].tmp) {
		t.Error("a worker's temporary folder outlived it")
	}
}

// A WORKER IS RECLAIMED EXACTLY ONCE: closing it again changes nothing, and
// its port goes back for a later worker only once -- never out from under a
// worker that was given it since.
func TestAWorkerIsReclaimedExactlyOnce(t *testing.T) {
	_, real := stageProject(t, map[string]string{"a.txt": "a\n"})
	base := newBase(t, real)
	ports := newPortPicker()
	// The third worker is first offered 5100 again: still the second's.
	handed := []int{5100, 5100, 5100, 5101}
	ports.listen = func(string, string) (net.Listener, error) {
		port := handed[0]
		if len(handed) > 1 {
			handed = handed[1:]
		}
		return fixedListener{port}, nil
	}
	first, err := newSwarmWorkerEnv(base, ports)
	if err != nil || first.port != 5100 {
		t.Fatalf("the first worker: %v, port %d", err, first.port)
	}
	first.close()
	if pathExists(first.tmp) {
		t.Fatal("the worker's temporary folder outlived it")
	}
	second, err := newSwarmWorkerEnv(base, ports) // the system hands back 5100, now free again
	if err != nil || second.port != 5100 {
		t.Fatalf("a later worker was not given the port the first gave back: %v, port %d", err, second.port)
	}
	t.Cleanup(second.close)
	first.close() // again: must not take 5100 from the second worker
	third, err := newSwarmWorkerEnv(base, ports)
	if err != nil || third.port != 5101 {
		t.Fatalf("a second close gave a live worker's port away: the third got %d (%v), want 5101", third.port, err)
	}
	t.Cleanup(third.close)
	var none *swarmWorkerEnv
	none.close()
	(&swarmWorkerEnv{tmp: filepath.Join(t.TempDir(), "x"), port: 1}).close() // no picker: nothing to give back
}

// fixedListener is a listener on a port a test chose.
type fixedListener struct{ port int }

func (l fixedListener) Accept() (net.Conn, error) { return nil, errors.New("not accepting") }
func (l fixedListener) Close() error              { return nil }
func (l fixedListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: l.port} }

// Every worker of a swarm gets a different port, even when the system hands
// back one it gave before; a system that only repeats itself is not asked for
// ever.
func TestEveryWorkerGetsADifferentPort(t *testing.T) {
	p := newPortPicker()
	seen := map[int]bool{}
	for range 8 {
		port, err := p.pick()
		if err != nil {
			t.Fatal(err)
		}
		if seen[port] {
			t.Fatalf("port %d given twice", port)
		}
		seen[port] = true
	}

	p = newPortPicker()
	handed := []int{4100, 4100, 4100, 4101}
	p.listen = func(string, string) (net.Listener, error) {
		port := handed[0]
		if len(handed) > 1 {
			handed = handed[1:]
		}
		return fixedListener{port}, nil
	}
	first, err := p.pick()
	if err != nil || first != 4100 {
		t.Fatalf("first pick %d, %v", first, err)
	}
	second, err := p.pick()
	if err != nil || second != 4101 {
		t.Fatalf("second pick %d, %v; want 4101, past the repeats", second, err)
	}
	if _, err := p.pick(); err == nil {
		t.Error("a system that only hands back a given port was asked until it gave another")
	}
}

// A worker's build sees its PORT through the sandbox, and keeps the
// sandbox's own temporary folder, which is the one it can reach.
func TestAWorkersBuildSeesItsPort(t *testing.T) {
	requireWorkingSandbox(t)
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed")
	}
	s := execToolFixture(t)
	makefile := "port:\n\t@echo PORT=[$$PORT] TMP=[$$TMPDIR]\n"
	if err := os.WriteFile(filepath.Join(s.workspace, "Makefile"), []byte(makefile), 0o600); err != nil {
		t.Fatal(err)
	}
	env := &swarmWorkerEnv{tmp: filepath.Join(t.TempDir(), "worker-tmp"), port: 4567}
	raw, _ := json.Marshal(map[string]string{"command": "make port"})
	res, err := s.builtinSandboxExecIn(withSwarmWorkerEnv(context.Background(), env), raw, s.workspace, execTimeout)
	if err != nil || !strings.Contains(res.Content, "PORT=[4567]") {
		t.Fatalf("the worker's build did not see its PORT: %v %s", err, res.Content)
	}
	if strings.Contains(res.Content, env.tmp) {
		t.Errorf("the sandboxed build was given the worker's TMPDIR, which its sandbox cannot reach: %s", res.Content)
	}
	res, _ = s.builtinSandboxExecIn(context.Background(), raw, s.workspace, execTimeout)
	if !strings.Contains(res.Content, "PORT=[]") {
		t.Errorf("outside a swarm the build saw a PORT: %s", res.Content)
	}
}
