//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// givePipe hands the browser its control pipe as descriptors 3 and 4, where it
// looks for it, and puts it in a process group of its own for killBrowser.
func givePipe(cmd *exec.Cmd, in, out *os.File) ([]string, error) {
	cmd.ExtraFiles = []*os.File{in, out}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return []string{"--remote-debugging-pipe"}, nil
}

func killBrowser(cmd *exec.Cmd) {
	if cmd.Process != nil && cmd.Process.Pid > 0 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
