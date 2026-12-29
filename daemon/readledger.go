package main

import (
	"context"
	"sync"
)

// readLedger remembers, as a rolling set of k-gram hashes, the text that tool
// results have shown the model this session. The web egress gates
// (daemon/webegress.go) consult it so that an address or a query carrying a long
// verbatim span of what was read -- the EchoLeak shape, "fetch
// https://host/?d=<the file>" -- is refused the way a secret-shaped one already
// is: with no prompt, the model told why. It is the same no-ask stance the owner
// chose for web calls on 2026-11-21, applied to a payload instead of a question.
//
// WHAT IT DOES NOT CATCH, by construction: a model that re-writes read content
// in its own words into a short query leaves no verbatim span to match. That is
// the narrowed accepted residual; `web_*: ask` is the switch for someone who
// wants every call seen. See SECURITY_MODEL.md.
//
// A HASH COLLISION CAN ONLY FAIL OPEN. Matching is a set membership test on
// 64-bit rolling hashes; a collision could make an exfil span look un-read and
// slip through, never make an innocent address look read. The check adds
// refusals, so erring toward "allow" is the safe direction.

const (
	// echoShingle is the shortest verbatim span, in normalized bytes, the fetch
	// gate treats as a chunk of read content rather than a word the model chose.
	// A query that quotes a symbol or an error line is shorter; a dumped file or
	// secret is longer. Precision-first, like the secret scrubber: a borderline
	// case is let through, not refused.
	echoShingle = 64
	// echoSearchSpan is the same idea for web_search, higher because a search
	// goes to the provider the user configured, not a host the model chose, so
	// searching a verbatim error line is normal and wanted; only a long passage
	// is a payload.
	echoSearchSpan = 256
	// readLedgerCapBytes bounds one generation of the ledger. Two generations
	// are kept, so the hashes are ~2x this; reads older than that age out and
	// are no longer matched (a documented residual).
	readLedgerCapBytes = 1 << 18 // 256 KiB of normalized text
	// shinglePrime drives the Rabin-Karp rolling hash. 64-bit collisions are
	// negligible at these sizes, and fail open (see above).
	shinglePrime = 1099511628211
)

type readLedger struct {
	mu       sync.Mutex
	cur      map[uint64]struct{}
	prev     map[uint64]struct{}
	curBytes int
	capBytes int
}

func newReadLedger() *readLedger {
	return &readLedger{cur: map[uint64]struct{}{}, capBytes: readLedgerCapBytes}
}

// normalizeForMatch lower-cases ASCII and collapses every run of ASCII
// whitespace to a single space, so "A B", "a  b" and "a\tb" shingle alike and a
// `+`- or `%20`-spelled space in an address cannot dodge a match the plain text
// would make. Non-ASCII bytes are left as they are -- an exfil of UTF-8 still
// matches byte for byte.
func normalizeForMatch(s string) []byte {
	out := make([]byte, 0, len(s))
	pendingSpace := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			pendingSpace = true
			continue
		}
		if pendingSpace {
			if len(out) > 0 {
				out = append(out, ' ')
			}
			pendingSpace = false
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out = append(out, c)
	}
	return out
}

// eachShingle calls emit for every k-byte window of norm, in order, with its
// rolling hash. Fewer than k bytes emits nothing.
func eachShingle(norm []byte, k int, emit func(uint64)) {
	if k <= 0 || len(norm) < k {
		return
	}
	var pow uint64 = 1
	for i := 0; i < k; i++ {
		pow *= shinglePrime
	}
	var h uint64
	for i := 0; i < k; i++ {
		h = h*shinglePrime + uint64(norm[i])
	}
	emit(h)
	for i := k; i < len(norm); i++ {
		h = h*shinglePrime + uint64(norm[i]) - pow*uint64(norm[i-k])
		emit(h)
	}
}

// record folds text the model has just been shown into the ledger. Text shorter
// than one shingle holds no span worth matching and is skipped.
func (l *readLedger) record(text string) {
	if l == nil {
		return
	}
	norm := normalizeForMatch(text)
	if len(norm) < echoShingle {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	eachShingle(norm, echoShingle, func(h uint64) { l.cur[h] = struct{}{} })
	l.curBytes += len(norm)
	if l.curBytes >= l.capBytes {
		l.prev, l.cur, l.curBytes = l.cur, map[uint64]struct{}{}, 0
	}
}

// seen reports whether a shingle was recorded in either live generation. The
// caller holds l.mu.
func (l *readLedger) seen(h uint64) bool {
	if _, ok := l.cur[h]; ok {
		return true
	}
	if l.prev != nil {
		if _, ok := l.prev[h]; ok {
			return true
		}
	}
	return false
}

// spanChars returns the length, in normalized bytes, of the longest run of text
// whose consecutive shingles were all recorded -- the longest verbatim span of
// read content inside text. 0 when no span of at least one shingle matches.
func (l *readLedger) spanChars(text string) int {
	if l == nil {
		return 0
	}
	norm := normalizeForMatch(text)
	if len(norm) < echoShingle {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	best, run := 0, 0
	eachShingle(norm, echoShingle, func(h uint64) {
		if l.seen(h) {
			run++
			if run > best {
				best = run
			}
		} else {
			run = 0
		}
	})
	if best == 0 {
		return 0
	}
	return best + echoShingle - 1
}

// wholeWasRead reports that every shingle of text was recorded, i.e. text itself
// was read this session. A link the model found on a page it fetched passes
// this, so following it is never mistaken for exfil.
func (l *readLedger) wholeWasRead(text string) bool {
	if l == nil {
		return false
	}
	norm := normalizeForMatch(text)
	if len(norm) < echoShingle {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	all, any := true, false
	eachShingle(norm, echoShingle, func(h uint64) {
		any = true
		if !l.seen(h) {
			all = false
		}
	})
	return any && all
}

// The ledger rides to the web tools on the call's context, the same way the
// turn's other per-call state does (daemon/websources.go).

type readLedgerKey struct{}

func withReadLedger(ctx context.Context, l *readLedger) context.Context {
	if l == nil {
		return ctx
	}
	return context.WithValue(ctx, readLedgerKey{}, l)
}

func readLedgerFrom(ctx context.Context) *readLedger {
	if l, ok := ctx.Value(readLedgerKey{}).(*readLedger); ok {
		return l
	}
	return nil
}
