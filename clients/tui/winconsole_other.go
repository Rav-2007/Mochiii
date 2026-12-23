//go:build !windows

package tui

import tea "github.com/charmbracelet/bubbletea"

// takeConsoleInput leaves the keys to Bubble Tea: a terminal here sends
// ctrl+space as NUL, which Bubble Tea names ctrl+@ (winconsole_windows.go).
func takeConsoleInput() (opts []tea.ProgramOption, start func(*tea.Program), release func()) {
	return nil, func(*tea.Program) {}, func() {}
}

// consoleMouseMode: the terminal is told by Bubble Tea's own sequences here.
func consoleMouseMode(bool) {}
