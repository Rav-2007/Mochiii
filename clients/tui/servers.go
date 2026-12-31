package tui

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"mochiii/protocol"
)

// THE SERVERS THE AGENT STARTED, FOR THE PERSON (owner, 2026-12-30: "when the
// local server starts, if the user clicks on the localhost:8080 then it must
// redirect to it"; and, asked: "open the browser automatically").
//
//   - The first time a server of this window has a page, the browser opens on
//     it. Once: a restart does not open another tab.
//   - While one runs, the row under the prompt names it: "● localhost:8000 ·
//     ctrl+o open". A key, because a plain click cannot open anything here: the
//     mouse is the terminal's (ADR-001), and taking it would end drag-to-copy.
//   - /servers lists them, and opens, restarts or stops one.
//
// THE DAEMON IS ASKED (protocol/devservers.go): after a command of the turn has
// ended, and every serversPoll while a server of this window runs, so the row
// goes when the server does. Nothing is asked in a session that starts none.
//
// WHAT CAN BE OPENED is an http(s) address on this machine and nothing else
// (localAddress): the address comes from text a program printed.

const (
	serversPoll = 3 * time.Second
	// serverRowRest is the room the rest of the row under the prompt needs for
	// the server to be named before it: "auto-approve off (ctrl+space)".
	serverRowRest = 30
)

// serversUI is what this client knows of the daemon's servers.
type serversUI struct {
	list []protocol.DevServer
	// opened is every server the browser was opened on by itself, by serverKey.
	opened map[string]bool
	// polling is a poll waiting to happen; asking, one on its way.
	polling, asking bool
	// open opens an address in the browser: openInBrowser in the real program,
	// nil in a model built by a test, which then opens nothing.
	open func(string) error
	// auto is whether a browser would open on the screen in front of the person.
	auto bool
}

// devServersMsg is the daemon's answer. action is what the person asked for
// ("" when nobody did), and id which one.
type devServersMsg struct {
	action, id string
	resp       protocol.DevServersResponse
	err        error
}

// serversTickMsg is time to ask again.
type serversTickMsg struct{}

// browserFailedMsg says an address could not be opened.
type browserFailedMsg struct {
	address string
	err     error
}

var errDaemonPredatesServers = errors.New("the running daemon is older than this client and cannot show its servers — restart it")

// sendDevServers is one round trip to the daemon.
func sendDevServers(clientName string, req protocol.DevServersRequest) (protocol.DevServersResponse, error) {
	var resp protocol.DevServersResponse
	sess, err := connectToDaemon(clientName)
	if err != nil {
		return resp, err
	}
	defer func() { _ = sess.Close() }()
	if !hasFeature(sess.handshake, protocol.FeatureDevServers) {
		return resp, errDaemonPredatesServers
	}
	req.ProtocolVersion, req.DevServers = protocol.ProtocolVersion, true
	if err := sess.enc.Encode(req); err != nil {
		return resp, fmt.Errorf("sending the request: %w", err)
	}
	if err := sess.dec.Decode(&resp); err != nil {
		return resp, fmt.Errorf("reading the answer: %w", err)
	}
	return resp, nil
}

// askServers performs it off the UI thread. said is what the person typed
// after /servers, "" when nobody did.
func askServers(clientName, said string, req protocol.DevServersRequest) tea.Cmd {
	return func() tea.Msg {
		resp, err := sendDevServers(clientName, req)
		return devServersMsg{action: said, id: req.ID, resp: resp, err: err}
	}
}

// watchServers runs after every message (Update, inline.go): it asks the
// daemon once a command of the turn has ended.
func (m *chatModel) watchServers(msg tea.Msg, cmd *tea.Cmd) bool {
	am, ok := msg.(toolActivityMsg)
	if !ok || m.servers.asking || am.activity.Agent != "" {
		return false
	}
	a := am.activity
	if a.Phase != protocol.ToolPhaseSucceeded || (a.Tool != "run_command" && a.Tool != "background") {
		return false
	}
	m.servers.asking = true
	*cmd = tea.Batch(*cmd, askServers(m.clientName, "", protocol.DevServersRequest{}))
	return true
}

func (m chatModel) handleServersTick() (tea.Model, tea.Cmd) {
	m.servers.polling = false
	if m.servers.asking {
		return m, nil // its answer starts the next wait
	}
	m.servers.asking = true
	return m, askServers(m.clientName, "", protocol.DevServersRequest{})
}

// handleDevServers takes the daemon's answer: opens a page that is new, keeps
// watching while one runs, and replies to /servers.
func (m chatModel) handleDevServers(msg devServersMsg) (tea.Model, tea.Cmd) {
	if msg.action == "" {
		m.servers.asking = false
	}
	if msg.err != nil {
		if msg.action == "" {
			m.servers.list = nil // nothing is claimed about a daemon that cannot be asked
			return m, nil
		}
		return m.sayLocally("servers: " + msg.err.Error())
	}
	m.servers.list = msg.resp.Servers
	var cmds []tea.Cmd
	running := false
	for _, s := range m.servers.list {
		if !m.ownServer(s) {
			continue
		}
		running = true
		if key := serverKey(s); s.Page && !m.servers.opened[key] {
			opened := map[string]bool{key: true} // a copy: models are values, and share maps
			for k := range m.servers.opened {
				opened[k] = true
			}
			m.servers.opened = opened
			if m.servers.auto {
				cmds = append(cmds, m.openAddress(s.URL))
			}
		}
	}
	if running && !m.servers.polling {
		m.servers.polling = true
		cmds = append(cmds, tea.Tick(serversPoll, func(time.Time) tea.Msg { return serversTickMsg{} }))
	}
	if msg.action == "open" {
		next, cmd := m.openNamed(msg.id)
		return next, tea.Batch(append(cmds, cmd)...)
	}
	if msg.action != "" {
		next, _ := m.sayLocally(m.serversReply(msg))
		return next, tea.Batch(cmds...)
	}
	return m, tea.Batch(cmds...)
}

// ownServer reports a running server that a question of this window started
// (not a swarm worker's, which tests its own copy with it).
func (m chatModel) ownServer(s protocol.DevServer) bool {
	return s.Running && !s.Agent && s.ClientPID == os.Getpid()
}

func serverKey(s protocol.DevServer) string { return fmt.Sprintf("%s@%d", s.ID, s.StartedMS) }

// shownServer is the server the row under the prompt names and ctrl+o opens:
// the latest of this window with a page, or else with an address.
func (m chatModel) shownServer() (protocol.DevServer, bool) {
	var best protocol.DevServer
	found := false
	for _, s := range m.servers.list {
		if !m.ownServer(s) || localAddress(s.URL) == "" {
			continue
		}
		if !found || (s.Page && !best.Page) || (s.Page == best.Page && s.StartedMS >= best.StartedMS) {
			best, found = s, true
		}
	}
	return best, found
}

// serverKeyPressed is ctrl+o, while there is something for it to open.
func (m chatModel) serverKeyPressed(msg tea.Msg) (tea.Cmd, bool) {
	if key, is := msg.(tea.KeyMsg); !is || key.Type != tea.KeyCtrlO {
		return nil, false
	}
	s, ok := m.shownServer()
	if !ok {
		return nil, false
	}
	return m.openAddress(s.URL), true
}

// openNamed is /servers open: the one named, or the one the row names.
func (m chatModel) openNamed(id string) (tea.Model, tea.Cmd) {
	s, found := m.shownServer()
	if id == "" && !found {
		return m.sayLocally("servers: none of this window's servers has an address to open.")
	}
	if id != "" {
		i := slices.IndexFunc(m.servers.list, func(each protocol.DevServer) bool { return each.ID == id })
		if i < 0 {
			return m.sayLocally("servers: no server is called " + oneCleanLine(id) + "\n\n" + serversTable(m.servers.list, time.Now()))
		}
		s = m.servers.list[i]
	}
	if !s.Running || localAddress(s.URL) == "" {
		return m.sayLocally("servers: " + s.ID + " has nothing to open: it is not running, or gave no address yet.")
	}
	next, _ := m.sayLocally("Opening " + s.URL)
	return next, m.openAddress(s.URL)
}

// openAddress opens a local address in the browser, off the UI thread.
func (m chatModel) openAddress(address string) tea.Cmd {
	target, open := localAddress(address), m.servers.open
	if target == "" || open == nil {
		return nil
	}
	return func() tea.Msg {
		if err := open(target); err != nil {
			return browserFailedMsg{address: target, err: err}
		}
		return nil
	}
}

func (m chatModel) handleBrowserFailed(msg browserFailedMsg) (tea.Model, tea.Cmd) {
	m.appendTurn(turn{role: roleSystem, text: fmt.Sprintf("the browser could not be opened (%v) — open %s yourself, or %s it", msg.err, msg.address, linkKey())})
	m.refreshViewport()
	return m, nil
}

// localAddress is address if it is an http(s) one on this machine that may be
// opened or linked, else "".
func localAddress(address string) string {
	target := hyperlinkTarget(address)
	u, err := url.Parse(target)
	if target == "" || err != nil || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return target
	}
	return ""
}

// shortAddress is an address as a person says it: localhost:8000/admin.
func shortAddress(address string) string {
	_, rest, ok := strings.Cut(address, "://")
	if !ok {
		rest = address
	}
	return strings.TrimSuffix(rest, "/")
}

var serverDotStyle = lipgloss.NewStyle().Foreground(colorGreen)

// serverChip is the running server at the start of the row under the prompt,
// "" when there is none.
func (m chatModel) serverChip() string {
	s, ok := m.shownServer()
	if !ok {
		return ""
	}
	return serverDotStyle.Render("●") + " " + statusModelStyle.Render(shortAddress(s.URL)) + statusLineStyle.Render(" · ") + renderKeys("ctrl+o open")
}

const serversUsage = "/servers open <id> · /servers restart <id> · /servers stop <id> (or all)"

// serversCommand is /servers and what follows it.
func (m chatModel) serversCommand(args string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		return m, askServers(m.clientName, protocol.DevServersList, protocol.DevServersRequest{})
	}
	id := ""
	if len(fields) > 1 {
		id = fields[1]
	}
	switch action := fields[0]; {
	case len(fields) > 2:
	case action == "open":
		return m, askServers(m.clientName, action, protocol.DevServersRequest{ID: id})
	case (action == protocol.DevServersStop || action == protocol.DevServersRestart) && id != "":
		return m, askServers(m.clientName, action, protocol.DevServersRequest{Action: action, ID: id})
	}
	return m.sayLocally("servers: " + serversUsage)
}

// serversReply is what /servers says, from the list as it now stands.
func (m chatModel) serversReply(msg devServersMsg) string {
	if msg.resp.Error != "" {
		return "servers: " + msg.resp.Error + "\n\n" + serversTable(m.servers.list, time.Now())
	}
	return serversTable(m.servers.list, time.Now())
}

// serversTable lists servers, the running ones first.
func serversTable(list []protocol.DevServer, now time.Time) string {
	if len(list) == 0 {
		return "No servers. Ask for one (\"run it\"), and it is listed here while it runs."
	}
	var running, ended []string
	for _, s := range list {
		where := "no address yet"
		if s.URL != "" {
			where = shortAddress(s.URL)
		}
		state := "running " + shortDuration(now.Sub(time.UnixMilli(s.StartedMS)))
		switch {
		case s.Stopped && !s.Running:
			state = "stopped"
		case !s.Running:
			state = fmt.Sprintf("ended by itself, exit code %d", s.ExitCode)
		}
		if s.Running && s.Network {
			state += " · other devices on your network can open it"
		}
		if s.Agent {
			state += " · a swarm worker's"
		}
		line := fmt.Sprintf("  %s  %s · %s\n      %s · in %s", s.ID, where, state, oneCleanLine(s.Command), oneCleanLine(s.Dir))
		if !s.Running && s.LogPath != "" {
			line += "\n      its output: " + s.LogPath
		}
		if s.Running {
			running = append(running, "●"+line[1:])
		} else {
			ended = append(ended, "○"+line[1:])
		}
	}
	return "Servers\n" + strings.Join(append(running, ended...), "\n") + "\n\n" + serversUsage
}

func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}
