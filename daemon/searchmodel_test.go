package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// WHICH MODEL A FOLDER'S INDEX USES IS KEPT WITH THE INDEX.
func TestTheSearchModelIsTheIndexsOwnChoice(t *testing.T) {
	dir := t.TempDir()
	if got := searchModelOf(dir); got.name != searchStandard {
		t.Fatalf("an index that says nothing uses %q", got.name)
	}
	if err := keepSearchModel(dir, betterSearch); err != nil {
		t.Fatal(err)
	}
	if got := searchModelOf(dir); got.id != betterSearch.id {
		t.Errorf("after choosing better search the index uses %q", got.name)
	}
	// A name from a later version, or a damaged file, is no choice.
	if err := os.WriteFile(filepath.Join(dir, searchModelFileName), []byte("best-ever\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := searchModelOf(dir); got.name != searchStandard {
		t.Errorf("an unknown name chose %q", got.name)
	}
	for range 2 { // going back twice is no error
		if err := keepSearchModel(dir, standardSearch); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, searchModelFileName)); !os.IsNotExist(err) {
		t.Errorf("going back to the standard model left its file: %v", err)
	}
}

// NOBODY'S INDEX IS REBUILT BY THIS FEATURE: the standard model stamps what it
// always stamped. And the two models can never read each other's index.
func TestTheStandardModelsStampIsUnchanged(t *testing.T) {
	if e := NewBgeEmbedder(nil); e.ID() != "bge-small-en-v1.5-int8+onnxruntime-1.26.0+seq512" || e.Dim() != 384 {
		t.Errorf("the standard model is now stamped %q, %d wide: every existing index would be refused", e.ID(), e.Dim())
	}
	if betterSearch.id == standardSearch.id || betterSearch.dim == standardSearch.dim || betterSearch.cacheDir == standardSearch.cacheDir {
		t.Error("the two models share an id, a width or a folder")
	}
}

// SWITCHING MODELS REPLACES THE INDEX. The two models' vectors have different
// widths, which the store can neither list nor search together, and a file that
// went away before the switch leaves one of the old width that no new chunk
// overwrites.
//
// Neuter check: drop the Clear in indexWorkspace and the switch fails with
// "vectors must have the same length".
func TestSwitchingModelsReplacesTheIndex(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	indexDir := filepath.Join(root, indexDirName)
	for name, body := range map[string]string{
		"keep.go": "package a\n\nfunc keepThisOne() {}\n",
		"gone.go": "package a\n\nfunc thisOneGoesAway() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	build := func(ctx context.Context, e Embedder) error {
		store, err := NewChromemStore(indexDir)
		if err != nil {
			t.Fatal(err)
		}
		lex, err := NewFTSChunkStore(indexDir)
		if err != nil {
			t.Fatal(err)
		}
		defer lex.Close()
		_, err = indexWorkspace(ctx, indexDir, root, e, store, lex, discardLogger())
		return err
	}
	check := func(what string, e Embedder) {
		t.Helper()
		store, err := NewChromemStore(indexDir) // as the daemon opens it, from disk
		if err != nil {
			t.Fatal(err)
		}
		lex, err := NewFTSChunkStore(indexDir)
		if err != nil {
			t.Fatal(err)
		}
		defer lex.Close()
		if err := checkEmbedderStamp(indexDir, e, false); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		hits, err := retrieveTopK(ctx, "keepThisOne", 5, e, store, lex, true)
		if err != nil || len(hits) == 0 || hits[0].FilePath != "keep.go" {
			t.Fatalf("%s: search gave %v, %v", what, hits, err)
		}
	}

	small, large := NewPlaceholderEmbedder(384), NewPlaceholderEmbedder(768)
	if err := build(ctx, small); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "gone.go")); err != nil {
		t.Fatal(err)
	}
	if err := build(ctx, large); err != nil {
		t.Fatalf("switching: %v", err)
	}
	check("after the switch", large)

	// Interrupted on the way back: no stamp, and the next build finishes it.
	stopped, cancel := context.WithCancel(ctx)
	if err := build(stopped, failingEmbedder{small, cancel}); err == nil {
		t.Fatal("the interrupted build reported success")
	}
	if err := checkEmbedderStamp(indexDir, small, false); err == nil {
		t.Error("an interrupted switch left an index that looks finished")
	}
	if err := build(ctx, small); err != nil {
		t.Fatalf("finishing an interrupted switch: %v", err)
	}
	check("after going back", small)
}

// A SWITCH IS REMEMBERED: by the next plain index, which is also what finishes
// one that was interrupted.
//
// Neuter check: drop keepSearchModel from indexFolder and the second build
// goes back to the standard model.
func TestAPlainIndexKeepsTheChosenModel(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc a() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var used []string
	fail := false
	index := func(search string) error {
		return indexFolder(root, search, func(m searchModel, _ *log.Logger) (Embedder, func(), error) {
			used = append(used, m.name)
			if fail {
				return failingEmbedder{NewPlaceholderEmbedder(m.dim), func() {}}, func() {}, nil
			}
			return NewPlaceholderEmbedder(m.dim), func() {}, nil
		}, discardLogger())
	}
	step := func(search string, wantErr bool) {
		t.Helper()
		if err := index(search); (err != nil) != wantErr {
			t.Fatalf("index %q: %v", search, err)
		}
	}
	step("", false)
	fail = true
	step(searchBetter, true) // interrupted
	fail = false
	step("", false)
	step("", false)
	step(searchStandard, false)
	step("", false)
	if got, want := strings.Join(used, " "), "standard better better better standard standard"; got != want {
		t.Errorf("built with %q, want %q", got, want)
	}
}

// failingEmbedder stops the build at its first batch.
type failingEmbedder struct {
	Embedder
	stop func()
}

func (f failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	f.stop()
	return nil, errors.New("interrupted")
}

// `index` on a folder with better search chosen asks for that model by name
// when it is missing, and does not fall back to the other one.
func TestAMissingBetterModelIsAskedForByName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	err := runIndexCommand([]string{"--search", searchBetter, root}, discardLogger())
	if err == nil || !strings.Contains(err.Error(), "download-model --search better") {
		t.Errorf("got %v; want it to name the download", err)
	}
	if got := searchModelOf(filepath.Join(root, indexDirName)); got.name != searchStandard {
		t.Error("a switch that never started was recorded")
	}
	if err := runIndexCommand([]string{"--search", "best", root}, discardLogger()); err == nil || !strings.Contains(err.Error(), "best") {
		t.Errorf("an unknown model: %v", err)
	}
}

// The daemon serves a folder with the model its index was built with.
func TestTheDaemonStartsTheIndexsModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := t.TempDir()
	if err := keepSearchModel(dir, betterSearch); err != nil {
		t.Fatal(err)
	}
	_, _, err := embedderForIndex(dir)(log.New(os.Stderr, "", 0))
	if err == nil || !strings.Contains(err.Error(), betterSearch.cacheDir) {
		t.Errorf("got %v; want it to look for %s", err, betterSearch.cacheDir)
	}
	h := NewHelperProcess("", "", "", discardLogger())
	h.use(betterSearch)
	if h.model != "jina-code" || h.perTextTimeout != betterSearch.perText || h.readyTimeout != betterSearch.ready {
		t.Errorf("the helper would run %q with %s a text", h.model, h.perTextTimeout)
	}
}
