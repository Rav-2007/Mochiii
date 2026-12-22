package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// THE OWNER'S "RUN THE LIVE SERVER" (2026-12-22): `cd site && nohup ... &`
// started the server and was reported as "the command could not be run:
// exec: WaitDelay expired before I/O complete". It worked: it says so, and that
// something is left running.
//
// Neuter check: drop the exec.ErrWaitDelay case from runShellLine and the
// result is the old failure.
//
// The ( ... ; :) is the background subshell bash made of the owner's line, which
// stays and holds the output while the server lives; some shells exec the last
// command of a list instead, and nothing is held.
func TestACommandThatLeavesAServerRunningWorked(t *testing.T) {
	s := terminalServer(t)
	if err := os.MkdirAll(filepath.Join(s.workspace, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(s.workspace, "site", "pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	res := runCmd(t, s, map[string]any{"command": `cd site && (nohup sh -c 'echo $$ > pid; exec sleep 30' > /dev/null 2>&1; :) &`})
	if res.IsError || !strings.HasPrefix(res.Content, "Exit code 0") || !strings.Contains(res.Content, "left a process running") {
		t.Fatalf("a server started in the background was reported as: %+v", res)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !pathExists(pidFile) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !pathExists(pidFile) {
		t.Error("the background process never started")
	}
}

// A refused local fetch says how to check a local server, so the model does not
// say one works without having seen it.
func TestALocalFetchRefusalSaysHowToCheck(t *testing.T) {
	if !strings.Contains(localFetchHint, "curl") || !strings.Contains(localFetchHint, "do not say the server works") {
		t.Errorf("the hint: %q", localFetchHint)
	}
}
