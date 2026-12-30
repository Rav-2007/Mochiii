package tui

import "strings"

// AN ADDRESS WRITTEN AS PLAIN TEXT IS A LINK TOO (owner, 2026-12-30: "if the
// user clicks on the localhost:8080 then it must redirect to it").
//
// hyperlink.go linked what markdown marks as an address. Models write most of
// them bare, in backticks or in a code block, and those were left to the
// terminal's own pattern: it knows "http://...", so ctrl+click on one that
// wrapped opened it cut short, and on "localhost:8080" did nothing at all.
//
// hyperlink.go's rule holds: ONLY TEXT THAT IS THE ADDRESS IS LINKED. The one
// thing added to it is the "http://" a bare localhost:8080 does not say, and
// only for this machine's own names -- "example.com:8080" might be anything.

// addressInWord returns where the first address in word starts and ends, and what
// it opens; ok is false when there is none. word has no spaces in it.
func addressInWord(word string) (from, to int, target string, ok bool) {
	for i := 0; i < len(word); i++ {
		switch word[i] {
		case 'h', 'H', 'l', 'L', '1':
		default:
			continue
		}
		if i > 0 && addressGoesOn(word[i-1]) {
			continue // the middle of something else: xhttp://, 10.127.0.0.1:80
		}
		rest := word[i:]
		full := hasPrefixFold(rest, "http://") || hasPrefixFold(rest, "https://")
		if !full && localHostPort(rest) == 0 {
			continue
		}
		end := addressEnd(rest)
		address := rest[:end]
		if !full {
			if n := localHostPort(rest); end < n || end > n && address[n] != '/' && address[n] != '?' && address[n] != '#' {
				end, address = n, rest[:n]
			}
			address = "http://" + address
		}
		if target := hyperlinkTarget(address); target != "" {
			return i, i + end, target, true
		}
		i += max(end-1, 0)
	}
	return 0, 0, "", false
}

// localHostPort is the length of the "localhost:8080" or "127.0.0.1:8080" s
// starts with, 0 when it starts with neither.
func localHostPort(s string) int {
	n := 0
	switch {
	case hasPrefixFold(s, "localhost:"):
		n = len("localhost:")
	case strings.HasPrefix(s, "127.0.0.1:"):
		n = len("127.0.0.1:")
	default:
		return 0
	}
	digits := 0
	for n+digits < len(s) && s[n+digits] >= '0' && s[n+digits] <= '9' {
		digits++
	}
	if digits < 2 || digits > 5 {
		return 0
	}
	if end := n + digits; end < len(s) && addressGoesOn(s[end]) && s[end] != '.' && s[end] != '/' {
		return 0 // localhost:8080x
	}
	return n + digits
}

// addressGoesOn reports a character that, right before an address, makes it
// part of a longer word.
func addressGoesOn(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c == '.' || c == '-' || c == '_' || c == '/' || c == '@' || c == '%' || c >= 0x80
}

// addressEnd is where the address s starts with ends: before a character no
// address has bare, and before the punctuation of the sentence around it.
func addressEnd(s string) int {
	end := 0
	for end < len(s) && s[end] > ' ' && s[end] < 0x7f && !strings.ContainsRune("<>\"'`|\\^{}", rune(s[end])) {
		end++
	}
	// A bracket at the end is the sentence's when the address did not open it.
	round := strings.Count(s[:end], ")") - strings.Count(s[:end], "(")
	square := strings.Count(s[:end], "]") - strings.Count(s[:end], "[")
	for end > 0 {
		switch c := s[end-1]; {
		case strings.IndexByte(".,;:!?*", c) >= 0:
		case c == ')' && round > 0:
			round--
		case c == ']' && square > 0:
			square--
		default:
			return end
		}
		end--
	}
	return end
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// linkWord makes every address in the gathered word a link. THE WHOLE WORD IS
// READ, not each piece of it: "/my_page.html" reaches here in pieces, cut where
// markdown looked for emphasis, and a link made of the first would open another
// page. A piece that carries a link of its own keeps it and is not read.
func (f *mdFlow) linkWord() {
	colon := false
	for _, seg := range f.word {
		colon = colon || seg.link == "" && strings.IndexByte(seg.text, ':') >= 0
	}
	if !colon {
		return // nearly every word
	}
	linked := make([]mdSeg, 0, len(f.word)+2)
	for i := 0; i < len(f.word); {
		if f.word[i].link != "" {
			linked = append(linked, f.word[i])
			i++
			continue
		}
		j, text := i, ""
		for ; j < len(f.word) && f.word[j].link == ""; j++ {
			text += f.word[j].text
		}
		linked = linkSegs(linked, f.word[i:j], text)
		i = j
	}
	f.word = append(f.word[:0], linked...)
}

// linkSegs appends segs, whose texts together are text, to out: cut where an
// address in text starts and ends, the pieces inside one linked to it.
func linkSegs(out, segs []mdSeg, text string) []mdSeg {
	at, searched := 0, 0 // where the next seg starts in text; what has been searched
	from, to, target := 0, 0, ""
	next := func() {
		a, b, found, ok := addressInWord(text[searched:])
		if !ok {
			from, to, target = len(text), len(text), ""
			return
		}
		from, to, target = searched+a, searched+b, found
		searched = to
	}
	next()
	for _, seg := range segs {
		for s := seg.text; s != ""; {
			for at >= to && to < len(text) {
				next()
			}
			cut, link := len(s), ""
			switch {
			case at < from:
				cut = min(cut, from-at)
			case at < to:
				cut, link = min(cut, to-at), target
			}
			out = append(out, mdSeg{s[:cut], seg.pen, textWidth(s[:cut]), link})
			s, at = s[cut:], at+cut
		}
	}
	return out
}
