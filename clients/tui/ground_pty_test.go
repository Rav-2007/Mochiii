//go:build linux

package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// colourTerm is a terminal with colours of its own: it keeps what it is asked to
// draw with, and says what that is.
type colourTerm struct {
	mu         sync.Mutex
	text, back string
	seen       strings.Builder
	sets       int
	// ignores is a terminal that answers and never changes, noReset one that does
	// not know OSC 110 and 111, and silent the questions one does not answer.
	ignores, noReset bool
	silent           string
}

const ownText, ownBack = "#ffffff", "#300a24"

var oscColour = regexp.MustCompile(`\x1b\](10|11|110|111)(?:;([^\x1b\x07]*))?(?:\x1b\\|\x07)|\x1b\[6n`)

func (c *colourTerm) take(data string) (answer string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen.WriteString(data)
	for _, hit := range oscColour.FindAllStringSubmatch(data, -1) {
		at, own := &c.text, ownText
		if strings.HasPrefix(hit[1], "11") && hit[1] != "110" {
			at, own = &c.back, ownBack
		}
		switch {
		case hit[1] == "":
			answer += "\x1b[1;1R"
		case hit[2] == "?" && !strings.Contains(c.silent, hit[1]):
			v := *at
			answer += "\x1b]" + hit[1] + ";rgb:" + strings.Join([]string{v[1:3] + v[1:3], v[3:5] + v[3:5], v[5:7] + v[5:7]}, "/") + "\x1b\\"
		case hit[2] == "?" || c.ignores:
		case len(hit[1]) == 3:
			if !c.noReset {
				*at = own
			}
		default:
			c.sets++
			*at = hit[2]
		}
	}
	return answer
}

func (c *colourTerm) now() (text, back string, sets int, seen string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text, c.back, c.sets, c.seen.String()
}

// open starts the real client in c and waits for its first screen.
func (c *colourTerm) open(t *testing.T, env ...string) (*exec.Cmd, *os.File) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a binary and starts a subprocess")
	}
	c.text, c.back = ownText, ownBack
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := buildTUI(t)
	hostileDaemonForPTY(t, real, "an ordinary answer")
	master, slaveName := ptyPair(t)
	setWinsize(t, master, 30, 100)
	slave, err := os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--workspace", real)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "CI=", "NO_COLOR=", groundEnv+"=")
	cmd.Env = append(cmd.Env, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = slave.Close()
	go func() {
		chunk := make([]byte, 1<<16)
		for {
			n, err := master.Read(chunk)
			if err != nil {
				return
			}
			if answer := c.take(string(chunk[:n])); answer != "" {
				_, _ = master.Write([]byte(answer))
			}
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = master.Close()
	})
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, _, _, seen := c.now(); strings.Contains(seen, "(ctrl+space)") {
			return cmd, master
		}
		if time.Now().After(deadline) {
			_, _, _, seen := c.now()
			t.Fatalf("the client never drew its first screen: %q", seen)
		}
	}
}

// THE TERMINAL GETS ITS OWN COLOURS BACK, however the chat ends, and whether or
// not it knows the sequences that reset them.
//
// Neuter checks: drop giveBack() from main.go -- every way out leaves it navy;
// call it after finish() -- SIGQUIT does; drop groundSet from groundReset -- the
// terminal without resets stays navy.
func TestTheTerminalGetsItsColoursBack(t *testing.T) {
	ways := map[string]func(*exec.Cmd, *os.File){
		"ctrl+c": func(_ *exec.Cmd, master *os.File) {
			_, _ = master.Write([]byte{3})
			time.Sleep(200 * time.Millisecond)
			_, _ = master.Write([]byte{3})
		},
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		ways[sig.String()] = func(cmd *exec.Cmd, _ *os.File) { _ = cmd.Process.Signal(sig) }
	}
	for name, leave := range ways {
		for _, noReset := range []bool{false, true} {
			c := &colourTerm{noReset: noReset}
			cmd, master := c.open(t)
			if text, back, _, _ := c.now(); text != groundText || back != groundBack {
				t.Fatalf("while the chat is open the terminal draws %s on %s, want %s on %s", text, back, groundText, groundBack)
			}
			leave(cmd, master)
			waitOrFail(t, cmd, 10*time.Second, syscall.SIGTERM)
			time.Sleep(100 * time.Millisecond) // its last bytes are read
			if text, back, _, _ := c.now(); text != ownText || back != ownBack {
				t.Errorf("after %s (no resets: %v) the terminal is left drawing %s on %s", name, noReset, text, back)
			}
		}
	}
}

// A terminal that does not say what it has is not changed, nor is one whose user
// said not to; and one that ignores the change is not taken for a dark one.
func TestTheTerminalsColoursAreLeftAlone(t *testing.T) {
	for name, c := range map[string]struct {
		term *colourTerm
		env  string
		asks bool
	}{
		"it does not answer":    {term: &colourTerm{silent: "10 11"}},
		"it has no text to say": {term: &colourTerm{silent: "10"}},
		"it has no back to say": {term: &colourTerm{silent: "11"}},
		"it ignores it":         {term: &colourTerm{ignores: true}, asks: true},
		"the off switch":        {term: &colourTerm{}, env: groundEnv + "=" + groundEnvKeep},
		"no colour":             {term: &colourTerm{}, env: "NO_COLOR=1"},
		"inside tmux":           {term: &colourTerm{}, env: "TERM=tmux-256color"},
	} {
		t.Run(name, func(t *testing.T) {
			term := c.term
			_, _ = term.open(t, c.env)
			text, back, sets, seen := term.now()
			if text != ownText || back != ownBack || sets != 0 {
				t.Errorf("the terminal draws %s on %s after %d changes", text, back, sets)
			}
			if asked := strings.Contains(seen, groundBack); asked != c.asks {
				t.Errorf("a change was asked for: %v, want %v", asked, c.asks)
			}
		})
	}
}
