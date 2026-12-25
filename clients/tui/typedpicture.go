package tui

import (
	"strings"
)

// A PICTURE'S PATH TYPED INTO THE QUESTION IS ATTACHED (2026-12-22).
//
// THE DEFECT, seen on Windows: a screenshot's path pasted into the prompt went
// to the model as text, the model read the file with read_file and got a PNG's
// bytes, and answered that it could not see the picture. imageKey makes a chip
// only of a PASTE, and the Windows console delivers a paste as typed keys, so
// msg.Paste was never set; a path typed by hand never was either.
//
// NOW, when a question is sent, every existing picture's path in it becomes a
// chip, as a pasted one does: the whole prompt, or a path inside a sentence
// ("what is wrong in D:\Shots 1\error.png?"), spaces and all. The text stays as
// typed -- the path still says which picture the question means.

// maxTypedPictureScan bounds the prompt scanned: a picture's path is at most
// 4096 bytes (pastedImagePath), and a prompt longer than this is a paste of
// text, not a question about a picture.
const maxTypedPictureScan = 64 << 10

// attachTypedPictures makes a chip of every picture's path in the prompt about
// to be sent. A command is scanned only when it takes pictures.
func (m *chatModel) attachTypedPictures() {
	value := m.input.Value()
	if looksLikeCommand(strings.TrimSpace(value)) { // a Unix path alone is a question
		if _, ok := imageCommandHead(value); !ok {
			return
		}
	}
	for _, p := range picturePathsIn(value) {
		m.addImageChip(p)
	}
}

// picturePathsIn is every existing picture's path in text, in order, once.
// For each picture name's end (".png" not followed by a letter or digit) the
// longest run before it that is a whole path is the one taken: a path's spaces
// mean the start cannot be found from the name, so each place a path could
// start -- the text's start, or after a space, quote or bracket -- is tried,
// earliest first, and pastedImagePath decides (absolute, a picture's name,
// there, a regular file).
func picturePathsIn(text string) []string {
	if len(text) > maxTypedPictureScan {
		return nil
	}
	lower := strings.ToLower(text)
	var found []string
	seen := map[string]bool{}
	taken := 0 // the end of the last path taken: paths do not overlap
	for i := 0; i < len(lower); i++ {
		end := pictureNameEnd(lower, i)
		if end < 0 {
			continue
		}
		for s := max(taken, end-4096); s < i; s++ {
			if s > 0 && !strings.ContainsRune(" \t'\"(<[", rune(text[s-1])) {
				continue
			}
			if p, ok := pastedImagePath(text[s:end]); ok {
				if !seen[p] {
					seen[p] = true
					found = append(found, p)
				}
				taken = end
				break
			}
		}
		i = end - 1
	}
	return found
}

// pictureNameEnd is where a picture's file extension starting at i ends, or -1.
func pictureNameEnd(lower string, i int) int {
	if lower[i] != '.' {
		return -1
	}
	for ext := range imageExts {
		if !strings.HasPrefix(lower[i:], ext) {
			continue
		}
		end := i + len(ext)
		if end < len(lower) {
			if c := lower[end]; c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
				continue // ".pngs", ".png2": not this extension
			}
		}
		return end
	}
	return -1
}
