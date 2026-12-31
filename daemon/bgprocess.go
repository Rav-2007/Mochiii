package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mochiii/daemon/mcp"
)

// THE AGENT STARTS AND MANAGES LOCAL SERVERS (owner, 2026-12-22: "why can't
// the agent be able to start the local server and manage the port to host in
// the local whether it is frontend, backend, or other things").
//
// From a user's screenshot: asked to "run in local server", the agent told the
// user to run `npm start` themselves. It had no way to: run_command waits for
// its command to end (5 minutes by default, then kills it and everything it
// started), and a dev server never ends. On Linux and macOS a line ending in &
// left one running (bgcommand.go), unmanaged; on Windows cmd.exe's & means "and
// then", so there was no way at all.
//
// run_command's keep_running starts the command DETACHED, in the user's real
// project (it outlives the call, the turn and any working copy), with its
// output kept here and in a log file, and:
//
//   - THE PORT. The port it should use -- given, or read from the command
//     (--port 3000, http.server 8000, PORT=5000) -- is checked first. Taken by
//     another program, the server is started on a free one nearby instead:
//     PORT is set to it and the old number in the command is replaced, and the
//     model is told exactly that. Known, PORT is set either way, which most
//     dev servers read (Create React App, Next.js, Express, Flask with it).
//   - READY. It waits until the server accepts a connection, or prints its
//     address, or exits (a failed start, with its output), up to wait_seconds,
//     and returns the address to give the user.
//   - LATER. The background tool (offered only while one exists) reads what
//     it printed since, or stops it and everything it started. A new turn is told what is still
//     running, so it is not started twice.
//   - WHEN THE USER QUITS MOCHIII it stops (owner's choice: a server left on a
//     port surprises people later). The daemon outlives the terminal app, so
//     each question carries the app's process id (PromptExtras.ClientPID) and
//     what a question started stops when that process is gone; everything
//     stops when the daemon does.

const (
	bgMaxRunning      = 6                // at most this many running at once
	bgMaxKept         = 20               // at most this many remembered, running or ended
	bgOutputTail      = 64 << 10         // the most of its output kept in memory
	bgLogMax          = 8 << 20          // the most of its output written to its log file
	bgWaitForPort     = 60 * time.Second // how long a start waits when the port is known
	bgWaitNoPort      = 15 * time.Second // and when only the output can say
	bgMaxWait         = 5 * time.Minute
	bgStopGrace       = 3 * time.Second // between asking a server to stop and making it
	bgOutputLines     = 60
	bgMaxOutputLines  = 400
	bgToolName        = "background"
	bgDialTimeout     = 300 * time.Millisecond
	bgAddressSettling = 3 * time.Second // an address printed but not yet answering is reported after this
)

// bgClientPoll is how often a client's process is looked for (a var for the tests).
var bgClientPoll = 2 * time.Second

// bgOutput is a background process's output: its tail in memory, and as much
// as bgLogMax in a log file the user can open.
type bgOutput struct {
	mu      sync.Mutex
	tail    []byte
	total   int64
	log     *os.File
	logged  int64
	logPath string
}

func (o *bgOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.total += int64(len(p))
	o.tail = append(o.tail, p...)
	if len(o.tail) > bgOutputTail {
		o.tail = append([]byte(nil), o.tail[len(o.tail)-bgOutputTail:]...)
	}
	if o.log != nil && o.logged < bgLogMax {
		n, _ := o.log.Write(p[:min(len(p), int(bgLogMax-o.logged))])
		o.logged += int64(n)
	}
	return len(p), nil
}

// text is the output kept, without terminal colour codes.
func (o *bgOutput) text() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return stripANSI(string(o.tail))
}

func (o *bgOutput) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.log != nil {
		_ = o.log.Close()
		o.log = nil
	}
}

var ansiCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)

func stripANSI(s string) string { return ansiCodes.ReplaceAllString(s, "") }

// bgProcess is one command run with keep_running.
type bgProcess struct {
	id, command, dir, shownDir string
	asked                      string // the command as the model gave it, before a port or --bind was changed
	port                       int    // the port it was started for, 0 when unknown
	clientPID                  int
	agent                      bool      // a swarm worker's, serving its own copy
	env                        []string  // beside runCommandEnv, for a restart
	started, first             time.Time // this run's start, and the first run's
	tree                       *bgTree   // bgprocess_unix.go, bgprocess_windows.go
	out                        *bgOutput
	done                       chan struct{}

	mu       sync.Mutex
	url      string // the address it answers on, once seen
	exitCode int
	ended    time.Time
	stopped  bool // the background tool, the user quitting, or the daemon stopping ended it

	page, pageKnown bool // a browser gets a page at url (devservers.go)
	network         bool // other devices can reach it (serverlines.go)
	pageTries       int
}

func (p *bgProcess) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *bgProcess) address() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.url
}

// status is one line about it: what, where, and how it is.
func (p *bgProcess) status() string {
	s := fmt.Sprintf("%s: `%s` in %s", p.id, truncateForClient(p.command, 120), p.shownDir)
	if u := p.address(); u != "" {
		s += ", " + u
	} else if p.port > 0 {
		s += fmt.Sprintf(", port %d", p.port)
	}
	if p.running() {
		return s + fmt.Sprintf(" -- running for %s", humanDuration(time.Since(p.started).Round(time.Second)))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return s + " -- stopped"
	}
	return s + fmt.Sprintf(" -- exited with code %d", p.exitCode)
}

// backgroundSet is the daemon's background processes. Its zero value is ready.
type backgroundSet struct {
	mu       sync.Mutex
	next     int
	procs    []*bgProcess
	watching map[int]bool // client processes being watched for

	restarting sync.Mutex // one restart at a time (devservers.go)
}

func (b *backgroundSet) everyProc() []*bgProcess {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*bgProcess(nil), b.procs...)
}

func (b *backgroundSet) procNamed(id string) *bgProcess {
	for _, p := range b.everyProc() {
		if p.id == id {
			return p
		}
	}
	return nil
}

func (b *backgroundSet) runningOnes() []*bgProcess {
	var out []*bgProcess
	for _, p := range b.everyProc() {
		if p.running() {
			out = append(out, p)
		}
	}
	return out
}

// add registers p under a new id, forgetting the oldest ended ones past bgMaxKept.
func (b *backgroundSet) add(p *bgProcess) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	p.id = fmt.Sprintf("s%d", b.next)
	b.procs = append(b.procs, p)
	for len(b.procs) > bgMaxKept {
		i := 0
		for i < len(b.procs) && b.procs[i].running() {
			i++
		}
		if i == len(b.procs) {
			break
		}
		b.procs = append(b.procs[:i], b.procs[i+1:]...)
	}
}

// stop ends p and everything it started: asked first, then made.
func (p *bgProcess) stop() {
	if !p.running() {
		return
	}
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	p.tree.terminate(false)
	select {
	case <-p.done:
	case <-time.After(bgStopGrace):
		p.tree.terminate(true)
		select {
		case <-p.done:
		case <-time.After(bgStopGrace):
		}
	}
}

// stopAll stops every running process, for the daemon's own shutdown.
func (b *backgroundSet) stopAll() {
	var wg sync.WaitGroup
	for _, p := range b.runningOnes() {
		wg.Add(1)
		go func() { defer wg.Done(); p.stop() }()
	}
	wg.Wait()
}

// watchClient stops what a client's questions started once its process is gone.
func (b *backgroundSet) watchClient(pid int, logf func(string, ...any)) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	b.mu.Lock()
	if b.watching == nil {
		b.watching = map[int]bool{}
	}
	if b.watching[pid] {
		b.mu.Unlock()
		return
	}
	b.watching[pid] = true
	b.mu.Unlock()
	go func() {
		defer func() {
			b.mu.Lock()
			delete(b.watching, pid)
			b.mu.Unlock()
		}()
		for {
			time.Sleep(bgClientPoll)
			var mine []*bgProcess
			for _, p := range b.runningOnes() {
				if p.clientPID == pid {
					mine = append(mine, p)
				}
			}
			if len(mine) == 0 {
				return
			}
			if processAlive(pid) {
				continue
			}
			for _, p := range mine {
				logf("background: %s stopped: the Mochiii window that started it (process %d) has gone", p.id, pid)
				p.stop()
			}
			return
		}
	}()
}

// ---------------------------------------------------------------------------
// Ports and addresses.
// ---------------------------------------------------------------------------

// portPatterns find the port a command line asks for.
var portPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(?:--port|--listen|--http-port|-p|-l)[= ]+(\d{2,5})\b`),
	regexp.MustCompile(`(?i)\bPORT=(\d{2,5})\b`),
	regexp.MustCompile(`(?i)http\.server\s+(\d{2,5})\b`),
	regexp.MustCompile(`(?i)runserver\s+(?:\S+:)?(\d{2,5})\b`),
	regexp.MustCompile(`(?i)(?:localhost|127\.0\.0\.1|0\.0\.0\.0):(\d{2,5})\b`),
}

// portInCommand is the port a command line asks for, 0 when it names none.
func portInCommand(line string) int {
	for _, re := range portPatterns {
		if m := re.FindStringSubmatch(line); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n < 65536 {
				return n
			}
		}
	}
	return 0
}

// addressPatterns find the address a server prints, best first.
var addressPatterns = []*regexp.Regexp{
	regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1?\]):(\d{2,5})(/[^\s'"<>)\]]*)?`),
	regexp.MustCompile(`https?://[A-Za-z0-9.-]+:(\d{2,5})(/[^\s'"<>)\]]*)?`),
	regexp.MustCompile(`(?i)(?:listening|running|started|serving|server)\b[^\n]{0,40}?\bport\s*:?\s*(\d{2,5})()`),
	regexp.MustCompile(`(?i)listening on\s+(?:\S*:)?(\d{2,5})()\b`),
}

// addressIn is the address output says a server is on, as the user should
// open it, and its port: "" and 0 when it says none.
func addressIn(output string) (string, int) {
	for _, re := range addressPatterns {
		ms := re.FindAllStringSubmatch(output, -1)
		if len(ms) == 0 {
			continue
		}
		m := ms[len(ms)-1] // the latest: a server that moved port says so last
		port, err := strconv.Atoi(m[1])
		if err != nil || port <= 0 || port > 65535 {
			continue
		}
		path := strings.TrimRight(m[2], ".,;")
		return fmt.Sprintf("http://localhost:%d%s", port, path), port
	}
	return "", 0
}

// answers reports whether something accepts connections on this machine's port.
func answers(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), bgDialTimeout)
		if err == nil {
			_ = c.Close()
			return true
		}
	}
	return false
}

// freePortNear is a port nothing answers on and this process can listen on:
// the next few after port first, so the address stays familiar.
func freePortNear(port int) int {
	for p := port + 1; p <= port+50 && p < 65536; p++ {
		if answers(p) {
			continue
		}
		if ln, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(p))); err == nil {
			_ = ln.Close()
			return p
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

var numberRun = regexp.MustCompile(`\d+`)

// withPort replaces every number in line that is exactly old with new.
func withPort(line string, old, new int) string {
	o, n := strconv.Itoa(old), strconv.Itoa(new)
	return numberRun.ReplaceAllStringFunc(line, func(m string) string {
		if m == o {
			return n
		}
		return m
	})
}

// ---------------------------------------------------------------------------
// Starting one.
// ---------------------------------------------------------------------------

// bgLogDir is where background processes' logs are written.
func bgLogDir() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cache, "mochiii", "background")
}

// keepRunningSaid is run_command's description of keep_running.
const keepRunningSaid = "To START SOMETHING THAT KEEPS RUNNING -- a dev server (npm start, npm run dev, vite, flask run, " +
	"python -m http.server, rails server), a backend, a watcher -- set keep_running (and port, when you know it): " +
	"it starts in the background in the user's real project, on a free port if that one is taken, and returns " +
	"once it is serving, with its address to give the user. Do not use &, nohup or start for that, and do not " +
	"tell the user to run it themselves. The background tool shows what it printed later, and stops it."

// startBackground is run_command with keep_running: started detached in the
// real project, waited on until it answers, prints its address, or ends.
func (s *Server) startBackground(ctx context.Context, args runCommandArgs, proposals *proposalSink) (mcp.Result, error) {
	line := strings.TrimSpace(args.Command)
	if line == "" {
		return toolError("no command was given")
	}
	dir, err := s.runCommandDir(args.Cwd)
	if err != nil {
		return toolError("not run: %v", err)
	}
	shown := "the project folder"
	if c := strings.TrimSpace(args.Cwd); c != "" && c != "." {
		shown = filepath.ToSlash(c)
	}
	// A SWARM WRITER'S SERVER serves its own copy, with its own TMPDIR and
	// PORT, and stops when the writer ends (swarmwriter.go).
	writer := swarmWriterFrom(ctx)
	if writer != nil {
		if dir, err = writer.copy.commandDir(args.Cwd); err != nil {
			return toolError("not run: %v", err)
		}
	}
	set := &s.background
	asked := line
	line, private := keptPrivate(line) // serverlines.go
	for _, p := range set.runningOnes() {
		if p.dir == dir && p.asked == asked {
			return mcp.Result{Content: "Not started again: it is already running.\n" + p.status() +
				"\nThe background tool shows what it printed, and stops it."}, nil
		}
	}
	if n := len(set.runningOnes()); n >= bgMaxRunning {
		return toolError("not started: %d processes are already running in the background (the background tool "+
			"lists them); stop one with it first", n)
	}

	port, moved, note := args.Port, 0, ""
	if port <= 0 {
		port = portInCommand(line)
	}
	if port <= 0 && writer != nil {
		port = writer.env.port
	}
	if port > 0 && answers(port) {
		holder := "another program"
		for _, p := range set.runningOnes() {
			if p.port == port || strings.HasSuffix(p.address(), fmt.Sprintf(":%d", port)) {
				holder = p.id + " (`" + truncateForClient(p.command, 60) + "`, which you started)"
			}
		}
		if free := freePortNear(port); free > 0 {
			moved, line = port, withPort(line, port, free)
			note = fmt.Sprintf("Port %d is taken by %s, so this was started on port %d instead: PORT=%d was set, "+
				"and %d in the command became %d. ", moved, holder, free, free, moved, free)
			port = free
		}
	}

	var env []string
	if writer != nil {
		env = append(env, writer.env.vars()...) // its PORT, if it has another, follows below
	}
	if port > 0 {
		env = append(env, "PORT="+strconv.Itoa(port))
	}
	if private {
		note += keptPrivateNote
	}
	p := &bgProcess{command: line, asked: asked, dir: dir, shownDir: shown, port: port, env: env, agent: writer != nil}
	if proposals != nil {
		p.clientPID = proposals.clientPID
	}
	if err := p.launch(); err != nil {
		return toolError("the command could not be started: %v%s", err, startFailureHint(err))
	}
	set.add(p)
	if writer != nil {
		writer.onBackground(p)
	}
	set.watchClient(p.clientPID, s.logger.Printf)
	s.logger.Printf("agent: background %s started in %s: %s", p.id, dir, truncateForClient(line, 200))

	ready := s.waitUntilServing(ctx, p, withinDeadline(ctx, p.startWait(args.WaitSeconds)))
	return mcp.Result{Content: note + startedReport(p, ready)}, nil
}

// startWait is how long a start waits for p to serve; seconds is the caller's
// own wish, 0 for none.
func (p *bgProcess) startWait(seconds int) time.Duration {
	switch {
	case seconds > 0:
		return min(time.Duration(seconds)*time.Second, bgMaxWait)
	case p.port > 0:
		return bgWaitForPort
	}
	return bgWaitNoPort
}

// launch starts p's command, detached, with its output kept and logged.
func (p *bgProcess) launch() error {
	out := &bgOutput{}
	if logs := bgLogDir(); logs != "" && os.MkdirAll(logs, 0o700) == nil {
		if f, err := os.CreateTemp(logs, time.Now().Format("20060102-150405")+"-*.log"); err == nil {
			out.log, out.logPath = f, f.Name()
		}
	}
	cmd := backgroundCommand(p.command, append(runCommandEnv(), p.env...)) // bgprocess_unix.go, bgprocess_windows.go
	cmd.Dir = p.dir
	cmd.Stdin = nil // nothing can be typed into it
	cmd.Stdout, cmd.Stderr = out, out
	tree, err := startBackgroundTree(cmd)
	if err != nil {
		out.close()
		return err
	}
	p.started, p.tree, p.out, p.done = time.Now(), tree, out, make(chan struct{})
	if p.first.IsZero() {
		p.first = p.started
	}
	go func() {
		err := cmd.Wait()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			code = -1
		}
		p.mu.Lock()
		p.exitCode, p.ended = code, time.Now()
		p.mu.Unlock()
		tree.release()
		out.close()
		close(p.done)
	}()
	return nil
}

// waitUntilServing waits until p answers on its port, prints an address that
// answers (or keeps printing one), or ends, within wait. It reports whether
// it is serving.
func (s *Server) waitUntilServing(ctx context.Context, p *bgProcess, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	var printedAt time.Time
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if p.port > 0 && answers(p.port) {
			if u, _ := addressIn(p.out.text()); u != "" {
				p.setAddress(u)
			} else {
				p.setAddress(fmt.Sprintf("http://localhost:%d", p.port))
			}
			return true
		}
		if u, port := addressIn(p.out.text()); u != "" {
			if answers(port) {
				p.setAddress(u)
				return true
			}
			if printedAt.IsZero() {
				printedAt = time.Now()
			} else if time.Since(printedAt) > bgAddressSettling {
				p.setAddress(u)
				return false
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-p.done:
			return false
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}

func (p *bgProcess) setAddress(u string) {
	p.mu.Lock()
	p.url = u
	p.mu.Unlock()
}

// bgLastLines is the end of output, at most n lines.
func bgLastLines(output string, n int) string {
	output = strings.TrimRight(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	lines := strings.Split(output, "\n")
	if len(lines) > n {
		lines = append([]string{fmt.Sprintf("[%d earlier lines not shown]", len(lines)-n)}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}

// startedReport is what the model is told after a start.
func startedReport(p *bgProcess, ready bool) string {
	var b strings.Builder
	output := bgLastLines(p.out.text(), 30)
	if output == "" {
		output = "(no output yet)"
	}
	if !p.running() {
		p.mu.Lock()
		code := p.exitCode
		p.mu.Unlock()
		fmt.Fprintf(&b, "It did NOT keep running: `%s` exited with code %d. Its output:\n%s\n", p.command, code, output)
		b.WriteString("Fix what it says (a missing dependency, a port in use, a wrong folder) and start it again.")
		return b.String()
	}
	fmt.Fprintf(&b, "Started in the background as %s: `%s` in %s (the user's real project, which has only the edits "+
		"they have accepted -- or that auto-approve wrote).\n", p.id, p.command, p.shownDir)
	switch u := p.address(); {
	case ready && u != "":
		fmt.Fprintf(&b, "It is serving at %s (it accepted a connection). Give the user that address to open.\n"+
			"BEFORE YOU SAY IT WORKS, open it with web_fetch (or curl, with run_command): for a page it also reports what did not "+
			"load, JavaScript errors and a screenshot, with this turn's edits in it. Fix what it finds and look again.\n", u)
		if p.openToNetwork() {
			b.WriteString(openToNetworkNote)
		}
	case u != "":
		fmt.Fprintf(&b, "It printed the address %s, but nothing answered there yet: check it with web_fetch, or run_command (curl -sS "+
			u+"), before telling the user it works.\n", u)
	case p.port > 0:
		fmt.Fprintf(&b, "It is still starting: nothing answers on port %d yet. Check it with web_fetch, or run_command (curl -sS "+
			"http://localhost:%d/), before telling the user it works.\n", p.port, p.port)
	default:
		b.WriteString("It is running; it has not printed an address yet. From the next question on, the background tool shows what it printed.\n")
	}
	fmt.Fprintf(&b, "Its output so far:\n%s\n", output)
	b.WriteString("It keeps running after this call and this turn -- until the background tool stops it (offered from the next question on), the user quits " +
		"Mochiii, or it exits. Do not start it again; a dev server reloads changed files by itself.")
	if p.out.logPath != "" {
		fmt.Fprintf(&b, " Its full output is written to %s.", p.out.logPath)
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// The tools.
// ---------------------------------------------------------------------------

// backgroundTools is the background tool, offered only while this daemon has
// something run_command keep_running started (running or ended): a menu slot
// is measured and scarce (defaultMaxAdvertisedTools), and an ordinary turn has
// nothing for it to show. The turn that starts a server is told how to check it
// without it (startedReport); from the next question on it is there.
func (s *Server) backgroundTools() []mcp.Builtin {
	if len(s.background.everyProc()) == 0 {
		return nil
	}
	return []mcp.Builtin{{
		Tool: mcp.Tool{
			Name: bgToolName,
			Description: "What run_command keep_running started (dev servers, backends, watchers): without id, " +
				"lists them; with id, whether it is still running, its address and its latest output; with id and " +
				`stop, stops it and everything it started (id "all": every one); with id and restart, stops it and starts ` +
				`the same command again on the same port (after a change it does not pick up by itself).`,
			Schema: schema(`{"type":"object","properties":{` +
				`"id":{"type":"string","description":"The process, as its start named it (s1, s2...)."},` +
				`"stop":{"type":"boolean","description":"Stop it."},` +
				`"restart":{"type":"boolean","description":"Stop it and start it again."},` +
				`"lines":{"type":"integer","minimum":1,"description":"How many of its last output lines (default ` +
				strconv.Itoa(bgOutputLines) + `, at most ` + strconv.Itoa(bgMaxOutputLines) + `)."}},` +
				`"additionalProperties":false}`),
			LaunchesSubprocess: true, // a restart
		},
		Launch: s.backgroundLaunch, // serverlines.go
		Handler: func(ctx context.Context, raw json.RawMessage) (mcp.Result, error) {
			return s.builtinBackground(ctx, raw)
		},
	}}
}

// builtinBackground is the background tool: a listing, one process's output,
// or a stop.
func (s *Server) builtinBackground(ctx context.Context, raw json.RawMessage) (mcp.Result, error) {
	var args struct {
		ID      string `json:"id"`
		Stop    bool   `json:"stop"`
		Restart bool   `json:"restart"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &args) != nil {
		return toolError("the arguments were not a valid JSON object")
	}
	if args.Stop {
		return s.builtinStopBackground(raw)
	}
	if args.Restart {
		return s.restartTool(ctx, strings.TrimSpace(args.ID)) // serverlines.go
	}
	return s.builtinBackgroundOutput(raw)
}

func (s *Server) builtinBackgroundOutput(raw json.RawMessage) (mcp.Result, error) {
	var args struct {
		ID    string `json:"id"`
		Lines int    `json:"lines"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &args) != nil {
		return toolError("the arguments were not a valid JSON object")
	}
	if strings.TrimSpace(args.ID) == "" {
		procs := s.background.everyProc()
		if len(procs) == 0 {
			return mcp.Result{Content: "Nothing was started in the background (run_command with keep_running starts something there).", Empty: true}, nil
		}
		lines := make([]string, 0, len(procs))
		for _, p := range procs {
			lines = append(lines, "- "+p.status())
		}
		return mcp.Result{Content: "Started in the background:\n" + strings.Join(lines, "\n")}, nil
	}
	p := s.background.procNamed(strings.TrimSpace(args.ID))
	if p == nil {
		return toolError("no background process is called %q (background without id lists them)", args.ID)
	}
	n := args.Lines
	if n <= 0 {
		n = bgOutputLines
	}
	n = min(n, bgMaxOutputLines)
	p.findAddress() // devservers.go
	output := bgLastLines(p.out.text(), n)
	if output == "" {
		output = "(no output)"
	}
	return mcp.Result{Content: p.status() + "\nIts latest output:\n" + output}, nil
}

func (s *Server) builtinStopBackground(raw json.RawMessage) (mcp.Result, error) {
	var args struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &args) != nil || strings.TrimSpace(args.ID) == "" {
		return toolError("give the id of the process to stop (background without id lists them)")
	}
	var targets []*bgProcess
	if strings.EqualFold(strings.TrimSpace(args.ID), "all") {
		targets = s.background.runningOnes()
	} else if p := s.background.procNamed(strings.TrimSpace(args.ID)); p != nil {
		targets = []*bgProcess{p}
	} else {
		return toolError("no background process is called %q (background without id lists them)", args.ID)
	}
	var done []string
	for _, p := range targets {
		if !p.running() {
			done = append(done, p.status()+" (it had already ended)")
			continue
		}
		p.stop()
		s.logger.Printf("agent: background %s stopped", p.id)
		done = append(done, p.status())
	}
	if len(done) == 0 {
		return mcp.Result{Content: "Nothing was running in the background.", Empty: true}, nil
	}
	return mcp.Result{Content: "Stopped:\n- " + strings.Join(done, "\n- ")}, nil
}

// withRunningBackground tells a turn what earlier turns left running, so it is
// checked or stopped rather than started again.
func (s *Server) withRunningBackground(offered bool, messages []chatMessage) []chatMessage {
	running := s.background.runningOnes()
	if !offered || len(running) == 0 {
		return messages
	}
	sort.Slice(running, func(i, j int) bool { return running[i].started.Before(running[j].started) })
	lines := make([]string, 0, len(running))
	for _, p := range running {
		lines = append(lines, "- "+p.status())
	}
	return withSystemNote(messages, "STILL RUNNING IN THE BACKGROUND, started with run_command keep_running "+
		"earlier in this conversation:\n"+strings.Join(lines, "\n")+"\nDo not start these again: "+
		"the background tool shows what they printed, or stops one.")
}

// offersTool reports whether the turn's registry offers a built-in tool.
func offersTool(ctx context.Context, registry *mcp.Registry, tool string) bool {
	if registry == nil {
		return false
	}
	_, policy, err := registry.Lookup(ctx, mcp.BuiltinServerName+mcp.QualifiedNameSeparator+tool)
	return err == nil && policy != mcp.PolicyDeny
}

// keepsRunning reports a run_command call with keep_running, and its arguments.
func keepsRunning(raw json.RawMessage) (runCommandArgs, bool) {
	var args runCommandArgs
	if json.Unmarshal(raw, &args) != nil {
		return args, false
	}
	return args, args.KeepRunning
}
