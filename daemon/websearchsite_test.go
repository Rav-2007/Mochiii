package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// siteStandIn is a company's site with the lists Razorpay publishes, and
// Wikidata naming it as the official one. Paths asked for are recorded.
type siteStandIn struct {
	host  string
	files map[string]string
	mu    sync.Mutex
	asked []string
	busy  bool // answers 429
	// wikiHit is what Wikipedia's search answers, when set.
	wikiHit string
}

func (s *siteStandIn) paths() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.asked, " ")
}

func newSiteStandIn(t *testing.T) (*siteStandIn, *http.Client) {
	t.Helper()
	newKeylessStandIn(t) // the other sources, all empty
	s := &siteStandIn{files: map[string]string{
		"/llms.txt": "# Razorpay\n- [Docs](/docs/llms.txt): the docs\n- [Pricing](/pricing/): Fees.\n" +
			"- [Elsewhere](https://evil.example/kyc-documents-proprietorship): KYC documents required for a proprietorship\n",
		"/docs/llms.txt": "- [India / Payments (763 pages)](/docs/_llms/india/payments.txt): Sign Up, Dashboard.\n",
		"/docs/_llms/india/payments.txt": "- [GST Details](/docs/gst-details.md): Steps to view your GST details.\n" +
			"- [KYC Documents for Business Types](/docs/payments/business-types-kyc-documents.md): List of required KYC Documents to register.\n" +
			"- [Settlements](/docs/settlements.md): When money arrives.\n",
		"/robots.txt":       "User-agent: *\nSitemap: /sitemap.xml\n",
		"/sitemap.xml":      `<sitemapindex><sitemap><loc>/docs/sitemap.xml</loc></sitemap></sitemapindex>`,
		"/docs/sitemap.xml": `<urlset><url><loc>/docs/payments/business-types-kyc-documents</loc></url><url><loc>/docs/payments/account-activation-support</loc></url></urlset>`,
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != webUserAgent {
			t.Errorf("%s was asked as %q, want Mochiii's own name", r.URL.Path, r.UserAgent())
		}
		if r.URL.Path == "/w/api.php" {
			_, _ = w.Write([]byte(s.wikiHit))
			return
		}
		if r.URL.Path == "/wikidata" {
			s.wikidata(w, r.URL.Query())
			return
		}
		s.mu.Lock()
		s.asked = append(s.asked, r.URL.Path)
		body, ok := s.files[r.URL.Path]
		busy := s.busy
		s.mu.Unlock()
		if busy {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	s.host = strings.TrimPrefix(srv.URL, "http://")
	siteScheme, wikidataEndpoint, wikipediaSearchEndpoint = "http", srv.URL+"/wikidata", srv.URL+"/w/api.php" // the endpoints are put back by newKeylessStandIn
	t.Cleanup(func() { siteScheme = "https" })
	return s, unguardedTestClient(srv)
}

// wikidata knows Razorpay: first as a package whose "site" is a page of
// another one, then as the company.
func (s *siteStandIn) wikidata(w io.Writer, q url.Values) {
	claim := func(v string) string {
		return `{"claims":{"P856":[{"rank":"normal","mainsnak":{"datavalue":{"value":"` + v + `"}}}]}}`
	}
	answer := `{"search":[]}`
	switch {
	case q.Get("entity") == "Q9": // another company whose name starts the same
		answer = claim("https://razorpay-software.example/")
	case q.Get("entity") == "Q1":
		answer = claim("https://pypi.example/project/razorpay/")
	case q.Get("entity") == "Q2":
		answer = claim("http://" + s.host + "/")
	case strings.EqualFold(q.Get("search"), "razorpay"):
		answer = `{"search":[{"id":"Q9","match":{"text":"Razorpay Software"}},{"id":"Q1","match":{"text":"razorpay"}},{"id":"Q2","match":{"text":"Razorpay"}}]}`
	}
	_, _ = io.WriteString(w, answer)
}

const razorpayQuestion = "Razorpay sole proprietorship without GST certificate documents required"

// THE DEFECT (owner's screen, 2026-12-19): a question about one company's
// rules found nothing, and the model guessed addresses that do not exist.
//
// Neuter check: drop "official site" from searchKeyless's sources.
func TestAQuestionAboutACompanyFindsThePageOnItsOwnSite(t *testing.T) {
	s, client := newSiteStandIn(t)
	s.wikiHit = `{"query":{"search":[{"title":"GST certificate","snippet":"x"}]}}`
	results, _, notes, err := searchWeb(context.Background(), client, MCPWebConfig{}, razorpayQuestion, 6)
	if err != nil {
		t.Fatalf("searchWeb: %v (notes %v)", err, notes)
	}
	top := results[0]
	if top.URL != "http://"+s.host+"/docs/payments/business-types-kyc-documents.md" || !top.Official {
		t.Errorf("first result %+v, want the site's page on KYC documents, marked official", top)
	}
	if !strings.Contains(top.Snippet, "required KYC Documents") {
		t.Errorf("snippet %q, want the site's own line about the page", top.Snippet)
	}
	seen := map[string]bool{}
	if last := results[len(results)-1]; !strings.HasSuffix(last.Title, "(Wikipedia)") {
		t.Errorf("the last result is %+v, want the encyclopedia's after the site's", last)
	}
	for _, r := range results[:len(results)-1] {
		if !strings.HasPrefix(r.URL, "http://"+s.host+"/") {
			t.Errorf("%s is not on the official site", r.URL)
		}
		if key := strings.TrimSuffix(r.URL, ".md"); seen[key] {
			t.Errorf("%s is listed twice", key)
		} else {
			seen[key] = true
		}
	}
	// A second question reads nothing again.
	before := s.paths()
	if _, _, _, err := searchWeb(context.Background(), client, MCPWebConfig{}, "Razorpay settlements money", 6); err != nil {
		t.Fatal(err)
	}
	if after := s.paths(); after != before {
		t.Errorf("the lists were read again: %s", strings.TrimPrefix(after, before))
	}
}

func TestTheOfficialSiteIsNotReadWhenItShouldNotBe(t *testing.T) {
	s, client := newSiteStandIn(t)
	for name, c := range map[string]struct {
		cfg   MCPWebConfig
		query string
	}{
		"allow_hosts leaves it out": {MCPWebConfig{AllowHosts: []string{"go.dev"}}, razorpayQuestion},
		"only the name":             {MCPWebConfig{}, "Razorpay"},
		"a weather question":        {MCPWebConfig{}, "Razorpay weather today"},
		"no such name":              {MCPWebConfig{}, "Nosuchthing documents required"},
	} {
		got, err := searchOfficialSite(context.Background(), client, c.cfg, c.query, 6)
		if err != nil || len(got) != 0 || s.paths() != "" {
			t.Errorf("%s: %d results, err %v, asked for %q; want nothing at all", name, len(got), err, s.paths())
		}
	}
}

// One shared word may be chance: the page is offered, not put first.
func TestAWeakMatchOnTheOfficialSiteDoesNotGoFirst(t *testing.T) {
	_, client := newSiteStandIn(t)
	got, err := searchOfficialSite(context.Background(), client, MCPWebConfig{}, "Razorpay cricket sponsorship money", 6)
	if err != nil || len(got) == 0 {
		t.Fatalf("%d results, err %v", len(got), err)
	}
	if got[0].Official {
		t.Errorf("%+v shares one word of three and is marked official", got[0])
	}
}

// A 404 names the pages the site does have.
func TestAMissingPageNamesTheNearestOnes(t *testing.T) {
	s, client := newSiteStandIn(t)
	missing := "http://" + s.host + "/docs/payments/activation/activation-checklist"
	_, err := fetchURL(context.Background(), client, missing, 0)
	if !errors.Is(err, errPageMissing) || !strings.HasSuffix(err.Error(), "returned HTTP 404") {
		t.Fatalf("a 404 is %v, want errPageMissing with its status", err)
	}
	got := nearestPages(context.Background(), client, missing)
	lines := strings.Split(got, "\n")
	if len(lines) < 2 || !strings.Contains(lines[1], "/docs/payments/account-activation-support") {
		t.Errorf("nearest pages:\n%s\nwant the activation page first", got)
	}
	if strings.Contains(got, "evil.example") {
		t.Errorf("an address off the site was offered:\n%s", got)
	}
	if got := nearestPages(context.Background(), client, "http://"+s.host+"/zzz"); got != "" {
		t.Errorf("nothing is near /zzz, got %q", got)
	}
}

func TestSiteNames(t *testing.T) {
	for q, want := range map[string][]string{
		"Razorpay account requirements sole proprietorship GST certificate": {"Razorpay", "GST"},
		"How does Tamil Nadu Generation bill":                               {"Tamil Nadu Generation", "Tamil Nadu", "Tamil"},
		"razorpay kyc documents needed":                                     {"razorpay kyc documents", "razorpay kyc", "razorpay"},
		"what is the latest":                                                nil,
	} {
		if got := siteNames(q); !reflect.DeepEqual(got, want) {
			t.Errorf("siteNames(%q) = %q, want %q", q, got, want)
		}
	}
	host, _, err := officialSite(context.Background(), nil, "docs.stripe.com webhooks retry")
	if err != nil || host != "docs.stripe.com" {
		t.Errorf("a site named by its address: %q, %v", host, err)
	}
}

func TestParseSiteList(t *testing.T) {
	at, _ := url.Parse("https://x.com/llms.txt")
	for name, c := range map[string]struct {
		body                 string
		pages, indexes, maps int
	}{
		"a home page instead of a list": {"<!DOCTYPE html><html><body>\n- [a](/a): b\n</body></html>", 0, 0, 0},
		"a sitemap":                     {"<urlset><url><loc>https://x.com/a?b=1&amp;c=2</loc></url><url><loc>https://y.com/</loc></url></urlset>", 1, 0, 0},
		"a sitemap of sitemaps":         {"<sitemapindex><sitemap><loc>https://x.com/s1.xml</loc></sitemap></sitemapindex>", 0, 0, 1},
		"a sitemap cut short":           {"<urlset><url><loc>https://x.com/a</loc></url><url><loc>https://x.c", 1, 0, 0},
		"robots.txt":                    {"User-agent: *\nDisallow: /x\nsitemap: https://x.com/s.xml", 0, 0, 1},
		"llms.txt":                      {"# X\n- [A](/a)\n* [B](https://docs.x.com/b): bee\n- [More](/_llms/more.txt): m\n- [J](javascript:alert)\n", 2, 1, 0},
	} {
		l := parseSiteList(c.body, at, "x.com")
		if len(l.pages) != c.pages || len(l.indexes) != c.indexes || len(l.maps) != c.maps {
			t.Errorf("%s: %+v, want %d pages, %d indexes, %d sitemaps", name, l, c.pages, c.indexes, c.maps)
		}
	}
	if onSite("https://notx.com/a", "x.com") {
		t.Error("notx.com passed for a name under x.com")
	}
}

// A site that is busy for a moment is not a site without lists for an hour.
func TestAPassingFailureIsNotRemembered(t *testing.T) {
	s, client := newSiteStandIn(t)
	s.busy = true
	if got := pagesOfSite(context.Background(), client, s.host, nil); len(got) != 0 {
		t.Fatalf("a busy site gave %d pages", len(got))
	}
	s.mu.Lock()
	s.busy = false
	s.mu.Unlock()
	if got := pagesOfSite(context.Background(), client, s.host, nil); len(got) == 0 {
		t.Error("the refusal was remembered: no pages once the site answers again")
	}
}

func TestASitemapPackedWithGzipIsRead(t *testing.T) {
	s, client := newSiteStandIn(t)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte("<urlset><url><loc>/packed-page</loc></url></urlset>"))
	_ = z.Close()
	s.files = map[string]string{"/sitemap.xml": b.String()}
	got := pagesOfSite(context.Background(), client, s.host, nil)
	if len(got) != 1 || got[0].Title != "packed page" {
		t.Errorf("pages %+v, want the one in the packed sitemap", got)
	}
}

// nearEmbedder puts every text that holds its word next to the query.
type nearEmbedder struct {
	fakeEmbedder
	word string
}

func (e nearEmbedder) EmbedQuery(context.Context, []string) ([][]float32, error) {
	return [][]float32{{1, 0}}, nil
}

func (e nearEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{0, 1}
		if strings.Contains(t, e.word) {
			out[i] = []float32{1, 0}
		}
	}
	return out, nil
}

// The embedder's order and the words' order both count.
func TestTheLocalEmbedderHelpsToOrderPages(t *testing.T) {
	pages := []sitePage{{"u/1", "account gst", ""}, {"u/22", "account list", ""}, {"u/333", "account kyc papers", ""}}
	words := stems("account gst")
	if got := rankSitePages(context.Background(), pages, words, "q", 2); got[1].Title != "account list" {
		t.Errorf("by words alone the second is %q", got[1].Title)
	}
	ctx := withPageRanker(context.Background(), &nearEmbedder{word: "kyc"})
	got := rankSitePages(ctx, pages, words, "q", 3)
	if got[2].Title != "account list" {
		t.Errorf("with the embedder the last is %q, want the page neither order likes", got[2].Title)
	}
}

// A page named for the question comes before one that only mentions it, and a
// page listed once for each country is offered once.
func TestAPageNamedForTheQuestionComesFirstAndOnce(t *testing.T) {
	pages := []sitePage{
		{"https://x.com/a", "Billing", "How refunds and other things work."},
		{"https://x.com/sg/docs/refunds", "Issue Refunds", "Give money back."},
		{"https://x.com/docs/refunds", "Issue Refunds", "Give money back."},
	}
	got := rankSitePages(context.Background(), pages, stems("refunds"), "refunds", 5)
	if len(got) != 2 || got[0].URL != "https://x.com/docs/refunds" || got[1].Title != "Billing" {
		t.Errorf("got %+v, want the refunds page once, by its shorter address, then Billing", got)
	}
}

func TestTwoPagesOfTheOfficialSiteAreOpened(t *testing.T) {
	r := func(u string, official bool) searchResult { return searchResult{URL: u, Official: official} }
	got := chooseDiverseResults(MCPWebConfig{}, []searchResult{r("https://a.com/1", true), r("https://a.com/2", true),
		r("https://a.com/3", true), r("https://b.org/1", false), r("https://c.org/1", false)}, 3)
	var urls []string
	for _, g := range got {
		urls = append(urls, g.URL)
	}
	if want := []string{"https://a.com/1", "https://a.com/2", "https://b.org/1"}; !reflect.DeepEqual(urls, want) {
		t.Errorf("opened %v, want %v", urls, want)
	}
}

// MOCHIII_LIVE_WEB=1 go test -run TestLiveOfficialSite ./daemon/
func TestLiveOfficialSite(t *testing.T) {
	liveOrSkip(t)
	for q, want := range map[string]string{
		"Razorpay account requirements sole proprietorship GST certificate": "proprietorship",
		"Stripe webhook signature verification":                             "webhook",
		"Zerodha account opening documents required for NRI":                "nri",
	} {
		t.Run(q, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			got, err := searchOfficialSite(context.Background(), webClient(15*time.Second), MCPWebConfig{}, q, 6)
			found := false
			for _, r := range got {
				t.Logf("%v %s | %s", r.Official, r.URL, r.Title)
				found = found || strings.Contains(strings.ToLower(r.URL), want)
			}
			t.Logf("%v", time.Since(start).Round(time.Millisecond))
			if err != nil || !found {
				t.Errorf("no result holds %q (err %v)", want, err)
			}
		})
	}
	t.Run("the 404", func(t *testing.T) {
		t.Parallel()
		s := &Server{cfg: &Config{}, logger: log.New(io.Discard, "", 0)}
		raw, _ := json.Marshal(map[string]string{"url": "https://razorpay.com/docs/payments/activation/activation-checklist/"})
		res, _ := s.builtinWebFetch(context.Background(), raw)
		t.Log(res.Content)
		if !res.IsError || !strings.Contains(res.Content, "\n- https://razorpay.com/") {
			t.Error("the missing page names no other")
		}
	})
}
