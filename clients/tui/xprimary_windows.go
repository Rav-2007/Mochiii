//go:build windows

package tui

import (
	"context"
	"errors"
)

// readXPrimary: Windows has no PRIMARY selection (xprimary.go), so a mouse
// selection in the terminal cannot be found in the prompt there.
func readXPrimary() (string, bool) { return "", false }

// Windows reads its clipboard with PowerShell (clipimage.go), never X11.
func xClipboardReachable() bool { return false }

func readXClipboardImage(context.Context, string) error { return errNoClipPicture }

var errNoClipPicture = errors.New("no picture on the clipboard")
