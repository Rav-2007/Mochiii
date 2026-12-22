//go:build windows

package tui

import (
	"os"
	"strings"
	"sync"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/erikgeiser/coninput"
	"golang.org/x/sys/windows"
)

// THE CONSOLE'S KEYS ARE READ HERE ON WINDOWS (winkeys.go says why).
//
// Bubble Tea is given an input that is already at its end, so it reads
// nothing, and this reads the console's records and sends Bubble Tea the
// messages they make. It sets the console up as Bubble Tea did (keys as
// records, ctrl+c a key, window sizes reported; the mouse only while /mouse
// has it) and puts the console back as it found it when the program ends.
//
// MOCHIII_BUBBLETEA_INPUT=1 leaves the keys to Bubble Tea, as before: a way
// back on a console this has not met, at the cost of ctrl+space and
// shift+enter.

// consoleInputModes is what the console is set to: what Bubble Tea set.
const consoleInputModes = windows.ENABLE_WINDOW_INPUT | windows.ENABLE_EXTENDED_FLAGS

type winConsole struct {
	conin    windows.Handle
	original uint32
	stop     windows.Handle // set when the program ends: the reader stops waiting

	mu    sync.Mutex
	mouse bool
}

// theConsole is the console this program reads, nil when Bubble Tea does.
var theConsole *winConsole

// takeConsoleInput takes the console's keys from Bubble Tea when standard
// input is a console. It returns the options that keep Bubble Tea from
// reading them, a start for the program once it exists, and a release that
// puts the console back; all three do nothing when it does not take them.
func takeConsoleInput() (opts []tea.ProgramOption, start func(*tea.Program), release func()) {
	none := func() ([]tea.ProgramOption, func(*tea.Program), func()) {
		return nil, func(*tea.Program) {}, func() {}
	}
	if os.Getenv("MOCHIII_BUBBLETEA_INPUT") == "1" {
		return none()
	}
	conin, err := coninput.NewStdinHandle()
	if err != nil {
		return none()
	}
	var original uint32
	if windows.GetConsoleMode(conin, &original) != nil {
		return none() // not a console: a pipe, or a terminal such as mintty
	}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return none()
	}
	if windows.SetConsoleMode(conin, consoleInputModes) != nil {
		_ = windows.CloseHandle(stop)
		return none()
	}
	c := &winConsole{conin: conin, original: original, stop: stop}
	theConsole = c
	// At its end already: Bubble Tea's reader stops at once, and reads
	// nothing again when /mouse makes it start another.
	opts = []tea.ProgramOption{tea.WithInput(strings.NewReader(""))}
	return opts, func(p *tea.Program) { go c.read(p) }, c.release
}

// read sends the program the messages the console's records make, until the
// program ends.
func (c *winConsole) read(p *tea.Program) {
	var reader consoleReader
	handles := []windows.Handle{c.conin, c.stop}
	for {
		which, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
		if err != nil || which != windows.WAIT_OBJECT_0 {
			return // stopped, or the console is gone
		}
		events, err := coninput.ReadNConsoleInputs(c.conin, 16)
		if err != nil {
			return
		}
		for _, ev := range events {
			for _, msg := range reader.msgs(ev) {
				p.Send(msg) // returns at once once the program has ended
			}
		}
	}
}

// release stops the reader and gives the console back as it was.
func (c *winConsole) release() {
	_ = windows.SetEvent(c.stop)
	_ = windows.SetConsoleMode(c.conin, c.original)
}

// consoleMouseMode has the console report the mouse, or stop, as Bubble Tea
// did when the mouse was captured (/mouse).
func consoleMouseMode(on bool) {
	c := theConsole
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mouse == on {
		return
	}
	c.mouse = on
	mode := uint32(consoleInputModes)
	if on {
		mode |= windows.ENABLE_MOUSE_INPUT
	}
	_ = windows.SetConsoleMode(c.conin, mode)
}
