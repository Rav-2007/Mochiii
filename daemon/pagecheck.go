package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mochiii/daemon/guardproxy"
	"mochiii/daemon/mcp"
)

// THE AGENT LOOKS AT WHAT IT BUILT BEFORE IT SAYS IT WORKS (owner's plan,
// 2026-12-30). web_fetch refused every address on this computer, so an agent
// that made a page and started its server could only curl it: the HTML came
// back, and a missing stylesheet, a script that threw and a blank screen did
// not show.
//
// web_fetch on a server THIS DAEMON STARTED (keep_running, bgprocess.go) opens
// the page in the browser (webbrowser.go) and returns its status, what did not
// load, its JavaScript errors, its text and a screenshot.
//
// WHAT STAYS CLOSED. Every other port here: the daemon's, the user's own
// servers, a database. An own server is reached by its literal name (localhost,
// 127.0.0.1, ::1) and its port, both checked where the connection is made
// (localRoutes.dial); a name that merely resolves here goes to the guarded
// dialler and is refused, and so is a redirect or a page's request to any other
// port. The browser is the one web pages get: an empty profile, everything
// through the proxy, no downloads.
//
// THE TURN'S EDITS ARE NOT IN THE REAL PROJECT YET (stage.go), and the server
// serves the real project, so a page checked right after an edit would be the
// old one. While edits wait:
//
//   - a plain file server (python's http.server) is stood in for by one of our
//     own over the copy, for the length of the check;
//   - any other server is started a second time in the copy, on a free port, and
//     stopped after the check. That runs code nobody has reviewed, so it is
//     asked about like a command (checkLaunch) and judged like one by
//     auto-approve (autorule.go);
//   - where neither can be done, the result says the edits are not in the page.

const (
	checkTime        = 20 * time.Second // the plain request
	checkBrowserTime = 40 * time.Second // the browser: a dev server compiles on the first one
	checkStartWait   = 45 * time.Second // how long the second copy may take to serve
	checkMaxProblems = 25
	checkMaxHeight   = 2400 // of the screenshot, in CSS pixels
)

// webToolsFor is webTools with web_fetch able to check this turn's own servers.
func (s *Server) webToolsFor(proposals *proposalSink) []mcp.Builtin {
	tools := s.webTools()
	for i := range tools {
		if tools[i].Tool.Name != "web_fetch" {
			continue
		}
		tools[i].Handler = func(ctx context.Context, raw json.RawMessage) (mcp.Result, error) {
			return s.builtinWebFetchIn(ctx, raw, proposals)
		}
		if tools[i].Launch != nil {
			tools[i].Launch = func(raw json.RawMessage) mcp.LaunchPlan { return s.checkLaunch(raw, proposals) }
			if proposals != nil {
				tools[i].WorkDir = proposals.copyRoot // whose scripts the second server runs, for whoever judges it
			}
		}
	}
	return tools
}

// builtinWebFetchIn is web_fetch's handler in a turn: a check of a page this
// turn's own server serves, and the web for every other address.
func (s *Server) builtinWebFetchIn(ctx context.Context, raw json.RawMessage, proposals *proposalSink) (mcp.Result, error) {
	if address, p := s.ownServerCall(raw); p != nil {
		return s.checkOwnPage(ctx, address, p, proposals)
	}
	return s.builtinWebFetch(ctx, raw)
}

// ownServerCall is the address of a web_fetch call that names a running server
// this daemon started, and that server.
func (s *Server) ownServerCall(raw json.RawMessage) (string, *bgProcess) {
	var args struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &args) != nil {
		return "", nil
	}
	address := strings.TrimSpace(args.URL)
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || !isLocalHostname(u) {
		return "", nil
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = 80
	}
	u.User = nil
	return u.String(), s.ownServers()[port]
}

// ownServers is every running server this daemon started, by the port it
// answers on.
func (s *Server) ownServers() map[int]*bgProcess {
	out := map[int]*bgProcess{}
	for _, p := range s.background.runningOnes() {
		p.findAddress()
		if _, port := addressIn(p.address()); port > 0 {
			out[port] = p
		} else if p.port > 0 {
			out[p.port] = p
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Where a check may connect.
// ---------------------------------------------------------------------------

// localRoutes is where each port of an own server is reached on this computer:
// itself, or what stands in for it during a check.
type localRoutes map[int]int

func (r localRoutes) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errBlockedAddress
	}
	if !isLocalHostname(&url.URL{Host: net.JoinHostPort(host, port)}) {
		return browserDial()(ctx, network, addr) // the web, through the guard
	}
	n, _ := strconv.Atoi(port)
	to, own := r[n]
	if !own {
		return nil, errBlockedAddress
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(to)))
	if err != nil {
		conn, err = d.DialContext(ctx, "tcp", net.JoinHostPort("::1", strconv.Itoa(to)))
	}
	return conn, err
}

// ---------------------------------------------------------------------------
// The turn's edits.
// ---------------------------------------------------------------------------

// waitingEdits are the files this turn changed in its copy that the real
// project does not have yet.
func waitingEdits(proposals *proposalSink) []string {
	if proposals == nil || proposals.stage == nil {
		return nil
	}
	st := proposals.stage
	var waiting []string
	for _, rel := range st.changedPaths() {
		ours, exists, err := st.readCopyFile(rel, maxCheckpointBytes)
		if err != nil {
			waiting = append(waiting, filepath.ToSlash(rel))
			continue
		}
		real, _, rerr := readBoundedFile(filepath.Join(st.real, rel), maxCheckpointBytes)
		if exists != (rerr == nil) || exists && string(real) != string(ours) {
			waiting = append(waiting, filepath.ToSlash(rel))
		}
	}
	return waiting
}

// realFolder is dir without symlinks, or as it is when it cannot be resolved.
func realFolder(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

// copyFolder is where p's folder is in the turn's working copy, "" when it is
// not there.
func copyFolder(p *bgProcess, proposals *proposalSink) string {
	rel, err := filepath.Rel(realFolder(proposals.stage.real), realFolder(p.dir))
	if err != nil {
		return ""
	}
	dir, err := proposals.stage.commandDir(rel)
	if err != nil {
		return ""
	}
	return dir
}

// servesPlainFiles reports a server that hands out the files of its own folder
// and does nothing else.
func servesPlainFiles(p *bgProcess) bool {
	lines := shellCommandWords(p.asked)
	if len(lines) != 1 {
		return false
	}
	words := commandCore(lines[0])
	if len(words) < 3 || !strings.HasPrefix(filepath.Base(words[0]), "python") || words[1] != "-m" || words[2] != "http.server" {
		return false
	}
	for _, w := range words[3:] {
		if strings.HasPrefix(w, "-d") || strings.HasPrefix(w, "--d") || strings.HasPrefix(w, "--cgi") {
			return false
		}
	}
	return true
}

// needsSecondServer reports a check that starts p again, on the turn's edits.
func needsSecondServer(p *bgProcess, proposals *proposalSink) bool {
	return !p.agent && !servesPlainFiles(p) && len(waitingEdits(proposals)) > 0 && copyFolder(p, proposals) != ""
}

func checkLaunchKey(p *bgProcess) string { return "check:" + p.dir + "\x00" + p.command }

// checkLaunch is web_fetch's launch probe: a check that starts the server's
// command on edits nobody has reviewed says so, and is asked about. Every check
// starts it afresh, so a yes for the turn covers the next one.
func (s *Server) checkLaunch(raw json.RawMessage, proposals *proposalSink) mcp.LaunchPlan {
	_, p := s.ownServerCall(raw)
	if p == nil || !needsSecondServer(p, proposals) {
		return webLaunch(raw)
	}
	return mcp.LaunchPlan{Needed: true, Program: "`" + truncateForClient(p.command, 80) + "` on this turn's edits",
		Key: checkLaunchKey(p), Repeatable: true}
}

// standIn puts the turn's edits behind p's port for one check. stop ends what it
// started; note is what the model must know about what was checked.
func (s *Server) standIn(ctx context.Context, p *bgProcess, port int, routes localRoutes, proposals *proposalSink) (note string, stop func()) {
	stop = func() {}
	waiting := waitingEdits(proposals)
	if len(waiting) == 0 || p.agent { // a swarm worker's server serves its own copy
		return "", stop
	}
	files := neutralizeDelimiters(strings.Join(firstN(waiting, 6), ", "))
	without := func(why string) string {
		return "THIS TURN'S EDITS ARE NOT IN THIS PAGE (" + files + "): they reach the server when the user accepts them, and " + why +
			". Do not judge the edits by it, and do not say they work.\n"
	}
	dir := copyFolder(p, proposals)
	if dir == "" {
		return without("its folder is not in this turn's working copy"), stop
	}
	if servesPlainFiles(p) {
		at, done, err := guardproxy.Files(dir)
		if err != nil {
			return without("a stand-in could not be started"), stop
		}
		routes[port] = at
		return "Checked with this turn's edits. " + p.id + " itself shows them once the user has accepted them.\n", done
	}
	if !launchApproved(ctx, checkLaunchKey(p)) {
		return without("a second copy of the server was not started"), stop
	}
	free := freePortNear(port)
	second := &bgProcess{id: p.id + "-check", command: withPort(p.command, port, free), dir: dir, port: free,
		env: append(append([]string{}, p.env...), "PORT="+strconv.Itoa(free))}
	if err := second.launch(); err != nil {
		return without("a second copy of the server could not be started"), stop
	}
	stop = second.stop
	ready := s.waitUntilServing(ctx, second, withinDeadline(ctx, checkStartWait))
	_, at := addressIn(second.address())
	if !ready || at == 0 || at == port {
		stop()
		return without("a copy of the server started on them did not come up. Its output:\n" +
			neutralizeDelimiters(bgLastLines(second.out.text(), 15)) + "\n"), func() {}
	}
	routes[port] = at
	s.logger.Printf("agent: checking a page of %s with this turn's edits, on port %d", p.id, at)
	return "Checked with this turn's edits, on a second copy of " + p.id + " started for this check and stopped after it. " +
		p.id + " itself shows them once the user has accepted them.\n", stop
}

// ---------------------------------------------------------------------------
// The check.
// ---------------------------------------------------------------------------

// checkOwnPage is web_fetch for a server this daemon started.
func (s *Server) checkOwnPage(ctx context.Context, address string, p *bgProcess, proposals *proposalSink) (mcp.Result, error) {
	raw, _ := json.Marshal(address)
	if res, refused := s.refuseOutboundCredential("web_fetch", string(raw)); refused {
		return res, nil // its own server, but a page of it can send its address on
	}
	if why, _ := outboundURLRefusal(address, s.noScrub()); why != "" {
		return toolError("%s", why)
	}
	u, err := url.Parse(address)
	if err != nil {
		return toolError("that is not an address")
	}
	port, _ := strconv.Atoi(u.Port())
	if port == 0 {
		port = 80
	}
	routes := localRoutes{}
	for n := range s.ownServers() {
		routes[n] = n
	}
	note, stop := s.standIn(ctx, p, port, routes, proposals)
	defer stop()

	got, err := getOwnPage(ctx, address, routes)
	if err != nil {
		return toolError("%s did not answer at %s: %v. Its latest output:\n%s", p.id, address, err, bgLastLines(p.out.text(), 20))
	}
	// The time makes a second look at the same page a new result: a change of
	// colour changes the picture and not one word of the text (agentloop.go).
	head := fmt.Sprintf("Checked %s at %s: HTTP %d, %s.\n%s", p.id, time.Now().Format("15:04:05"), got.status, displayContentType(got.ctype), note)
	if got.status >= 500 {
		head += "The server's latest output:\n" + neutralizeDelimiters(bgLastLines(p.out.text(), 20)) + "\n"
	}
	page := fetchedPage{URL: got.url, Text: got.body}
	if !isHTMLType(got.ctype) {
		if got.ctype != "" && !readableContentType(got.ctype) {
			page.Text = fmt.Sprintf("(%d bytes that are not text)", len(got.body))
		}
		return checkResult(head, page, nil), nil
	}
	page.Title, page.Text = extractHTML(got.body)
	browser := ""
	if !s.cfg.MCP.Web.NoBrowser {
		browser = findPageBrowser()
	}
	if browser == "" {
		return checkResult(head+"No browser was used (none is installed, or mcp.web.no_browser is set), so scripts were not run, and "+
			"what they, the styles and the pictures do was not checked. Say so.\n", page, nil), nil
	}
	seen, err := s.lookAtPage(ctx, browser, address, routes)
	if err != nil {
		s.logger.Printf("agent: a page check with %s failed: %v", filepath.Base(browser), err)
		return checkResult(head+"The browser on this computer could not open it, so scripts were not run and nothing they do was checked. Say so.\n", page, nil), nil
	}
	switch n := len(seen.problems); n {
	case 0:
		head += "Opened in the browser: everything it asked for loaded, and no JavaScript error.\n"
	default:
		head += fmt.Sprintf("Opened in the browser: %d problem(s), listed first below. Fix them, and check again, before you say it works.\n", n)
		seen.page.Text = "PROBLEMS:\n- " + strings.Join(seen.problems, "\n- ") + "\n\nTHE PAGE'S TEXT:\n" + seen.page.Text
	}
	if strings.TrimSpace(seen.text) == "" {
		head += "The page shows NO TEXT.\n"
	}
	return checkResult(head, seen.page, seen.shot), nil
}

// checkResult is what the model is given: our own words, then the page's, inside
// the fence every web page gets.
func checkResult(head string, page fetchedPage, shot []byte) mcp.Result {
	res := mcp.Result{PreNeutralized: true}
	if len(shot) > 0 {
		head += "[image content omitted here: a screenshot of the page, for a model that can see pictures. Look at it: does the page look right?]\n"
		res.Images = []mcp.Image{{MIMEType: "image/png", Data: shot}}
	}
	res.Content = head + webContentEnvelope(page)
	return res
}

type ownPage struct {
	status           int
	url, ctype, body string
}

// getOwnPage asks for address as a browser would, and returns whatever comes
// back: here an error page is the answer.
func getOwnPage(ctx context.Context, address string, routes localRoutes) (ownPage, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return ownPage{}, errors.New("that is not an address")
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	client := webClient(checkTime)
	client.Transport = &http.Transport{DialContext: routes.dial, DisableKeepAlives: true, Proxy: nil}
	resp, err := client.Do(req)
	if errors.Is(err, errBlockedAddress) {
		return ownPage{}, errors.New("it leads to another address on this computer, which is not a server you started")
	}
	if err != nil {
		return ownPage{}, errors.New("the connection failed, or it took too long")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readCapped(resp.Body, maxWebFetchBytes)
	if err != nil && body == "" {
		return ownPage{}, errors.New("the answer broke off")
	}
	ctype := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	return ownPage{status: resp.StatusCode, url: resp.Request.URL.String(), ctype: ctype, body: body}, nil
}

// ---------------------------------------------------------------------------
// In the browser.
// ---------------------------------------------------------------------------

type seenPage struct {
	page     fetchedPage
	text     string // what is on the screen
	problems []string
	shot     []byte
}

// lookAtPage opens address in the browser, and says what went wrong in it and
// what it looks like.
func (s *Server) lookAtPage(ctx context.Context, browser, address string, routes localRoutes) (seenPage, error) {
	ctx, cancel := context.WithTimeout(ctx, checkBrowserTime)
	defer cancel()
	allow := func(host string) bool {
		return isLocalHostname(&url.URL{Host: host}) || s.cfg.MCP.Web.hostAllowed(host)
	}
	var seen seenPage
	err := inBrowser(ctx, browser, routes.dial, allow, checkFlags, func(ctx context.Context, conn *browserConn) error {
		watch := &pageWatch{routes: routes, asked: map[string]string{}}
		conn.watchWith(watch.event)
		tab, err := conn.openTab(ctx, "Runtime.enable", "Log.enable")
		if err != nil {
			return err
		}
		// A screen's size, so the page is laid out as the person sees it.
		if err := conn.call(ctx, tab, "Emulation.setDeviceMetricsOverride",
			map[string]any{"width": 1280, "height": 800, "deviceScaleFactor": 1, "mobile": false}, nil); err != nil {
			return err
		}
		if err := conn.navigate(ctx, tab, address); err != nil {
			return err
		}
		if err := conn.settle(ctx, tab); err != nil {
			return err
		}
		var got struct{ URL, Title, HTML, Text string }
		if err := conn.evaluate(ctx, tab, fmt.Sprintf(pageHTMLJS, maxWebFetchBytes), &got); err != nil {
			return err
		}
		seen.text = got.Text
		seen.page = fetchedPage{URL: address, Title: normaliseSpace(got.Title), Text: collapseBlankLines(got.Text)}
		if u, err := url.Parse(got.URL); err == nil && u.Host != "" && checkWebScheme(u) == nil {
			seen.page.URL = got.URL
		}
		seen.shot = conn.screenshot(ctx, tab) // nil when it could not be taken: the rest still stands
		watch.settleRefused(ctx)
		seen.problems = watch.found()
		return nil
	})
	return seen, err
}

// checkFlags are browserFlags for a page that is looked at: with its pictures.
func checkFlags(profile, proxy string) []string {
	var out []string
	for _, f := range browserFlags(profile, proxy) {
		if f != "--blink-settings=imagesEnabled=false" {
			out = append(out, f)
		}
	}
	return out
}

// screenshot is the page from its top, as a PNG.
func (c *browserConn) screenshot(ctx context.Context, tab string) []byte {
	var size struct {
		CSSContentSize struct{ Height float64 } `json:"cssContentSize"`
	}
	_ = c.call(ctx, tab, "Page.getLayoutMetrics", struct{}{}, &size)
	height := min(max(size.CSSContentSize.Height, 800), checkMaxHeight)
	var shot struct{ Data string }
	if err := c.call(ctx, tab, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true,
		"clip": map[string]any{"x": 0, "y": 0, "width": 1280, "height": height, "scale": 1}}, &shot); err != nil {
		return nil
	}
	png, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil || len(png) > mcp.MaxImageBytes {
		return nil
	}
	return png
}

// pageWatch collects what goes wrong while a page loads.
type pageWatch struct {
	routes localRoutes

	mu       sync.Mutex
	asked    map[string]string // request id -> its address
	problems []string
	refused  []string // what the browser says about a file it would not use
	more     int
}

// refusedFile is a file the browser got and would not use. When that is because
// a 404 came back in its place, the browser reports no 404, only this
// (measured 2026-12-30, a stylesheet with X-Content-Type-Options: nosniff).
var refusedFile = regexp.MustCompile(`^Refused to (?:apply style|execute script) from '([^']+)'`)

// settleRefused asks for each refused file itself, so that a missing one is
// called missing.
func (w *pageWatch) settleRefused(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, text := range w.refused {
		at := refusedFile.FindStringSubmatch(text)[1]
		if u, err := url.Parse(at); err == nil && isLocalHostname(u) && !w.closed(at) {
			if got, err := getOwnPage(ctx, at, w.routes); err == nil && got.status >= 400 {
				w.add("%s did not load: HTTP %d", at, got.status)
				continue
			}
		}
		w.add("%s", text)
	}
	w.refused = nil
}

func (w *pageWatch) add(format string, args ...any) {
	line := truncateRunes(normaliseSpace(fmt.Sprintf(format, args...)), 400)
	for _, had := range w.problems {
		if had == line {
			return
		}
	}
	if len(w.problems) >= checkMaxProblems {
		w.more++
		return
	}
	w.problems = append(w.problems, line)
}

func (w *pageWatch) found() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := append([]string(nil), w.problems...)
	if w.more > 0 {
		out = append(out, fmt.Sprintf("and %d more", w.more))
	}
	return out
}

// closed reports an address on this computer that a check may not reach.
func (w *pageWatch) closed(address string) bool {
	u, err := url.Parse(address)
	if err != nil || !isLocalHostname(u) {
		return false
	}
	port, _ := strconv.Atoi(u.Port())
	_, own := w.routes[port]
	return !own
}

// event reads one of the browser's messages. What it says is the page's own.
func (w *pageWatch) event(method string, params json.RawMessage) {
	type value struct {
		Value       any    `json:"value"`
		Description string `json:"description"`
	}
	var p struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL string `json:"url"`
		} `json:"request"`
		Response struct {
			URL    string `json:"url"`
			Status int    `json:"status"`
		} `json:"response"`
		ErrorText string  `json:"errorText"`
		Canceled  bool    `json:"canceled"`
		Type      string  `json:"type"`
		Args      []value `json:"args"`
		Details   struct {
			Text      string `json:"text"`
			URL       string `json:"url"`
			Line      int    `json:"lineNumber"`
			Exception value  `json:"exception"`
		} `json:"exceptionDetails"`
		Entry struct {
			Source, Level, Text, URL string
		} `json:"entry"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	const notOurs = "%s was not asked: a check reaches only the servers you started, so what needs it was not checked"
	switch method {
	case "Network.requestWillBeSent":
		w.asked[p.RequestID] = p.Request.URL
	case "Network.responseReceived":
		at := p.Response.URL
		if u, err := url.Parse(at); p.Response.Status < 400 || err == nil && u.Path == "/favicon.ico" { // asked for by the browser, not the page
			return
		}
		if w.closed(at) {
			w.add(notOurs, at)
			return
		}
		w.add("%s did not load: HTTP %d", at, p.Response.Status)
	case "Network.loadingFailed":
		at := w.asked[p.RequestID]
		if p.Canceled || at == "" || strings.HasSuffix(at, "/favicon.ico") {
			return
		}
		if w.closed(at) {
			w.add(notOurs, at)
			return
		}
		w.add("%s did not load: %s", at, p.ErrorText)
	case "Runtime.exceptionThrown":
		what := p.Details.Exception.Description
		if what == "" {
			what = strings.TrimSpace(p.Details.Text + " " + valueText(p.Details.Exception.Value))
		}
		w.add("JavaScript error: %s (%s line %d)", what, p.Details.URL, p.Details.Line+1)
	case "Runtime.consoleAPICalled":
		if p.Type != "error" && p.Type != "assert" {
			return
		}
		var said []string
		for _, a := range p.Args {
			if a.Value != nil {
				said = append(said, valueText(a.Value))
			} else {
				said = append(said, a.Description)
			}
		}
		w.add("console.%s: %s", p.Type, strings.Join(said, " "))
	case "Log.entryAdded": // what the browser itself says: a blocked script, mixed content
		if refusedFile.MatchString(p.Entry.Text) {
			w.refused = append(w.refused, p.Entry.Text)
		} else if p.Entry.Level == "error" && p.Entry.Source != "network" && p.Entry.Source != "javascript" {
			w.add("%s (%s)", p.Entry.Text, p.Entry.URL)
		}
	}
}

func valueText(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
