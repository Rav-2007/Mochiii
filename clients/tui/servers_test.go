package tui

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"mochiii/protocol"
)

// linksIn is every link a drawn answer has, its pieces joined, by target.
func linksIn(t *testing.T, answer string, width int) map[string]string {
	t.Helper()
	var out string
	withColorProfile(t, termenv.ANSI256, func() { out = renderAnswer(answer, width) })
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if why := badHyperlinks(line); why != "" {
			t.Fatalf("%s: %q", why, line)
		}
		spans, _ := hyperlinkSpans(line)
		for _, s := range spans {
			got[s.target] += s.text
		}
	}
	return got
}

// AN ADDRESS IS A LINK WHEREVER THE MODEL WRITES IT (addresslink.go; the
// owner's screenshot, 2026-12-30: a localhost address in a code block).
//
// Neuter check: have addWord add s as it is, and every case fails.
func TestAnAddressInPlainTextIsALink(t *testing.T) {
	for answer, want := range map[string]map[string]string{
		"Open localhost:8080 now.":                          {"http://localhost:8080": "localhost:8080"},
		"Open `localhost:8080/admin`.":                      {"http://localhost:8080/admin": "localhost:8080/admin"},
		"**Open:**\n```\nhttp://localhost:8000/i.html\n```": {"http://localhost:8000/i.html": "http://localhost:8000/i.html"},
		"see (http://127.0.0.1:3000/a_(b)), then":           {"http://127.0.0.1:3000/a_(b)": "http://127.0.0.1:3000/a_(b)"},
		"at 127.0.0.1:5173, or https://a.dev/x?y=1.":        {"http://127.0.0.1:5173": "127.0.0.1:5173", "https://a.dev/x?y=1": "https://a.dev/x?y=1"},
		// Cut into pieces by markdown, which looks for emphasis at _ and *.
		"http://localhost:8000/my_page.html": {"http://localhost:8000/my_page.html": "http://localhost:8000/my_page.html"},
		"**http://localhost:8000/a_b**":      {"http://localhost:8000/a_b": "http://localhost:8000/a_b"},
		"localhost:80/a,http://a.dev/b_c:x":  {"http://localhost:80/a,http://a.dev/b_c:x": "localhost:80/a,http://a.dev/b_c:x"},
		"[docs](https://x.dev/a_b) is odd.":  {"https://x.dev/a_b": "https://x.dev/a_b"},
		// Not addresses, or not ones this program may say more about.
		"example.com:8080, mylocalhost:8080, localhost:8080x, localhost:1": {},
		"10.127.0.0.1:8080 and a.localhost:80 and x@localhost:8080":        {},
		"the file main.go:42 and std::vector and http:// alone":            {},
	} {
		got := linksIn(t, answer, 100)
		if len(got) != len(want) {
			t.Errorf("%q links %v, want %v", answer, got, want)
		}
		for target, text := range want {
			if got[target] != text {
				t.Errorf("%q: %q is drawn as the link %q, want %q", answer, target, got[target], text)
			}
		}
	}
}

// A BARE ADDRESS THAT WRAPS OPENS WHOLE, as a marked one does.
func TestAWrappedBareAddressOpensWhole(t *testing.T) {
	const address = "http://localhost:8000/a/very/long/path/that/does/not/fit/in/forty/columns.html"
	if got := linksIn(t, "Open "+address, 40); got[address] != address {
		t.Errorf("the pieces linked spell %q", got[address])
	}
}

func devServer(id string, change func(*protocol.DevServer)) protocol.DevServer {
	s := protocol.DevServer{ID: id, Command: "python3 -m http.server 8000", Dir: "medical-portal",
		URL: "http://localhost:8000/", Page: true, Running: true, StartedMS: 1, ClientPID: os.Getpid()}
	if change != nil {
		change(&s)
	}
	return s
}

// serverModel is a sized chat whose browser records what it was asked to open.
func serverModel(t *testing.T, width int) (chatModel, *[]string) {
	t.Helper()
	var opened []string
	m := newChatModel("test", "/w", "/w", nil)
	m.servers.open = func(address string) error { opened = append(opened, address); return nil }
	m.servers.auto = true
	next, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
	m = next.(chatModel)
	m.state = stateIdle
	m.turns = []turn{{role: roleUser, text: "run it"}, {role: roleAssistant, text: "ok"}}
	return m, &opened
}

// serversAnswer gives the model the daemon's answer and runs what it asks for, but
// for a wait: a tea.Tick blocks until it is time.
func serversAnswer(t *testing.T, m chatModel, msg devServersMsg) chatModel {
	t.Helper()
	polling := m.servers.polling
	m.servers.polling = true // no wait is started, so every command below ends
	next, cmd := m.Update(msg)
	m = next.(chatModel)
	m.servers.polling = polling
	runAll(cmd)
	return m
}

func runAll(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			runAll(c)
		}
	}
}

func listing(servers ...protocol.DevServer) devServersMsg {
	return devServersMsg{resp: protocol.DevServersResponse{Servers: servers}}
}

// THE BROWSER OPENS BY ITSELF, ONCE PER SERVER (owner, 2026-12-30).
//
// Neuter checks: drop the opened map; drop ownServer; drop s.Page.
func TestTheBrowserOpensOnceForAServerOfThisWindow(t *testing.T) {
	m, opened := serverModel(t, 120)
	m = serversAnswer(t, m, listing(devServer("s1", nil)))
	m = serversAnswer(t, m, listing(devServer("s1", nil)))
	if want := []string{"http://localhost:8000/"}; !slices.Equal(*opened, want) {
		t.Fatalf("opened %q, want %q", *opened, want)
	}
	_ = serversAnswer(t, m, listing(devServer("s1", nil), devServer("s2", func(s *protocol.DevServer) { s.URL = "http://localhost:3000" })))
	if len(*opened) != 2 || (*opened)[1] != "http://localhost:3000" {
		t.Fatalf("a second server opened %q", *opened)
	}
	for name, change := range map[string]func(*protocol.DevServer){
		"an API has no page":        func(s *protocol.DevServer) { s.Page = false },
		"another window's":          func(s *protocol.DevServer) { s.ClientPID++ },
		"a swarm worker's":          func(s *protocol.DevServer) { s.Agent = true },
		"one that ended":            func(s *protocol.DevServer) { s.Running = false },
		"one not on this machine":   func(s *protocol.DevServer) { s.URL = "http://evil.example/" },
		"one hiding another's name": func(s *protocol.DevServer) { s.URL = "http://localhost:80@evil.example/" },
		"one that is no web page":   func(s *protocol.DevServer) { s.URL = "file:///etc/passwd" },
	} {
		m, opened := serverModel(t, 120)
		serversAnswer(t, m, listing(devServer("s1", change)))
		if len(*opened) != 0 {
			t.Errorf("%s: opened %q", name, *opened)
		}
	}
	m, opened = serverModel(t, 120)
	m.servers.auto = false // over SSH: no browser of the person's is on this machine
	serversAnswer(t, m, listing(devServer("s1", nil)))
	if len(*opened) != 0 {
		t.Errorf("opened %q with no screen for it", *opened)
	}
}

// THE ROW NAMES THE SERVER AND CTRL+O OPENS IT, also in the middle of an
// approval, which it does not answer. With no server the key is nothing.
func TestCtrlOOpensTheRunningServer(t *testing.T) {
	m, opened := serverModel(t, 120)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	runAll(cmd)
	if len(*opened) != 0 {
		t.Fatalf("ctrl+o opened %q with nothing running", *opened)
	}
	m = serversAnswer(t, next.(chatModel), listing(devServer("s1", nil)))
	if screen := ansi.Strip(m.View()); !strings.Contains(screen, "● localhost:8000 · ctrl+o open · auto-approve off") {
		t.Errorf("the row does not name the server:\n%s", screen)
	}
	*opened = nil
	paused, reply := pausedOn(m, laneBRequest())
	next, cmd = paused.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	runAll(cmd)
	if len(*opened) != 1 || next.(chatModel).state != stateToolApproval || len(reply) != 0 {
		t.Errorf("ctrl+o at a question: opened %q, state %v, %d answers", *opened, next.(chatModel).state, len(reply))
	}
	m = serversAnswer(t, m, listing(devServer("s1", func(s *protocol.DevServer) { s.Running, s.Stopped = false, true })))
	if strings.Contains(ansi.Strip(m.View()), "ctrl+o open") {
		t.Error("the row still names a server that stopped")
	}
}

// THE ROW STAYS ONE ROW, inside the window, at every width.
func TestTheServerRowFitsTheWindow(t *testing.T) {
	for _, width := range []int{30, 60, 80, 183} {
		m, _ := serverModel(t, width)
		plain := strings.Count(m.View(), "\n")
		m.autoApprove = true
		m = serversAnswer(t, m, listing(devServer("s1", nil)))
		view := m.View()
		if got := strings.Count(view, "\n"); got != plain {
			t.Errorf("width %d: %d rows with a server, %d without", width, got, plain)
		}
		for _, line := range strings.Split(view, "\n") {
			if w := ansi.StringWidth(line); w > width {
				t.Errorf("width %d: a row of %d columns: %q", width, w, ansi.Strip(line))
			}
		}
	}
}

// THE DAEMON IS ASKED WHEN A COMMAND OF THE TURN ENDS, and by nothing else.
func TestServersAreAskedForAfterACommand(t *testing.T) {
	for _, c := range []struct {
		a    protocol.ToolActivity
		want bool
	}{
		{protocol.ToolActivity{Tool: "run_command", Phase: protocol.ToolPhaseSucceeded}, true},
		{protocol.ToolActivity{Tool: "background", Phase: protocol.ToolPhaseSucceeded}, true},
		{protocol.ToolActivity{Tool: "run_command", Phase: protocol.ToolPhaseRunning}, false},
		{protocol.ToolActivity{Tool: "read_file", Phase: protocol.ToolPhaseSucceeded}, false},
		{protocol.ToolActivity{Tool: "run_command", Phase: protocol.ToolPhaseSucceeded, Agent: "w1"}, false},
	} {
		m, _ := serverModel(t, 80)
		m.streamCh = make(chan tea.Msg, 1)
		next, _ := m.Update(toolActivityMsg{activity: c.a})
		if got := next.(chatModel).servers.asking; got != c.want {
			t.Errorf("%+v: asked = %v, want %v", c.a, got, c.want)
		}
	}
}

func TestServersCommandReplies(t *testing.T) {
	m, opened := serverModel(t, 100)
	msg := listing(devServer("s1", nil), devServer("s2", func(s *protocol.DevServer) {
		s.Running, s.ExitCode, s.LogPath = false, 1, "/tmp/s2.log"
	}))
	msg.action = protocol.DevServersList
	m = serversAnswer(t, m, msg)
	said := m.turns[len(m.turns)-1].text
	for _, want := range []string{"● s1  localhost:8000 · running", "○ s2", "exit code 1", "/tmp/s2.log", serversUsage} {
		if !strings.Contains(said, want) {
			t.Errorf("/servers does not say %q:\n%s", want, said)
		}
	}
	*opened = nil
	msg.action, msg.id = "open", "s1"
	m = serversAnswer(t, m, msg)
	if len(*opened) != 1 {
		t.Errorf("/servers open s1 opened %q", *opened)
	}
	msg.id = "s9"
	m = serversAnswer(t, m, msg)
	if said := m.turns[len(m.turns)-1].text; !strings.Contains(said, "no server is called s9") || len(*opened) != 1 {
		t.Errorf("/servers open s9 said %q, opened %q", said, *opened)
	}
	next, _ := m.Update(browserFailedMsg{address: "http://localhost:8000/", err: errors.New("no xdg-open")})
	m = next.(chatModel)
	if said := m.turns[len(m.turns)-1].text; !strings.Contains(said, "http://localhost:8000/") {
		t.Errorf("a browser that failed to open said %q", said)
	}
}

func TestWhereABrowserWouldBeInFrontOfThePerson(t *testing.T) {
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	for _, c := range []struct {
		goos string
		env  func(string) string
		want bool
	}{
		{"linux", env("WAYLAND_DISPLAY", "wayland-0"), true},
		{"linux", env("DISPLAY", ":0"), true},
		{"linux", env(), false},
		{"linux", env("DISPLAY", ":10", "SSH_CONNECTION", "a b"), false},
		{"linux", env("WSL_DISTRO_NAME", "Ubuntu"), true},
		{"darwin", env(), true},
		{"darwin", env("SSH_TTY", "/dev/ttys1"), false},
		{"windows", env(), true},
	} {
		if got := browserOnThisScreen(c.goos, c.env); got != c.want {
			t.Errorf("%s: %v, want %v", c.goos, got, c.want)
		}
	}
}
