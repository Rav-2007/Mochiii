package helper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// goldenBPE is testdata/bytebpe_golden.json: texts, with the words and the ids
// HuggingFace's tokenizers 0.21 gives them for jina-embeddings-v2-base-code.
func goldenBPE(t *testing.T) (out []struct {
	Text  string   `json:"text"`
	Words []string `json:"words"`
	IDs   []int    `json:"ids"`
}) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "bytebpe_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out) < 10 {
		t.Fatalf("golden file: %d texts, %v", len(out), err)
	}
	return out
}

// THE WORDS ARE THE REFERENCE'S. A run of spaces gives its last one to the
// word after it, which is the rule the library gets wrong for all code.
//
// Neuter check: make nextWord take the whole run of spaces and this fails.
func TestWordsSplitAsTheReferenceSplitsThem(t *testing.T) {
	for _, g := range goldenBPE(t) {
		var got []string
		for s := g.Text; s != ""; {
			n := nextWord(s)
			if n <= 0 || n > len(s) {
				t.Fatalf("%q: a word of %d bytes from %q", g.Text, n, s)
			}
			got, s = append(got, s[:n]), s[n:]
		}
		if !slices.Equal(got, g.Words) {
			t.Errorf("%q split as %q; the reference has %q", g.Text, got, g.Words)
		}
	}
}

// Merges apply in the order they were learned, not left to right, and a piece
// the vocabulary lacks is <unk>.
func TestMergesApplyInTheirLearnedOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokenizer.json")
	if err := os.WriteFile(path, []byte(`{"added_tokens":[{"id":0,"content":"<s>"},{"id":1,"content":"</s>"},{"id":2,"content":"<unk>"}],
		"model":{"type":"BPE","vocab":{"a":3,"b":4,"c":5,"bc":6,"ab":7,"abc":8},"merges":["b c",["a","b"]]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tk, err := loadByteBPE(path)
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string][]int{
		"":         {0, 1},
		"abc":      {0, 3, 6, 1}, // b+c is learned first, so a+b never happens
		"ab":       {0, 7, 1},
		"az":       {0, 3, 2, 1},
		"a</s>abc": {0, 3, 1, 3, 6, 1},
	} {
		if got := tk.encode(text, 512); !slices.Equal(got, want) {
			t.Errorf("%q = %v, want %v", text, got, want)
		}
		if got := tk.encode(text, 512); !slices.Equal(got, want) {
			t.Errorf("%q from the cache = %v, want %v", text, got, want)
		}
	}
	if got := tk.encode("abcabcabc", 4); !slices.Equal(got, []int{0, 3, 6, 1}) {
		t.Errorf("cut to 4 tokens: %v, want the first ones and </s>", got)
	}
	// Ten megabytes with no space in it: only its start is worked on. One
	// merge at a time over all of it would not end today.
	long := strings.Repeat("abca", 2_500_000)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := tk.encode(long, 512)
	runtime.ReadMemStats(&after)
	if len(got) != 512 || got[511] != 1 {
		t.Errorf("a long line gave %d tokens", len(got))
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 4<<20 {
		t.Errorf("a long line took %d bytes of memory", n)
	}
	if _, err := loadByteBPE(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing tokenizer.json loaded")
	}
}

// codeModelDir is where the code model is cached, skipping when it is not.
func codeModelDir(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home dir: %v", err)
	}
	dir := filepath.Join(home, ".mochiii", "models", "jina-embeddings-v2-base-code-int8")
	if _, err := os.Stat(filepath.Join(dir, "tokenizer.json")); err != nil {
		t.Skipf("the code model is not on this computer: %v", err)
	}
	return dir
}

// With the model's own vocabulary, the ids are the reference's too.
func TestTheCodeModelsTokensAreTheReferences(t *testing.T) {
	tk, err := loadByteBPE(filepath.Join(codeModelDir(t), "tokenizer.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range goldenBPE(t) {
		if got := tk.encode(g.Text, 512); !slices.Equal(got, g.IDs) {
			t.Errorf("%q = %v; the reference has %v", g.Text, got, g.IDs)
		}
	}
}

// The code model runs: vectors of its own width, and a question nearer the code
// that answers it than other code.
func TestTheCodeModelPutsAQuestionNearItsCode(t *testing.T) {
	dir := codeModelDir(t)
	fullEmbedder(t) // starts ONNX Runtime, once for the package
	e, err := newModelEmbedder("jina-code", dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	v, err := e.Embed([]string{
		"how is a file's checksum verified",
		"func verify(path, want string) error {\n\tif got := sha256File(path); got != want {\n\t\treturn errMismatch\n\t}\n\treturn nil\n}",
		"func (m *menu) View() string {\n\treturn strings.Join(m.items, \"\\n\")\n}",
	})
	if err != nil {
		t.Fatal(err)
	}
	dot := func(a, b []float32) (s float64) {
		for i := range a {
			s += float64(a[i]) * float64(b[i])
		}
		return s
	}
	if len(v[0]) != 768 {
		t.Fatalf("a vector of %d numbers, want 768", len(v[0]))
	}
	if n := dot(v[0], v[0]); n < 0.999 || n > 1.001 {
		t.Errorf("the vector's length squared is %f, want 1", n)
	}
	// The model averages its tokens. Taking the first one instead still gives a
	// usable-looking vector, a different one: these are its own first numbers.
	if got := v[1][:4]; !nearAll(got, codeModelSample) {
		t.Errorf("the vector starts %v, want about %v", got, codeModelSample)
	}
	if right, wrong := dot(v[0], v[1]), dot(v[0], v[2]); right <= wrong {
		t.Errorf("the answering code scores %.3f and the other code %.3f", right, wrong)
	}
}

var codeModelSample = []float32{0.0681, -0.0262, 0.0003, 0.1061}

func nearAll(a, b []float32) bool {
	for i := range a {
		if d := a[i] - b[i]; d > 0.01 || d < -0.01 {
			return false
		}
	}
	return true
}

func TestAnUnknownModelNameIsRefused(t *testing.T) {
	if _, err := newModelEmbedder("no-such-model", t.TempDir(), 0); err == nil {
		t.Error("a model this helper does not have was accepted")
	}
}
