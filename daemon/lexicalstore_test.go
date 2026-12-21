package main

import (
	"context"
	"path/filepath"
	"testing"
)

func TestFTSChunkStore_UpsertSearchRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFTSChunkStore(filepath.Join(dir, "index"))
	if err != nil {
		t.Fatalf("NewFTSChunkStore: %v", err)
	}
	defer store.Close()

	chunks := []Chunk{
		{ID: "a.go:1-10", FilePath: "a.go", StartLine: 1, EndLine: 10, Class: FileClassCode, Content: "func SearchRequest() {}"},
		{ID: "b.go:1-10", FilePath: "b.go", StartLine: 1, EndLine: 10, Class: FileClassCode, Content: "func unrelatedThing() {}"},
	}
	if err := store.Upsert(context.Background(), chunks); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	results, err := store.Search(context.Background(), "where is SearchRequest defined", 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1, results=%+v", len(results), results)
	}
	got := results[0]
	if got.FilePath != "a.go" || got.StartLine != 1 || got.EndLine != 10 {
		t.Errorf("metadata round-trip mismatch: %+v", got)
	}
	if got.Class != FileClassCode {
		t.Errorf("Class = %q, want %q", got.Class, FileClassCode)
	}
	if got.Content != "func SearchRequest() {}" {
		t.Errorf("Content = %q, want the original chunk content", got.Content)
	}
	if got.ID != "a.go:1-10" {
		t.Errorf("ID = %q, want %q", got.ID, "a.go:1-10")
	}
}

func TestFTSChunkStore_UpsertReplacesRatherThanDuplicates(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFTSChunkStore(filepath.Join(dir, "index"))
	if err != nil {
		t.Fatalf("NewFTSChunkStore: %v", err)
	}
	defer store.Close()

	chunk := Chunk{ID: "a.go:1-10", FilePath: "a.go", StartLine: 1, EndLine: 10, Class: FileClassCode, Content: "func Original() {}"}
	if err := store.Upsert(context.Background(), []Chunk{chunk}); err != nil {
		t.Fatalf("first Upsert: %v", err)
	}

	updated := chunk
	updated.Content = "func Renamed() {}"
	if err := store.Upsert(context.Background(), []Chunk{updated}); err != nil {
		t.Fatalf("second Upsert: %v", err)
	}

	results, err := store.Search(context.Background(), "Renamed", 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("got %d results for the same chunk ID re-indexed, want exactly 1 (replaced, not duplicated): %+v", len(results), results)
	}
	if results[0].Content != "func Renamed() {}" {
		t.Errorf("Content = %q, want the updated content", results[0].Content)
	}
}

func TestFTSChunkStore_SearchOnEmptyStoreReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFTSChunkStore(filepath.Join(dir, "index"))
	if err != nil {
		t.Fatalf("NewFTSChunkStore: %v", err)
	}
	defer store.Close()

	results, err := store.Search(context.Background(), "anything at all", 5)
	if err != nil {
		t.Fatalf("unexpected error on empty store: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("got %d results, want 0", len(results))
	}
}

func TestFTSChunkStore_UpsertEmptyIsNoop(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFTSChunkStore(filepath.Join(dir, "index"))
	if err != nil {
		t.Fatalf("NewFTSChunkStore: %v", err)
	}
	defer store.Close()

	if err := store.Upsert(context.Background(), nil); err != nil {
		t.Fatalf("Upsert(nil) should be a no-op, got error: %v", err)
	}
}

func TestBuildLexicalQuery_DropsStopwordsAndQuotesRemainingTokens(t *testing.T) {
	got := buildLexicalQuery("where is the ZDR refusal string matched", lexicalPolicy{})
	want := `"ZDR" OR "refusal" OR "string" OR "matched"`
	if got != want {
		t.Errorf("buildLexicalQuery = %q, want %q", got, want)
	}
}

func TestBuildLexicalQuery_PreservesDottedTokens(t *testing.T) {
	// "does" and "do" are both stopwords -- only the dotted identifier
	// itself should survive.
	got := buildLexicalQuery("what does fmt.Println do", lexicalPolicy{})
	want := `"fmt.Println"`
	if got != want {
		t.Errorf("buildLexicalQuery = %q, want %q", got, want)
	}
}

func TestBuildLexicalQuery_AllStopwordsYieldsEmptyString(t *testing.T) {
	got := buildLexicalQuery("what is the", lexicalPolicy{})
	if got != "" {
		t.Errorf("buildLexicalQuery(%q) = %q, want empty string", "what is the", got)
	}
}

func TestFTSChunkStore_SearchWithOnlyStopwordsReturnsEmptyNotError(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFTSChunkStore(filepath.Join(dir, "index"))
	if err != nil {
		t.Fatalf("NewFTSChunkStore: %v", err)
	}
	defer store.Close()

	chunk := Chunk{ID: "a.go:1-10", FilePath: "a.go", StartLine: 1, EndLine: 10, Class: FileClassCode, Content: "func Foo() {}"}
	if err := store.Upsert(context.Background(), []Chunk{chunk}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	results, err := store.Search(context.Background(), "what is the", 5)
	if err != nil {
		t.Fatalf("a stopword-only query must not error, got: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("got %d results for a stopword-only query, want 0", len(results))
	}
}

func TestBeginsWord(t *testing.T) {
	cases := []struct {
		s    string
		i    int
		want bool
	}{
		{"turn", 0, true},
		{"next turn", 5, true},
		{"return x", 2, false},         // "turn" inside "return"
		{"maxTurnIterations", 3, true}, // camelCase part
		{"maxTurnIterations", 7, true}, // "Iterations"
		{"MAX_TURNS", 4, true},         // after an underscore
		{"HTTPServer", 4, true},        // acronym ends at the S
		{"HTTPServer", 2, false},       // inside the acronym
		{"utf8Decode", 4, true},        // after a digit
		{"utf8decode", 4, true},        // letter after a digit
		{"agentturn", 5, false},        // lowercase compound
		{"x.gone = true", 2, true},     // after a dot
	}
	for _, c := range cases {
		if got := beginsWord(c.s, c.i); got != c.want {
			t.Errorf("beginsWord(%q, %d) = %v, want %v", c.s, c.i, got, c.want)
		}
	}
}

func TestWordStartShare(t *testing.T) {
	terms := []string{"turn"}
	if got := wordStartShare("return a; return b", "x.go", terms); got != 0 {
		t.Errorf("only mid-word matches: share = %v, want 0", got)
	}
	if got := wordStartShare("the turn ends; return", "x.go", terms); got != 0.5 {
		t.Errorf("one start, one mid-word: share = %v, want 0.5", got)
	}
	if got := wordStartShare("func helper() {}", "turnwriter.go", terms); got != 1 {
		t.Errorf("a path-only match keeps its score: share = %v, want 1", got)
	}
	if got := wordStartShare("return 1", "agentturn.go", terms); got != 0.5 {
		t.Errorf("path matches count as starts: share = %v, want 0.5", got)
	}
	if got := wordStartShare("nothing here", "x.go", terms); got != 1 {
		t.Errorf("no match at all: share = %v, want 1", got)
	}
}

// A chunk full of return statements must not outrank one about turns under
// WordStart, and without it (the shipped policy) the order is FTS5's own.
func TestSearchWith_WordStartDemotesMidWordMatches(t *testing.T) {
	store, err := NewFTSChunkStore(filepath.Join(t.TempDir(), "index"))
	if err != nil {
		t.Fatalf("NewFTSChunkStore: %v", err)
	}
	defer store.Close()
	chunks := []Chunk{
		lexChunk("m.go:1-40", "m.go", "func mean(xs []float64) float64 {\n\tif len(xs) == 0 {\n\t\treturn 0\n\t}\n\treturn sum(xs) / n\n}\nfunc median() float64 { return 0 }\nfunc mode() float64 { return 1 }\nfunc max() float64 { return 2 }", 1),
		lexChunk("w.go:1-40", "w.go", "// the writer marks the turn as over when the peer is gone\nfunc (w *writer) Write(p []byte) (int, error) {\n\tw.gone = true\n\treturn 0, nil\n}", 1),
	}
	if err := store.Upsert(context.Background(), chunks); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	query := "where does the turn end"

	got, err := store.searchWith(context.Background(), query, 2, lexicalPolicy{WordStart: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "w.go:1-40" {
		t.Fatalf("WordStart: got %v, want w.go first", ids(got))
	}

	plain, err := store.searchWith(context.Background(), query, 2, lexicalPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) != 2 || plain[0].ID != "m.go:1-40" {
		t.Fatalf("without WordStart the return-heavy chunk should lead (that is the defect): got %v", ids(plain))
	}
}
