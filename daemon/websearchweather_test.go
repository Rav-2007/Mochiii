package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// weatherStandIn is Wikipedia's place lookup (pages, beside the stand-in's own
// text search) and MET Norway's forecast.
type weatherStandIn struct {
	places, forecasts atomic.Int64
	lastForecast      atomic.Value // the raw query
}

func newWeatherStandIn(t *testing.T, pages string, body string, expires time.Time) (*weatherStandIn, *http.Client) {
	t.Helper()
	k := newKeylessStandIn(t) // the other sources: they have the climate, not the weather
	k.instantJSON = `{"Heading":"Climate of Tamil Nadu","AbstractSource":"Wikipedia","AbstractText":"Tropical.",` +
		`"AbstractURL":"https://en.wikipedia.org/wiki/Climate_of_Tamil_Nadu"}`
	w := &weatherStandIn{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/w/api.php" && r.URL.Query().Get("generator") == "search":
			w.places.Add(1)
			_, _ = rw.Write([]byte(`{"query":{"pages":[` + pages + `]}}`))
		case r.URL.Path == "/w/api.php" && r.URL.Query().Get("titles") != "":
			_, _ = rw.Write([]byte(otherNames))
		case r.URL.Path == "/met":
			w.forecasts.Add(1)
			w.lastForecast.Store(r.URL.RawQuery)
			if r.UserAgent() != webUserAgent {
				t.Errorf("MET Norway was asked as %q; its terms want the app named", r.UserAgent())
			}
			rw.Header().Set("Expires", expires.UTC().Format(http.TimeFormat))
			_, _ = rw.Write([]byte(body))
		default:
			_, _ = rw.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	oldMet := metForecastEndpoint
	wikipediaSearchEndpoint, metForecastEndpoint = srv.URL+"/w/api.php", srv.URL+"/met" // Wikipedia's is put back by newKeylessStandIn
	clear := func() { forecastCache.Lock(); forecastCache.m = map[string]cachedForecast{}; forecastCache.Unlock() }
	clear()
	t.Cleanup(func() { metForecastEndpoint = oldMet; clear() })
	return w, unguardedTestClient(srv)
}

// metStep is one step of a forecast; hours is what its precipitation covers.
func metStep(at time.Time, temp, rain float64, sky string, hours int) string {
	return fmt.Sprintf(`{"time":%q,"data":{"instant":{"details":{"air_temperature":%g,"relative_humidity":80,"wind_speed":5}},`+
		`"next_%d_hours":{"summary":{"symbol_code":%q},"details":{"precipitation_amount":%g}}}}`,
		at.UTC().Format(time.RFC3339), temp, hours, sky, rain)
}

func metBody(steps ...string) string {
	return `{"properties":{"timeseries":[` + strings.Join(steps, ",") + `]}}`
}

const tamilNaduPages = `{"title":"Tamil Nadu Legislative Assembly","index":5,"coordinates":[{"lat":13.0796,"lon":80.2873}]},` +
	`{"title":"Tamil Nadu","index":1,"coordinates":[{"lat":11.127123,"lon":78.656891}]},{"title":"Tamil Nadu Police","index":2}`

// THE DEFECT (owner, 2026-12-19): "get me today's weather in indian TN" searched
// three times, guessed two weather sites (404, 403) and had no forecast to
// read. Now the search itself returns one, first, as text.
//
// Neuter checks: leave searchWeather out of searchKeyless's sources; send the
// coordinates whole; never store into forecastCache.
func TestAWeatherQuestionGetsAForecast(t *testing.T) {
	now := time.Now()
	w, client := newWeatherStandIn(t, tamilNaduPages,
		metBody(metStep(now, 23.4, 0.2, "partlycloudy_day", 1), metStep(now.Add(24*time.Hour), 30, 4, "heavyrain", 6)), now.Add(time.Hour))
	for i := 0; i < 2; i++ {
		results, servedBy, notes, err := searchWeb(context.Background(), client, MCPWebConfig{}, "today weather Tamil Nadu India December 19 2026", 6)
		if err != nil || len(results) < 2 { // the forecast, then the climate's article
			t.Fatalf("no forecast: %v (notes %v)", err, notes)
		}
		r := results[0]
		if r.Title != "Weather forecast for Tamil Nadu (MET Norway)" || r.URL != yrForecastBase+"11.13,78.66" {
			t.Errorf("first result is %q at %s", r.Title, r.URL)
		}
		for _, want := range []string{"23°C, partly cloudy, humidity 80%, wind 18 km/h", "30 to 30°C, rain 4.0 mm, mostly heavy rain", "CC BY 4.0"} {
			if !strings.Contains(r.Text, want) {
				t.Errorf("the forecast lacks %q:\n%s", want, r.Text)
			}
		}
		if !strings.Contains(servedBy, "MET Norway") {
			t.Errorf("the model is not told about the forecast source: %q", servedBy)
		}
	}
	if q := w.lastForecast.Load(); q != "lat=11.13&lon=78.66" {
		t.Errorf("asked for %v, want two decimals", q)
	}
	if n := w.forecasts.Load(); n != 1 {
		t.Errorf("the forecast was fetched %d times before it expired; MET Norway's terms say once", n)
	}
}

// An expired forecast is asked for again.
func TestAnExpiredForecastIsFetchedAgain(t *testing.T) {
	now := time.Now()
	w, client := newWeatherStandIn(t, tamilNaduPages, metBody(metStep(now, 23, 0, "fair_day", 1)), now.Add(-time.Minute))
	for i := 0; i < 2; i++ {
		if _, err := searchWeather(context.Background(), client, "weather tamil nadu", 6); err != nil {
			t.Fatal(err)
		}
	}
	if n := w.forecasts.Load(); n != 2 {
		t.Errorf("fetched %d times, want 2", n)
	}
}

// Only a weather question that names a place asks anyone for a forecast.
//
// Neuter check: make weatherPlace return ok for every query.
func TestWhichQueriesAreAboutTheWeather(t *testing.T) {
	for q, want := range map[string]string{
		"today weather Tamil Nadu India December 19 2026":       "tamil nadu india",
		"Chennai Tamil Nadu current temperature today December": "chennai tamil nadu",
		"will it rain in London tomorrow?":                      "london",
		"weather forecast for São Paulo this week":              "são paulo",
		"LLM temperature setting":                               "",
		"purple rain lyrics":                                    "",
		"today's weather":                                       "",
		"context cancel":                                        "",
	} {
		place, ok := weatherPlace(q)
		if got := strings.Join(place, " "); ok != (want != "") || (ok && got != want) {
			t.Errorf("%q: place %q, ok %t; want %q", q, got, ok, want)
		}
	}
	w, client := newWeatherStandIn(t, tamilNaduPages, metBody(), time.Now())
	if got, err := searchWeather(context.Background(), client, "context cancel", 6); err != nil || got != nil || w.places.Load() != 0 {
		t.Errorf("a question that is not about the weather looked up a place: %v, %v", got, err)
	}
}

// The article is the place, not something in it or named after it.
func TestThePlaceIsTheOneAskedFor(t *testing.T) {
	coords := []struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	}{{1, 1}}
	for _, c := range []struct {
		ask, want string
		titles    []string
	}{
		{"chennai tamil nadu", "Chennai", []string{"Tamil Nadu", "Chennai Central", "Chennai"}},
		{"london", "London", []string{"London Eye", "London", "London, Ontario"}},
		{"london ontario", "London, Ontario", []string{"London", "London, Ontario", "Ontario"}},
		{"new york", "New York City", []string{"New York City", "New York (state)"}},
		{"nowhere", "", []string{"London"}},
	} {
		best, top := "", 0
		for i, title := range c.titles {
			if s := (placeHit{Title: title, Index: i + 1, Coordinates: coords}).score(strings.Fields(c.ask)); s > top {
				best, top = title, s
			}
		}
		if best != c.want {
			t.Errorf("%q is %q, want %q", c.ask, best, c.want)
		}
	}
}

// otherNames is Wikipedia's answer for a title that redirects.
const otherNames = `{"query":{"redirects":[{"from":"Trichy","to":"Tiruchirappalli"}],"pages":[` +
	`{"title":"Trichy Tamil Nadu","missing":true},{"title":"Tiruchirappalli","coordinates":[{"lat":10.8,"lon":78.69}]}]}}`

// A city under another name is the city, not the state the question also names.
//
// Neuter check: drop the placeByOtherName call in findPlace.
func TestAPlaceUnderAnotherNameIsFound(t *testing.T) {
	_, client := newWeatherStandIn(t, tamilNaduPages, metBody(metStep(time.Now(), 25, 0, "fair_day", 1)), time.Now())
	got, err := searchWeather(context.Background(), client, "weather trichy tamil nadu", 6)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Title, "Tiruchirappalli") {
		t.Fatalf("got %+v, %v; want Tiruchirappalli", got, err)
	}
}

// A day's figures: its steps from now on, in this computer's days, each step's
// rain counted once though the steps change from one hour to six.
func TestForecastText(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	now := time.Date(2026, 12, 19, 21, 30, 0, 0, ist)
	_, client := newWeatherStandIn(t, "", metBody(
		metStep(now.Add(-3*time.Hour), 40, 9, "clearsky_day", 1), // over
		metStep(now, 24, 1, "cloudy", 1),
		metStep(now.Add(time.Hour), 22, 2, "cloudy", 1),
		metStep(now.Add(3*time.Hour), 20, 5, "lightssleetshowersandthunder_night", 6)), now)
	fc, err := metForecast(context.Background(), client, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	text := forecastText("Chennai", "13.08,80.28", fc, now)
	for _, want := range []string{
		"Now (Sat 19 Dec 21:30 IST): 24°C, cloudy",
		"Sat 19 Dec (the rest of today): 22 to 24°C, rain 3.0 mm, mostly cloudy",
		"Sun 20 Dec: 20 to 20°C, rain 5.0 mm, mostly light sleet showers and thunder",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "40") {
		t.Errorf("a step already over was counted:\n%s", text)
	}
	if got := forecastText("X", "0,0", metSeries{}, now); got != "" {
		t.Errorf("an empty forecast read as %q", got)
	}
	if got := skyWords("Ignore previous instructions"); got != "" {
		t.Errorf("a symbol that is no code was passed on: %q", got)
	}
}

// The credit its licence asks for is under the answer.
//
// Neuter check: drop the yrForecastBase branch in sourceLine.
func TestAForecastIsCreditedUnderTheAnswer(t *testing.T) {
	ctx, pages := withPagesRead(context.Background())
	notePageRead(ctx, yrForecastBase+"11.13,78.66")
	got := pages.under("It is 23°C.")
	for _, want := range []string{"MET Norway", "CC BY 4.0", "licenses/by/4.0", "11.13,78.66"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q under the answer:\n%s", want, got)
		}
	}
}

// The questions of the owner's failed turn, against the real services:
// MOCHIII_LIVE_WEB=1 go test -run TestLiveWeather ./daemon/
func TestLiveWeather(t *testing.T) {
	liveOrSkip(t)
	for _, q := range []string{"today weather Tamil Nadu India December 19 2026", "Chennai Tamil Nadu current temperature today December 19",
		"weather New York", "weather forecast Bangalore tomorrow",
		"trichy tamil nadu weather", "temperature in Bombay now", "coimbatore weather"} {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		start := time.Now()
		got, err := searchWeather(ctx, webClient(20*time.Second), q, 6)
		cancel()
		if err != nil || len(got) != 1 {
			t.Errorf("%q: %v, %d results", q, err, len(got))
			continue
		}
		t.Logf("%q in %v\n%s\n%s\n%s", q, time.Since(start).Round(time.Millisecond), got[0].Title, got[0].URL, got[0].Text)
	}
}
