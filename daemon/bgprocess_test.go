package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"mochiii/daemon/mcp"
)

// bgServeRoleArg makes this test binary a stand-in dev server (TestMain): it
// listens on $PORT, says where as a dev server does, and serves until killed.
// "files" serves its folder; "exit N" instead prints a line and exits with N, a server that fails to start.
const bgServeRoleArg = "--bg-serve-role"

func bgServeRoleMain(args []string) int {
	if len(args) == 2 && args[0] == "exit" {
		fmt.Println("Error: something is wrong with this project")
		n, _ := strconv.Atoi(args[1])
		return n
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("PORT"))
	if err != nil {
		fmt.Println("could not listen:", err)
		return 1
	}
	fmt.Printf("\x1b[32mready\x1b[0m - Local: http://localhost:%d/\n", ln.Addr().(*net.TCPAddr).Port)
	if len(args) == 1 && args[0] == "files" { // a dev server: the files of the folder it was started in
		_ = http.Serve(ln, http.FileServer(http.Dir(".")))
		return 0
	}
	_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) }))
	return 0
}

// serveLine is the command line that runs the stand-in, quoted for this
// system's shell.
func serveLine(t *testing.T, role ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(append([]string{`"` + exe + `"`, bgServeRoleArg}, role...), " ")
}

func bgServer(t *testing.T) *Server {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Setenv("SHELL", "/bin/sh")
	}
	s := &Server{cfg: &Config{}, workspace: t.TempDir(), logger: quietLogger()}
	t.Cleanup(s.background.stopAll)
	return s
}

func freeTestPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func startBg(t *testing.T, s *Server, sink *proposalSink, args map[string]any) string {
	t.Helper()
	args["keep_running"] = true
	raw, _ := json.Marshal(args)
	res, err := s.builtinRunCommandIn(context.Background(), raw, sink)
	if err != nil || res.IsError {
		t.Fatalf("run_command keep_running: %v %s", err, res.Content)
	}
	return res.Content
}

func callTool(t *testing.T, call func(json.RawMessage) (mcp.Result, error), args map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(args)
	res, err := call(raw)
	if err != nil {
		t.Fatal(err)
	}
	return res.Content
}

// THE AGENT STARTS A SERVER AND MANAGES IT (bgprocess.go): keep_running
// returns once it answers, with its address; a second start of the same thing
// is refused; its output can be read; stopping it frees the port.
//
// Neuter check: route keep_running to the ordinary run (drop the keepsRunning
// case in builtinRunCommandIn) and the call waits for a server that never ends.
func TestAServerStartedToKeepRunningServesAndStops(t *testing.T) {
	s := bgServer(t)
	if tools := s.backgroundTools(); len(tools) != 0 {
		t.Fatalf("the background tool is offered with nothing started: %d tools", len(tools))
	}
	port := freeTestPort(t)
	out := startBg(t, s, nil, map[string]any{"command": serveLine(t), "port": port})
	want := fmt.Sprintf("serving at http://localhost:%d/", port)
	if !strings.Contains(out, want) || !strings.Contains(out, "Started in the background as s1") {
		t.Fatalf("the start did not report the address %q:\n%s", want, out)
	}
	if !answers(port) {
		t.Fatal("nothing answers on the port after a start said it was serving")
	}
	if again := startBg(t, s, nil, map[string]any{"command": serveLine(t), "port": port}); !strings.Contains(again, "Not started again") {
		t.Errorf("the same server was started twice:\n%s", again)
	}
	tools := s.backgroundTools()
	if len(tools) != 1 || tools[0].Tool.Name != bgToolName {
		t.Fatalf("the background tool is not offered once a server runs: %+v", tools)
	}
	background := func(raw json.RawMessage) (mcp.Result, error) { return tools[0].Handler(context.Background(), raw) }
	if got := callTool(t, background, map[string]any{"id": "s1"}); !strings.Contains(got, "ready - Local") ||
		strings.Contains(got, "\x1b[") || !strings.Contains(got, "running for") {
		t.Errorf("the background tool:\n%q", got)
	}
	if got := callTool(t, background, map[string]any{}); !strings.Contains(got, "s1:") {
		t.Errorf("the background tool without id does not list it:\n%s", got)
	}
	note := s.withRunningBackground(true, []chatMessage{{Role: "system", Content: "sys"}})
	if !strings.Contains(note[0].Content, "STILL RUNNING IN THE BACKGROUND") || !strings.Contains(note[0].Content, "s1:") {
		t.Errorf("a new turn is not told what is running:\n%s", note[0].Content)
	}
	if got := callTool(t, background, map[string]any{"id": "s1", "stop": true}); !strings.Contains(got, "stopped") {
		t.Errorf("a stop: %s", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for answers(port) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if answers(port) {
		t.Error("the port still answers after a stop")
	}
}

// A port another program holds: started on a free one instead, and told so.
func TestAServerWhosePortIsTakenMovesToAFreeOne(t *testing.T) {
	s := bgServer(t)
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	go func() {
		for {
			c, err := held.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := held.Addr().(*net.TCPAddr).Port
	out := startBg(t, s, nil, map[string]any{"command": serveLine(t), "port": port})
	m := regexp.MustCompile(`started on port (\d+) instead`).FindStringSubmatch(out)
	if !strings.Contains(out, fmt.Sprintf("Port %d is taken by another program", port)) || m == nil {
		t.Fatalf("the taken port was not said, or no other port chosen:\n%s", out)
	}
	if !strings.Contains(out, "serving at http://localhost:"+m[1]) {
		t.Errorf("the server is not serving on the port chosen (%s):\n%s", m[1], out)
	}
}

// A start that fails says so, with what it printed: no "it is serving".
func TestAServerThatExitsAtOnceIsReportedAsFailed(t *testing.T) {
	s := bgServer(t)
	out := startBg(t, s, nil, map[string]any{"command": serveLine(t, "exit", "3")})
	if !strings.Contains(out, "did NOT keep running") || !strings.Contains(out, "code 3") ||
		!strings.Contains(out, "something is wrong") {
		t.Errorf("a failed start was reported as:\n%s", out)
	}
}

// WHEN THE USER QUITS MOCHIII the servers its window started stop.
func TestServersStopWhenTheWindowThatStartedThemQuits(t *testing.T) {
	prev := bgClientPoll
	bgClientPoll = 100 * time.Millisecond
	t.Cleanup(func() { bgClientPoll = prev })
	s := bgServer(t)
	window := exec.Command(os.Args[0], bgServeRoleArg, "exit", "0")
	if err := window.Start(); err != nil {
		t.Fatal(err)
	}
	port := freeTestPort(t)
	startBg(t, s, &proposalSink{clientPID: window.Process.Pid}, map[string]any{"command": serveLine(t), "port": port})
	_ = window.Wait() // the window quits
	deadline := time.Now().Add(10 * time.Second)
	for answers(port) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if answers(port) {
		t.Error("the server outlived the window that started it")
	}
	// The port closes as the server dies; it is said to be stopped once the
	// daemon has collected it (cmd.Wait), a moment later. macOS CI read the
	// list in between: "running for 0s".
	var got string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		got = callTool(t, s.builtinBackgroundOutput, map[string]any{})
		if strings.Contains(got, "stopped") || time.Now().After(deadline) {
			break
		}
	}
	if !strings.Contains(got, "stopped") {
		t.Errorf("not said to be stopped:\n%s", got)
	}
}

func TestPortsAndAddressesAreReadFromWhatServersSay(t *testing.T) {
	for line, want := range map[string]int{
		"python3 -m http.server 8080":             8080,
		"npx vite --port 5173":                    5173,
		"npm start -- --port=4000":                4000,
		"PORT=3001 node server.js":                3001,
		"python manage.py runserver 0.0.0.0:8000": 8000,
		"flask run -p 5001":                       5001,
		"npm start":                               0,
		"mkdir -p build":                          0,
	} {
		if got := portInCommand(line); got != want {
			t.Errorf("portInCommand(%q) = %d, want %d", line, got, want)
		}
	}
	for output, want := range map[string]string{
		"  Local:            http://localhost:3000\n  On Your Network:  http://192.168.1.4:3000": "http://localhost:3000",
		"Serving HTTP on 0.0.0.0 port 8000 (http://0.0.0.0:8000/) ...":                           "http://localhost:8000/",
		" * Running on http://127.0.0.1:5000":                                                    "http://localhost:5000",
		"Server listening on port 4000":                                                          "http://localhost:4000",
		"compiling...":                                                                           "",
	} {
		if got, _ := addressIn(output); got != want {
			t.Errorf("addressIn(%q) = %q, want %q", output, got, want)
		}
	}
	if got := withPort("python3 -m http.server 8080 --bind 0.0.0.0", 8080, 8081); got != "python3 -m http.server 8081 --bind 0.0.0.0" {
		t.Errorf("withPort: %q", got)
	}
}

// withABackgroundProcess gives s one finished background process, so the
// background tool -- offered only while one exists -- is registered, the way
// withASavedTask registers recall.
func withABackgroundProcess(s *Server) {
	if len(s.background.everyProc()) > 0 {
		return
	}
	p := &bgProcess{command: "true", started: time.Now(), out: &bgOutput{}, done: make(chan struct{})}
	close(p.done)
	s.background.add(p)
}
