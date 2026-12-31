package tui

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"

	"mochiii/protocol"
)

// FIRST RUN IN A FOLDER (2026-10-17).
//
// Code search needs two things nothing used to set up. One is the embedding
// model, downloaded once per computer. The other is the folder's index, built
// once per folder: the daemon keeps an existing index fresh but never builds
// the first (daemon/retrieval_setup.go turns retrieval off when there is none).
// So for every new user "knows your codebase" was silently off. Before the chat
// opens, in the plain terminal, this offers to set up both.
//
// It asks rather than assumes. Indexing reads every file in the folder and takes
// minutes on a large one, and a folder can be the home directory, which the
// extension once indexed by accident (clients/vscode/src/extension.ts). The
// answer "never" is remembered per folder; "not now" asks again next time.

// indexStampFile is written last by a successful `index` run
// (daemon/embedderstamp.go). An index directory without it is unfinished.
const indexStampFile = "embedder_stamp.json"

// folderIndexed reports whether root has a finished index.
func folderIndexed(root string) bool {
	return isRegularFile(filepath.Join(root, ".mochiii", "index", indexStampFile))
}

// indexableFolder reports whether root is a folder Mochiii may offer to index
// on its own. The home directory and a filesystem root are never offered.
func indexableFolder(root, home string) bool {
	return notAProject(root, home, runtime.GOOS) == ""
}

// notAProject names what root is when it is the home directory or the top of
// the file system, and is "" for any other folder. Windows compares the two
// paths without regard to case, as it opens them.
func notAProject(root, home, goos string) string {
	clean := filepath.Clean(root)
	if filepath.Dir(clean) == clean {
		if goos == "windows" {
			return "the top of a drive"
		}
		return "the root of the file system"
	}
	if home == "" {
		return ""
	}
	h := filepath.Clean(home)
	if clean == h || (goos == "windows" && strings.EqualFold(clean, h)) {
		return "your home folder"
	}
	return ""
}

// notAProjectNote is what the terminal app says when it starts in the home
// folder or at the top of the file system, and "" anywhere else.
//
// Started there, Mochiii works on everything under it. It is never offered for
// indexing, so code search stays off, and until 1.2.2 the daemon walked all of
// it before answering: on Windows, `mochiii` in C:\Users\<name> (2026-10-23)
// timed out at "did not answer within 30s" with no hint of why.
func notAProjectNote(root, home, goos string) string {
	what := notAProject(root, home, goos)
	if what == "" {
		return ""
	}
	// Since 2026-12-23 it works there: the daemon copies only the project an
	// edit is in (daemon/stagescope.go) and searches the rest when asked.
	return fmt.Sprintf("Note: %s is %s, not a project folder. Mochiii still works here: name the project or "+
		"the files you mean, and it searches for them and copies only the project it changes. Starting inside "+
		"a project is quicker: cd into one and run mochiii there.\n", root, what)
}

// sayIfNotAProject prints notAProjectNote for root, if there is one.
func sayIfNotAProject(w io.Writer, root string) {
	note(w, "%s", notAProjectNote(root, homeDir(), runtime.GOOS))
}

// homeDir is the user's home folder with symlinks resolved -- the form a
// workspace root takes (editapply.ResolveRealWorkspaceRoot) -- so the two
// compare. It is "" when there is none.
func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		return real
	}
	return home
}

// folderSetup is everything the first-run offer needs, passed in so the
// decisions can be tested without a daemon binary or a terminal.
type folderSetup struct {
	root     string
	home     string
	in       *bufio.Reader
	out      io.Writer
	runner   func(args []string, stdout, stderr io.Writer) error // runs mochiii-daemon <args>
	declined *declinedFolders
	running  func() bool  // a daemon serves this folder now
	stop     func() error // stop it
	search   string       // --better-search or --standard-search: the model to switch to, "" to keep the folder's
}

// The names the daemon gives the two code-search models (daemon/searchmodel.go).
const (
	searchBetter   = "better"
	searchStandard = "standard"
)

// switchSearch rebuilds the folder's index with the model s.search names,
// after saying what that costs. An index already built with it is left alone:
// --index is what rebuilds one.
func (s folderSetup) switchSearch() {
	state, ok := s.modelState()
	if !ok {
		return
	}
	if state.Search == s.search && folderIndexed(s.root) {
		note(s.out, "This folder already uses %s search. To rebuild its index: mochiii --index\n", s.search)
		return
	}
	if s.search == searchBetter {
		download := ""
		if !state.Cached {
			download = fmt.Sprintf("It downloads %d MB, once for this computer. ", megabytes(state.DownloadBytes))
		}
		say(s.out, "\nBetter search finds code with a larger model, made for code. It runs on this computer too.\n"+
			"%sIndexing takes about four times as long as usual, and code\n"+
			"search is off in this folder until it finishes. To go back: mochiii --standard-search\n"+
			"Switch %s to better search now? [Y/n] ", download, s.root)
		if a := strings.ToLower(strings.TrimSpace(readLine(s.in))); a != "" && a != "y" && a != "yes" {
			note(s.out, "Not switched.\n")
			return
		}
	}
	s.offer(true)
}

// offer runs the first-run offer. force skips the question (--index), and
// rebuilds an index that already exists.
func (s folderSetup) offer(force bool) {
	if !force {
		if folderIndexed(s.root) || !indexableFolder(s.root, s.home) || s.declined.has(s.root) {
			return
		}
		say(s.out, "\nMochiii can index this folder so it finds the right code for your questions.\n"+
			"It runs on this computer and takes a minute or two for most projects.\n"+
			"Index %s now? [Y/n/never] ", s.root)
		switch answer := strings.ToLower(strings.TrimSpace(readLine(s.in))); answer {
		case "", "y", "yes":
		case "never":
			if err := s.declined.add(s.root); err != nil {
				note(s.out, "(could not remember that: %v)\n", err)
			}
			note(s.out, "Mochiii won't ask again for this folder. To index it later, run: mochiii --index\n")
			return
		default:
			note(s.out, "Skipped for now. Mochiii will ask again next time, or run: mochiii --index\n")
			return
		}
	}

	// A daemon reading the index must not have it rebuilt underneath it, and
	// one that started without an index never picks one up. Either way it has
	// to go before indexing; it is started again straight after.
	if s.running() {
		if err := s.stop(); err != nil && !errors.Is(err, errNoDaemonRunning) {
			note(s.out, "Could not stop the background service, so indexing is skipped: %v\n", err)
			return
		}
	}

	if !s.ensureModel() {
		return
	}

	say(s.out, "Indexing %s… (Ctrl-C to skip)\n", s.root)
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt)
	index := []string{"index", s.root}
	if s.search != "" {
		index = []string{"index", "--search", s.search, s.root}
	}
	err := s.runner(index, s.out, s.out)
	signal.Stop(interrupted)
	select {
	case <-interrupted:
		note(s.out, "Skipped. Code search stays off for this folder until you run: mochiii --index\n")
		return
	default:
	}
	if err != nil {
		note(s.out, "Indexing did not finish (%v). Mochiii works without code search; to try again: mochiii --index\n", err)
		return
	}
	note(s.out, "Indexed. Code search is on for this folder.\n")
}

// modelState is what the daemon says about the model this folder needs.
type modelState struct {
	Cached        bool   `json:"cached"`
	DownloadBytes int64  `json:"download_bytes"`
	Search        string `json:"search"` // the model the folder's index uses now
}

func megabytes(n int64) int64 { return (n + (1 << 20) - 1) >> 20 }

// downloadModel is the daemon command for the model this folder needs.
func (s folderSetup) downloadModel(more ...string) []string {
	args := append([]string{"download-model"}, more...)
	if s.search != "" {
		args = append(args, "--search", s.search)
	}
	return append(args, "--folder", s.root)
}

// modelState asks the daemon about the model this folder needs, and says so
// when it gets no answer.
func (s folderSetup) modelState() (state modelState, ok bool) {
	var check strings.Builder
	if err := s.runner(s.downloadModel("--check"), &check, io.Discard); err != nil && check.Len() == 0 {
		// --check exits 1 both when the model is missing and on a real error,
		// so only an empty answer is an error (see modelSetup.ts).
		note(s.out, "Could not check for the code-search model: %v\n", err)
		return state, false
	}
	if err := json.Unmarshal([]byte(lastLine(check.String())), &state); err != nil {
		note(s.out, "Could not read the code-search model's status (%q).\n", strings.TrimSpace(check.String()))
		return state, false
	}
	return state, true
}

// ensureModel downloads the embedding model when it is missing. It reports
// whether the model is in place afterwards.
func (s folderSetup) ensureModel() bool {
	state, ok := s.modelState()
	if !ok {
		return false
	}
	if state.Cached {
		return true
	}
	say(s.out, "Downloading Mochiii's code-search model (%d MB, once for this computer)…\n", megabytes(state.DownloadBytes))
	if err := s.runner(s.downloadModel(), s.out, s.out); err != nil {
		if s.search != "" {
			note(s.out, "The download did not finish (%v). Nothing was switched; to try again: mochiii --%s-search\n", err, s.search)
			return false
		}
		note(s.out, "The download did not finish (%v). Mochiii works without code search; to try again: mochiii --index\n", err)
		return false
	}
	return true
}

// runDaemonCommand returns a runner for folderSetup that runs the installed
// daemon binary in the foreground.
func runDaemonCommand(daemon string) func(args []string, stdout, stderr io.Writer) error {
	return func(args []string, stdout, stderr io.Writer) error {
		cmd := daemonCommand(daemon, args...)
		cmd.Stdin = nil
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return cmd.Run()
	}
}

func readLine(r *bufio.Reader) string {
	if r == nil {
		return ""
	}
	line, _ := r.ReadString('\n')
	return line
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// declinedFolders is the set of folders whose owner answered "never". It
// holds workspace tags, not paths, so the file says nothing about which
// projects exist on this computer.
type declinedFolders struct{ path string }

func newDeclinedFolders() *declinedFolders {
	dir, err := stateDir()
	if err != nil {
		return &declinedFolders{}
	}
	return &declinedFolders{path: filepath.Join(dir, "no-index")}
}

func (d *declinedFolders) has(root string) bool {
	if d == nil || d.path == "" {
		return false
	}
	data, err := os.ReadFile(d.path)
	if err != nil {
		return false
	}
	tag := protocol.WorkspaceTag(root)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == tag {
			return true
		}
	}
	return false
}

func (d *declinedFolders) add(root string) error {
	if d == nil || d.path == "" {
		return errors.New("no state directory")
	}
	if err := os.MkdirAll(filepath.Dir(d.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(d.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, protocol.WorkspaceTag(root))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
