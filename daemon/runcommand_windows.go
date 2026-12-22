//go:build windows

package main

import (
	"context"
	"errors"

	"mochiii/daemon/mcp"
	"os/exec"
	"strconv"
	"syscall"
)

// startFailureHint says what a refusal to start cmd.exe means.
//
// FROM A USER'S SCREENSHOTS (2026-12-22): every command on one Windows machine
// failed with "fork/exec C:\WINDOWS\system32\cmd.exe: Access is denied", and
// the model, told nothing more, tried python, then powershell, then mkdir, until
// its steps ran out. Windows refuses to start a program like that when
// something stands between this program and cmd.exe -- most often antivirus,
// or a policy set on the machine -- and then every command fails alike, so the
// model is told not to retry, and how the user can find out.
func startFailureHint(err error) string {
	if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		return ""
	}
	return ". Windows refused to start cmd.exe for Mochiii. Antivirus software, or a policy on this computer, " +
		"that stops a program from starting a command prompt usually does this (Windows Security's Protection " +
		"history names a block it made). Every command will fail the same way until it is allowed: do not retry " +
		"commands in this turn, write files with the edit tools, and tell the user what could not be run"
}

// shellCommand runs line through cmd.exe, and ending it ends the whole tree.
func shellCommand(ctx context.Context, line string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd.exe")
	// Never nil: nil would hand it the daemon's environment, keys and all.
	cmd.Env = runCommandEnv()
	// Passed as written: cmd.exe parses its own command line.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `/d /s /c "` + line + `"`}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		kill.Env = mcp.ServerEnv(nil)
		return kill.Run()
	}
	return cmd
}
