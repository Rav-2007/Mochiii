//go:build !windows

package tui

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A FAKE X SERVER, just enough of one: it owns CLIPBOARD, offers TARGETS and
// pictures, and sends a large picture in INCR pieces the way the ICCCM says.
// What xclipboard.go must get right without a desktop, in CI.

const (
	fxWin       = 0x200001
	fxClipboard = 100
	fxTargets   = 101
	fxProp      = 102
	fxIncr      = 103
	fxPNG       = 110
	fxJPEG      = 111
)

type fakeXClip struct {
	offered []uint32          // TARGETS
	data    map[uint32][]byte // a picture per format
	piece   int               // above zero: sent with INCR in pieces this big
	// eventFirst sends each piece's PropertyNotify BEFORE the reply to the
	// read that deleted the previous one: the reply loop must not lose it.
	eventFirst bool

	propType uint32
	propVal  []byte
	propSet  bool
	incrLeft []byte // what INCR has still to send; nil when not sending
	incrOn   bool
}

func (f *fakeXClip) serve(t *testing.T, c net.Conn) {
	le := binary.LittleEndian
	ev := func(code byte, fill func(p []byte)) {
		p := make([]byte, 32)
		p[0] = code
		fill(p)
		if _, err := c.Write(p); err != nil {
			return
		}
	}
	newValue := func() {
		ev(xEvPropertyNotify, func(p []byte) { le.PutUint32(p[4:], fxWin); le.PutUint32(p[8:], fxProp) })
	}
	nextPiece := func() {
		n := min(f.piece, len(f.incrLeft))
		f.propType, f.propVal, f.propSet = fxPNG, f.incrLeft[:n], true
		f.incrLeft = f.incrLeft[n:]
		if n == 0 {
			f.incrOn = false
		}
	}
	for {
		req := make([]byte, 24)
		if _, err := io.ReadFull(c, req); err != nil {
			return
		}
		switch req[0] {
		case xOpConvertSel:
			target := le.Uint32(req[12:])
			prop := uint32(fxProp)
			switch {
			case target == fxTargets:
				var b []byte
				for _, a := range f.offered {
					b = le.AppendUint32(b, a)
				}
				f.propType, f.propVal, f.propSet = xAtomAtom, b, true
			case f.data[target] != nil && f.piece > 0:
				f.propType, f.propVal, f.propSet = fxIncr, le.AppendUint32(nil, uint32(len(f.data[target]))), true
				f.incrLeft, f.incrOn = f.data[target], true
			case f.data[target] != nil:
				f.propType, f.propVal, f.propSet = fxPNG, f.data[target], true
			default:
				prop = 0
			}
			if prop != 0 {
				newValue()
			}
			ev(xEvSelNotify, func(p []byte) {
				le.PutUint32(p[8:], fxWin)
				le.PutUint32(p[12:], fxClipboard)
				le.PutUint32(p[16:], target)
				le.PutUint32(p[20:], prop)
			})
		case xOpGetProperty:
			if !f.propSet {
				t.Error("a property was read before it was written")
				return
			}
			off, length := int(le.Uint32(req[16:]))*4, int(le.Uint32(req[20:]))*4
			val := f.propVal[min(off, len(f.propVal)):]
			n := min(length, len(val))
			after := len(val) - n
			format := byte(8)
			if f.propType == xAtomAtom || f.propType == fxIncr {
				format = 32
			}
			reply := make([]byte, 32, 32+n+pad4(n))
			reply[0], reply[1] = 1, format
			le.PutUint32(reply[4:], uint32((n+pad4(n))/4))
			le.PutUint32(reply[8:], f.propType)
			le.PutUint32(reply[12:], uint32(after))
			le.PutUint32(reply[16:], uint32(n/(int(format)/8)))
			reply = append(reply, val[:n]...)
			reply = append(reply, make([]byte, pad4(n))...)
			deleted := req[1] == 1 && after == 0
			if deleted {
				f.propSet = false
			}
			sendPiece := deleted && f.incrOn
			if sendPiece {
				nextPiece()
			}
			if sendPiece && f.eventFirst {
				newValue()
			}
			if _, err := c.Write(reply); err != nil {
				return
			}
			if sendPiece && !f.eventFirst {
				newValue()
			}
		default:
			t.Errorf("unexpected X request %d", req[0])
			return
		}
	}
}

// fakeXClipConn is an xClip talking to f.
func fakeXClipConn(t *testing.T, f *fakeXClip) *xClip {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go f.serve(t, server)
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	return &xClip{
		xConn:     &xConn{c: client, win: fxWin, incr: fxIncr},
		clipboard: fxClipboard, targets: fxTargets, prop: fxProp,
		formats: []uint32{fxPNG, fxJPEG},
	}
}

func fakePicture(n int) []byte {
	b := make([]byte, n)
	copy(b, "\x89PNG\r\n\x1a\n")
	for i := 8; i < n; i++ {
		b[i] = byte(i * 7)
	}
	return b
}

// A screenshot is megabytes: it comes in INCR pieces, each larger than one
// read, and every piece must be put together in order -- whichever way round
// the next piece's event and the last read's reply arrive.
//
// Neuter checks: drop the pieceReady count in packet (eventFirst hangs to the
// deadline); return after the first piece; read the INCR property's own value
// as the picture.
func TestXClipboardReadsALargePictureInPieces(t *testing.T) {
	want := fakePicture(2<<20 + 12345)
	for _, eventFirst := range []bool{false, true} {
		f := &fakeXClip{offered: []uint32{fxTargets, fxPNG}, data: map[uint32][]byte{fxPNG: want}, piece: 300 << 10, eventFirst: eventFirst}
		x := fakeXClipConn(t, f)
		got, err := x.convert(fxPNG)
		if err != nil {
			t.Fatalf("eventFirst=%t: %v", eventFirst, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("eventFirst=%t: read %d bytes, want the %d sent, in order", eventFirst, len(got), len(want))
		}
	}
}

// A picture under the INCR size still spans several reads.
func TestXClipboardReadsAPictureInOneProperty(t *testing.T) {
	want := fakePicture(600<<10 + 3)
	f := &fakeXClip{offered: []uint32{fxTargets, fxPNG}, data: map[uint32][]byte{fxPNG: want}}
	got, err := fakeXClipConn(t, f).convert(fxPNG)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read %d bytes (%v), want %d", len(got), err, len(want))
	}
}

// Over the bound is refused while it arrives, not after holding it all.
func TestXClipboardRefusesAnOversizedPicture(t *testing.T) {
	f := &fakeXClip{offered: []uint32{fxTargets, fxPNG}, data: map[uint32][]byte{fxPNG: fakePicture(maxClipImageBytes + 1)}, piece: 1 << 20}
	if _, err := fakeXClipConn(t, f).convert(fxPNG); err == nil {
		t.Fatal("a picture over the bound was read")
	}
}

// TARGETS is read as atoms, and a clipboard of text offers no picture.
func TestXClipboardTargets(t *testing.T) {
	f := &fakeXClip{offered: []uint32{fxTargets, 555, fxJPEG}}
	b, err := fakeXClipConn(t, f).convert(fxTargets)
	if err != nil {
		t.Fatal(err)
	}
	if got := targetAtoms(b); len(got) != 3 || got[2] != fxJPEG {
		t.Fatalf("TARGETS read as %v", got)
	}
	if _, err := fakeXClipConn(t, f).convert(fxPNG); !errors.Is(err, errNoClipPicture) {
		t.Fatalf("a format not offered read as %v, want no picture", err)
	}
}

// The saved file is named by its bytes; bytes that are no picture are refused,
// out loud (a clipReadError), and removed.
func TestClipboardFileIsNamedByItsContent(t *testing.T) {
	dir := t.TempDir()
	for head, ext := range map[string]string{
		"\xff\xd8\xff\xe0": ".jpg", "GIF89a": ".gif", "RIFF\x00\x00\x00\x00WEBPVP8 ": ".webp", "\x89PNG\r\n\x1a\n": ".png",
	} {
		path := filepath.Join(dir, "clipboard-x.png")
		if err := os.WriteFile(path, []byte(head+"rest"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := nameByContent(path)
		if err != nil || filepath.Ext(got) != ext {
			t.Errorf("%q named %s (%v), want %s", head[:4], got, err, ext)
		}
		_ = os.Remove(got)
	}
	path := filepath.Join(dir, "clipboard-y.png")
	if err := os.WriteFile(path, []byte("<html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cre *clipReadError
	if _, err := nameByContent(path); !errors.As(err, &cre) {
		t.Errorf("bytes that are no picture gave %v, want a said refusal", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("bytes that are no picture were kept")
	}
}

// No display is no picture, quietly: not an error to say.
func TestXClipboardWithNoDisplayIsQuiet(t *testing.T) {
	t.Setenv("DISPLAY", "")
	if xClipboardReachable() {
		t.Error("no DISPLAY reachable")
	}
	err := readXClipboardImage(context.Background(), filepath.Join(t.TempDir(), "x.png"))
	if !errors.Is(err, errNoClipPicture) {
		t.Errorf("no display gave %v, want no picture", err)
	}
}
