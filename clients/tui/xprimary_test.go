//go:build !windows

package tui

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The real display, only when asked: MOCHIII_X11_LIVE holds the text some other
// program owns as PRIMARY. A developer check of xprimary.go against a real X
// server or Xwayland; never in CI, which has no display.
func TestLiveXPrimaryReadsTheSelection(t *testing.T) {
	want := os.Getenv("MOCHIII_X11_LIVE")
	if want == "" {
		t.Skip("set MOCHIII_X11_LIVE to the text PRIMARY holds, on a desktop")
	}
	got, ok := readXPrimary()
	if !ok || got != want {
		t.Fatalf("PRIMARY read as %q (ok=%t), want %q", got, ok, want)
	}
}

func TestXDisplayNumberIsLocalOnly(t *testing.T) {
	for d, want := range map[string]string{":0": "0", ":1.0": "1", "unix:12": "12"} {
		if got, ok := xDisplayNumber(d); !ok || got != want {
			t.Errorf("%q → %q ok=%t, want %q", d, got, ok, want)
		}
	}
	for _, d := range []string{"", "host:0", "/private/tmp/xquartz:0", ":", ":x"} {
		if _, ok := xDisplayNumber(d); ok {
			t.Errorf("%q taken as a local display", d)
		}
	}
}

// The real clipboard, only when asked: MOCHIII_X11_CLIP_LIVE=1 on a desktop
// whose clipboard holds a picture (a screenshot). A developer check of
// xclipboard.go against Xwayland; never in CI, which has no display.
func TestLiveXClipboardReadsAPicture(t *testing.T) {
	if os.Getenv("MOCHIII_X11_CLIP_LIVE") == "" {
		t.Skip("set MOCHIII_X11_CLIP_LIVE=1 with a picture on the clipboard, on a desktop")
	}
	path := filepath.Join(t.TempDir(), "clip.png")
	start := time.Now()
	if err := readXClipboardImage(context.Background(), path); err != nil {
		t.Fatalf("no picture read: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	named, err := nameByContent(path)
	if filepath.Ext(named) == ".png" {
		f, ferr := os.Open(named)
		if ferr != nil {
			t.Fatal(ferr)
		}
		defer func() { _ = f.Close() }()
		if _, derr := png.Decode(f); derr != nil {
			t.Fatalf("the picture read does not decode whole: %v", derr)
		}
	}
	t.Logf("read %d bytes in %v, named %s (%v)", info.Size(), time.Since(start), filepath.Base(named), err)
}
