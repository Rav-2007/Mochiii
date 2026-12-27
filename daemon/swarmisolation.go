package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"mochiii/protocol"
)

// WHAT KEEPS A SWARM'S WORKERS APART (docs/SWARM_DESIGN.md, "Isolated by
// construction"), besides each one's copy (stagefork.go) and the lanes they
// share (swarmlanes.go).

// ---------------------------------------------------------------------------
// Ownership: which files a worker may edit.
// ---------------------------------------------------------------------------
//
// The plan gives every unit the files it owns, and no two units own the same
// one, so the workers' changes meet only where the plan says they will. A
// sentence telling a model to keep to its files would not hold: run_command's
// description told the model its edits were not in the real project, and it
// made 107 calls there anyway (runplace.go). So the edit itself is refused.
// stagedWorkspace.apply is the one way an edit tool writes in a copy, and it
// asks owns first; the refusal says what to do instead (editfailure.go).
//
// A COMMAND IS NOT REFUSED. `gofmt -w .` in a worker's copy changes files it
// does not own, and nothing outside a command can hold it to a list of files.
// The join takes a worker's changes to its own files only, and says what else
// changed, so what a command did elsewhere stays in that worker's copy.

// ownedPathsFold is whether two names that differ only in case are one file,
// as they are by default on macOS and Windows.
var ownedPathsFold = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// ownership is the files one worker may edit.
type ownership struct {
	worker  string   // the worker's name, for the refusal
	entries []string // slash-separated and clean: a file, or a folder and everything under it
	// refused counts the edits refused, for the guard (swarmguard.go); nil
	// counts none.
	refused *refusalCount
}

// newOwnership checks entries: each relative to the project, inside it, and
// not the whole project. A path that does not exist yet is fine: a unit may
// own the new file it is to write.
func newOwnership(worker string, entries []string) (*ownership, error) {
	o := &ownership{worker: worker, refused: &refusalCount{}}
	for _, e := range entries {
		slash := strings.TrimSpace(strings.ReplaceAll(e, `\`, "/"))
		clean := path.Clean(slash)
		switch {
		case slash == "" || clean == ".":
			return nil, fmt.Errorf("an owned path must name a file or folder in the project, not %q", e)
		case path.IsAbs(clean) || filepath.IsAbs(e) || filepath.VolumeName(e) != "":
			return nil, fmt.Errorf("an owned path must be relative to the project: %q", e)
		case clean == ".." || strings.HasPrefix(clean, "../"):
			return nil, fmt.Errorf("an owned path must be inside the project: %q", e)
		}
		o.entries = append(o.entries, clean)
	}
	if len(o.entries) == 0 {
		return nil, errors.New("a unit that edits must own at least one file or folder")
	}
	return o, nil
}

// covers reports whether rel, relative to the project with either separator,
// is an owned file or inside an owned folder. A nil ownership covers all.
func (o *ownership) covers(rel string) bool {
	if o == nil {
		return true
	}
	slash := path.Clean(filepath.ToSlash(rel))
	for _, e := range o.entries {
		if sameOwnedPath(slash, e) || (len(slash) > len(e) && slash[len(e)] == '/' && sameOwnedPath(slash[:len(e)], e)) {
			return true
		}
	}
	return false
}

func sameOwnedPath(a, b string) bool {
	if ownedPathsFold {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// errNotOwned marks an edit refused because the file is not the worker's.
var errNotOwned = errors.New("not this worker's file")

// refusal is the error for an edit of shown, a file the worker does not own.
func (o *ownership) refusal(shown string) error {
	if o.refused != nil {
		o.refused.add(filepath.ToSlash(shown))
	}
	return fmt.Errorf("%w: %s is not among the files this worker (%s) owns: %s", errNotOwned,
		filepath.ToSlash(shown), o.worker, strings.Join(firstN(o.entries, 8), ", "))
}

// ---------------------------------------------------------------------------
// A worker's own TMPDIR and PORT.
// ---------------------------------------------------------------------------

// swarmWorkerEnv is what every command a worker runs finds in its environment,
// so that workers running at once do not meet where a command goes unasked: its
// own TMPDIR (a test's fixed-name temporary file, a socket) and its own PORT
// (a dev server, a test that starts one).
type swarmWorkerEnv struct {
	tmp   string
	port  int
	ports *portPicker // the port goes back here when the worker ends
	once  sync.Once
}

// newSwarmWorkerEnv makes the temporary folder of the worker working in copy,
// beside the copies and named as they are (so sweepStaleStages removes it
// after a crash), and gives the worker a port of its own.
//
// NOT NAMED AFTER THE COPY. A command's output has the copy's path turned into
// the project's (toReal, a plain replacement), so "<copy>-tmp" came back to the
// model as "<project>-tmp", a folder that does not exist.
func newSwarmWorkerEnv(copy *stagedWorkspace, ports *portPicker) (*swarmWorkerEnv, error) {
	tmp, err := os.MkdirTemp(filepath.Dir(copy.root), protocol.WorkspaceTag(copy.real)+"-tmp-")
	if err != nil {
		return nil, err
	}
	port, err := ports.pick()
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, err
	}
	return &swarmWorkerEnv{tmp: tmp, port: port, ports: ports}, nil
}

// close removes the worker's temporary folder and all in it, and gives its
// port back -- once, however many times it is called: a worker is reclaimed
// exactly once.
func (e *swarmWorkerEnv) close() {
	if e == nil {
		return
	}
	e.once.Do(func() {
		_ = os.RemoveAll(e.tmp)
		e.ports.release(e.port)
	})
}

// vars are the variables for a command the worker runs; none outside a swarm.
func (e *swarmWorkerEnv) vars() []string {
	if e == nil {
		return nil
	}
	return []string{"TMPDIR=" + e.tmp, "TMP=" + e.tmp, "TEMP=" + e.tmp, "PORT=" + strconv.Itoa(e.port)}
}

// portVar is PORT alone, for a sandboxed command: its sandbox gives it a
// temporary folder of its own already, and could not reach the worker's.
func (e *swarmWorkerEnv) portVar() []string {
	if e == nil {
		return nil
	}
	return []string{"PORT=" + strconv.Itoa(e.port)}
}

type swarmWorkerEnvKey struct{}

// withSwarmWorkerEnv returns ctx carrying a worker's environment, for every
// command it runs.
func withSwarmWorkerEnv(ctx context.Context, e *swarmWorkerEnv) context.Context {
	return context.WithValue(ctx, swarmWorkerEnvKey{}, e)
}

// swarmWorkerEnvFrom is the worker's environment, nil outside a swarm.
func swarmWorkerEnvFrom(ctx context.Context) *swarmWorkerEnv {
	e, _ := ctx.Value(swarmWorkerEnvKey{}).(*swarmWorkerEnv)
	return e
}

// portPicker gives each worker of a swarm a different free port.
type portPicker struct {
	mu    sync.Mutex
	given map[int]bool
	// listen is net.Listen, a var so a test can make the system repeat itself.
	listen func(network, address string) (net.Listener, error)
}

func newPortPicker() *portPicker {
	return &portPicker{given: map[int]bool{}, listen: net.Listen}
}

// release gives port back, for a later worker; a port not given out is
// ignored.
func (p *portPicker) release(port int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.given, port)
}

// pick returns a port free on this machine now that no other worker of the
// swarm was given. The system chooses it, and may choose one it chose before
// once that is closed, so a repeat is asked again.
func (p *portPicker) pick() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range 16 {
		l, err := p.listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, fmt.Errorf("no free port for a worker: %w", err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		if !p.given[port] {
			p.given[port] = true
			return port, nil
		}
	}
	return 0, errors.New("no free port for a worker: the system kept giving ports already given")
}
