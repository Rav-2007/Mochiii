package main

import (
	"bytes"

	"mochiii/daemon/mcp"
)

// A FILE THAT IS NOT TEXT IS SAID TO BE, NOT READ OUT (2026-12-22).
//
// THE DEFECT, from a user's screenshot: asked to read a PRD saved as a PDF,
// the agent's read_file returned the file's 25 KB of bytes as if they were
// text -- a PDF's words are compressed inside it -- and the model spent its
// sixteen steps trying commands to get at them. Now read_file says what the
// file is and what would read it, and sends none of the bytes.

// notTextSample is how much of a file is looked at: git's rule, a NUL in the
// first 8,000 bytes, is what marks a file binary.
const notTextSample = 8000

// notText is what kind of file data begins, when it is not text, and "" when
// it is.
func notText(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return "pdf"
	case bytes.IndexByte(data[:min(len(data), notTextSample)], 0) >= 0:
		return "binary"
	}
	return ""
}

// unreadable is read_file's answer for a file it could not read (err), or one
// that is not text.
func unreadable(shown string, data []byte, err error) (mcp.Result, error) {
	switch {
	case err != nil:
		return toolError("cannot read %s", shown)
	case notText(data) == "pdf":
		return toolError("%s is a PDF: its text is stored compressed inside it, and read_file shows a file's bytes as text, "+
			"so it cannot be read this way. Ask the user for a text or Markdown copy of it, or extract the text with a "+
			"program that is installed (pdftotext, or Python with pypdf) -- do not retry read_file on it", shown)
	}
	return toolError("%s is a binary file, not text: read_file cannot show it", shown)
}
