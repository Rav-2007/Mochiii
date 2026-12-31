package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// buildPDF writes a one-page PDF whose single content stream is content, and
// returns its path. It computes the cross-reference offsets itself so the file
// is well-formed for a strict reader, with no external tool.
func buildPDF(t *testing.T, content string) string {
	return buildPDFTrailer(t, content, "")
}

// buildPDFTrailer is buildPDF with trailerExtra spliced into the trailer
// dictionary, so a test can plant a hostile value the reader must parse to open
// the file.
func buildPDFTrailer(t *testing.T, content, trailerExtra string) string {
	t.Helper()
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		// A real font carries per-glyph widths, so glyphs advance and a space
		// becomes a gap the reader can see (the reader drops the space glyph).
		// Code 32 (space) is narrow; every other code is a normal letter width.
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /FirstChar 32 /LastChar 122 /Widths " + fontWidths() + " >>",
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, body := range objs {
		offsets[i+1] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xrefOff := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(objs)+1)
	buf.WriteString("0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R %s>>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, trailerExtra, xrefOff)

	path := filepath.Join(t.TempDir(), "doc.pdf")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fontWidths is a /Widths array for codes 32..122: a narrow space (278) and a
// uniform letter width (556), in the 1/1000-em units a PDF font uses.
func fontWidths() string {
	ws := make([]string, 0, 122-32+1)
	for c := 32; c <= 122; c++ {
		if c == ' ' {
			ws = append(ws, "278")
			continue
		}
		ws = append(ws, "556")
	}
	return "[" + strings.Join(ws, " ") + "]"
}

func TestPdfTextReadsATextLayer(t *testing.T) {
	content := "BT /F1 12 Tf 72 720 Td (Hello PDF world) Tj 0 -16 Td (second line here) Tj ET"
	got := pdfText(buildPDF(t, content))
	for _, want := range []string{"Hello PDF world", "second line here"} {
		if !strings.Contains(got, want) {
			t.Errorf("extracted text is missing %q; got %q", want, got)
		}
	}
	// The two Td moves are on different baselines, so they are different lines.
	if !strings.Contains(got, "\n") {
		t.Errorf("the two lines were not separated by a newline: %q", got)
	}
}

func TestPdfTextOnePageKeepsWordsApart(t *testing.T) {
	// Two shows on one baseline with a wide horizontal gap are two words.
	content := "BT /F1 12 Tf 72 720 Td (alpha) Tj 120 0 Td (omega) Tj ET"
	got := pdfText(buildPDF(t, content))
	if !strings.Contains(got, "alpha") || !strings.Contains(got, "omega") {
		t.Fatalf("missing a word: %q", got)
	}
	if strings.Contains(got, "alphaomega") {
		t.Errorf("a horizontal gap should have become a space: %q", got)
	}
}

func TestPdfTextScannedOrEmptyReturnsNothing(t *testing.T) {
	// A valid page that draws no text -- an image-only (scanned) page in the
	// small -- yields no extractable text.
	if got := pdfText(buildPDF(t, "q Q")); got != "" {
		t.Errorf("a page with no text should extract to nothing; got %q", got)
	}
}

func TestPdfTextMalformedNeverPanicsAndReadsNothing(t *testing.T) {
	cases := map[string][]byte{
		"header only, no body": []byte("%PDF-1.4\n"),
		"no %%EOF":             []byte("%PDF-1.4\ngarbage that is not a pdf body\n"),
		"truncated mid-object": []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog"),
		"bogus startxref":      []byte("%PDF-1.4\njunk\nstartxref\n999999\n%%EOF\n"),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.pdf")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			// The assertion is simply that this returns, without a panic
			// escaping pdfText, and with no text.
			if got := pdfText(path); got != "" {
				t.Errorf("a malformed PDF should extract to nothing; got %q", got)
			}
		})
	}
}

func TestPdfTextHostileNestingDoesNotCrash(t *testing.T) {
	// A trailer value nested far past the reader's depth guard once drove
	// rsc.io/pdf into an UNCATCHABLE stack overflow (GO-2026-5781) that a
	// recover could not stop -- it would take the whole test binary (and, in
	// production, the daemon) down. The maintained fork bounds nesting and
	// panics recoverably instead; pdfText must catch that and read nothing.
	// This test even reaching its assertion is the proof it no longer crashes.
	deep := strings.Repeat("[", 5000) + strings.Repeat("]", 5000)
	path := buildPDFTrailer(t, "BT /F1 12 Tf 72 720 Td (hi) Tj ET", "/Deep "+deep+" ")
	if got := pdfText(path); got != "" {
		t.Errorf("a PDF whose trailer the reader rejected should read as nothing; got %q", got)
	}
}

func TestUnreadablePdfIsExtractedOrNamedScanned(t *testing.T) {
	textPDF := buildPDF(t, "BT /F1 12 Tf 72 720 Td (the extracted body) Tj ET")
	data, err := os.ReadFile(textPDF)
	if err != nil {
		t.Fatal(err)
	}
	res, _ := unreadable("doc.pdf", textPDF, data, nil)
	if res.IsError {
		t.Fatalf("a readable PDF came back as an error: %q", res.Content)
	}
	if !strings.Contains(res.Content, "the extracted body") {
		t.Errorf("read_file did not return the PDF's text: %q", res.Content)
	}

	scanned := buildPDF(t, "q Q")
	sdata, err := os.ReadFile(scanned)
	if err != nil {
		t.Fatal(err)
	}
	sres, _ := unreadable("scan.pdf", scanned, sdata, nil)
	if !sres.IsError || !strings.Contains(sres.Content, "no text") {
		t.Errorf("a scanned PDF should be named as having no text to read: %q", sres.Content)
	}
}

func TestAttachedPdfIsExtractedOrRefusedPlainly(t *testing.T) {
	textPDF := buildPDF(t, "BT /F1 12 Tf 72 720 Td (attached pdf body) Tj ET")
	r := readAttachedLines(textPDF, "doc.pdf", 0, 0, maxAttachedFileBytes, false)
	if r.block == "" {
		t.Fatalf("a readable PDF was not attached: refused %q", r.report.Refused)
	}
	if !strings.Contains(r.block, "attached pdf body") {
		t.Errorf("the attached PDF lost its text: %q", r.block)
	}

	rng := readAttachedLines(textPDF, "doc.pdf", 10, 20, maxAttachedFileBytes, false)
	if rng.block != "" || !strings.Contains(rng.report.Refused, "no lines to range") {
		t.Errorf("a ranged PDF attach should be refused for having no lines: block=%q refused=%q", rng.block, rng.report.Refused)
	}

	scanned := buildPDF(t, "q Q")
	s := readAttachedLines(scanned, "scan.pdf", 0, 0, maxAttachedFileBytes, false)
	if s.block != "" || !strings.Contains(s.report.Refused, "no text") {
		t.Errorf("a scanned PDF attach should be refused as having no text: block=%q refused=%q", s.block, s.report.Refused)
	}
}

func TestPdfResultBoundsAndAnnounces(t *testing.T) {
	short, _ := pdfResult("notes.pdf", "a short body")
	if !strings.Contains(short.Content, "notes.pdf") || !strings.Contains(short.Content, "a short body") {
		t.Errorf("a short extract lost its note or body: %q", short.Content)
	}
	if strings.Contains(short.Content, "showing the first") {
		t.Errorf("a short extract should not claim truncation: %q", short.Content)
	}

	big, _ := pdfResult("big.pdf", strings.Repeat("x", maxBuiltinReadBytes+500))
	if len(big.Content) > maxBuiltinReadBytes+400 {
		t.Errorf("extracted text was not bounded to maxBuiltinReadBytes: %d bytes", len(big.Content))
	}
	if !strings.Contains(big.Content, "showing the first") {
		t.Errorf("a cut extract should announce the cut: %q", big.Content[:120])
	}
}
