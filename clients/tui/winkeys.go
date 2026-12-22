package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/erikgeiser/coninput"
)

// THE WINDOWS CONSOLE'S KEYS, READ HERE RATHER THAN BY BUBBLE TEA (2026-12-22).
//
// THE DEFECT, from a user's screenshots of Windows Terminal running cmd.exe:
// ctrl+space never turned auto-approve on, and shift+enter sent the prompt
// instead of starting a new line. Windows hands a console program each key as
// a record that says which key it was and which of ctrl, shift and alt were
// held. Bubble Tea 1.3.4 (key_windows.go) reads those records and drops the
// part that matters: the space bar is always a plain space, ctrl or not, and
// Enter is always Enter, shift or not. Its key message has no field to carry
// ctrl or shift, so nothing after it can tell.
//
// So on Windows this program reads the console's records itself
// (winconsole_windows.go) and hands Bubble Tea the messages below, built as
// Bubble Tea builds them -- this is its keyType and mouseEvent, adapted (MIT,
// Copyright (c) 2020-2025 Charmbracelet, Inc; THIRD_PARTY_LICENSES.txt) --
// except for these:
//
//   - ctrl+space is ctrl+@, the name every other terminal's NUL gets, which is
//     the key auto-approve listens for (autoapprove.go);
//   - shift+enter and ctrl+enter are ctrl+j, a line feed, which starts a new
//     line in the prompt (linebreak.go) -- the one key every terminal can send
//     for it;
//   - a modifier pressed on its own (ctrl, alt, shift, caps lock, the Windows
//     key) is not a key at all. Bubble Tea skipped shift alone and sent the
//     others as a NUL character;
//   - a character typed with AltGr is not alt+ it: Bubble Tea marked it Alt,
//     and the prompt's alt+b, alt+f and alt+d would have taken those.
//
// It is plain Go over the record, so it is tested on every platform
// (winkeys_test.go).

// consoleReader turns console input records into Bubble Tea messages. It
// remembers the last mouse buttons and window size, as Bubble Tea's reader did.
type consoleReader struct {
	buttons coninput.ButtonState
	size    coninput.WindowBufferSizeEventRecord
}

// msgs is what one input record becomes: a key held down for repeats is that
// many keys; a record that is nothing to this program is none.
func (c *consoleReader) msgs(ev coninput.InputRecord) []tea.Msg {
	switch e := ev.Unwrap().(type) {
	case coninput.KeyEventRecord:
		if !e.KeyDown || modifierOnly(e.VirtualKeyCode) {
			return nil
		}
		key := consoleKey(e)
		out := make([]tea.Msg, 0, max(1, int(e.RepeatCount)))
		for i := 0; i < int(e.RepeatCount); i++ {
			out = append(out, key)
		}
		return out
	case coninput.WindowBufferSizeEventRecord:
		if e == c.size {
			return nil
		}
		c.size = e
		return []tea.Msg{tea.WindowSizeMsg{Width: int(e.Size.X), Height: int(e.Size.Y)}}
	case coninput.MouseEventRecord:
		m := consoleMouse(c.buttons, e)
		c.buttons = e.ButtonState
		if m.Button == tea.MouseButtonNone && m.Action != tea.MouseActionMotion {
			return nil // a record that is no press, release, wheel or move
		}
		return []tea.Msg{m}
	}
	return nil
}

// modifierOnly reports a key that only changes what other keys mean.
func modifierOnly(code coninput.VirtualKeyCode) bool {
	switch code {
	case coninput.VK_SHIFT, coninput.VK_CONTROL, coninput.VK_MENU, coninput.VK_CAPITAL,
		coninput.VK_LWIN, coninput.VK_RWIN:
		return true
	}
	return false
}

// consoleKey is the key message for one key record.
func consoleKey(e coninput.KeyEventRecord) tea.KeyMsg {
	alt := e.ControlKeyState.Contains(coninput.LEFT_ALT_PRESSED | coninput.RIGHT_ALT_PRESSED)
	ctrl := e.ControlKeyState.Contains(coninput.LEFT_CTRL_PRESSED | coninput.RIGHT_CTRL_PRESSED)
	shift := e.ControlKeyState.Contains(coninput.SHIFT_PRESSED)
	// AltGr is reported as left ctrl with right alt: it types a character (@,
	// € and { on many keyboards), and the ctrl in it is not a ctrl.
	altGr := e.ControlKeyState.Contains(coninput.LEFT_CTRL_PRESSED) && e.ControlKeyState.Contains(coninput.RIGHT_ALT_PRESSED)
	switch e.VirtualKeyCode {
	case coninput.VK_SPACE:
		if (ctrl && !altGr) || e.Char == 0 {
			return tea.KeyMsg{Type: tea.KeyCtrlAt, Alt: alt && !altGr}
		}
	case coninput.VK_RETURN:
		if (shift || ctrl) && !altGr {
			return tea.KeyMsg{Type: tea.KeyCtrlJ, Alt: alt}
		}
	}
	t := consoleKeyType(e)
	msg := tea.KeyMsg{Type: t, Alt: alt && !altGr}
	// The character only for a key that types one, as Bubble Tea does.
	if t == tea.KeyRunes {
		msg.Runes = []rune{e.Char}
	}
	return msg
}

// consoleKeyType is Bubble Tea's keyType (key_windows.go, v1.3.4).
func consoleKeyType(e coninput.KeyEventRecord) tea.KeyType {
	code := e.VirtualKeyCode
	shift := e.ControlKeyState.Contains(coninput.SHIFT_PRESSED)
	ctrl := e.ControlKeyState.Contains(coninput.LEFT_CTRL_PRESSED | coninput.RIGHT_CTRL_PRESSED)
	// arrow picks one of four kinds of the same key by what is held.
	arrow := func(both, s, c, plain tea.KeyType) tea.KeyType {
		switch {
		case shift && ctrl:
			return both
		case shift:
			return s
		case ctrl:
			return c
		}
		return plain
	}
	switch code {
	case coninput.VK_RETURN:
		return tea.KeyEnter
	case coninput.VK_BACK:
		return tea.KeyBackspace
	case coninput.VK_TAB:
		if shift {
			return tea.KeyShiftTab
		}
		return tea.KeyTab
	case coninput.VK_SPACE:
		return tea.KeyRunes // as on every other platform: a space is text
	case coninput.VK_ESCAPE:
		return tea.KeyEscape
	case coninput.VK_UP:
		return arrow(tea.KeyCtrlShiftUp, tea.KeyShiftUp, tea.KeyCtrlUp, tea.KeyUp)
	case coninput.VK_DOWN:
		return arrow(tea.KeyCtrlShiftDown, tea.KeyShiftDown, tea.KeyCtrlDown, tea.KeyDown)
	case coninput.VK_RIGHT:
		return arrow(tea.KeyCtrlShiftRight, tea.KeyShiftRight, tea.KeyCtrlRight, tea.KeyRight)
	case coninput.VK_LEFT:
		return arrow(tea.KeyCtrlShiftLeft, tea.KeyShiftLeft, tea.KeyCtrlLeft, tea.KeyLeft)
	case coninput.VK_HOME:
		return arrow(tea.KeyCtrlShiftHome, tea.KeyShiftHome, tea.KeyCtrlHome, tea.KeyHome)
	case coninput.VK_END:
		return arrow(tea.KeyCtrlShiftEnd, tea.KeyShiftEnd, tea.KeyCtrlEnd, tea.KeyEnd)
	case coninput.VK_PRIOR:
		return tea.KeyPgUp
	case coninput.VK_NEXT:
		return tea.KeyPgDown
	case coninput.VK_DELETE:
		return tea.KeyDelete
	}
	cks := e.ControlKeyState
	if (cks.Contains(coninput.LEFT_CTRL_PRESSED) && cks.Contains(coninput.RIGHT_ALT_PRESSED)) ||
		(!cks.Contains(coninput.LEFT_CTRL_PRESSED) && !cks.Contains(coninput.RIGHT_CTRL_PRESSED)) {
		return tea.KeyRunes // AltGr, or no ctrl: the character typed
	}
	// ctrl and a letter: the control character it makes.
	switch {
	case e.Char == '@':
		return tea.KeyCtrlAt
	case e.Char >= 0x01 && e.Char <= 0x1a:
		return tea.KeyCtrlA + tea.KeyType(e.Char-0x01) // ctrl+a .. ctrl+z
	case e.Char == 0x1b:
		return tea.KeyCtrlOpenBracket
	case e.Char == 0x1c:
		return tea.KeyCtrlBackslash
	case e.Char == 0x1f:
		return tea.KeyCtrlUnderscore
	}
	switch code {
	case coninput.VK_OEM_4:
		return tea.KeyCtrlOpenBracket
	case coninput.VK_OEM_6:
		return tea.KeyCtrlCloseBracket
	}
	return tea.KeyRunes
}

// consoleMouse is Bubble Tea's mouseEvent (key_windows.go, v1.3.4): mouse
// records arrive only while /mouse has the mouse captured. Button and Action
// only: the chat's viewport reads nothing else, and Type is deprecated.
func consoleMouse(p coninput.ButtonState, e coninput.MouseEventRecord) tea.MouseMsg {
	ev := tea.MouseMsg{
		X:     int(e.MousePositon.X),
		Y:     int(e.MousePositon.Y),
		Alt:   e.ControlKeyState.Contains(coninput.LEFT_ALT_PRESSED | coninput.RIGHT_ALT_PRESSED),
		Ctrl:  e.ControlKeyState.Contains(coninput.LEFT_CTRL_PRESSED | coninput.RIGHT_CTRL_PRESSED),
		Shift: e.ControlKeyState.Contains(coninput.SHIFT_PRESSED),
	}
	switch e.EventFlags {
	case coninput.CLICK, coninput.DOUBLE_CLICK:
		ev.Button, ev.Action = consoleMouseButton(p, e.ButtonState)
	case coninput.MOUSE_WHEELED:
		ev.Button = tea.MouseButtonWheelDown
		if e.WheelDirection > 0 {
			ev.Button = tea.MouseButtonWheelUp
		}
	case coninput.MOUSE_HWHEELED:
		ev.Button = tea.MouseButtonWheelLeft
		if e.WheelDirection > 0 {
			ev.Button = tea.MouseButtonWheelRight
		}
	case coninput.MOUSE_MOVED:
		ev.Button, _ = consoleMouseButton(p, e.ButtonState)
		ev.Action = tea.MouseActionMotion
	}
	return ev
}

// consoleMouseButton is which button changed between two records, and how.
func consoleMouseButton(p, s coninput.ButtonState) (button tea.MouseButton, action tea.MouseAction) {
	btn := p ^ s
	action = tea.MouseActionPress
	if btn&s == 0 {
		action = tea.MouseActionRelease
	}
	which := btn
	if btn == 0 {
		which = s // nothing changed: the button still held
	}
	switch {
	case which&coninput.FROM_LEFT_1ST_BUTTON_PRESSED > 0:
		button = tea.MouseButtonLeft
	case which&coninput.FROM_LEFT_2ND_BUTTON_PRESSED > 0:
		button = tea.MouseButtonMiddle
	case which&coninput.RIGHTMOST_BUTTON_PRESSED > 0:
		button = tea.MouseButtonRight
	case which&coninput.FROM_LEFT_3RD_BUTTON_PRESSED > 0:
		button = tea.MouseButtonBackward
	case which&coninput.FROM_LEFT_4TH_BUTTON_PRESSED > 0:
		button = tea.MouseButtonForward
	}
	return button, action
}
