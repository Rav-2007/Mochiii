package tui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// OPENING THE USER'S OWN BROWSER, with what the system already has: nothing is
// installed for it. The address is checked by the caller (localAddress) and is
// one argument of a program started directly, never a line given to a shell.

// browserLaunchWait is how long an opener may take to fail. One still running
// after it has opened the page: xdg-open can become the browser itself.
const browserLaunchWait = 2 * time.Second

var errNoBrowserOpener = errors.New("nothing here opens one: no xdg-open or gio")

// browserOpeners are the programs that open an address, first choice first.
func browserOpeners(goos string, env func(string) string) [][]string {
	switch goos {
	case "darwin":
		return [][]string{{"open"}}
	case "windows":
		return [][]string{{"rundll32", "url.dll,FileProtocolHandler"}}
	}
	openers := [][]string{{"xdg-open"}, {"gio", "open"}}
	if env("WSL_DISTRO_NAME") != "" { // the browser is Windows'
		openers = append([][]string{{"wslview"}, {"rundll32.exe", "url.dll,FileProtocolHandler"}}, openers...)
	}
	return openers
}

// browserOnThisScreen says whether a browser opened here would be in front of
// the person: not over SSH, and not on a Linux machine with no desktop.
func browserOnThisScreen(goos string, env func(string) string) bool {
	if env("SSH_CONNECTION") != "" || env("SSH_TTY") != "" {
		return false
	}
	if goos == "darwin" || goos == "windows" || env("WSL_DISTRO_NAME") != "" {
		return true
	}
	return env("DISPLAY") != "" || env("WAYLAND_DISPLAY") != ""
}

// openInBrowser opens address with the first opener this machine has.
func openInBrowser(address string) error {
	if !browserOnThisScreen(runtime.GOOS, os.Getenv) {
		return errors.New("this session has no screen for one")
	}
	for _, opener := range browserOpeners(runtime.GOOS, os.Getenv) {
		path, err := exec.LookPath(opener[0])
		if err != nil {
			continue
		}
		// No terminal and no output: what a browser prints belongs nowhere in the chat.
		cmd := exec.Command(path, append(append([]string{}, opener[1:]...), address)...) //nolint:gosec // a fixed program, and an address localAddress allowed
		cmd.SysProcAttr = detachedProcAttr()                                             // it outlives this program, and ctrl+c here is not for it
		if err := cmd.Start(); err != nil {
			return err
		}
		ended := make(chan error, 1)
		go func() { ended <- cmd.Wait() }()
		select {
		case err := <-ended:
			if err != nil {
				return fmt.Errorf("%s: %w", opener[0], err)
			}
		case <-time.After(browserLaunchWait):
		}
		return nil
	}
	return errNoBrowserOpener
}
