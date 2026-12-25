package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mochiii/protocol"
)

// A PICTURE'S PATH TYPED KEY BY KEY -- how the Windows console delivers a
// paste -- goes with the question as a picture, spaces and all, not as text
// the model can only read_file into bytes.
//
// Neuter check: drop attachTypedPictures from labelImages -- the request
// carries no picture.
func TestATypedPicturePathGoesAsAPicture(t *testing.T) {
	requests := make(chan protocol.PromptRequest, 1)
	daemonTakingPrompts(t, []string{protocol.FeatureAttachedOutput, protocol.FeatureAttachedFiles, protocol.FeatureAttachedImages}, requests)
	dir := filepath.Join(t.TempDir(), "Screenshots 1")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	shot := picture(t, dir, "Screenshot 2026-12-22 213329.png")

	m, req := ask(t, newTestModel(), requests, shot) // typed, not pasted
	if len(req.Attached) != 1 || req.Attached[0] != (protocol.AttachedOutput{Kind: protocol.AttachedKindImage, Path: shot}) {
		t.Fatalf("the request carried %+v, want the picture %q", req.Attached, shot)
	}
	if !strings.HasPrefix(req.Prompt, "[image 1: Screenshot 2026-12-22 213329.png] ") {
		t.Errorf("the question went as %q, want the picture's label in front", req.Prompt)
	}
	if len(m.images.chips) != 0 {
		t.Errorf("the chip stayed after the question took it: %+v", m.images.chips)
	}
}

// WHERE A PATH SITS IN A QUESTION: inside a sentence, quoted, two of them,
// next to words that are not paths -- and nothing that is not there or not a
// picture.
//
// Neuter checks: drop the existence check in pastedImagePath (missing.png is
// taken); take the latest start instead of the earliest (the spaced path is
// cut to "1/a b.png" and missed).
func TestPicturePathsIn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Shots 1")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	spaced := picture(t, dir, "a b.png")
	jpeg := picture(t, dir, "c.JPEG")
	missing := filepath.Join(dir, "missing.png")
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		text string
		want []string
	}{
		{spaced, []string{spaced}},
		{"what is wrong in " + spaced + "?", []string{spaced}},
		{`look at "` + spaced + `" and ` + jpeg + ` please`, []string{spaced, jpeg}},
		{spaced + " " + spaced, []string{spaced}},
		{"see " + missing, nil},
		{"see " + notes, nil},
		{"a.png is a name, not a path", nil},
		{spaced + "s", nil}, // a.png followed by more name
	} {
		got := picturePathsIn(c.text)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("picturePathsIn(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// A COMMAND THAT TAKES NO PICTURES is not scanned: /help with a path stays text.
func TestACommandsPathIsNotAttached(t *testing.T) {
	shot := picture(t, t.TempDir(), "a.png")
	m := typeText(newTestModel(), "/help "+shot)
	m.attachTypedPictures()
	if len(m.images.chips) != 0 {
		t.Errorf("a command's path became a chip: %+v", m.images.chips)
	}
}
