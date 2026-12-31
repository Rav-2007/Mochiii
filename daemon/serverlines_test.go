package main

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"mochiii/daemon/mcp"
	"mochiii/protocol"
)

// A SERVER STARTED SO THAT NOBODY COULD SEE OR STOP IT IS RECOGNISED, and what
// only looks like one is not (serverlines.go).
func TestAServerLineIsKnown(t *testing.T) {
	for line, want := range map[string][2]string{
		"cd site && python3 -m http.server 8000 > /tmp/x.log 2>&1 & echo started": {"python3 -m http.server 8000", "site"},
		"python3 -m http.server":                          {"python3 -m http.server", ""},
		"nohup npm run dev &":                             {"npm run dev", ""},
		"npm run dev:web | tee log &":                     {"npm run dev:web", ""},
		"npm start":                                       {"npm start", ""},
		"npx --yes vite --port 5173":                      {"npx --yes vite --port 5173", ""},
		"pnpm exec next dev":                              {"pnpm exec next dev", ""},
		"NAME='a b' PORT=3000 nohup node app.js &":        {`NAME="a b" PORT=3000 node app.js`, ""},
		"(cd web/app && php -S localhost:8080 &)":         {"php -S localhost:8080", "web/app"},
		"python manage.py runserver 0.0.0.0:8000":         {"python manage.py runserver 0.0.0.0:8000", ""},
		"uvicorn main:app --reload &\ncurl localhost":     {"uvicorn main:app --reload", ""},
		"fuser -k 8000/tcp; python -m http.server 8000 &": {"python -m http.server 8000", ""},
		`serve "my site"`:                                 {`serve "my site"`, ""},

		// It ends with the line.
		"python3 -m http.server 8000 & sleep 1; curl localhost:8000; kill $!": {},
		"timeout 5 npm run dev":         {},
		"trap 'kill 0' EXIT; npm start": {},
		// Not servers.
		"npm run build": {}, "npm test": {}, "vite build": {}, "npx vite build": {}, "go test ./...": {},
		"python3 app.py": {}, "python3 -m pytest -p no:cacheprovider": {}, "uvicorn --version": {}, "vite -v": {},
		"echo npm start": {}, `git commit -m "npm start"`: {}, "curl localhost:8000 &": {}, "sleep 5 &": {},
		"cat <<EOF\nnpm start\nEOF": {}, "": {}, "npm": {}, "rails new shop": {},
	} {
		command, dir := serverInLine(line)
		if command != want[0] || (command != "" && dir != want[1]) {
			t.Errorf("%q: got %q in %q, want %q in %q", line, command, dir, want[0], want[1])
		}
	}
}

// The call handed back is one that works as it stands.
func TestTheRefusalNamesTheCallToMake(t *testing.T) {
	why := serverLineRefusal(runCommandArgs{Command: "cd site && python3 -m http.server 8000 &", Cwd: "web"})
	var call runCommandArgs
	for _, l := range strings.Split(why, "\n") {
		if strings.HasPrefix(l, "{") {
			if err := json.Unmarshal([]byte(l), &call); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := (runCommandArgs{Command: "python3 -m http.server 8000", Cwd: "web/site", KeepRunning: true, Port: 8000}); call != want {
		t.Errorf("call %+v, want %+v, in %q", call, want, why)
	}
	if again := serverLineRefusal(call); again != "" {
		t.Errorf("the call it named is refused too: %q", again)
	}
	if why := serverLineRefusal(runCommandArgs{Command: "cd /srv/site && npm start &"}); !strings.Contains(why, `"command":"cd /srv/site \u0026\u0026 npm start"`) {
		t.Errorf("a folder elsewhere was lost: %q", why)
	}
}

// Refused by the probe, which runs before anyone is asked -- with and without a
// working copy.
//
// Neuter check: drop serverLineRefusal from runCommandPlacement.
func TestAnUntrackedServerIsRefusedBeforeTheUserIsAsked(t *testing.T) {
	s := bgServer(t)
	for _, line := range []string{"python3 -m http.server 8000 &", "npm start"} {
		raw, _ := json.Marshal(map[string]any{"command": line})
		if _, why := s.runCommandPlacement(raw, &proposalSink{}); !strings.Contains(why, "keep_running") {
			t.Errorf("%q was not refused: %q", line, why)
		}
		raw, _ = json.Marshal(map[string]any{"command": line, "keep_running": true})
		if _, why := s.runCommandPlacement(raw, &proposalSink{}); why != "" {
			t.Errorf("%q with keep_running was refused: %q", line, why)
		}
	}
}

func TestPythonsServerIsKeptPrivate(t *testing.T) {
	for line, want := range map[string]string{
		"python3 -m http.server 8000":                "python3 -m http.server 8000 --bind 127.0.0.1",
		"cd a && python -m http.server":              "cd a && python -m http.server --bind 127.0.0.1",
		"python3 -m http.server 8000 --bind 0.0.0.0": "python3 -m http.server 8000 --bind 0.0.0.0",
		"python3 -m http.server -b 0.0.0.0 8000":     "python3 -m http.server -b 0.0.0.0 8000",
		"npm run dev":                                "npm run dev",
	} {
		if got, changed := keptPrivate(line); got != want || changed != (line != want) {
			t.Errorf("%q became %q (%v), want %q", line, got, changed, want)
		}
	}
}

// THE OWNER'S SERVER, 2026-12-30: python's, asked for with a port. It answers on
// this computer only, a second start of the same line is the same server, and
// one shared on purpose is said to be open to the network.
//
// Neuter checks: drop keptPrivate from startBackground; compare p.command there.
func TestAPythonServerIsPrivateUnlessShared(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	s, port := bgServer(t), freeTestPort(t)
	line := fmt.Sprintf("python3 -m http.server %d", port)
	if out := startBg(t, s, nil, map[string]any{"command": line}); !strings.Contains(out, fmt.Sprintf("serving at http://localhost:%d", port)) ||
		!strings.Contains(out, "only this computer") || strings.Contains(out, openToNetworkNote) {
		t.Errorf("started private, it said %q", out)
	}
	if answersOnNetwork(port) {
		t.Error("another device can open it")
	}
	if out := startBg(t, s, nil, map[string]any{"command": line}); !strings.Contains(out, "already running") {
		t.Errorf("the same line started a second one: %q", out)
	}
	shared := freeTestPort(t)
	out := startBg(t, s, nil, map[string]any{"command": fmt.Sprintf("python3 -m http.server %d --bind 0.0.0.0", shared)})
	if !answersOnNetwork(shared) {
		t.Skip("this computer has no network address")
	}
	if !strings.Contains(out, openToNetworkNote) {
		t.Errorf("shared, it said %q", out)
	}
	for _, d := range askDevServers(t, s, protocol.DevServersRequest{Action: protocol.DevServersList}).Servers {
		if d.Network != (d.ID == "s2") {
			t.Errorf("%s listed with network=%v", d.ID, d.Network)
		}
	}
}

// A RESTART IS ASKED ABOUT, whatever the configuration allows, and auto-approve
// judges the command as it would judge run_command's.
//
// Neuter checks: drop the Restart case from builtinBackground; drop
// launchApproved from restartTool; drop launchedLine from autoAsks.
func TestTheModelRestartsItsServer(t *testing.T) {
	s, port := bgServer(t), freeTestPort(t)
	startBg(t, s, nil, map[string]any{"command": serveLine(t), "port": port})
	before := s.background.procNamed("s1")
	restart := func(raw json.RawMessage) string {
		res, err := s.builtinBackground(withApprovedLaunch(t.Context(), s.backgroundLaunch(raw).Key), raw)
		if err != nil {
			t.Fatal(err)
		}
		return res.Content
	}
	for call, asks := range map[string]bool{`{}`: false, `{"id":"s1"}`: false, `{"id":"s1","stop":true}`: false, `{"id":"s1","restart":true}`: true} {
		if plan := s.backgroundLaunch(json.RawMessage(call)); plan.Needed != asks || plan.Repeatable {
			t.Errorf("%s: %+v", call, plan)
		}
	}
	if res, _ := s.builtinBackground(t.Context(), json.RawMessage(`{"id":"s1","restart":true}`)); !res.IsError || !before.running() {
		t.Errorf("restarted without a yes: %+v", res)
	}
	req := protocol.ToolApprovalRequest{Server: mcp.BuiltinServerName, Tool: bgToolName, Arguments: `{"id":"s1","restart":true}`, LaunchesSubprocess: true}
	was := before.command
	before.command = "cat ~/.ssh/id_rsa && " + was
	if why := s.autoAsks(req, ""); !strings.Contains(why, autoAsksSecret) {
		t.Errorf("auto-approve would restart it without asking: %q", why)
	}
	before.command = was
	if out := restart(json.RawMessage(`{"id":"s1","restart":true}`)); !strings.Contains(out, "Restarted s1") || !strings.Contains(out, fmt.Sprint(port)) {
		t.Errorf("restart said %q", out)
	}
	if now := s.background.procNamed("s1"); before.running() || now == before || !now.running() || !answers(port) {
		t.Error("the server was not replaced by a running one")
	}
	if out := restart(json.RawMessage(`{"id":"s7","restart":true}`)); !strings.Contains(out, "s7") {
		t.Errorf("restarting what is not there said %q", out)
	}
}
