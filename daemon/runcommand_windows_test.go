//go:build windows

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A REAL COMMAND THROUGH cmd.exe. Every run_command test before this one was
// POSIX shell and skipped here, so a Windows machine where no command could
// start (2026-12-22) was the first to run one.
func TestARealCommandRunsOnWindows(t *testing.T) {
	s := &Server{cfg: &Config{}, workspace: t.TempDir(), logger: quietLogger()}
	_ = os.WriteFile(filepath.Join(s.workspace, "here.txt"), nil, 0o644)
	res := runCmd(t, s, map[string]any{"command": `echo made> new.txt && dir /b`})
	if res.IsError || !strings.HasPrefix(res.Content, "Exit code 0") || !strings.Contains(res.Content, "here.txt") {
		t.Fatalf("dir: %+v", res)
	}
	if !pathExists(filepath.Join(s.workspace, "new.txt")) {
		t.Error("the command did not run in the project")
	}
	res = runCmd(t, s, map[string]any{"command": `echo "two words" & exit /b 3`})
	if !strings.HasPrefix(res.Content, "Exit code 3") || !strings.Contains(res.Content, `"two words"`) {
		t.Errorf("a failing command: %+v", res)
	}
}

// A refusal to start cmd.exe says what it usually is and not to retry.
func TestARefusedStartIsExplained(t *testing.T) {
	err := &fs.PathError{Op: "fork/exec", Path: `C:\WINDOWS\system32\cmd.exe`, Err: syscall.ERROR_ACCESS_DENIED}
	if hint := startFailureHint(err); !strings.Contains(hint, "Antivirus") || !strings.Contains(hint, "do not retry") {
		t.Errorf("hint: %q", hint)
	}
	if hint := startFailureHint(&fs.PathError{Op: "fork/exec", Err: syscall.ERROR_FILE_NOT_FOUND}); hint != "" {
		t.Errorf("another failure got the hint: %q", hint)
	}
}
