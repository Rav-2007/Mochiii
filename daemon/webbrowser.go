package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"mochiii/daemon/guardproxy"
	"mochiii/daemon/mcp"
)

// Pages that only exist after JavaScript has run, read with the browser the
// user already has.
//
// A BROWSER RUNS THE PAGE'S CODE ON THE USER'S MACHINE, which fetchURL never
// does, so what fetchURL gets from its dialler has to be rebuilt around it:
//
//   - WHERE IT CAN GO. All its traffic is sent to the proxy in guardproxy/,
//     which dials through guardedDialContext. Without that a page's script
//     reaches services on this computer and on the LAN: measured 2026-12-19,
//     over fetch, WebSocket and WebRTC.
//   - WHAT IT KNOWS. A new empty profile each time, deleted afterwards: no
//     cookies, no logins, no history. Its environment is a short list of names,
//     so the daemon's keys are not in it.
//   - WHAT IT LEAVES. Downloads are refused (the same measurement put a file in
//     ~/Downloads), and the browser's own sandbox is never switched off: where
//     it cannot run sandboxed, the page is not read.
//
// It is driven over a pipe only this process holds, not a debugging port any
// local program could connect to. The browser exits when the pipe closes, so a
// daemon that dies leaves none behind.

const (
	// browserPageTime bounds one page, from starting the browser to its text.
	browserPageTime = 25 * time.Second

	// browserSettleTime is how much of that may go on waiting for the page to
	// stop changing. What is there by then is what is read.
	browserSettleTime = 14 * time.Second

	// thinPageChars: an HTML page with scripts and less text than this is
	// probably a shell its scripts fill in.
	thinPageChars = 400

	// maxBrowserMessage bounds one message from the browser: a page of
	// maxWebFetchBytes, escaped.
	maxBrowserMessage = 16 << 20
)

// errPageNeedsBrowser: the page came back, with nothing in it to read.
var errPageNeedsBrowser = errors.New("that page had no readable text: it builds its content with JavaScript")

// oneBrowser: a browser is several hundred megabytes, so one at a time.
var oneBrowser = make(chan struct{}, 1)

// Replaced in tests.
var (
	findPageBrowser  = installedBrowser
	browserDial      = guardedDialContext
	browserDirPrefix = "mochiii-browser-"
)

// needsBrowser reports whether an HTML page looks like a shell for its scripts.
// Too eager costs a few seconds, not an answer: the longer text is kept.
func needsBrowser(body, ctype, text string) bool {
	return isHTMLType(ctype) && utf8.RuneCountInString(text) < thinPageChars && strings.Contains(strings.ToLower(body), "<script")
}

// readPage is fetchURL, and then the browser for a page that needs one, or when
// the model asks for it (force).
func (s *Server) readPage(ctx context.Context, client *http.Client, raw string, force bool) (fetchedPage, error) {
	page, err := fetchURL(ctx, client, raw, maxWebFetchBytes)
	if err != nil && !errors.Is(err, errPageNeedsBrowser) {
		// A site that refused the request is not asked again by other means.
		return page, err
	}
	if err == nil && !page.Thin && !force {
		return page, nil
	}
	if s.cfg.MCP.Web.NoBrowser {
		return page, withReason(err, "opening pages in a browser is switched off here (mcp.web.no_browser)")
	}
	browser := findPageBrowser()
	if browser == "" {
		return page, withReason(err, "reading it needs Chrome, Chromium, Edge or Brave, and none was found on this computer")
	}
	rendered, rerr := renderPage(ctx, browser, page.URL, s.cfg.MCP.Web.hostAllowed)
	if rerr != nil {
		s.logger.Printf("agent: web_fetch could not read a page with %s: %v", filepath.Base(browser), rerr)
		return page, withReason(err, "opening it in the browser on this computer did not work either")
	}
	if err == nil && !force && len(rendered.Text) <= len(page.Text) {
		return page, nil
	}
	return rendered, nil
}

// withReason adds why the browser did not help; a page that was readable
// without it is still returned.
func withReason(err error, why string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w; %s", err, why)
}

// installedBrowser finds a Chromium-family browser, or "". Firefox is not one:
// it does not speak this protocol over a pipe.
func installedBrowser() string {
	for _, p := range browserPlaces() {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	for _, name := range []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser", "microsoft-edge-stable", "microsoft-edge", "brave-browser", "brave"} {
		// LookPath refuses a name found through a relative PATH entry, so a
		// project cannot supply the browser.
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func browserPlaces() []string {
	var places []string
	switch runtime.GOOS {
	case "darwin":
		for _, root := range []string{"/Applications", filepath.Join(os.Getenv("HOME"), "Applications")} {
			for _, app := range []string{"Google Chrome", "Chromium", "Microsoft Edge", "Brave Browser"} {
				places = append(places, filepath.Join(root, app+".app", "Contents", "MacOS", app))
			}
		}
	case "windows":
		for _, app := range []string{`Google\Chrome\Application\chrome.exe`, `Microsoft\Edge\Application\msedge.exe`, `BraveSoftware\Brave-Browser\Application\brave.exe`} {
			for _, root := range []string{"PROGRAMFILES", "PROGRAMFILES(X86)", "LOCALAPPDATA"} {
				if dir := os.Getenv(root); dir != "" {
					places = append(places, filepath.Join(dir, app))
				}
			}
		}
	}
	return places
}

// browserProfileRoot is where a profile folder for this browser can live. A
// snap sees its own /tmp, which nobody else can clean up, and no hidden folder
// in HOME; its "common" folder is the one place both sides can use.
func browserProfileRoot(browser string) string {
	if target, err := filepath.EvalSymlinks(browser); err == nil && strings.HasPrefix(filepath.Base(target), "snap") { // snap, or snapd
		return filepath.Join(os.Getenv("HOME"), "snap", filepath.Base(browser), "common")
	}
	return os.TempDir()
}

// newBrowserProfile makes an empty profile folder, and removes any a killed
// daemon left behind.
func newBrowserProfile(browser string) (string, error) {
	root := browserProfileRoot(browser)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	if old, err := filepath.Glob(filepath.Join(root, browserDirPrefix+"*")); err == nil {
		for _, dir := range old {
			if info, err := os.Lstat(dir); err == nil && info.IsDir() && time.Since(info.ModTime()) > time.Hour {
				_ = os.RemoveAll(dir)
			}
		}
	}
	return os.MkdirTemp(root, browserDirPrefix)
}

// browserEnv is the names a browser needs to start, and never a key.
func browserEnv() []string {
	return mcp.ServerEnv([]string{
		"LANG", "LC_ALL", "TMPDIR",
		"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", // a snap starts through these
		"PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMDATA", "SYSTEMDRIVE",
	})
}

func browserFlags(profile, proxy string) []string {
	return []string{
		"--headless", "--user-data-dir=" + profile,
		// Everything through the guard: "<-loopback>" removes the built-in
		// exception for this computer, names are not looked up by the browser,
		// and QUIC and WebRTC, which go around a proxy, are off.
		"--proxy-server=http://" + proxy, "--proxy-bypass-list=<-loopback>",
		"--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1",
		"--disable-quic", "--webrtc-ip-handling-policy=disable_non_proxied_udp", "--force-webrtc-ip-handling-policy",
		// Nothing of the browser's own: no updates, sync, or keychain prompt.
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking",
		"--disable-component-update", "--disable-sync", "--disable-extensions", "--disable-default-apps",
		"--disable-breakpad", "--no-pings", "--password-store=basic", "--use-mock-keychain",
		// Text is all that is read.
		"--mute-audio", "--disable-gpu", "--blink-settings=imagesEnabled=false",
	}
}

// renderPage opens one address in the browser and returns its text once the
// page has stopped changing. allow is mcp.web.allow_hosts, applied to every
// request the page makes.
func renderPage(ctx context.Context, browser, address string, allow func(string) bool) (fetchedPage, error) {
	ctx, cancel := context.WithTimeout(ctx, browserPageTime)
	defer cancel()
	var page fetchedPage
	err := inBrowser(ctx, browser, browserDial(), allow, browserFlags, func(ctx context.Context, conn *browserConn) (err error) {
		page, err = conn.read(ctx, address)
		return err
	})
	return page, err
}

// inBrowser runs use with a browser of its own, whose every connection goes
// through dial and allow.
func inBrowser(ctx context.Context, browser string, dial guardproxy.DialFunc, allow func(string) bool,
	flags func(profile, proxy string) []string, use func(context.Context, *browserConn) error) error {
	select {
	case oneBrowser <- struct{}{}:
		defer func() { <-oneBrowser }()
	case <-ctx.Done():
		return ctx.Err()
	}

	proxy, err := guardproxy.Start(dial, allow)
	if err != nil {
		return err
	}
	defer proxy.Close()
	profile, err := newBrowserProfile(browser)
	if err != nil {
		return err
	}
	defer removeProfile(profile)

	conn, stop, err := startBrowser(browser, flags(profile, proxy.Addr()))
	if err != nil {
		return err
	}
	defer stop()
	return use(ctx, conn)
}

// removeProfile tries a few times: a browser that was killed can still be
// writing.
func removeProfile(dir string) {
	for range 10 {
		if os.RemoveAll(dir) == nil {
			if _, err := os.Lstat(dir); err != nil {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// startBrowser starts it with the two ends of its control pipe. stop closes the
// pipe, which a browser takes as the order to quit, and kills one that stays.
func startBrowser(browser string, flags []string) (*browserConn, func(), error) {
	theirIn, ourOut, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	ourIn, theirOut, err := os.Pipe()
	if err != nil {
		_, _ = theirIn.Close(), ourOut.Close()
		return nil, nil, err
	}
	cmd := exec.Command(browser) //nolint:gosec // found by installedBrowser, never named by a model or a project
	cmd.Env = browserEnv()
	pipeFlags, err := givePipe(cmd, theirIn, theirOut)
	if err == nil {
		cmd.Args = append(append(append(cmd.Args, pipeFlags...), flags...), "about:blank")
		err = cmd.Start()
	}
	_, _ = theirIn.Close(), theirOut.Close()
	if err != nil {
		_, _ = ourIn.Close(), ourOut.Close()
		return nil, nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	conn := newBrowserConn(ourIn, ourOut)
	return conn, func() {
		_ = ourOut.Close()
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
		killBrowser(cmd) // also what the browser itself started
		<-exited
		_ = ourIn.Close()
	}, nil
}

// browserConn speaks the DevTools protocol: JSON messages, each ended by a NUL.
type browserConn struct {
	w io.Writer

	mu      sync.Mutex
	last    int
	waiting map[int]chan browserMessage
	loading map[string]bool // requests the page is waiting for
	gone    chan struct{}
	watch   func(method string, params json.RawMessage) // also given every event (pagecheck.go)
}

type browserMessage struct {
	ID        int             `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
}

var errBrowserGone = errors.New("the browser closed")

func newBrowserConn(r io.Reader, w io.Writer) *browserConn {
	c := &browserConn{w: w, waiting: map[int]chan browserMessage{}, loading: map[string]bool{}, gone: make(chan struct{})}
	go c.listen(r)
	return c
}

func (c *browserConn) listen(r io.Reader) {
	defer close(c.gone)
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 0, 64<<10), maxBrowserMessage)
	lines.Split(func(data []byte, _ bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		return 0, nil, nil
	})
	for lines.Scan() {
		var m browserMessage
		if json.Unmarshal(lines.Bytes(), &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.waiting[m.ID]
			delete(c.waiting, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		c.event(m)
	}
}

func (c *browserConn) watchWith(watch func(string, json.RawMessage)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watch = watch
}

func (c *browserConn) event(m browserMessage) {
	c.mu.Lock()
	watch := c.watch
	c.mu.Unlock()
	if watch != nil {
		watch(m.Method, m.Params)
	}
	var p struct {
		RequestID string `json:"requestId"`
		Type      string `json:"type"`
	}
	switch m.Method {
	case "Network.requestWillBeSent":
		if json.Unmarshal(m.Params, &p) == nil && p.Type != "EventSource" && p.Type != "Media" && p.Type != "Ping" {
			c.mu.Lock()
			c.loading[p.RequestID] = true
			c.mu.Unlock()
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		if json.Unmarshal(m.Params, &p) == nil {
			c.mu.Lock()
			delete(c.loading, p.RequestID)
			c.mu.Unlock()
		}
	case "Page.javascriptDialogOpening":
		// An alert() stops the page until someone answers it. Not awaited: this
		// goroutine is the one that would receive the answer.
		go func() { _, _ = c.send(m.SessionID, "Page.handleJavaScriptDialog", map[string]any{"accept": false}) }()
	}
}

func (c *browserConn) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.loading) > 0
}

func (c *browserConn) send(session, method string, params any) (chan browserMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last++
	req := map[string]any{"id": c.last, "method": method, "params": params}
	if session != "" {
		req["sessionId"] = session
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ch := make(chan browserMessage, 1)
	c.waiting[c.last] = ch
	if _, err := c.w.Write(append(b, 0)); err != nil {
		return nil, errBrowserGone
	}
	return ch, nil
}

func (c *browserConn) call(ctx context.Context, session, method string, params, out any) error {
	ch, err := c.send(session, method, params)
	if err != nil {
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	case <-c.gone:
		return errBrowserGone
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

// evaluate runs one of the expressions below in the page. What comes back is
// the page's to choose, like its text.
func (c *browserConn) evaluate(ctx context.Context, session, expression string, out any) error {
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
	}
	if err := c.call(ctx, session, "Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true}, &res); err != nil {
		return err
	}
	return json.Unmarshal(res.Result.Value, out)
}

const (
	pageStateJS = `({ready: document.readyState, chars: document.body ? document.body.innerText.length : 0})`

	// The document, then the inside of any web component, which outerHTML
	// leaves out.
	pageHTMLJS = `(() => {
	const max = %d; let html = document.documentElement.outerHTML;
	const walk = root => { for (const e of root.querySelectorAll('*')) {
		if (html.length > max) return;
		if (e.shadowRoot) { html += '<div>' + e.shadowRoot.innerHTML + '</div>'; walk(e.shadowRoot) } } };
	walk(document);
	return {url: location.href, title: document.title, html: html.slice(0, max),
		text: document.body ? document.body.innerText.slice(0, max) : ''} })()`
)

// openTab opens an empty tab, with each of enable also called on it.
func (c *browserConn) openTab(ctx context.Context, enable ...string) (tab string, err error) {
	var version struct {
		UserAgent string `json:"userAgent"`
	}
	if err := c.call(ctx, "", "Browser.getVersion", struct{}{}, &version); err != nil {
		return "", err
	}
	if err := c.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}, nil); err != nil {
		return "", err
	}
	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &target); err != nil {
		return "", err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached); err != nil {
		return "", err
	}
	for _, method := range append([]string{"Page.enable", "Network.enable"}, enable...) {
		if err := c.call(ctx, attached.SessionID, method, struct{}{}, nil); err != nil {
			return "", err
		}
	}
	// What it is (a headless browser) and who runs it.
	return attached.SessionID, c.call(ctx, attached.SessionID, "Network.setUserAgentOverride",
		map[string]any{"userAgent": strings.TrimSpace(version.UserAgent + " " + webUserAgent)}, nil)
}

func (c *browserConn) navigate(ctx context.Context, tab, address string) error {
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if err := c.call(ctx, tab, "Page.navigate", map[string]any{"url": address}, &nav); err != nil {
		return err
	}
	if nav.ErrorText != "" {
		return fmt.Errorf("the page did not open: %s", nav.ErrorText)
	}
	return nil
}

// read opens address in a new tab and returns what the page says.
func (c *browserConn) read(ctx context.Context, address string) (fetchedPage, error) {
	tab, err := c.openTab(ctx)
	if err != nil {
		return fetchedPage{}, err
	}
	if err := c.navigate(ctx, tab, address); err != nil {
		return fetchedPage{}, err
	}
	if err := c.settle(ctx, tab); err != nil {
		return fetchedPage{}, err
	}

	var got struct{ URL, Title, HTML, Text string }
	if err := c.evaluate(ctx, tab, fmt.Sprintf(pageHTMLJS, maxWebFetchBytes), &got); err != nil {
		return fetchedPage{}, err
	}
	_, text := extractHTML(got.HTML)
	if utf8.RuneCountInString(text) < thinPageChars && len(got.Text) > len(text) {
		// extractHTML leaves out forms and menus, and some pages are one form.
		text = collapseBlankLines(got.Text)
	}
	if strings.TrimSpace(text) == "" {
		return fetchedPage{}, errors.New("the page stayed empty")
	}
	// The address the page ended on, unless it is not one that can be cited.
	final := address
	if u, err := url.Parse(got.URL); err == nil && u.Host != "" && checkWebScheme(u) == nil {
		final = got.URL
	}
	return fetchedPage{URL: final, Title: normaliseSpace(got.Title), Text: text}, nil
}

// settle waits until the page has text that has stopped changing. A page still
// loading something, or with hardly any text, is given longer; one that never
// rests is read as it is when the time is up.
func (c *browserConn) settle(ctx context.Context, tab string) error {
	const every = 250 * time.Millisecond
	end := time.Now().Add(browserSettleTime)
	var quietSince time.Time
	before := -1
	for time.Now().Before(end) {
		var now struct {
			Ready string
			Chars int
		}
		err := c.evaluate(ctx, tab, pageStateJS, &now)
		switch {
		case errors.Is(err, errBrowserGone) || ctx.Err() != nil:
			return err
		case err != nil:
			// Between two documents, as on a redirect made by a script.
			before = -1
		case now.Ready == "loading" || now.Chars != before:
			before, quietSince = now.Chars, time.Now()
		default:
			enough := time.Second
			switch {
			case now.Chars == 0 || c.busy():
				enough = 4 * time.Second
			case now.Chars < thinPageChars:
				enough = 2 * time.Second
			}
			if time.Since(quietSince) >= enough {
				return nil
			}
		}
		select {
		case <-time.After(every):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// webLaunch is the launch probe of both web tools (mcp.Builtin.Launch). Whether
// a page needs the browser is known only once it has been fetched, so it never
// says one is Needed, which would put a question before every page: the owner
// decided that reading the web does not ask. That question guards against a
// program that reads the project's own configuration, and this one is given
// nothing of the project. The prompt of someone who set these tools to "ask"
// still says that a program may start (startsProgram, agentloop.go).
func webLaunch(json.RawMessage) mcp.LaunchPlan { return mcp.LaunchPlan{} }
