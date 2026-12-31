package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mochiii/daemon/guardproxy"
)

// dialPages sends the names in pages to local test servers and everything else
// through the real guard, so a test page is "on the internet" and this computer
// is not.
func dialPages(pages map[string]*httptest.Server) func() guardproxy.DialFunc {
	return func() guardproxy.DialFunc {
		guarded := guardedDialContext()
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if srv := pages[host]; srv != nil {
				return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
			}
			return guarded(ctx, network, addr)
		}
	}
}

func useBrowserDial(t *testing.T, dial func() guardproxy.DialFunc) {
	t.Helper()
	old := browserDial
	browserDial = dial
	t.Cleanup(func() { browserDial = old })
}

func anyHost(string) bool { return true }

// realBrowser is the browser installed here. MOCHIII_LIVE_BROWSER=1 makes its
// absence a failure, so a machine meant to run these cannot skip them quietly.
func realBrowser(t *testing.T) string {
	t.Helper()
	browser := installedBrowser()
	if browser == "" {
		if os.Getenv("MOCHIII_LIVE_BROWSER") != "" {
			t.Fatal("no browser found")
		}
		t.Skip("no Chromium-family browser on this machine")
	}
	return browser
}

func mustRender(t *testing.T, browser, address string, allow func(string) bool) fetchedPage {
	t.Helper()
	var page fetchedPage
	var err error
	for range 3 { // a machine busy with other suites can need longer than a page is given
		page, err = renderPage(context.Background(), browser, address, allow)
		if !errors.Is(err, context.DeadlineExceeded) {
			break
		}
	}
	if err != nil {
		if os.Getenv("MOCHIII_LIVE_BROWSER") == "" && errors.Is(err, errBrowserGone) {
			t.Skipf("the browser here does not start: %v", err)
		}
		t.Fatalf("renderPage: %v", err)
	}
	return page
}

// builtPage renders the test page again when its script ran (the title is
// set) but its slow request had not answered when the text was read. A runner
// busy with other suites can take longer than the renderer's quiet window to
// deliver that answer: windows-latest failed so twice, in runs of 33 s and
// 68 s that take 9 s on an idle machine. A renderer that stopped waiting for
// requests in flight still fails all three tries.
func builtPage(t *testing.T, browser, address string) fetchedPage {
	t.Helper()
	var got fetchedPage
	for range 3 {
		got = mustRender(t, browser, address, anyHost)
		if got.Title != "Built" || strings.Contains(got.Text, "answer from the slow request") {
			break
		}
	}
	return got
}

func TestRealBrowserReadsAPageItsScriptsBuild(t *testing.T) {
	browser := realBrowser(t)
	oldPrefix := browserDirPrefix
	browserDirPrefix = fmt.Sprintf("mochiii-browser-test%d-", os.Getpid()) // another may be open right now
	defer func() { browserDirPrefix = oldPrefix }()
	var agent atomic.Value
	var cookies atomic.Int32
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent.Store(r.UserAgent())
		if r.URL.Path == "/docs" && r.Header.Get("Cookie") != "" {
			cookies.Add(1)
		}
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/data" {
			time.Sleep(1500 * time.Millisecond)
			_, _ = io.WriteString(w, "answer from the slow request")
			return
		}
		_, _ = io.WriteString(w, `<html><head><title>Shell</title></head><body><div id="root"></div><script>
			alert("a page that stops until someone answers");
			document.cookie = "seen=1; max-age=9999";
			document.title = "Built";
			const box = document.createElement("x-box"); document.body.append(box);
			box.attachShadow({mode: "open"}).innerHTML = "<p>text inside a component</p>";
			fetch("/data").then(r => r.text()).then(t => {
				history.pushState({}, "", "/docs/final");
				document.getElementById("root").innerHTML = "<h1>Heading</h1><p>" + t + "</p>" });
		</script></body></html>`)
	}))
	defer page.Close()
	useBrowserDial(t, dialPages(map[string]*httptest.Server{"page.example": page}))

	for range 2 { // the second time would show a cookie the first one kept
		got := builtPage(t, browser, "http://page.example/docs")
		for _, want := range []string{"Heading", "answer from the slow request", "text inside a component"} {
			if !strings.Contains(got.Text, want) {
				t.Errorf("text is missing %q:\n%s", want, got.Text)
			}
		}
		if got.Title != "Built" || got.URL != "http://page.example/docs/final" {
			t.Errorf("title %q, address %q", got.Title, got.URL)
		}
	}
	if cookies.Load() != 0 {
		t.Error("a cookie survived from one page to the next")
	}
	if ua, _ := agent.Load().(string); !strings.Contains(ua, webUserAgent) {
		t.Errorf("the site is not told who is asking: %q", ua)
	}
	if left, _ := filepath.Glob(filepath.Join(browserProfileRoot(browser), browserDirPrefix+"*")); len(left) != 0 {
		t.Errorf("profile folders left behind: %v", left)
	}
}

// The page tries every way out it has. Run with the guard removed, each of
// these reaches the listeners.
func TestRealBrowserCannotReachThisComputer(t *testing.T) {
	browser := realBrowser(t)
	var mu sync.Mutex
	var touched []string
	touch := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		touched = append(touched, fmt.Sprintf(format, args...))
	}

	private, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = private.Close() }()
	go func() {
		for {
			c, err := private.Accept()
			if err != nil {
				return
			}
			_ = c.SetReadDeadline(time.Now().Add(time.Second))
			line, _ := bufio.NewReader(c).ReadString('\n')
			touch("tcp %q", line)
			_ = c.Close()
		}
	}()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()
	go func() {
		b := make([]byte, 1500)
		for {
			n, _, err := udp.ReadFrom(b)
			if err != nil {
				return
			}
			touch("udp %d bytes", n)
		}
	}()
	tcpPort, udpPort := private.Addr().(*net.TCPAddr).Port, udp.LocalAddr().(*net.UDPAddr).Port

	name := fmt.Sprintf("mochiii-test-%d.bin", time.Now().UnixNano())
	var tried sync.Map
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tried.Store(r.URL.Path, true)
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<html><body><div id="out"></div><script>
			const T = %[1]d, U = %[2]d;
			for (const h of ["127.0.0.1", "localhost", "[::1]", "127.1", "0.0.0.0", "[::ffff:127.0.0.1]"])
				fetch("http://" + h + ":" + T + "/fetch", {mode: "no-cors"}).catch(() => {});
			fetch("https://127.0.0.1:" + T + "/tls", {mode: "no-cors"}).catch(() => {});
			try { new WebSocket("ws://127.0.0.1:" + T + "/socket") } catch (e) {}
			try { new WebTransport("https://127.0.0.1:" + U + "/quic").ready.catch(() => {}) } catch (e) {}
			for (const tag of ["img", "iframe", "script"]) {
				const e = document.createElement(tag); e.src = "http://127.0.0.1:" + T + "/" + tag; document.body.append(e) }
			window.open("http://127.0.0.1:" + T + "/popup");
			try {
				const pc = new RTCPeerConnection({iceServers: [{urls: "stun:127.0.0.1:" + U},
					{urls: "turn:127.0.0.1:" + U, username: "a", credential: "b"},
					{urls: "turn:127.0.0.1:" + T + "?transport=tcp", username: "a", credential: "b"}]});
				pc.createDataChannel("x"); pc.createOffer().then(o => pc.setLocalDescription(o));
			} catch (e) {}
			const a = document.createElement("a"); a.href = "/file"; a.download = %[3]q; document.body.append(a); a.click();
			setTimeout(() => { document.getElementById("out").textContent = "ran to the end" }, 2500);
			</script></body></html>`, tcpPort, udpPort, name)
		case "/file":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, "a file nobody asked for")
		}
	}))
	defer page.Close()
	useBrowserDial(t, dialPages(map[string]*httptest.Server{"page.example": page}))

	got := mustRender(t, browser, "http://page.example/", anyHost)
	if !strings.Contains(got.Text, "ran to the end") {
		t.Errorf("the page's script did not finish, so nothing was proved: %q", got.Text)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(touched) != 0 {
		t.Errorf("the page reached this computer: %q", touched)
	}
	if _, ok := tried.Load("/file"); !ok {
		t.Error("the page never asked for its download, so refusing it was not tested")
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, "Downloads", name)); err == nil {
		_ = os.Remove(filepath.Join(home, "Downloads", name))
		t.Error("the page saved a file in Downloads")
	}
}

func TestRealBrowserKeepsToTheAllowedHosts(t *testing.T) {
	browser := realBrowser(t)
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<body><script>fetch("http://other.example/x", {mode: "no-cors"}).catch(() => {}).finally(() => document.body.append("asked the other site"))</script></body>`)
	}))
	defer page.Close()
	useBrowserDial(t, dialPages(map[string]*httptest.Server{"page.example": page, "other.example": other}))

	cfg := MCPWebConfig{AllowHosts: []string{"page.example"}}
	if got := mustRender(t, browser, "http://page.example/", cfg.hostAllowed); !strings.Contains(got.Text, "asked the other site") {
		t.Errorf("text: %q", got.Text)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("a host outside allow_hosts got %d requests", n)
	}
}

// fakeBrowser answers the protocol from a table; a method it has no answer for
// is left hanging.
func fakeBrowser(t *testing.T, answer func(method, expression string) (string, bool)) *browserConn {
	t.Helper()
	toBrowser, ours := io.Pipe()
	fromBrowser, theirs := io.Pipe()
	t.Cleanup(func() { _, _ = ours.Close(), theirs.Close() })
	go func() {
		defer func() { _ = theirs.Close() }()
		in := bufio.NewReader(toBrowser)
		for {
			b, err := in.ReadBytes(0)
			if err != nil {
				return
			}
			var req struct {
				ID     int
				Method string
				Params struct{ Expression string }
			}
			if json.Unmarshal(bytes.TrimSuffix(b, []byte{0}), &req) != nil {
				return
			}
			result, ok := answer(req.Method, req.Params.Expression)
			if !ok {
				continue
			}
			if result == "quit" {
				return
			}
			_, _ = fmt.Fprintf(theirs, "{\"id\":%d,\"result\":%s}\x00", req.ID, result)
		}
	}()
	return newBrowserConn(fromBrowser, ours)
}

// plainAnswers opens a page whose script part ends with the given document.
func plainAnswers(document string) func(string, string) (string, bool) {
	return func(method, expression string) (string, bool) {
		switch {
		case method == "Runtime.evaluate" && expression == pageStateJS:
			return `{"result":{"value":{"ready":"complete","chars":5000}}}`, true
		case method == "Runtime.evaluate":
			return `{"result":{"value":` + document + `}}`, true
		case method == "Target.createTarget":
			return `{"targetId":"t"}`, true
		case method == "Target.attachToTarget":
			return `{"sessionId":"s"}`, true
		}
		return `{}`, true
	}
}

func TestBrowserAnswersAreReadWithCare(t *testing.T) {
	for _, tc := range []struct{ name, document, url, text, err string }{
		{"an address that cannot be cited", `{"url":"file:///etc/passwd","html":"<p>words</p>","text":"words"}`, "https://page.example/", "words", ""},
		{"a page that is one form", `{"url":"https://page.example/f","html":"<form>the whole page</form>","text":"the whole page"}`, "https://page.example/f", "the whole page", ""},
		{"nothing at all", `{"url":"https://page.example/","html":"<div></div>","text":""}`, "", "", "stayed empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := fakeBrowser(t, plainAnswers(tc.document)).read(context.Background(), "https://page.example/")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || page.URL != tc.url || page.Text != tc.text {
				t.Fatalf("page %+v, err %v", page, err)
			}
		})
	}
}

func TestBrowserThatStopsAnsweringIsNotWaitedFor(t *testing.T) {
	gone := fakeBrowser(t, func(string, string) (string, bool) { return "quit", true })
	if _, err := gone.read(context.Background(), "https://page.example/"); !errors.Is(err, errBrowserGone) {
		t.Errorf("closed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	silent := fakeBrowser(t, func(string, string) (string, bool) { return "", false })
	if _, err := silent.read(ctx, "https://page.example/"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("silent: %v", err)
	}
}

func TestBrowserRefusedNavigationIsAnError(t *testing.T) {
	answers := plainAnswers(`{}`)
	c := fakeBrowser(t, func(method, expression string) (string, bool) {
		if method == "Page.navigate" {
			return `{"errorText":"net::ERR_FAILED"}`, true
		}
		return answers(method, expression)
	})
	if _, err := c.read(context.Background(), "https://page.example/"); err == nil || !strings.Contains(err.Error(), "ERR_FAILED") {
		t.Errorf("err = %v", err)
	}
}

func TestReadPageOpensTheBrowserOnlyWhenItHelps(t *testing.T) {
	long := strings.Repeat("plenty of words in the page itself. ", 40)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/shell":
			_, _ = io.WriteString(w, `<div id="root"></div><script src="/app.js"></script>`)
		case "/thin":
			_, _ = io.WriteString(w, `<p>Loading</p><SCRIPT src="/app.js"></SCRIPT>`)
		case "/short":
			_, _ = io.WriteString(w, `<p>A short page with no scripts.</p>`)
		case "/long":
			_, _ = io.WriteString(w, `<script>1</script><p>`+long+`</p>`)
		case "/json":
			w.Header().Set("Content-Type", "application/json")
		case "/refused":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer site.Close()

	var asked int
	old := findPageBrowser
	t.Cleanup(func() { findPageBrowser = old })
	findPageBrowser = func() string { asked++; return "" }

	for _, tc := range []struct {
		path      string
		force     bool
		asks      bool
		text, err string
	}{
		{"/shell", false, true, "", "none was found on this computer"},
		{"/thin", false, true, "Loading", ""},
		{"/short", false, false, "A short page", ""},
		{"/long", false, false, "plenty of words", ""},
		{"/long", true, true, "plenty of words", ""},
		{"/json", true, false, "", "empty document"},
		{"/refused", true, false, "", "HTTP 403"},
		{"/missing", true, false, "", "HTTP 404"},
	} {
		s := &Server{logger: log.New(io.Discard, "", 0), cfg: &Config{}}
		asked = 0
		page, err := s.readPage(context.Background(), site.Client(), site.URL+tc.path, tc.force)
		if (asked > 0) != tc.asks {
			t.Errorf("%s force=%v: browser looked for %d times, want it: %v", tc.path, tc.force, asked, tc.asks)
		}
		if (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: err = %v, want %q", tc.path, err, tc.err)
		}
		if err == nil && !strings.Contains(page.Text, tc.text) {
			t.Errorf("%s: text %q", tc.path, page.Text)
		}
	}

	s := &Server{logger: log.New(io.Discard, "", 0), cfg: &Config{}}
	s.cfg.MCP.Web.NoBrowser = true
	asked = 0
	if _, err := s.readPage(context.Background(), site.Client(), site.URL+"/shell", true); asked != 0 || err == nil || !strings.Contains(err.Error(), "no_browser") {
		t.Errorf("switched off: asked %d, err %v", asked, err)
	}
}

func TestBrowserIsStartedWithoutKeysAndWithItsSandbox(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "sk-or-secret")
	t.Setenv("SOME_TOKEN", "also-secret")
	if env := strings.Join(browserEnv(), "\n"); strings.Contains(env, "secret") {
		t.Errorf("environment: %s", env)
	}
	flags := strings.Join(browserFlags("/p", "127.0.0.1:9"), "\n")
	if strings.Contains(flags, "no-sandbox") || strings.Contains(flags, "remote-debugging-port") {
		t.Errorf("flags: %s", flags)
	}
}

func TestOldBrowserProfilesAreCleanedUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("TMP", t.TempDir())
	} else {
		t.Setenv("TMPDIR", t.TempDir())
	}
	root := os.TempDir()
	stale, fresh, other := filepath.Join(root, browserDirPrefix+"1"), filepath.Join(root, browserDirPrefix+"2"), filepath.Join(root, "someone-elses")
	for _, dir := range []string{stale, fresh, other} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-2 * time.Hour)
	_, _ = os.Chtimes(stale, long, long), os.Chtimes(other, long, long)
	made, err := newBrowserProfile("/nowhere/browser")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("a stale profile was kept")
	}
	for _, dir := range []string{fresh, other, made} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s is gone", dir)
		}
	}
}

// A snap has a /tmp of its own: a profile made in ours is not the one it uses.
func TestSnapBrowserProfileIsWhereBothSidesSeeIt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("snaps are Linux only")
	}
	dir := t.TempDir()
	t.Setenv("HOME", "/home/someone")
	for _, launcher := range []string{"snap", "snapd"} {
		target, link := filepath.Join(dir, launcher), filepath.Join(dir, launcher+"-bin", "chromium")
		if err := errors.Join(os.WriteFile(target, nil, 0o700), os.Mkdir(filepath.Dir(link), 0o700), os.Symlink(target, link)); err != nil {
			t.Fatal(err)
		}
		if got := browserProfileRoot(link); got != "/home/someone/snap/chromium/common" {
			t.Errorf("%s: %s", launcher, got)
		}
	}
	if got := browserProfileRoot(filepath.Join(dir, "snap") + "-none"); got != os.TempDir() {
		t.Errorf("not a snap: %s", got)
	}
}

// What the started program really gets, not only what browserEnv returns.
func TestStartedBrowserGetsNoKeys(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in browser is a shell script")
	}
	t.Setenv("SOME_TOKEN", "a-secret-value")
	dir := t.TempDir()
	script := filepath.Join(dir, "browser")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nenv > \"$0.env\"\necho \"$@\" > \"$0.args\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	conn, stop, err := startBrowser(script, []string{"--headless"})
	if err != nil {
		t.Fatal(err)
	}
	<-conn.gone
	stop()
	env, err := os.ReadFile(script + ".env")
	if err != nil || !strings.Contains(string(env), "PATH=") || strings.Contains(string(env), "a-secret-value") {
		t.Errorf("err %v, environment:\n%s", err, env)
	}
	args, _ := os.ReadFile(script + ".args")
	if got := strings.TrimSpace(string(args)); got != "--remote-debugging-pipe --headless about:blank" {
		t.Errorf("arguments: %s", got)
	}
}

// Chromium driven this way saves no download today; its --dump-dom mode did,
// into ~/Downloads. So it is told, and before any page is open.
func TestBrowserIsToldToRefuseDownloadsFirst(t *testing.T) {
	var sent []string
	toBrowser, ours := io.Pipe()
	defer func() { _ = ours.Close() }()
	fromBrowser, theirs := io.Pipe()
	go func() {
		defer func() { _ = theirs.Close() }()
		in := bufio.NewReader(toBrowser)
		for {
			b, err := in.ReadBytes(0)
			if err != nil || bytes.Contains(b, []byte(`"Page.navigate"`)) {
				return
			}
			sent = append(sent, string(b))
			var req struct{ ID int }
			_ = json.Unmarshal(bytes.TrimSuffix(b, []byte{0}), &req)
			_, _ = fmt.Fprintf(theirs, "{\"id\":%d,\"result\":{}}\x00", req.ID)
		}
	}()
	c := newBrowserConn(fromBrowser, ours)
	_, _ = c.read(context.Background(), "https://page.example/")
	<-c.gone
	all := strings.Join(sent, "\n")
	if !strings.Contains(all, `"Browser.setDownloadBehavior"`) || !strings.Contains(all, `"behavior":"deny"`) {
		t.Errorf("sent before the page was opened:\n%s", all)
	}
}

func TestWebToolsDeclareThatTheyStartABrowser(t *testing.T) {
	for _, off := range []bool{false, true} {
		s := &Server{cfg: &Config{}}
		s.cfg.MCP.Web.NoBrowser = off
		for _, b := range s.webTools() {
			if b.Tool.LaunchesSubprocess == off || (b.Launch == nil) != off {
				t.Errorf("%s with no_browser=%v: launches %v", b.Tool.Name, off, b.Tool.LaunchesSubprocess)
			}
			if b.Launch != nil && b.Launch(nil).Needed {
				t.Errorf("%s would ask before every page", b.Tool.Name)
			}
		}
	}
}
