package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mochiii/daemon/mcp"
	"mochiii/protocol"
)

// webFetchOf is the turn's web_fetch, as the agent gets it.
func webFetchOf(t *testing.T, s *Server, sink *proposalSink) mcp.Builtin {
	t.Helper()
	for _, b := range s.webToolsFor(sink) {
		if b.Tool.Name == "web_fetch" {
			return b
		}
	}
	t.Fatal("no web_fetch")
	return mcp.Builtin{}
}

func checkURL(t *testing.T, ctx context.Context, s *Server, sink *proposalSink, address string) mcp.Result {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"url": address})
	res, err := webFetchOf(t, s, sink).Handler(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// withoutBrowser leaves the browser out, for what does not need one.
func withoutBrowser(t *testing.T) {
	t.Helper()
	old := findPageBrowser
	findPageBrowser = func() string { return "" }
	t.Cleanup(func() { findPageBrowser = old })
}

func fileServer(t *testing.T, s *Server, sink *proposalSink) (port int) {
	t.Helper()
	port = freeTestPort(t)
	if out := startBg(t, s, sink, map[string]any{"command": serveLine(t, "files"), "port": port}); !strings.Contains(out, "web_fetch") {
		t.Errorf("the start does not say how to look at it: %q", out)
	}
	return port
}

// ONLY WHAT THIS DAEMON STARTED IS OPENED: not another server here, not by a
// name that merely leads here, not through a redirect.
//
// Neuter checks: have localRoutes.dial connect to any local port; have
// ownServerCall accept any host.
func TestOnlyAnOwnServerIsOpened(t *testing.T) {
	withoutBrowser(t)
	s := bgServer(t)
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++; _, _ = w.Write([]byte("private")) }))
	defer other.Close()
	port := freeTestPort(t)
	startBg(t, s, nil, map[string]any{"command": serveLine(t), "port": port})

	for _, address := range []string{fmt.Sprintf("http://localhost:%d/", port), fmt.Sprintf("localhost:%d", port), fmt.Sprintf("http://127.0.0.1:%d/", port)} {
		if res := checkURL(t, context.Background(), s, nil, address); res.IsError || !strings.Contains(res.Content, "hello") || !strings.Contains(res.Content, "HTTP 200") {
			t.Errorf("%s: %+v", address, res)
		}
	}
	for _, address := range []string{other.URL, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), fmt.Sprintf("http://127.1:%d/", port), fmt.Sprintf("http://0.0.0.0:%d/", port)} {
		if res := checkURL(t, context.Background(), s, nil, address); !res.IsError {
			t.Errorf("%s was opened: %s", address, res.Content)
		}
	}
	for _, address := range []string{fmt.Sprintf("http://example.com:%d/", port), fmt.Sprintf("http://localhost.example.com:%d/", port), fmt.Sprintf("https://localhost:%d/", port)} {
		raw, _ := json.Marshal(map[string]string{"url": address})
		if _, p := s.ownServerCall(raw); p != nil {
			t.Errorf("%s is taken for an own server", address)
		}
	}
	// A redirect from an own server to another port.
	from := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer from.Close()
	routes := localRoutes{}
	_, fromPort, _ := net.SplitHostPort(from.Listener.Addr().String())
	n := 0
	_, _ = fmt.Sscan(fromPort, &n)
	routes[n] = n
	if _, err := getOwnPage(context.Background(), from.URL, routes); err == nil || !strings.Contains(err.Error(), "another address on this computer") {
		t.Errorf("a redirect to another local port: %v", err)
	}
	if hits != 0 {
		t.Errorf("another program's server was asked %d time(s)", hits)
	}
	s.background.stopAll()
	if res := checkURL(t, context.Background(), s, nil, fmt.Sprintf("http://localhost:%d/", port)); !res.IsError {
		t.Error("a server that was stopped is still an own one")
	}
}

// THE EDITS THE USER HAS NOT SEEN YET ARE IN THE PAGE THAT IS CHECKED. A dev
// server is started a second time on them, which is asked about, judged as a
// command by auto-approve, and stopped after the check. Not approved, the
// result says the page is the old one.
//
// Neuter checks: have waitingEdits return nil; drop defer stop() from
// checkOwnPage; drop web_fetch from launchedLine.
func TestACheckSeesTheTurnsEdits(t *testing.T) {
	withoutBrowser(t)
	s, _, sink := posixRunPlace(t, map[string]string{"index.html": "<p>old words</p>\n"})
	t.Cleanup(s.background.stopAll)
	port := fileServer(t, s, sink)
	address := fmt.Sprintf("http://localhost:%d/", port)
	raw, _ := json.Marshal(map[string]string{"url": address})
	launch := func() mcp.LaunchPlan { return webFetchOf(t, s, sink).Launch(raw) }
	if launch().Needed {
		t.Error("with nothing edited, a check would ask")
	}
	if res := checkURL(t, context.Background(), s, sink, address); !strings.Contains(res.Content, "old words") || strings.Contains(res.Content, "EDITS") {
		t.Errorf("before any edit: %s", res.Content)
	}
	if out, failed := propose(t, s, sink, "index.html", "old words", "new words"); failed {
		t.Fatal(out)
	}
	if res := checkURL(t, context.Background(), s, sink, address); !strings.Contains(res.Content, "old words") || !strings.Contains(res.Content, "EDITS ARE NOT IN THIS PAGE (index.html)") {
		t.Errorf("not approved: %s", res.Content)
	}
	plan := launch()
	if !plan.Needed || !strings.Contains(plan.Program, "on this turn's edits") {
		t.Fatalf("the second server is not asked about: %+v", plan)
	}
	res := checkURL(t, withApprovedLaunch(context.Background(), plan.Key), s, sink, address)
	if !strings.Contains(res.Content, "new words") || !strings.Contains(res.Content, "Checked with this turn's edits") {
		t.Errorf("approved: %s", res.Content)
	}
	if n := len(s.background.runningOnes()); n != 1 {
		t.Errorf("%d servers after the check", n)
	}
	if again := freePortNear(port); again > 0 && answers(port+1) {
		t.Errorf("the second server still answers on port %d", port+1)
	}
	// Auto-approve reads the command as it would read run_command's.
	p := s.background.procNamed("s1")
	p.command = "cat ~/.ssh/id_rsa && " + p.command
	req := protocol.ToolApprovalRequest{Server: mcp.BuiltinServerName, Tool: "web_fetch", Arguments: string(raw), LaunchesSubprocess: true}
	if why := s.autoAsks(req, sink.copyRoot()); !strings.Contains(why, autoAsksSecret) {
		t.Errorf("auto-approve would start it without asking: %q", why)
	}
}

// A project reached through a symlink, as every macOS temp folder is: the
// server's folder is spelt one way and the working copy's origin the other.
//
// Neuter check: drop EvalSymlinks from realFolder.
func TestACheckSeesTheEditsThroughASymlink(t *testing.T) {
	withoutBrowser(t)
	s, real, sink := posixRunPlace(t, map[string]string{"index.html": "<p>old words</p>\n"})
	t.Cleanup(s.background.stopAll)
	link := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	s.workspace = link
	port := fileServer(t, s, sink)
	if out, failed := propose(t, s, sink, "index.html", "old words", "new words"); failed {
		t.Fatal(out)
	}
	raw, _ := json.Marshal(map[string]string{"url": fmt.Sprintf("http://localhost:%d/", port)})
	if plan := webFetchOf(t, s, sink).Launch(raw); !plan.Needed {
		t.Error("the server's folder was not found in the working copy")
	}
	if got := s.folderOf(s.background.procNamed("s1")); got != "." {
		t.Errorf("auto-approve would judge the command in %q", got)
	}
}

// A plain file server needs no second process, and so no question.
func TestAPlainFileServerIsStoodInFor(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	withoutBrowser(t)
	s, _, sink := posixRunPlace(t, map[string]string{"site/index.html": "<p>old words</p>\n"})
	t.Cleanup(s.background.stopAll)
	port := freeTestPort(t)
	startBg(t, s, sink, map[string]any{"command": fmt.Sprintf("python3 -m http.server %d", port), "cwd": "site"})
	if out, failed := propose(t, s, sink, "site/index.html", "old words", "new words"); failed {
		t.Fatal(out)
	}
	raw, _ := json.Marshal(map[string]string{"url": fmt.Sprintf("http://localhost:%d/", port)})
	if webFetchOf(t, s, sink).Launch(raw).Needed {
		t.Error("it would ask")
	}
	if res := checkURL(t, context.Background(), s, sink, fmt.Sprintf("http://localhost:%d/index.html", port)); !strings.Contains(res.Content, "new words") {
		t.Errorf("checked: %s", res.Content)
	}
}

func TestAServerErrorIsReportedWithItsOutput(t *testing.T) {
	withoutBrowser(t)
	s := bgServer(t)
	port := fileServer(t, s, nil)
	res := checkURL(t, context.Background(), s, nil, fmt.Sprintf("http://localhost:%d/none", port))
	if res.IsError || !strings.Contains(res.Content, "HTTP 404") {
		t.Errorf("a missing page: %+v", res)
	}
}

// WHAT CURL COULD NOT SHOW: a stylesheet that is not there, a script that
// throws, an error it logs, a call to a server nobody started; and a picture of
// the page.
//
// Neuter check: drop conn.watchWith from lookAtPage.
func TestRealBrowserReportsWhatIsBrokenInAPage(t *testing.T) {
	realBrowser(t)
	s := bgServer(t)
	asked := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer other.Close()
	write := func(name, body string) {
		if err := os.WriteFile(s.workspace+"/"+name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("bad.html", `<html><head><title>Shop</title><link rel="stylesheet" href="missing.css"></head><body><h1>Welcome to the shop</h1>
		<img src="gone.png"><script>console.error("cart is empty", 7); fetch("`+other.URL+`/api").catch(() => {}); setTimeout(() => nothing.here(), 50)</script></body></html>`)
	write("good.html", `<html><body style="background:#00f"><h1>All fine</h1><script>document.body.append("built by a script")</script></body></html>`)
	port := fileServer(t, s, nil)

	res := checkURL(t, context.Background(), s, nil, fmt.Sprintf("http://localhost:%d/bad.html", port))
	if strings.Contains(res.Content, "could not open it") && os.Getenv("MOCHIII_LIVE_BROWSER") == "" {
		t.Skip("the browser here does not start")
	}
	for _, want := range []string{"missing.css did not load: HTTP 404", "gone.png did not load: HTTP 404", "console.error: cart is empty 7",
		"nothing is not defined", "/api was not asked", "Welcome to the shop", `title="Shop"`} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("not reported: %q", want)
		}
	}
	if strings.Contains(res.Content, "favicon") {
		t.Error("the browser's own request for an icon is reported as the page's")
	}
	if t.Failed() {
		t.Log(res.Content)
	}
	if asked != 0 {
		t.Error("the page reached a server the agent did not start")
	}

	good := checkURL(t, context.Background(), s, nil, fmt.Sprintf("http://localhost:%d/good.html", port))
	if !strings.Contains(good.Content, "no JavaScript error") || !strings.Contains(good.Content, "built by a script") || strings.Contains(good.Content, "PROBLEMS") {
		t.Errorf("a page with nothing wrong: %s", good.Content)
	}
	if len(good.Images) != 1 {
		t.Fatalf("%d pictures", len(good.Images))
	}
	shot, err := png.Decode(bytes.NewReader(good.Images[0].Data))
	if err != nil || shot.Bounds().Dx() != 1280 || shot.Bounds().Dy() < 800 {
		t.Fatalf("the screenshot: %v %v", err, shot)
	}
	if r, g, b, _ := shot.At(1000, 700).RGBA(); r != 0 || g != 0 || b < 0xf000 {
		t.Errorf("the screenshot does not show the page: %x %x %x", r, g, b)
	}
}
