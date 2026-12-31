package helper

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// THE CODE MODEL'S TOKENIZER, WRITTEN HERE BECAUSE THE LIBRARY'S IS WRONG FOR IT.
//
// jina-embeddings-v2-base-code uses byte-level BPE (GPT-2's, as RoBERTa has it).
// The rule that splits text into words keeps the last space of a run with the
// word after it, "\s+(?!\S)", and Go's regexp has no lookahead, so
// sugarme/tokenizer splits every run of spaces, tabs and newlines differently.
// MEASURED 2026-12-31 against the reference (HuggingFace tokenizers 0.21): 571
// of 606 pieces of real code came out as other tokens. Nothing fails when that
// happens; every vector is simply made from text the model was not trained to
// read, and goes into people's indexes like that.
//
// This one is held to the reference token for token (bytebpe_test.go).
type byteBPE struct {
	vocab map[string]int
	ranks map[[2]string]int
	// added are the tokens matched in the raw text before anything is split,
	// longest first, as the reference does.
	added []addedToken
	bos   int
	eos   int
	unk   int
	bytes [256]string // GPT-2's byte -> printable character table

	mu    sync.Mutex
	cache map[string][]int // word -> ids; words repeat, and merging is the slow part
}

type addedToken struct {
	Content string `json:"content"`
	ID      int    `json:"id"`
	LStrip  bool   `json:"lstrip"`
	RStrip  bool   `json:"rstrip"`
}

// byteBPECacheMax bounds the word cache. Past it the cache starts over: code
// has a long tail of words seen once, and this process lives as long as the
// daemon does.
const byteBPECacheMax = 50_000

// A word's merging costs its length squared, so a longer one -- a line of
// base64, a minified file -- is merged in pieces of this many bytes, which the
// reference does not do. A long word is also not worth caching.
const (
	byteBPEWordMax  = 1024
	byteBPECacheLen = 64
)

func loadByteBPE(path string) (*byteBPE, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f struct {
		Added []addedToken `json:"added_tokens"`
		Model struct {
			Type   string            `json:"type"`
			Vocab  map[string]int    `json:"vocab"`
			Merges []json.RawMessage `json:"merges"`
		} `json:"model"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if f.Model.Type != "BPE" || len(f.Model.Vocab) == 0 || len(f.Model.Merges) == 0 {
		return nil, fmt.Errorf("%s is not a BPE tokenizer", path)
	}
	t := &byteBPE{vocab: f.Model.Vocab, ranks: make(map[[2]string]int, len(f.Model.Merges)),
		added: f.Added, cache: map[string][]int{}, bos: -1, eos: -1, unk: -1}
	for i, m := range f.Model.Merges {
		pair, err := mergePair(m)
		if err != nil {
			return nil, fmt.Errorf("%s: merge %d: %w", path, i, err)
		}
		t.ranks[pair] = i
	}
	for _, a := range f.Added {
		switch a.Content {
		case "<s>":
			t.bos = a.ID
		case "</s>":
			t.eos = a.ID
		case "<unk>":
			t.unk = a.ID
		}
	}
	if t.bos < 0 || t.eos < 0 || t.unk < 0 {
		return nil, fmt.Errorf("%s names no <s>, </s> or <unk>", path)
	}
	sort.SliceStable(t.added, func(i, j int) bool { return len(t.added[i].Content) > len(t.added[j].Content) })
	// Every byte that prints as itself keeps its character; the rest take the
	// characters from U+0100 up, in byte order.
	next := rune(256)
	for b := range 256 {
		r := rune(b)
		if !(b >= '!' && b <= '~' || b >= 0xA1 && b <= 0xAC || b >= 0xAE) {
			r = next
			next++
		}
		t.bytes[b] = string(r)
	}
	return t, nil
}

// mergePair reads one merge rule, which files write as "a b" or as ["a","b"].
func mergePair(m json.RawMessage) ([2]string, error) {
	var pair [2]string
	if len(m) > 0 && m[0] == '[' {
		var parts []string
		if err := json.Unmarshal(m, &parts); err != nil || len(parts) != 2 {
			return pair, fmt.Errorf("not a pair: %s", m)
		}
		return [2]string{parts[0], parts[1]}, nil
	}
	var s string
	if err := json.Unmarshal(m, &s); err != nil {
		return pair, err
	}
	a, b, ok := strings.Cut(s, " ")
	if !ok || a == "" || b == "" {
		return pair, fmt.Errorf("not a pair: %q", s)
	}
	return [2]string{a, b}, nil
}

// encode returns text's token ids between <s> and </s>, at most limit of them
// in all. It stops reading there: a text can be a whole file on one line.
func (t *byteBPE) encode(text string, limit int) []int {
	ids := []int{t.bos}
	for text != "" && len(ids) < limit {
		at, tok := t.nextAdded(text)
		if tok == nil {
			ids = t.appendWords(ids, text, limit)
			break
		}
		before, after := text[:at], text[at+len(tok.Content):]
		if tok.LStrip {
			before = strings.TrimRightFunc(before, unicode.IsSpace)
		}
		if tok.RStrip {
			after = strings.TrimLeftFunc(after, unicode.IsSpace)
		}
		ids = append(t.appendWords(ids, before, limit), tok.ID)
		text = after
	}
	return append(ids[:min(len(ids), limit-1)], t.eos)
}

// nextAdded finds the first added token in text; at the same place the longest wins.
func (t *byteBPE) nextAdded(text string) (int, *addedToken) {
	best, found := -1, (*addedToken)(nil)
	for i := range t.added {
		if at := strings.Index(text, t.added[i].Content); at >= 0 && (best < 0 || at < best) {
			best, found = at, &t.added[i]
		}
	}
	return best, found
}

func (t *byteBPE) appendWords(ids []int, text string, limit int) []int {
	for text != "" && len(ids) < limit {
		n := min(nextWord(text), byteBPEWordMax)
		ids = append(ids, t.word(text[:n])...)
		text = text[n:]
	}
	return ids
}

// nextWord is the length of the first match of GPT-2's pattern:
//
//	's|'t|'re|'ve|'m|'ll|'d| ?\p{L}+| ?\p{N}+| ?[^\s\p{L}\p{N}]+|\s+(?!\S)|\s+
func nextWord(s string) int {
	if s[0] == '\'' {
		for _, c := range [...]string{"'s", "'t", "'re", "'ve", "'m", "'ll", "'d"} {
			if strings.HasPrefix(s, c) {
				return len(c)
			}
		}
	}
	start := 0
	if s[0] == ' ' {
		start = 1
	}
	if r, _ := utf8.DecodeRuneInString(s[start:]); start < len(s) && !unicode.IsSpace(r) {
		kind := wordKind(r)
		for i, r := range s[start:] {
			if unicode.IsSpace(r) || wordKind(r) != kind {
				return start + i
			}
		}
		return len(s)
	}
	// Spaces: all of them at the end of the text, else all but the last,
	// which belongs to what follows -- unless there is only one.
	last := 0
	for i, r := range s {
		if !unicode.IsSpace(r) {
			if last == 0 {
				return i
			}
			return last
		}
		last = i
	}
	return len(s)
}

func wordKind(r rune) int {
	switch {
	case unicode.IsLetter(r):
		return 1
	case unicode.IsNumber(r):
		return 2
	}
	return 3
}

// word is the ids of one word: its bytes, merged pair by pair in the order the
// merges were learned.
func (t *byteBPE) word(w string) []int {
	t.mu.Lock()
	ids, ok := t.cache[w]
	t.mu.Unlock()
	if ok {
		return ids
	}
	parts := make([]string, len(w))
	for i := range len(w) {
		parts[i] = t.bytes[w[i]]
	}
	for len(parts) > 1 {
		best, rank := -1, len(t.ranks)
		for i := range len(parts) - 1 {
			if r, ok := t.ranks[[2]string{parts[i], parts[i+1]}]; ok && r < rank {
				best, rank = i, r
			}
		}
		if best < 0 {
			break
		}
		a, b := parts[best], parts[best+1]
		merged := parts[:0]
		for i := 0; i < len(parts); i++ {
			if i+1 < len(parts) && parts[i] == a && parts[i+1] == b {
				merged = append(merged, a+b)
				i++
				continue
			}
			merged = append(merged, parts[i])
		}
		parts = merged
	}
	ids = make([]int, len(parts))
	for i, p := range parts {
		id, ok := t.vocab[p]
		if !ok {
			id = t.unk
		}
		ids[i] = id
	}
	if len(w) > byteBPECacheLen {
		return ids
	}
	t.mu.Lock()
	if len(t.cache) >= byteBPECacheMax {
		clear(t.cache)
	}
	t.cache[w] = ids
	t.mu.Unlock()
	return ids
}
