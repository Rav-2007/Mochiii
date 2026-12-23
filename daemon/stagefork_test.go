package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"mochiii/editapply"
)

// A SWARM'S COPIES: ONE BASE, AND A COPY OF IT FOR EACH WORKER (stagefork.go).

func newBase(t *testing.T, real string) *stagedWorkspace {
	t.Helper()
	base, err := newStagedWorkspace(real)
	if err != nil {
		t.Fatalf("taking the base: %v", err)
	}
	t.Cleanup(base.close)
	return base
}

func newFork(t *testing.T, base *stagedWorkspace) *stagedWorkspace {
	t.Helper()
	fork, err := forkFrom(base)
	if err != nil {
		t.Fatalf("forking the base: %v", err)
	}
	t.Cleanup(fork.close)
	return fork
}

func stagesHeld(t *testing.T, parent string) []string {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// EVERY WORKER STARTS FROM THE SAME FILES, even when the person edits the
// project after the base is taken; and what the person changed is still
// theirs: the worker's version of that file is not offered over it.
func TestEveryWorkerStartsFromTheBaseEvenWhileThePersonEdits(t *testing.T) {
	_, real := stageProject(t, map[string]string{"a.txt": "one\n", "b.txt": "two\n", "pkg/c.go": "package pkg\n"})
	base := newBase(t, real)
	if err := os.WriteFile(filepath.Join(real, "a.txt"), []byte("the person's\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fork := newFork(t, base)

	if len(fork.manifest) != len(base.manifest) {
		t.Fatalf("the fork records %d files, the base %d", len(fork.manifest), len(base.manifest))
	}
	for rel, was := range base.manifest {
		if got, want := fileText(t, filepath.Join(fork.root, rel)), fileText(t, filepath.Join(base.root, rel)); got != want {
			t.Errorf("%s in the fork is %q, in the base %q", rel, got, want)
		}
		if f := fork.manifest[rel]; f.realSize != was.realSize || !f.realMod.Equal(was.realMod) {
			t.Errorf("%s: the fork forgot what the base knew of the real file", rel)
		}
	}

	for _, b := range []editapply.EditBlock{{FilePath: "a.txt", Search: "one", Replace: "worker's"},
		{FilePath: "b.txt", Search: "two", Replace: "worker's two"}} {
		if _, err := fork.apply(b); err != nil {
			t.Fatalf("an edit in the fork: %v", err)
		}
	}
	blocks, notOffered := fork.netChanges()
	offered := map[string]bool{}
	for _, b := range blocks {
		offered[b.FilePath] = true
	}
	if !offered["b.txt"] || offered["a.txt"] {
		t.Errorf("offered %v; want b.txt, and never a.txt, which the person changed after the base", offered)
	}
	if !strings.Contains(strings.Join(notOffered, "\n"), "a.txt: changed on disk while the agent worked") {
		t.Errorf("the person's change to a.txt was not named: %q", notOffered)
	}
	if got := fileText(t, filepath.Join(base.root, "a.txt")); got != "one\n" {
		t.Errorf("an edit in a fork changed the base: %q", got)
	}
}

// WORKERS WRITING AT ONCE NEVER SEE EACH OTHER: four forks made and edited at
// the same time, each with only its own edits, and the base and the project
// untouched.
func TestForkedCopiesNeverSeeEachOthersWrites(t *testing.T) {
	_, real := stageProject(t, map[string]string{"shared.go": "package x\n\nvar v = 0\n"})
	base := newBase(t, real)
	forks := make([]*stagedWorkspace, 4)
	var wg sync.WaitGroup
	for i := range forks {
		wg.Go(func() {
			fork, err := forkFrom(base)
			if err != nil {
				t.Errorf("fork %d: %v", i, err)
				return
			}
			forks[i] = fork
			for _, b := range []editapply.EditBlock{
				{FilePath: "shared.go", Search: "var v = 0", Replace: fmt.Sprintf("var v = %d", i+1)},
				{FilePath: fmt.Sprintf("w%d.go", i), Search: "", Replace: "package x\n"},
			} {
				if _, err := fork.apply(b); err != nil {
					t.Errorf("fork %d: %v", i, err)
				}
			}
		})
	}
	wg.Wait()
	for i, fork := range forks {
		if fork == nil {
			continue
		}
		t.Cleanup(fork.close)
		if got := fileText(t, filepath.Join(fork.root, "shared.go")); !strings.Contains(got, fmt.Sprintf("var v = %d", i+1)) {
			t.Errorf("fork %d has %q: another worker's edit, or none", i, got)
		}
		for j := range forks {
			if exists := pathExists(filepath.Join(fork.root, fmt.Sprintf("w%d.go", j))); exists != (i == j) {
				t.Errorf("fork %d: w%d.go exists = %v", i, j, exists)
			}
		}
	}
	for _, root := range []string{base.root, real} {
		if got := fileText(t, filepath.Join(root, "shared.go")); got != "package x\n\nvar v = 0\n" {
			t.Errorf("%s changed under the workers: %q", root, got)
		}
		if matches, _ := filepath.Glob(filepath.Join(root, "w*.go")); len(matches) > 0 {
			t.Errorf("a worker's new file reached %s: %v", root, matches)
		}
	}
}

// A UNIT THAT DEPENDS ON OTHERS FORKS THE INTEGRATION COPY, and has their
// merged work: the files they changed and the files they made. Its review
// would offer what theirs did, and its own record of edits is its own.
func TestAForkOfTheIntegrationCopyHasTheMergedWork(t *testing.T) {
	_, real := stageProject(t, map[string]string{"api.go": "package x\n\nfunc A() {}\n", "b.txt": "b\n"})
	base := newBase(t, real)
	integration := newFork(t, base)
	for _, b := range []editapply.EditBlock{
		{FilePath: "api.go", Search: "func A() {}", Replace: "func A() {}\n\nfunc B() {}"},
		{FilePath: "newpkg/c.go", Search: "", Replace: "package newpkg\n"},
	} {
		if _, err := integration.apply(b); err != nil {
			t.Fatal(err)
		}
	}
	before := integration.fileStates()
	if err := os.WriteFile(filepath.Join(integration.root, "b.txt"), []byte("gofmt'd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	integration.noteCommandChanges(before, "gofmt -w .")

	dependent := newFork(t, integration)
	for rel, want := range map[string]string{"api.go": "func B() {}", "newpkg/c.go": "package newpkg", "b.txt": "gofmt'd"} {
		if got := fileText(t, filepath.Join(dependent.root, filepath.FromSlash(rel))); !strings.Contains(got, want) {
			t.Errorf("the dependent's %s is %q: the merged work is missing", rel, got)
		}
	}
	if len(dependent.order) != 0 || len(dependent.applied) != 0 {
		t.Errorf("the dependent carried its source's own record of edits: order %v, %d applied", dependent.order, len(dependent.applied))
	}
	blocks, notOffered := dependent.netChanges()
	offered := map[string]bool{}
	for _, b := range blocks {
		offered[b.FilePath] = true
	}
	if !offered["api.go"] || !offered["newpkg/c.go"] || !offered["b.txt"] {
		t.Errorf("the dependent's review offers %v (not offered: %q); want what the integration copy's would", offered, notOffered)
	}
	if !strings.Contains(strings.Join(dependent.offeredByCommand, "\n"), "b.txt (gofmt -w .)") {
		t.Errorf("the command's change is no longer named as the command's: %q", dependent.offeredByCommand)
	}
}

// A fork keeps the base's links as they are written: a linked dependency
// folder still points into the project, a link in the project still names
// its file.
func TestAForkKeepsTheBasesLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("making a link needs a privilege on Windows")
	}
	_, real := stageProject(t, map[string]string{"node_modules/left-pad/index.js": "x\n", "src/a.js": "a\n"})
	if err := os.Symlink(filepath.Join("src", "a.js"), filepath.Join(real, "alias.js")); err != nil {
		t.Fatal(err)
	}
	base := newBase(t, real)
	fork := newFork(t, base)
	for _, rel := range []string{"node_modules", "alias.js"} {
		want, err := os.Readlink(filepath.Join(base.root, rel))
		if err != nil {
			t.Fatalf("the base has no link %s: %v", rel, err)
		}
		if got, err := os.Readlink(filepath.Join(fork.root, rel)); err != nil || got != want {
			t.Errorf("the fork's %s links to %q (%v), the base's to %q", rel, got, err, want)
		}
	}
	if got := fileText(t, filepath.Join(fork.root, "node_modules", "left-pad", "index.js")); got != "x\n" {
		t.Errorf("the linked dependency folder does not reach the project's: %q", got)
	}
}

// A FORK DOES NOT FILL THE DISK: refused before anything is written when the
// copy would leave less than the margin free, made when it would not, and
// made where free space cannot be told.
func TestAForkRefusesToFillTheDisk(t *testing.T) {
	switch runtime.GOOS {
	case "linux", "darwin", "freebsd", "windows":
		if free, ok := availableBytes(t.TempDir()); !ok || free <= 0 {
			t.Errorf("this machine's free disk reads as %d, %v", free, ok)
		}
	}
	_, real := stageProject(t, map[string]string{"a.txt": strings.Repeat("x", 4096)})
	base := newBase(t, real)
	parent := filepath.Dir(base.root)
	before := stagesHeld(t, parent)

	prev := diskFree
	t.Cleanup(func() { diskFree = prev })
	diskFree = func(string) (int64, bool) { return forkMarginBytes + 100, true }
	if _, err := forkFrom(base); !errors.Is(err, errForkNoDisk) {
		t.Fatalf("a fork that would eat into the margin: %v, want errForkNoDisk", err)
	}
	if after := stagesHeld(t, parent); len(after) != len(before) {
		t.Errorf("a refused fork left something: %v, before %v", after, before)
	}
	diskFree = func(string) (int64, bool) { return forkMarginBytes + 1<<20, true }
	newFork(t, base)
	diskFree = func(string) (int64, bool) { return 0, false }
	newFork(t, base)
}

// A fork that fails partway removes what it wrote: base is this daemon's own
// copy, so a file it cannot copy is a failure, not a file left out.
func TestAFailedForkLeavesNothingBehind(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file its owner cannot read")
	}
	_, real := stageProject(t, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	base := newBase(t, real)
	unreadable := filepath.Join(base.root, "b.txt")
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })
	parent := filepath.Dir(base.root)
	before := stagesHeld(t, parent)
	if fork, err := forkFrom(base); err == nil {
		fork.close()
		t.Fatal("a fork that could not copy b.txt was made anyway")
	}
	if after := stagesHeld(t, parent); len(after) != len(before) {
		t.Errorf("a failed fork left something: %v, before %v", after, before)
	}
}

// What a daemon that died mid-swarm left -- the base, the workers' copies and
// their temporary folders -- is removed at the next start.
func TestADeadSwarmsCopiesAreSweptAtStartup(t *testing.T) {
	_, real := stageProject(t, map[string]string{"a.txt": "a\n"})
	base, err := newStagedWorkspace(real)
	if err != nil {
		t.Fatal(err)
	}
	fork, err := forkFrom(base)
	if err != nil {
		t.Fatal(err)
	}
	env, err := newSwarmWorkerEnv(fork, newPortPicker())
	if err != nil {
		t.Fatal(err)
	}
	sweepStaleStages(real)
	for _, dir := range []string{base.root, fork.root, env.tmp} {
		if pathExists(dir) {
			t.Errorf("%s outlived the sweep", dir)
		}
	}
}

// The fork's files are its own: a command that rewrites a file in place in
// one copy (no rename, as `sed -i` on some systems and many build tools do)
// changes no other copy and not the base.
func TestAnInPlaceWriteInOneForkStaysInIt(t *testing.T) {
	_, real := stageProject(t, map[string]string{"gen.txt": "before\n"})
	base := newBase(t, real)
	one, two := newFork(t, base), newFork(t, base)
	f, err := os.OpenFile(filepath.Join(one.root, "gen.txt"), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("rewritten in place\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	for _, root := range []string{base.root, two.root} {
		if got := fileText(t, filepath.Join(root, "gen.txt")); got != "before\n" {
			t.Errorf("a write in one fork reached %s: %q", root, got)
		}
	}
}
