//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// backgroundCommand runs line through the user's shell, as run_command does
// (shellCommand), with env and in a process group of its own so stopping it
// stops everything it started -- but bound to no context: it outlives the call.
func backgroundCommand(line string, env []string) *exec.Cmd {
	shell, login := shellPath()
	flag := "-c"
	if login {
		flag = "-lc"
	}
	cmd := exec.Command(shell, flag, line)
	cmd.Env = env // never nil: nil would hand it the daemon's environment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// bgTree is what stopping a background process and everything it started
// needs: on POSIX its process group, whose id is its pid.
type bgTree struct{ pid int }

// startBackgroundTree starts cmd as the leader of its own group.
func startBackgroundTree(cmd *exec.Cmd) (*bgTree, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &bgTree{pid: cmd.Process.Pid}, nil
}

// terminate asks the group to stop (SIGTERM), or makes it (SIGKILL). The pid
// guard is not padding: kill(2) reads -0 as the daemon's own group.
func (t *bgTree) terminate(force bool) {
	if t == nil || t.pid <= 0 {
		return
	}
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	_ = syscall.Kill(-t.pid, sig)
}

// release drops what the tree held: nothing on POSIX.
func (t *bgTree) release() {}
