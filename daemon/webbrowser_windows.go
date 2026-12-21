//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// givePipe hands the browser its control pipe as two inherited handles named on
// its command line; Windows has no numbered descriptors to agree on.
func givePipe(cmd *exec.Cmd, in, out *os.File) ([]string, error) {
	var handles []syscall.Handle
	for _, f := range []*os.File{in, out} {
		h := windows.Handle(f.Fd())
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return nil, err
		}
		handles = append(handles, syscall.Handle(h))
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: handles}
	return []string{"--remote-debugging-pipe", fmt.Sprintf("--remote-debugging-io-pipes=%d,%d", handles[0], handles[1])}, nil
}

// killBrowser ends the browser; its own child processes end when it does.
func killBrowser(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
