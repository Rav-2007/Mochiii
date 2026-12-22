package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestALineThatLeavesSomethingRunningIsKnown(t *testing.T) {
	for line, want := range map[string]bool{
		"cd /p/trpio && nohup python3 -m http.server 8080 > /dev/null 2>&1 &": true,
		"cd trpio && python3 -m http.server 8080 &":                           true,
		"npm run dev &":                         true,
		"setsid node server.js":                 true,
		"PORT=3000 nohup node server.js":        true,
		"(cd site && python3 -m http.server) &": true,
		"sleep 1 & wait":                        true,
		"make test && echo ok":                  false,
		"go test ./... 2>&1 | tail":             false,
		"ls &> out.txt":                         false,
		"echo 'a & b'":                          false,
		`echo "fish & chips"`:                   false,
		"echo a\\&b":                            false,
		"cat <&3":                               false,
		"python3 -m http.server 8080":           false,
	} {
		if got := startsInBackground(line); got != want {
			t.Errorf("startsInBackground(%q) = %v, want %v", line, got, want)
		}
	}
}

// THE OWNER'S 404 (2026-12-22): a server started in the working copy kept
// running after the copy was removed. In a turn with a working copy, a line that
// leaves something running runs in the real project, and says so.
//
// Neuter check: drop the startsInBackground case from runCommandPlacement and
// the server's folder is the copy's.
func TestAServerStartedInATurnRunsInTheRealProject(t *testing.T) {
	s, real, sink := posixRunPlace(t, map[string]string{"site/index.html": "<h1>hi</h1>\n", "a.txt": "old\n"})
	if out, failed := propose(t, s, sink, "a.txt", "old", "new"); failed {
		t.Fatalf("the edit did not land in the working copy: %s", out)
	}
	pidFile := filepath.Join(real, "site", "pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	// The stand-in server writes where it runs, then stays.
	res := runIn(t, s, sink, map[string]any{"command": `cd site && nohup sh -c 'pwd > where; echo $$ > pid; exec sleep 30' > /dev/null 2>&1 &`})
	if res.IsError || !strings.Contains(res.Content, "ran in the user's real project") {
		t.Fatalf("the server line was not run, or not said to run, in the real project: %+v", res)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !pathExists(filepath.Join(real, "site", "where")) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	where, err := os.ReadFile(filepath.Join(real, "site", "where"))
	want, _ := filepath.EvalSymlinks(filepath.Join(real, "site"))
	if err != nil || strings.TrimSpace(string(where)) != want {
		t.Errorf("the server runs in %q, want the real project's %q (%v)", strings.TrimSpace(string(where)), want, err)
	}
	// Everything else still runs in the copy, with the edit.
	if res := runIn(t, s, sink, map[string]any{"command": "cat a.txt"}); !strings.Contains(res.Content, "new") {
		t.Errorf("an ordinary command no longer runs in the copy: %q", res.Content)
	}
}
