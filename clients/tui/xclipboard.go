//go:build !windows

package tui

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"time"
)

// A PICTURE ON THE CLIPBOARD, WITH NOTHING INSTALLED (owner, 2026-12-18: "I
// can't add the image (ctrl+v) after taking the screenshot").
//
// A stock Ubuntu desktop has neither wl-paste nor xclip, so clipimage.go's
// programs found nothing and ctrl+v did nothing. But GNOME's screenshot puts
// the picture on the clipboard as image/png, and the desktop offers that
// clipboard to X11 programs too (Xwayland), as it does the PRIMARY selection
// xprimary.go reads. So this asks for CLIPBOARD the same way: first its
// TARGETS, the formats it is offered in; then a picture format among them.
//
// A screenshot is megabytes, far over what one X property carries, so the
// owner sends it in pieces (the INCR protocol of the ICCCM, 2.7.2): it writes
// a piece to our window's property, we read and delete it, and it writes the
// next, until a piece of length zero. Our window listens for PropertyChange
// events to see each piece arrive.
//
// Each probe uses a connection of its own and closes it: ctrl+v is rare, and
// the PRIMARY connection's window listens for nothing.

// xClipFormats are the picture formats asked for, best first: the ones the
// daemon reads (daemon/images.go).
var xClipFormats = []string{"image/png", "image/jpeg", "image/webp", "image/gif"}

const (
	xAtomAtom          = 4 // predefined
	xEvPropertyNotify  = 28
	xPropertyChangeBit = 0x400000
	// xClipPiece is the most asked for in one GetProperty, in bytes.
	xClipPiece = 256 << 10
)

// errNoClipPicture is "the clipboard holds no picture": quiet, like no program.
var errNoClipPicture = errors.New("no picture on the clipboard")

// xClipboardReachable reports whether a local X display is named, so ctrl+v
// may ask it for a picture.
func xClipboardReachable() bool {
	_, ok := xDisplayNumber(os.Getenv("DISPLAY"))
	return ok
}

// readXClipboardImage writes the CLIPBOARD's picture to path (a new 0600
// file). errNoClipPicture when there is none; a *clipReadError when there is
// one that could not be read.
func readXClipboardImage(ctx context.Context, path string) error {
	c, err := dialXDisplayMask(os.Getenv("DISPLAY"), xPropertyChangeBit)
	if err != nil {
		return errNoClipPicture // no display: nothing to ask
	}
	defer func() { _ = c.close() }()
	x := &xClip{xConn: c}
	if err := x.atoms(); err != nil {
		return errNoClipPicture
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.c.SetDeadline(dl)
	} else {
		_ = c.c.SetDeadline(time.Now().Add(clipImageTimeout))
	}

	targets, err := x.convert(x.targets)
	if err != nil {
		return errNoClipPicture
	}
	offered := targetAtoms(targets)
	format := uint32(0)
	for _, f := range x.formats {
		if slices.Contains(offered, f) {
			format = f
			break
		}
	}
	if format == 0 {
		return errNoClipPicture
	}
	// From here there IS a picture: a failure is worth saying.
	data, err := x.convert(format)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			err = errors.New("the program holding it did not hand it over in time")
		}
		return &clipReadError{err}
	}
	if len(data) == 0 {
		return &clipReadError{errors.New("the clipboard gave an empty picture")}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return &clipReadError{err}
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return &clipReadError{werr}
	}
	return nil
}

// targetAtoms reads a TARGETS answer: a list of 32-bit atoms.
func targetAtoms(b []byte) []uint32 {
	out := make([]uint32, 0, len(b)/4)
	for i := 0; i+4 <= len(b); i += 4 {
		out = append(out, binary.LittleEndian.Uint32(b[i:]))
	}
	return out
}

// xClip is a connection asking for CLIPBOARD.
type xClip struct {
	*xConn
	clipboard, targets, prop uint32
	formats                  []uint32 // xClipFormats' atoms, in order
	// pieceReady counts PropertyNotify(NewValue) events on our property seen
	// while waiting for something else, so none is lost.
	pieceReady int
}

func (x *xClip) atoms() error {
	var err error
	if x.clipboard, err = x.internAtom("CLIPBOARD"); err != nil {
		return err
	}
	if x.targets, err = x.internAtom("TARGETS"); err != nil {
		return err
	}
	if x.prop, err = x.internAtom("MOCHIII_CLIPBOARD"); err != nil {
		return err
	}
	for _, name := range xClipFormats {
		a, err := x.internAtom(name)
		if err != nil {
			return err
		}
		x.formats = append(x.formats, a)
	}
	return nil
}

// packet reads the next packet, counting the events that announce a piece.
func (x *xClip) packet() ([]byte, error) {
	p, err := x.next()
	if err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	if p[0]&0x7f == xEvPropertyNotify && le.Uint32(p[4:]) == x.win && le.Uint32(p[8:]) == x.prop && p[16] == 0 {
		x.pieceReady++
	}
	return p, nil
}

// reply is the next reply, past (and counting) events.
func (x *xClip) reply() ([]byte, error) {
	for {
		p, err := x.packet()
		if err != nil || p[0] == 1 {
			return p, err
		}
	}
}

// convert asks the clipboard's owner for target onto our property, and
// returns what it put there, following INCR when it sends in pieces.
func (x *xClip) convert(target uint32) ([]byte, error) {
	le := binary.LittleEndian
	req := make([]byte, 24)
	req[0] = xOpConvertSel
	le.PutUint16(req[2:], 6)
	le.PutUint32(req[4:], x.win)
	le.PutUint32(req[8:], x.clipboard)
	le.PutUint32(req[12:], target)
	le.PutUint32(req[16:], x.prop)
	if _, err := x.c.Write(req); err != nil {
		return nil, err
	}
	for {
		p, err := x.packet()
		if err != nil {
			return nil, err
		}
		// SelectionNotify: time, requestor, selection, target, property.
		if p[0]&0x7f != xEvSelNotify || le.Uint32(p[8:]) != x.win || le.Uint32(p[12:]) != x.clipboard {
			continue
		}
		if le.Uint32(p[20:]) == 0 {
			return nil, errNoClipPicture // refused: nobody owns it, or not in that format
		}
		break
	}
	x.pieceReady = 0 // the owner's write before its answer is not a piece
	typ, data, err := x.readProperty(maxClipImageBytes)
	if err != nil {
		return nil, err
	}
	if typ != x.incr {
		return data, nil
	}
	// INCR: reading (and so deleting) the property above told the owner to
	// begin. Each piece arrives as a new value of the property.
	var all []byte
	for {
		for x.pieceReady == 0 {
			if _, err := x.packet(); err != nil {
				return nil, err
			}
		}
		x.pieceReady--
		_, piece, err := x.readProperty(maxClipImageBytes + 1 - len(all))
		if err != nil {
			return nil, err
		}
		if len(piece) == 0 {
			return all, nil
		}
		all = append(all, piece...)
		if len(all) > maxClipImageBytes {
			return nil, fmt.Errorf("the clipboard's picture is over %d MB", maxClipImageBytes>>20)
		}
	}
}

// readProperty reads our property whole, in GetProperty-sized parts, and
// deletes it (the server deletes it on the read that reaches its end). At most
// limit bytes are kept; more is an error.
func (x *xClip) readProperty(limit int) (typ uint32, data []byte, err error) {
	le := binary.LittleEndian
	for offset := 0; ; {
		get := make([]byte, 24)
		get[0] = xOpGetProperty
		get[1] = 1 // delete once read to the end
		le.PutUint16(get[2:], 6)
		le.PutUint32(get[4:], x.win)
		le.PutUint32(get[8:], x.prop)
		le.PutUint32(get[16:], uint32(offset/4))
		le.PutUint32(get[20:], xClipPiece/4)
		if _, err := x.c.Write(get); err != nil {
			return 0, nil, err
		}
		p, err := x.reply()
		if err != nil {
			return 0, nil, err
		}
		typ = le.Uint32(p[8:])
		after := int(le.Uint32(p[12:]))
		n := int(le.Uint32(p[16:])) * int(p[1]) / 8
		if 32+n > len(p) {
			return 0, nil, io.ErrUnexpectedEOF
		}
		data = append(data, p[32:32+n]...)
		offset += n
		if len(data) > limit {
			return 0, nil, fmt.Errorf("the clipboard's picture is over %d MB", maxClipImageBytes>>20)
		}
		if after == 0 {
			return typ, data, nil
		}
		if n == 0 || n%4 != 0 {
			return 0, nil, errors.New("an X property read did not move on")
		}
	}
}
