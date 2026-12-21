package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// THE OFFICIAL SITE'S OWN LIST OF ITS PAGES (2026-12-19).
//
// A question about one company ("can a sole proprietor open a Razorpay
// account without a GST certificate") has its answer on that company's site,
// and none of the keyless sources holds it. The search found nothing, so the
// model guessed two addresses on razorpay.com and got two 404s.
//
// A site says what it has, for programs to read: llms.txt (titles and a line
// about each page) and sitemap.xml (addresses). So: the name in the query ->
// its official site, from Wikidata -> that site's lists -> the pages that
// match the rest of the query. The same lists answer a 404 from web_fetch:
// instead of a dead end, the pages of that site nearest the address asked for.
//
// Every request goes through the caller's guarded client (webfetch.go), and
// only addresses on the site itself are followed or listed.

var (
	wikidataEndpoint = "https://www.wikidata.org/w/api.php"
	// siteScheme is https except against a test's stand-in.
	siteScheme = "https"
)

const (
	// Each step has its own clock, so a slow name leaves time for the lists.
	// The lists that have arrived when theirs runs out are used.
	siteNameBudget = 7 * time.Second
	siteListBudget = 9 * time.Second
	// A list's own lists are read too, one level down: the best few of the
	// llms.txt indexes it names, and of the sitemaps.
	siteLLMSIndexes = 6
	siteSitemaps    = 3
	siteListsMax    = 20
	sitePagesMax    = 5000 // on one list
	siteResults     = 5
	siteRankPool    = 64
	siteRankTimeout = 3 * time.Second
	siteCacheMax    = 60 // three sites, read as far as siteListsMax lets them
	siteCacheFor    = time.Hour
)

// sitePage is one page a site lists. About is the site's own line on it, when
// the list has one.
type sitePage struct{ URL, Title, About string }

func (p sitePage) text() string {
	if p.About == "" {
		return p.Title
	}
	return p.Title + ". " + p.About
}

// pageRankerKey carries the daemon's local embedder to the ranking.
type pageRankerKey struct{}

func withPageRanker(ctx context.Context, e Embedder) context.Context {
	if e == nil {
		return ctx
	}
	return context.WithValue(ctx, pageRankerKey{}, e)
}

// searchOfficialSite finds pages on the official site of what the query names.
func searchOfficialSite(ctx context.Context, client *http.Client, cfg MCPWebConfig, query string, n int) ([]searchResult, error) {
	if _, weather := weatherPlace(query); weather {
		return nil, nil // the forecast answers it (websearchweather.go)
	}
	nctx, cancel := context.WithTimeout(ctx, siteNameBudget)
	defer cancel()
	host, name, err := officialSite(nctx, client, query)
	if err != nil || host == "" {
		return nil, err
	}
	if !hostOfURLAllowed(cfg, siteScheme+"://"+host+"/") {
		return nil, nil
	}
	words := stems(query)
	for w := range stems(name + " " + host) {
		delete(words, w)
	}
	if len(words) == 0 {
		return nil, nil // only the name: the other sources say what it is
	}
	pages := pagesOfSite(ctx, client, host, words)
	ranked := rankSitePages(ctx, pages, words, query, min(n, siteResults))
	out := make([]searchResult, 0, len(ranked))
	// One shared word may be chance ("India election results" and a page of
	// tender results on india.gov.in): such pages take turns with the other
	// sources instead of going first.
	strong := false
	for _, p := range ranked {
		shared := 0
		for w := range stems(p.URL + " " + p.text()) {
			if words[w] {
				shared++
			}
		}
		strong = strong || shared >= min(2, len(words))
		out = append(out, searchResult{Title: p.Title + " (" + host + ")", URL: p.URL, Snippet: p.About})
	}
	for i := range out {
		out[i].Official = strong
	}
	return out, nil
}

// nearestPages is what a 404 from web_fetch adds: the pages of that site whose
// address or title is nearest to the one that does not exist.
func nearestPages(ctx context.Context, client *http.Client, missing string) string {
	u, err := url.Parse(strings.TrimSpace(missing))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := bareHost(u.Host)
	asked := strings.Join(strings.FieldsFunc(u.Path, notWordRune), " ")
	words := stems(asked)
	for _, generic := range []string{"docs", "html", "index", "page", "pages"} {
		delete(words, stem(generic))
	}
	ranked := rankSitePages(ctx, pagesOfSite(ctx, client, host, words), words, asked, siteResults)
	if len(ranked) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(". Pages that site does list, nearest first; open one of these rather than guessing another address:")
	for _, p := range ranked {
		b.WriteString("\n- " + p.URL + " (" + p.Title + ")")
	}
	return b.String()
}

// --- which site ------------------------------------------------------------

var domainInQuery = regexp.MustCompile(`(?i)\b(?:[a-z0-9][a-z0-9-]*\.)+(?:com|org|net|io|dev|in|ai|co|gov|edu|app|uk|eu|de|fr)\b`)

// officialSite is the host to look through and the name it belongs to, or ""
// when the query names nothing that has a site.
func officialSite(ctx context.Context, client *http.Client, query string) (host, name string, err error) {
	if d := domainInQuery.FindString(query); d != "" {
		return bareHost(d), d, nil
	}
	names := siteNames(query)
	hosts := make([]string, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() { defer wg.Done(); hosts[i], errs[i] = siteOfName(ctx, client, n) }()
	}
	wg.Wait()
	for i, h := range hosts { // siteNames puts the most specific name first
		if h != "" {
			return h, names[i], nil
		}
	}
	return "", "", errors.Join(errs...)
}

// siteNames are the names a query may hold, most specific first: the first
// run of capitalised words at its longest three, two and one words, then the
// next run's first word. A query with no capitals offers its first words.
func siteNames(query string) []string {
	var runs [][]string
	open := false
	var plain []string
	for _, w := range strings.FieldsFunc(query, func(r rune) bool { return notWordRune(r) && !strings.ContainsRune("-.&+", r) }) {
		w = strings.Trim(w, "-.&+")
		if w == "" || glueWords[strings.ToLower(w)] {
			open = false
			continue
		}
		letters := []rune(w)
		if len(letters) > 2 { // "is", "my": not a name unless it is written as one
			plain = append(plain, w)
		}
		if !unicode.IsUpper(letters[0]) {
			open = false
			continue
		}
		if !open {
			runs = append(runs, nil)
			open = true
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], w)
	}
	if len(runs) == 0 && len(plain) > 0 {
		runs = [][]string{plain}
	}
	var names []string
	for i, run := range runs {
		longest := min(3, len(run))
		if i > 0 {
			longest = 1
		}
		for k := longest; k > 0 && len(names) < 4; k-- {
			names = append(names, strings.Join(run[:k], " "))
		}
	}
	return names
}

// siteOfName asks Wikidata for the thing called exactly name (by its label or
// another name of it) and returns its official website's host.
func siteOfName(ctx context.Context, client *http.Client, name string) (string, error) {
	key := strings.ToLower(name)
	if h, ok := siteNameCache.get(key); ok {
		return h, nil
	}
	var found struct {
		Search []struct {
			ID    string `json:"id"`
			Match struct {
				Text string `json:"text"`
			} `json:"match"`
		} `json:"search"`
	}
	if err := getJSON(ctx, client, wikidataEndpoint, url.Values{"action": {"wbsearchentities"}, "search": {name},
		"language": {"en"}, "format": {"json"}, "limit": {"7"}}, &found); err != nil {
		return "", err
	}
	asked := 0
	for _, e := range found.Search {
		if !strings.EqualFold(e.Match.Text, name) || asked >= 3 {
			continue
		}
		asked++
		host, err := officialWebsite(ctx, client, e.ID)
		if err != nil {
			return "", err
		}
		if host != "" {
			siteNameCache.put(key, host, siteCacheFor)
			return host, nil
		}
	}
	siteNameCache.put(key, "", siteCacheFor)
	return "", nil
}

// officialWebsite is the host of an item's "official website" (P856). An
// address deep inside another site (a package on PyPI) is not a site of its
// own and is passed over.
func officialWebsite(ctx context.Context, client *http.Client, id string) (string, error) {
	var got struct {
		Claims map[string][]struct {
			Rank     string `json:"rank"`
			Mainsnak struct {
				Datavalue struct {
					Value any `json:"value"`
				} `json:"datavalue"`
			} `json:"mainsnak"`
		} `json:"claims"`
	}
	if err := getJSON(ctx, client, wikidataEndpoint, url.Values{"action": {"wbgetclaims"}, "entity": {id},
		"property": {"P856"}, "format": {"json"}}, &got); err != nil {
		return "", err
	}
	best := ""
	for _, c := range got.Claims["P856"] {
		raw, _ := c.Mainsnak.Datavalue.Value.(string)
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || c.Rank == "deprecated" || strings.Count(strings.Trim(u.Path, "/"), "/") > 0 {
			continue
		}
		if best == "" || c.Rank == "preferred" {
			best = bareHost(u.Host)
		}
	}
	return best, nil
}

// bareHost is a host lower-cased and without its www.
func bareHost(h string) string { return strings.TrimPrefix(strings.ToLower(h), "www.") }

// onSite reports whether raw is an http(s) address on host or a name under it.
func onSite(raw, host string) bool {
	u, err := url.Parse(raw)
	if err != nil || checkWebScheme(u) != nil {
		return false
	}
	h := bareHost(u.Host)
	return h == host || strings.HasSuffix(h, "."+host)
}

// --- its pages -------------------------------------------------------------

// siteList is one llms.txt or sitemap: the pages on it and the lists it names.
type siteList struct {
	pages   []sitePage
	indexes []sitePage // other llms lists
	maps    []sitePage // other sitemaps
}

// pagesOfSite reads the lists host publishes and, as each arrives, the lists
// it names that look nearest to words -- one slow list holds up no other.
// Nothing found is no pages, never an error: a site need not publish any.
func pagesOfSite(ctx context.Context, client *http.Client, host string, words map[string]bool) []sitePage {
	ctx, cancel := context.WithTimeout(ctx, siteListBudget)
	defer cancel()
	root := siteScheme + "://" + host
	first := []string{root + "/llms.txt", root + "/docs/llms.txt", root + "/sitemap.xml", root + "/robots.txt"}
	if !strings.HasPrefix(host, "docs.") && strings.Count(host, ".") <= 2 {
		first = append(first, siteScheme+"://docs."+host+"/llms.txt", siteScheme+"://docs."+host+"/sitemap.xml")
	}

	type arrived struct {
		list  siteList
		child bool
	}
	lists := make(chan arrived, siteListsMax)
	seen := map[string]bool{}
	open := 0
	read := func(address string, child bool) {
		if seen[address] || len(seen) >= siteListsMax {
			return
		}
		seen[address] = true
		open++
		go func() { lists <- arrived{readSiteList(ctx, client, host, address), child} }()
	}
	for _, u := range first {
		read(u, false)
	}

	var pages []sitePage
	at := map[string]int{}
	for ; open > 0; open-- {
		a := <-lists // every read ends with ctx
		for _, p := range a.list.pages {
			key := strings.TrimSuffix(strings.TrimSuffix(p.URL, ".md"), "/")
			if i, dup := at[key]; !dup {
				at[key] = len(pages)
				pages = append(pages, p)
			} else if pages[i].About == "" && p.About != "" {
				pages[i] = p
			}
		}
		if a.child {
			continue
		}
		for _, p := range bestLists(a.list.indexes, words, siteLLMSIndexes) {
			read(p.URL, true)
		}
		for _, p := range bestLists(a.list.maps, words, siteSitemaps) {
			read(p.URL, true)
		}
	}
	return pages
}

func bestLists(all []sitePage, words map[string]bool, most int) []sitePage {
	all = append([]sitePage(nil), all...) // the caller's is the remembered one
	sort.SliceStable(all, func(i, j int) bool { return listWorth(all[i], words) > listWorth(all[j], words) })
	return all[:min(most, len(all))]
}

// listWorth orders a site's lists: the ones that share words with the
// question, then documentation and help, and news and tag lists last.
func listWorth(p sitePage, words map[string]bool) int {
	worth := 0
	has := stems(p.URL + " " + p.text())
	for w := range words {
		if has[w] {
			worth += 2
		}
	}
	for _, good := range []string{"docs", "documentation", "support", "help", "faq", "guide"} {
		if has[stem(good)] {
			worth += 3
			break
		}
	}
	for _, bad := range []string{"blog", "news", "newsroom", "tag", "author", "image", "video", "category", "careers", "archive"} {
		if has[stem(bad)] {
			worth -= 3
			break
		}
	}
	return worth
}

// readSiteList reads one list, or remembers it. One that cannot be read is an
// empty list. Only an answer is remembered -- the list, or that the site has
// none -- never a failure that may pass: a timeout, or the 429 zerodha.com
// sent while this was being tested.
func readSiteList(ctx context.Context, client *http.Client, host, address string) siteList {
	if l, ok := siteListCache.get(address); ok {
		return l
	}
	var l siteList
	body, at, err := getSiteList(ctx, client, address)
	if err == nil && onSite(at.String(), host) {
		l = parseSiteList(body, at, host)
	}
	if ctx.Err() == nil && (err == nil || errors.Is(err, errPageMissing)) {
		siteListCache.put(address, l, siteCacheFor)
	}
	return l
}

// getSiteList GETs one list, unpacking a .gz, within maxWebFetchBytes either way.
func getSiteList(ctx context.Context, client *http.Client, address string) (string, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", webUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return "", nil, errPageMissing
	}
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// What arrived before the budget ran out is still a list of pages.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWebFetchBytes))
	if bytes.HasPrefix(body, []byte{0x1f, 0x8b}) {
		if zr, zerr := gzip.NewReader(bytes.NewReader(body)); zerr == nil {
			body, _ = io.ReadAll(io.LimitReader(zr, maxWebFetchBytes))
		}
	}
	return string(body), resp.Request.URL, nil
}

var (
	llmsLink    = regexp.MustCompile(`(?m)^[ \t]*[-*+][ \t]*\[([^\]\n]+)\]\(([^)\s]+)\)[ \t]*:?[ \t]*(.*)$`)
	sitemapLoc  = regexp.MustCompile(`(?i)<loc>\s*(?:<!\[CDATA\[)?\s*([^<\]\s]+)`)
	robotsMap   = regexp.MustCompile(`(?im)^\s*sitemap:\s*(\S+)`)
	llmsIndex   = regexp.MustCompile(`(?i)llms[^/]*(?:/.*)?\.txt$`)
	htmlOpening = regexp.MustCompile(`(?i)^\s*(?:<!--.*?-->\s*)?<(?:!doctype html|html)`)
)

// parseSiteList reads a list by what it is, not by its name: a site that has
// no llms.txt often answers with its home page. Matched rather than parsed,
// since a list cut at the size bound is still worth reading.
func parseSiteList(body string, at *url.URL, host string) siteList {
	var l siteList
	if htmlOpening.MatchString(body) {
		return l
	}
	add := func(to *[]sitePage, raw, title, about string) {
		u, err := at.Parse(html.UnescapeString(raw))
		if err != nil || !onSite(u.String(), host) {
			return
		}
		u.Fragment = ""
		if title == "" {
			title = titleFromPath(u.Path)
		}
		*to = append(*to, sitePage{URL: u.String(), Title: clipUTF8(normaliseSpace(title), 140), About: clipUTF8(normaliseSpace(about), 240)})
	}
	if locs := sitemapLoc.FindAllStringSubmatch(body, sitePagesMax); len(locs) > 0 {
		to := &l.pages
		if strings.Contains(body[:min(len(body), 4096)], "<sitemapindex") {
			to = &l.maps
		}
		for _, m := range locs {
			add(to, m[1], "", "")
		}
		return l
	}
	for _, m := range robotsMap.FindAllStringSubmatch(body, 20) {
		add(&l.maps, m[1], "", "")
	}
	for _, m := range llmsLink.FindAllStringSubmatch(body, sitePagesMax) {
		to := &l.pages
		if llmsIndex.MatchString(m[2]) {
			to = &l.indexes
		}
		add(to, m[2], m[1], m[3])
	}
	return l
}

// titleFromPath makes a title of an address's last two parts.
func titleFromPath(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	words := strings.FieldsFunc(strings.Join(parts[max(0, len(parts)-2):], " "), notWordRune)
	if len(words) == 0 {
		return "home page"
	}
	return strings.Join(words, " ")
}

// --- which of them ---------------------------------------------------------

func notWordRune(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

// stem is a word's first six letters: enough for "required" to meet
// "requirements" and "payment" "payments", on both sides alike.
func stem(w string) string {
	if r := []rune(w); len(r) > 6 {
		return string(r[:6])
	}
	return w
}

func stems(s string) map[string]bool {
	out := map[string]bool{}
	for w := range queryWords(s) {
		out[stem(w)] = true
	}
	return out
}

// rankSitePages orders the pages that share a word with the question, rarest
// words first, a word in the title or the end of the address counting twice
// one in the line about it; then -- when the local embedder is there -- lets
// the two orders vote. A page a site lists once per country counts once.
//
// MEASURED 2026-12-19 on 19 questions about Razorpay, Stripe, Vercel and
// Supabase (549 to 5253 pages), the right page in the first five: words alone
// 15, with the embedder 16. The embedder alone is worse than either: it put
// "Charge a Card Manually" above "Test Cards" for test card numbers. Counting
// every word the same gave 14 and 15.
func rankSitePages(ctx context.Context, pages []sitePage, words map[string]bool, query string, n int) []sitePage {
	type hit struct {
		p     sitePage
		score float64
	}
	has := make([][]string, len(pages))
	df := map[string]int{}
	for i, p := range pages {
		for w := range stems(p.URL + " " + p.text()) {
			if words[w] {
				has[i] = append(has[i], w)
				df[w]++
			}
		}
	}
	var hits []hit
	for i, p := range pages {
		if len(has[i]) == 0 {
			continue
		}
		score, named := 0.0, stems(p.Title+" "+titleFromPath(p.URL))
		for _, w := range has[i] {
			worth := math.Log(1 + float64(len(pages))/float64(df[w]))
			if !named[w] {
				worth /= 2
			}
			score += worth
		}
		hits = append(hits, hit{p, score})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if a, b := len(hits[i].p.URL), len(hits[j].p.URL); a != b {
			return a < b // the general page before its details
		}
		return hits[i].p.URL < hits[j].p.URL // lists arrive in any order
	})
	once := map[string]bool{}
	hits = slices.DeleteFunc(hits, func(h hit) bool {
		dup := once[h.p.text()]
		once[h.p.text()] = true
		return dup
	})
	hits = hits[:min(len(hits), siteRankPool)]
	if near := nearness(ctx, query, func(i int) string { return hits[i].p.text() }, len(hits)); near != nil {
		byNear := make([]int, len(hits))
		for i := range byNear {
			byNear[i] = i
		}
		sort.SliceStable(byNear, func(a, b int) bool { return near[byNear[a]] > near[byNear[b]] })
		for i := range hits {
			hits[i].score = 1 / float64(10+i)
		}
		for rank, i := range byNear {
			hits[i].score += 1 / float64(10+rank)
		}
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	}
	var out []sitePage
	for _, h := range hits[:min(n, len(hits))] {
		out = append(out, h.p)
	}
	return out
}

// nearness is each text's similarity to query by the local embedder, or nil
// when there is none or it does not answer in time.
func nearness(ctx context.Context, query string, text func(int) string, n int) []float32 {
	e, _ := ctx.Value(pageRankerKey{}).(Embedder)
	if e == nil || n < 2 {
		return nil
	}
	// Its own clock: the lists may have used the whole budget, and this is local.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), siteRankTimeout)
	defer cancel()
	q, err := e.EmbedQuery(ctx, []string{query})
	if err != nil || len(q) != 1 {
		return nil
	}
	texts := make([]string, n)
	for i := range texts {
		texts[i] = text(i)
	}
	vecs, err := e.Embed(ctx, texts)
	if err != nil || len(vecs) != n {
		return nil
	}
	out := make([]float32, n)
	for i, v := range vecs {
		if len(v) != len(q[0]) {
			return nil
		}
		for j := range v {
			out[i] += v[j] * q[0][j]
		}
	}
	return out
}

// --- remembering -----------------------------------------------------------

// timedCache is a small map whose entries expire.
type timedCache[V any] struct {
	mu sync.Mutex
	m  map[string]timedEntry[V]
}

type timedEntry[V any] struct {
	v     V
	until time.Time
}

func (c *timedCache[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || time.Now().After(e.until) {
		var none V
		return none, false
	}
	return e.v, true
}

func (c *timedCache[V]) put(key string, v V, keep time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= siteCacheMax {
		c.m = map[string]timedEntry[V]{} // full: start over, it is only a cache
	}
	c.m[key] = timedEntry[V]{v, time.Now().Add(keep)}
}

var (
	siteNameCache timedCache[string]
	siteListCache timedCache[siteList]
)
