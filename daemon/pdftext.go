package main

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"mochiii/daemon/mcp"

	"github.com/ledongthuc/pdf"
)

// READING A PDF'S TEXT (2026-12-30).
//
// read_file used to name a PDF and refuse it (readtext.go): a PDF stores its
// words compressed, so showing the file's bytes as text was useless. The user
// then had to find pdftotext or pypdf. Now read_file extracts the text itself
// with a pure-Go reader, github.com/ledongthuc/pdf, so a PDF reads in the same
// call as any other file.
//
// WHY THIS READER. It is the maintained fork of rsc.io/pdf, whose only release
// carries an unfixable, uncatchable stack-overflow on malformed input
// (GO-2026-5781, no fix). The fork bounds object nesting, so that crash is now
// a recoverable panic -- which the recovers below turn into "no text" rather
// than a dead daemon.
//
// WHAT IS NOT READ: a scanned PDF is page images with no text layer, so there
// is nothing to extract; an encrypted PDF cannot be decoded without its
// password; a malformed one the reader cannot parse. Each yields no text, and
// read_file says so plainly rather than returning an empty or garbled result.

// pdfLineEpsilon is how close, in points (1/72 inch), two text spans' baselines
// must be to count as the same line. Lines are normally a font-height apart,
// well over this; the tolerance keeps a baseline's spans together.
const pdfLineEpsilon = 3.0

// pdfText extracts the text of the PDF at full, laid out line by line, bounded
// to maxBuiltinReadBytes. It returns "" when there is nothing to extract -- a
// scanned, encrypted, empty or malformed PDF -- so the caller can say so.
func pdfText(full string) string {
	f, r, err := pdf.Open(full)
	if err != nil || r == nil {
		return "" // not a PDF the reader can open, or malformed (Open recovers its own panics)
	}
	defer func() { _ = f.Close() }() // read-only; a close error after reading changes nothing

	var b strings.Builder
	for i, n := 1, pdfNumPages(r); i <= n && b.Len() < maxBuiltinReadBytes; i++ {
		page := pdfPageText(r, i)
		if page == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(page)
	}
	return strings.TrimSpace(b.String())
}

// pdfNumPages is r.NumPage guarded: reading the page tree of a malformed PDF
// can panic, and a count of zero simply yields no text.
func pdfNumPages(r *pdf.Reader) (n int) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	return r.NumPage()
}

// pdfPageText reconstructs the text of one page, or "" if the page has none or
// the reader panics on it -- one bad page does not lose the rest of the file.
func pdfPageText(r *pdf.Reader, i int) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	return pdfLines(r.Page(i).Content().Text)
}

// pdfLines turns a page's positioned text spans into lines: spans are ordered
// top-to-bottom then left-to-right, a change in baseline starts a new line, and
// a horizontal gap within a line becomes a space so words are not run together.
func pdfLines(spans []pdf.Text) string {
	sort.SliceStable(spans, func(i, j int) bool {
		if dy := spans[i].Y - spans[j].Y; dy > pdfLineEpsilon || dy < -pdfLineEpsilon {
			return spans[i].Y > spans[j].Y // higher on the page comes first
		}
		return spans[i].X < spans[j].X
	})
	var b strings.Builder
	var lastY, lastXEnd float64
	onLine := false
	for _, t := range spans {
		if t.S == "" {
			continue
		}
		switch {
		case !onLine:
		case math.Abs(t.Y-lastY) > pdfLineEpsilon:
			b.WriteByte('\n')
		case t.X-lastXEnd > spanGap(t.FontSize):
			b.WriteByte(' ')
		}
		b.WriteString(t.S)
		lastY, lastXEnd, onLine = t.Y, t.X+t.W, true
	}
	return b.String()
}

// spanGap is the horizontal gap, in points, above which two spans on one line
// are taken to be separate words -- a space the PDF drew as advance, not as a
// glyph (the reader omits the space character and widens the gap instead). It
// is a fifth of the font height: below the narrowest real space (about a fifth
// of an em) a word stays whole, above it the gap becomes a space. A floor keeps
// it sane when the font size is unknown.
func spanGap(fontSize float64) float64 {
	if g := fontSize * 0.2; g > 0.6 {
		return g
	}
	return 0.6
}

// pdfResult is read_file's answer for a PDF whose text was extracted. It notes
// that the text came from a PDF (so a model does not take the layout as exact)
// and bounds the text to maxBuiltinReadBytes, announcing any cut as a plain
// read does.
func pdfResult(shown, text string) (mcp.Result, error) {
	note := fmt.Sprintf("[read_file extracted the text of %s, a PDF; its original layout (columns, tables, spacing) may not be exact]", shown)
	if len(text) > maxBuiltinReadBytes {
		text = strings.ToValidUTF8(text[:maxBuiltinReadBytes], "")
		note = fmt.Sprintf("[read_file extracted the text of %s, a PDF, showing the first %d bytes; its original layout may not be exact]", shown, maxBuiltinReadBytes)
	}
	return mcp.Result{Content: note + "\n\n" + text}, nil
}
