package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mochiii/protocol"
)

// THE PERSON'S SIDE OF run_command keep_running (protocol/devservers.go): what
// is running, where it answers, and stopping or restarting it. The model has
// the background tool (bgprocess.go); both act on the same backgroundSet.

const (
	// devPageTimeout bounds the one GET that says whether a server has a page.
	// A dev server compiles on its first request, so it is not short.
	devPageTimeout = 5 * time.Second
	// devPageTries is how many listings may ask again a server that gave no
	// answer at all.
	devPageTries = 6
	// devPortFree is how long a restart waits for the port the stopped one held.
	devPortFree = 5 * time.Second
)

// isDevServersRequest recognises the request by its discriminator.
func isDevServersRequest(raw json.RawMessage) bool {
	fields, ok := fieldsNaming(raw, "dev_servers")
	return ok && hasBoolKey(fields, "dev_servers")
}

// handleDevServersRaw decodes and answers a DevServersRequest.
func (s *Server) handleDevServersRaw(ctx context.Context, enc *json.Encoder, raw json.RawMessage) {
	var req protocol.DevServersRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		s.count(func(c *counters) { c.malformed.Add(1) })
		s.logger.Print("dev servers request decode error")
		return
	}
	resp := s.devServers(ctx, req)
	resp.ProtocolVersion = protocol.ProtocolVersion
	if err := enc.Encode(resp); err != nil {
		s.logger.Printf("dev servers response encode error: %v", err)
	}
}

func (s *Server) devServers(ctx context.Context, req protocol.DevServersRequest) protocol.DevServersResponse {
	var resp protocol.DevServersResponse
	switch req.Action {
	case "", protocol.DevServersList:
	case protocol.DevServersStop:
		targets := s.background.runningOnes()
		if !strings.EqualFold(req.ID, "all") {
			p := s.background.procNamed(req.ID)
			if p == nil {
				resp.Error = fmt.Sprintf("no server is called %q", req.ID)
				break
			}
			targets = []*bgProcess{p}
		}
		for _, p := range targets {
			p.stop()
			s.logger.Printf("background %s stopped by the user", p.id)
		}
	case protocol.DevServersRestart:
		p := s.background.procNamed(req.ID)
		if p == nil {
			resp.Error = fmt.Sprintf("no server is called %q", req.ID)
			break
		}
		if again, ready, err := s.restartBackground(ctx, p); err != nil {
			resp.Error = err.Error()
		} else if !ready && !again.running() {
			resp.Error = "it did not start again: " + bgLastLines(again.out.text(), 5)
		}
	default:
		resp.Error = fmt.Sprintf("unknown servers action %q", req.Action)
	}
	resp.Servers = []protocol.DevServer{}
	procs := s.background.everyProc()
	var asked sync.WaitGroup
	for _, p := range procs {
		asked.Add(1)
		go func() { defer asked.Done(); p.findAddress(); p.findPage(ctx) }()
	}
	asked.Wait()
	for _, p := range procs {
		resp.Servers = append(resp.Servers, p.shown())
	}
	return resp
}

// shown is p as a client is told about it.
func (p *bgProcess) shown() protocol.DevServer {
	running := p.running()
	p.mu.Lock()
	defer p.mu.Unlock()
	d := protocol.DevServer{
		ID: p.id, Command: truncateForClient(p.command, 200), Dir: p.shownDir, URL: p.url, Page: p.page,
		Running: running, Stopped: p.stopped, StartedMS: p.first.UnixMilli(), ClientPID: p.clientPID,
		Agent: p.agent, Network: p.network, LogPath: p.out.logPath,
	}
	if !running {
		d.ExitCode = p.exitCode
	}
	return d
}

// findAddress fills in the address of a server that was still starting when
// its start stopped waiting.
func (p *bgProcess) findAddress() {
	if !p.running() || p.address() != "" {
		return
	}
	if p.port > 0 && answers(p.port) {
		p.setAddress(fmt.Sprintf("http://localhost:%d", p.port))
		return
	}
	if u, port := addressIn(p.out.text()); u != "" && answers(port) {
		p.setAddress(u)
	}
}

// findPage asks p's address, once it has one, whether a browser gets a page
// there. Asked until it answers, at most devPageTries times.
func (p *bgProcess) findPage(ctx context.Context) {
	p.mu.Lock()
	address, ask := p.url, !p.pageKnown && p.pageTries < devPageTries
	if ask && address != "" {
		p.pageTries++
	}
	p.mu.Unlock()
	if !ask || address == "" || !p.running() {
		return
	}
	page, answered := servesPage(ctx, address)
	network := p.openToNetwork() // serverlines.go
	p.mu.Lock()
	p.network = network
	p.page, p.pageKnown = page, answered
	p.mu.Unlock()
}

// servesPage reports whether a GET of a local address answers with HTML, and
// whether it answered at all.
func servesPage(ctx context.Context, address string) (page, answered bool) {
	ctx, cancel := context.WithTimeout(ctx, devPageTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false, true
	}
	req.Header.Set("Accept", "text/html,*/*;q=0.1") // a dev server's fallback page is given only to a browser
	client := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true}, // no proxy: this machine is asked directly
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) > 5 || !isLocalHostname(next.URL) {
				return http.ErrUseLastResponse // it leads off this machine (a sign-in, say): a browser is what follows it
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return true, true
	}
	ctype := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	return resp.StatusCode < 400 && ctype != "" && isHTMLType(ctype), true
}

func isLocalHostname(u *url.URL) bool {
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

// restartBackground stops p if it is running and starts the same command
// again, in the same folder, on the same port, under the same id. ready is
// whether it answers.
func (s *Server) restartBackground(ctx context.Context, p *bgProcess) (again *bgProcess, ready bool, err error) {
	if p.agent { // the worker holds the process it started, and would leave the new one running
		return nil, false, fmt.Errorf("%s belongs to a swarm worker, which starts and stops it itself", p.id)
	}
	s.background.restarting.Lock()
	defer s.background.restarting.Unlock()
	if now := s.background.procNamed(p.id); now != nil {
		p = now // restarted by someone else while this waited
	}
	if n := len(s.background.runningOnes()); !p.running() && n >= bgMaxRunning {
		return nil, false, fmt.Errorf("not started: %d are already running; stop one first", n)
	}
	p.stop()
	if p.running() {
		return nil, false, fmt.Errorf("%s did not stop, so it was not started again", p.id)
	}
	for end := time.Now().Add(devPortFree); p.port > 0 && answers(p.port); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			return nil, false, fmt.Errorf("another program is using port %d now, so %s was not started again", p.port, p.id)
		}
	}
	again = &bgProcess{id: p.id, command: p.command, asked: p.asked, dir: p.dir, shownDir: p.shownDir, port: p.port,
		clientPID: p.clientPID, agent: p.agent, env: p.env, first: p.first}
	if err := again.launch(); err != nil {
		return nil, false, fmt.Errorf("the command could not be started: %w%s", err, startFailureHint(err))
	}
	s.background.replace(p, again)
	s.background.watchClient(again.clientPID, s.logger.Printf)
	s.logger.Printf("background %s restarted in %s: %s", again.id, again.dir, truncateForClient(again.command, 200))
	return again, s.waitUntilServing(ctx, again, withinDeadline(ctx, again.startWait(0))), nil
}

// replace puts next in old's place, under old's id.
func (b *backgroundSet) replace(old, next *bgProcess) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, p := range b.procs {
		if p == old {
			b.procs[i] = next
			return
		}
	}
	b.procs = append(b.procs, next)
}
