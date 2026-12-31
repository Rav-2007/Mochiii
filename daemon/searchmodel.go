package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mochiii/helper/helperproto"
)

// THE MODEL AN INDEX IS BUILT WITH IS THE INDEX'S OWN CHOICE.
//
// "Better search" is a second, larger embedding model made for code. It is off
// unless someone turns it on for a folder, because it is not better for free:
// it is a 157 MB download against 33, it takes about four times as long to
// index with, and it does not win everywhere (docs/RETRIEVAL_EVAL_TREND.md,
// 2026-12-31).
//
// The choice is per folder and lives in the folder's index, not in a setting:
// an index can only be searched with the model that built it, so a setting for
// the whole computer would turn search off in every folder indexed before it
// was changed.

// searchModel is one embedding model code search can use.
type searchModel struct {
	name     string // what --search and the choice file say
	helper   string // the helper's --model name, "" for the standard one
	id       string // stamped into an index (embedderstamp.go)
	dim      int
	prefix   string // put before a question, never before a document
	cacheDir string // under ~/.mochiii/models
	assets   []modelAsset
	// ready and perText are how long the helper may take to load this model
	// and to embed one text before it counts as hung; zero keeps the helper's
	// own (helperproc.go).
	ready, perText time.Duration
}

const (
	searchStandard = "standard"
	searchBetter   = "better"
)

var standardSearch = searchModel{
	name:     searchStandard,
	id:       bgeEmbedderID,
	dim:      embedDim,
	prefix:   bgeQueryPrefix,
	cacheDir: "bge-small-en-v1.5-int8",
	assets:   bgeModelAssets,
}

// betterSearch is jina-embeddings-v2-base-code (Apache-2.0), int8. It was
// trained without an instruction before the question.
//
// "bytebpe1" names the tokenizer (helper/bytebpe.go). It decides what the model
// reads, so a change to it must be a change to this id.
var betterSearch = searchModel{
	name:   searchBetter,
	helper: helperproto.ModelCode,
	id: fmt.Sprintf("jina-embeddings-v2-base-code-int8+bytebpe1+onnxruntime-1.26.0+seq%d",
		helperproto.MaxSequenceLength),
	dim:      helperproto.ModelCodeDim,
	cacheDir: "jina-embeddings-v2-base-code-int8",
	assets:   jinaCodeModelAssets,
	ready:    20 * time.Second,
	perText:  5 * time.Second,
}

// jinaCodeModelBaseURL is pinned to one revision of the model's own repository.
const jinaCodeModelBaseURL = "https://huggingface.co/jinaai/jina-embeddings-v2-base-code/resolve/516f4baf13dec4ddddda8631e019b5737c8bc250"

// jinaCodeModelAssets: sizes and checksums were read off the downloaded files
// on 2026-12-31. The model file is stored under the name the helper opens.
var jinaCodeModelAssets = []modelAsset{
	{
		name:      "model_int8.onnx",
		url:       jinaCodeModelBaseURL + "/onnx/model_quantized.onnx",
		size:      161895621,
		sha256Hex: "ed45870251c9f0cf656e78aab0d37a23489066df8a222bb1c8caf8a45f2cb16d",
	},
	{
		name:      "tokenizer.json",
		url:       jinaCodeModelBaseURL + "/tokenizer.json",
		size:      2561316,
		sha256Hex: "b01c78a902aa4facb2f47f95449f48e2f7bbfea5d2472ee2f6ce92323c6f86e5",
	},
}

// searchModelNamed is the model called name.
func searchModelNamed(name string) (searchModel, error) {
	switch name {
	case searchStandard:
		return standardSearch, nil
	case searchBetter:
		return betterSearch, nil
	}
	return searchModel{}, fmt.Errorf("unknown search model %q: use %s or %s", name, searchBetter, searchStandard)
}

// searchModelFileName holds an index's choice, beside its stamp. The stamp
// cannot hold it: a build removes the stamp first and writes it last, so a
// build that was interrupted would forget which model it was for.
const searchModelFileName = "search_model"

// searchModelOf is the model indexDir's index is built with, the standard one
// when it says nothing. A name this version does not know counts as nothing:
// the stamp then refuses the index, which is what it is for.
func searchModelOf(indexDir string) searchModel {
	data, _, err := readBoundedFile(filepath.Join(indexDir, searchModelFileName), 64)
	if err != nil {
		return standardSearch
	}
	m, err := searchModelNamed(strings.TrimSpace(string(data)))
	if err != nil {
		return standardSearch
	}
	return m
}

// keepSearchModel records m as indexDir's choice. The standard model is the
// absence of the file, so an index nobody switched has nothing new in it.
func keepSearchModel(indexDir string, m searchModel) error {
	path := filepath.Join(indexDir, searchModelFileName)
	if m.name == searchStandard {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeFileNoFollow(path, []byte(m.name+"\n"), 0600)
}

// dir is where m's files are cached.
func (m searchModel) dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	return filepath.Join(home, ".mochiii", "models", m.cacheDir), nil
}

// downloadCommand is what fetches m, for the messages that say it is missing.
func (m searchModel) downloadCommand() string {
	if m.name == searchStandard {
		return "download-model"
	}
	return "download-model --search " + m.name
}

// embedderForIndex starts the embedder of whichever model indexDir's index
// chose. It has the shape setupRetrieval takes.
func embedderForIndex(indexDir string) func(*log.Logger) (Embedder, func(), error) {
	return func(logger *log.Logger) (Embedder, func(), error) {
		return newEmbedderFor(searchModelOf(indexDir), logger)
	}
}

// startBuild makes indexDir ready for a build. It removes the stamp, and
// when nothing of the previous index can be reused it empties the store too:
// the two models' vectors have different widths, and the store cannot list or
// search a mix of them ("vectors must have the same length"), so switching
// models, or finishing a switch that was interrupted, would fail on its first
// read. The stamp goes first, so a crash in between leaves an index nothing
// trusts.
func startBuild(indexDir string, store VectorStore, reuse bool, logger *log.Logger) error {
	_ = os.Remove(filepath.Join(indexDir, embedderStampFileName))
	if reuse {
		return nil
	}
	logger.Print("index: no comparable previous index, embedding every chunk")
	if s, ok := store.(interface{ Clear() error }); ok {
		if err := s.Clear(); err != nil {
			return fmt.Errorf("clearing the previous index: %w", err)
		}
	}
	return nil
}
