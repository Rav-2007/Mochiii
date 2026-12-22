package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// THE SCREENSHOT'S PDF: read_file handed the model a PDF's compressed bytes as
// text. It says what the file is now, whole or by lines, and sends none of it;
// a file with a NUL in it is named binary; text is read as ever.
//
// Neuter check: make notText return "" and the PDF's bytes come back as text.
func TestReadFileNamesAPDFAndABinaryFile(t *testing.T) {
	s, dir := stageProject(t, nil)
	pdf := "%PDF-1.7\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<< /Filter /FlateDecode >>\nstream\nx\x9c\x03\x00\nendstream\n"
	for name, body := range map[string]string{"prd.pdf": pdf, "logo.png": "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR", "notes.md": "# Notes\nplain text\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []string{`{"path":"prd.pdf"}`, `{"path":"prd.pdf","start_line":1,"end_line":200}`} {
		res, _ := s.builtinReadFile(context.Background(), json.RawMessage(args))
		if !res.IsError || !strings.Contains(res.Content, "is a PDF") || strings.Contains(res.Content, "FlateDecode") {
			t.Errorf("%s: %+v", args, res)
		}
	}
	if res, _ := s.builtinReadFile(context.Background(), json.RawMessage(`{"path":"logo.png"}`)); !res.IsError ||
		!strings.Contains(res.Content, "binary file") {
		t.Errorf("a PNG: %+v", res)
	}
	if res, _ := s.builtinReadFile(context.Background(), json.RawMessage(`{"path":"notes.md"}`)); res.IsError ||
		!strings.Contains(res.Content, "plain text") {
		t.Errorf("a text file: %+v", res)
	}
}
