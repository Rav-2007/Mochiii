package tui

import (
	"encoding/binary"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/erikgeiser/coninput"
)

// keyRecord is a console key record as Windows hands it over.
func keyRecord(vk coninput.VirtualKeyCode, char rune, state coninput.ControlKeyState) coninput.KeyEventRecord {
	return coninput.KeyEventRecord{KeyDown: true, RepeatCount: 1, VirtualKeyCode: vk, Char: char, ControlKeyState: state}
}

// inputRecord packs a key record as ReadConsoleInput fills one in.
func inputRecord(e coninput.KeyEventRecord) coninput.InputRecord {
	var ir coninput.InputRecord
	ir.EventType = coninput.KeyEventType
	down := uint32(0)
	if e.KeyDown {
		down = 1
	}
	binary.LittleEndian.PutUint32(ir.Event[0:4], down)
	binary.LittleEndian.PutUint16(ir.Event[4:6], e.RepeatCount)
	binary.LittleEndian.PutUint16(ir.Event[6:8], uint16(e.VirtualKeyCode))
	binary.LittleEndian.PutUint16(ir.Event[8:10], uint16(e.VirtualScanCode))
	binary.LittleEndian.PutUint16(ir.Event[10:12], uint16(e.Char))
	binary.LittleEndian.PutUint32(ir.Event[12:16], uint32(e.ControlKeyState))
	return ir
}

// THE SCREENSHOT'S TWO KEYS, as Windows Terminal and the old console send them,
// and the keys around them that must not change.
//
// Neuter checks: drop the VK_SPACE case in consoleKey and ctrl+space is a
// space, as Bubble Tea made it; drop the VK_RETURN case and shift+enter is
// enter.
func TestWindowsConsoleKeys(t *testing.T) {
	const (
		lctrl = coninput.LEFT_CTRL_PRESSED
		rctrl = coninput.RIGHT_CTRL_PRESSED
		shift = coninput.SHIFT_PRESSED
		ralt  = coninput.RIGHT_ALT_PRESSED
		lalt  = coninput.LEFT_ALT_PRESSED
	)
	for _, tc := range []struct {
		name string
		rec  coninput.KeyEventRecord
		want string
	}{
		{"ctrl+space, space as its character", keyRecord(coninput.VK_SPACE, ' ', lctrl), autoApproveKey},
		{"ctrl+space, NUL as its character", keyRecord(coninput.VK_SPACE, 0, lctrl), autoApproveKey},
		{"right ctrl+space", keyRecord(coninput.VK_SPACE, ' ', rctrl), autoApproveKey},
		{"space", keyRecord(coninput.VK_SPACE, ' ', 0), " "},
		{"shift+space", keyRecord(coninput.VK_SPACE, ' ', shift), " "},
		{"AltGr+space is a character", keyRecord(coninput.VK_SPACE, ' ', lctrl|ralt), " "},
		{"shift+enter", keyRecord(coninput.VK_RETURN, '\r', shift), "ctrl+j"},
		{"ctrl+enter", keyRecord(coninput.VK_RETURN, '\n', lctrl), "ctrl+j"},
		{"enter", keyRecord(coninput.VK_RETURN, '\r', 0), "enter"},
		{"alt+enter", keyRecord(coninput.VK_RETURN, '\r', lalt), "alt+enter"},
		{"a", keyRecord(0x41, 'a', 0), "a"},
		{"ctrl+c", keyRecord(0x43, 0x03, lctrl), "ctrl+c"},
		{"ctrl+v", keyRecord(0x56, 0x16, lctrl), "ctrl+v"},
		{"ctrl+n", keyRecord(0x4e, 0x0e, lctrl), "ctrl+n"},
		{"AltGr+q is @", keyRecord(0x51, '@', lctrl|ralt), "@"},
		{"alt+b", keyRecord(0x42, 'b', lalt), "alt+b"},
		{"shift+tab", keyRecord(coninput.VK_TAB, '\t', shift), "shift+tab"},
		{"ctrl+up", keyRecord(coninput.VK_UP, 0, lctrl), "ctrl+up"},
		{"shift+left", keyRecord(coninput.VK_LEFT, 0, shift), "shift+left"},
		{"esc", keyRecord(coninput.VK_ESCAPE, 0x1b, 0), "esc"},
		{"backspace", keyRecord(coninput.VK_BACK, '\b', 0), "backspace"},
	} {
		if got := consoleKey(tc.rec).String(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A modifier pressed alone is no key, a key let go is none, and a key held
// down arrives as many times as the console counted it.
func TestWindowsConsoleRecords(t *testing.T) {
	var r consoleReader
	for _, vk := range []coninput.VirtualKeyCode{coninput.VK_SHIFT, coninput.VK_CONTROL, coninput.VK_MENU, coninput.VK_CAPITAL, coninput.VK_LWIN} {
		if got := r.msgs(inputRecord(keyRecord(vk, 0, coninput.LEFT_CTRL_PRESSED))); len(got) != 0 {
			t.Errorf("modifier %#x alone sent %v", vk, got)
		}
	}
	up := keyRecord(0x41, 'a', 0)
	up.KeyDown = false
	if got := r.msgs(inputRecord(up)); len(got) != 0 {
		t.Errorf("a key let go sent %v", got)
	}
	held := keyRecord(0x41, 'a', 0)
	held.RepeatCount = 3
	if got := r.msgs(inputRecord(held)); len(got) != 3 {
		t.Errorf("a key held for 3 sent %d messages", len(got))
	}
}

// THROUGH THE CHAT: ctrl+space as the Windows console sends it turns
// auto-approve on, and types nothing.
func TestWindowsCtrlSpaceTurnsAutoApproveOn(t *testing.T) {
	m := newTestModel()
	next, _ := m.Update(consoleKey(keyRecord(coninput.VK_SPACE, ' ', coninput.LEFT_CTRL_PRESSED)))
	m = next.(chatModel)
	if !m.autoApprove || m.input.Value() != "" {
		t.Fatalf("ctrl+space from the Windows console: on=%t, typed %q", m.autoApprove, m.input.Value())
	}
	var _ tea.Msg = consoleKey(keyRecord(coninput.VK_SPACE, ' ', 0))
}
