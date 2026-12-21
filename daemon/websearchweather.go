package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// THE WEATHER, WITH NO KEY (2026-12-19).
//
// "get me today's weather in Tamil Nadu" failed for the owner: the results
// pages are behind a bot check, Wikipedia knows a state's climate and not its
// sky, and the model then guessed at weather sites, which answered 404 and
// 403. No source Mochiii had could say what the weather is.
//
//   - WHERE: Wikipedia, which the search asks anyway, has the coordinates of
//     places. OpenStreetMap's public geocoder is not used: its policy allows
//     one request a second over ALL of an app's users, and asks that an app be
//     switchable off it without an update.
//   - WHAT: MET Norway's Locationforecast (api.met.no), worldwide, for a
//     program that names itself. Its terms, all kept here: at most 4 decimals
//     (2 are sent: a kilometre, and no more of where the user asked about), no
//     repeat before the answer's Expires, and credit under CC BY 4.0, which
//     sourceLine (websources.go) writes under the answer.
//
// A forecast is for a point. For a state or a country that is one spot in it,
// and the text says so: the model is told to ask again with a city.

// metForecastEndpoint is a var so tests can point it at a stand-in.
var metForecastEndpoint = "https://api.met.no/weatherapi/locationforecast/2.0/compact"

// yrForecastBase is the same forecast as a page a person can read.
const yrForecastBase = "https://www.yr.no/en/forecast/daily-table/"

// weatherDays is how many days the text covers, today among them.
const weatherDays = 4

var (
	weatherWords = wordSet("weather forecast forecasts")
	// Weather only beside a word about now: "temperature" alone is also a
	// model's setting, and "rain" a song.
	weatherHints = wordSet("temperature temperatures rain raining rainfall humidity humid snow snowing windy")
	nowWords     = wordSet("today tonight tomorrow now current currently weekend")
	// placeGlue is what a weather question has besides its place.
	placeGlue = wordSet("a an the in at on of for to is it be will what whats how hot cold like and or s " +
		"me get show tell right live this next week weekly day days daily hour hours hourly latest update updates " +
		"report conditions condition chance degrees celsius fahrenheit date time wind sunny cloudy " +
		"monday tuesday wednesday thursday friday saturday sunday " +
		"january february march april may june july august september october november december " +
		"jan feb mar apr jun jul aug sep sept oct nov dec " +
		"accuweather imd bbc com")
)

func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

func lowerWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}

// weatherPlace is the place a weather query asks about: "today weather Tamil
// Nadu India December 19 2026" is "tamil nadu india". ok is false for a query
// that is not about the weather, or names no place.
func weatherPlace(query string) (place []string, ok bool) {
	var weather, hint, now bool
	for _, w := range lowerWords(query) {
		switch {
		case weatherWords[w]:
			weather = true
		case weatherHints[w]:
			hint = true
		case nowWords[w]:
			now = true
		case placeGlue[w] || unicode.IsDigit([]rune(w)[0]): // 19, 19th, 2026
		default:
			place = append(place, w)
		}
	}
	return place, (weather || (hint && now)) && len(place) > 0
}

// searchWeather answers a weather query with a forecast as its text, and any
// other query with nothing.
func searchWeather(ctx context.Context, client *http.Client, query string, _ int) ([]searchResult, error) {
	place, ok := weatherPlace(query)
	if !ok {
		return nil, nil
	}
	name, lat, lon, err := findPlace(ctx, client, place)
	if err != nil || name == "" {
		return nil, err
	}
	at := fmt.Sprintf("%.2f,%.2f", lat, lon)
	fc, err := metForecast(ctx, client, lat, lon)
	if err != nil {
		return nil, err
	}
	text := forecastText(name, at, fc, time.Now())
	if text == "" {
		return nil, nil
	}
	return []searchResult{{
		Title:   "Weather forecast for " + name + " (MET Norway)",
		URL:     yrForecastBase + at,
		Snippet: "current conditions and the next days",
		Text:    text,
	}}, nil
}

// findPlace asks Wikipedia for the place's article and its coordinates. An
// empty name is "no such place".
func findPlace(ctx context.Context, client *http.Client, place []string) (name string, lat, lon float64, err error) {
	var w struct {
		Query struct {
			Pages []placeHit `json:"pages"`
		} `json:"query"`
	}
	params := url.Values{"action": {"query"}, "generator": {"search"}, "gsrsearch": {strings.Join(place, " ")},
		"gsrlimit": {"8"}, "prop": {"coordinates"}, "colimit": {"8"}, "format": {"json"}, "formatversion": {"2"}}
	if err := getJSON(ctx, client, wikipediaSearchEndpoint, params, &w); err != nil {
		return "", 0, 0, err
	}
	best, bestScore := -1, 0
	for i, h := range w.Query.Pages {
		if len(h.Coordinates) == 0 {
			continue
		}
		if s := h.score(place); s > bestScore {
			best, bestScore = i, s
		}
	}
	if best < 0 || lowerWords(w.Query.Pages[best].Title)[0] != place[0] {
		// ANOTHER NAME FOR IT. "Bangalore" is the article Bengaluru, and
		// "trichy tamil nadu" matched only its state, which would have been
		// answered as if it were the city.
		h, err := placeByOtherName(ctx, client, place)
		if err != nil {
			return "", 0, 0, err
		}
		if h != nil {
			return h.Title, h.Coordinates[0].Lat, h.Coordinates[0].Lon, nil
		}
	}
	if best < 0 {
		return "", 0, 0, nil
	}
	h := w.Query.Pages[best]
	return h.Title, h.Coordinates[0].Lat, h.Coordinates[0].Lon, nil
}

// placeByOtherName looks the place up by title, through Wikipedia's redirects:
// all its words, then the first two, then the first. nil when none is a place.
func placeByOtherName(ctx context.Context, client *http.Client, place []string) (*placeHit, error) {
	var names []string
	for _, n := range []int{len(place), 2, 1} {
		if n > len(place) || n > 5 {
			continue
		}
		words := make([]string, n)
		for i, w := range place[:n] {
			r := []rune(w)
			words[i] = string(unicode.ToUpper(r[0])) + string(r[1:])
		}
		names = append(names, strings.Join(words, " "))
	}
	var w struct {
		Query struct {
			Redirects []struct{ From, To string } `json:"redirects"`
			Pages     []placeHit                  `json:"pages"`
		} `json:"query"`
	}
	params := url.Values{"action": {"query"}, "titles": {strings.Join(names, "|")}, "redirects": {"1"},
		"prop": {"coordinates"}, "format": {"json"}, "formatversion": {"2"}}
	if err := getJSON(ctx, client, wikipediaSearchEndpoint, params, &w); err != nil {
		return nil, err
	}
	for _, name := range names {
		for _, r := range w.Query.Redirects {
			if r.From == name {
				name = r.To
				break
			}
		}
		for i, h := range w.Query.Pages {
			if h.Title == name && len(h.Coordinates) > 0 {
				return &w.Query.Pages[i], nil
			}
		}
	}
	return nil, nil
}

type placeHit struct {
	Title       string `json:"title"`
	Index       int    `json:"index"` // the search's rank, from 1
	Coordinates []struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	} `json:"coordinates"`
}

// score ranks an article as the place asked for; 0 is not it. A title with no
// word of its own beats one that has ("Chennai" over "Chennai Central" for
// "chennai tamil nadu"), then one that starts as the question does (the city
// is named before its state), then one that says more of it ("London,
// Ontario" over "London"), then the search's own order.
func (h placeHit) score(place []string) int {
	asked := map[string]bool{}
	for _, w := range place {
		asked[w] = true
	}
	words := lowerWords(h.Title)
	shared, extra := 0, 0
	for _, w := range words {
		if asked[w] {
			shared++
		} else {
			extra++
		}
	}
	if shared == 0 {
		return 0
	}
	s := min(shared, 9)*100 + max(0, 50-h.Index)
	if words[0] == place[0] {
		s += 1000
	}
	if extra == 0 {
		s += 10000
	}
	return s
}

// metSeries is the part of a Locationforecast answer used here.
type metSeries struct {
	Properties struct {
		Timeseries []struct {
			Time time.Time `json:"time"`
			Data struct {
				Instant struct {
					Details struct {
						Temp     float64 `json:"air_temperature"`
						Humidity float64 `json:"relative_humidity"`
						Wind     float64 `json:"wind_speed"` // m/s
					} `json:"details"`
				} `json:"instant"`
				Next1 *metAhead `json:"next_1_hours"`
				Next6 *metAhead `json:"next_6_hours"`
			} `json:"data"`
		} `json:"timeseries"`
	} `json:"properties"`
}

type metAhead struct {
	Summary struct {
		Symbol string `json:"symbol_code"`
	} `json:"summary"`
	Details struct {
		Rain float64 `json:"precipitation_amount"` // mm
	} `json:"details"`
}

// forecastCache keeps each place's forecast until its Expires.
var forecastCache = struct {
	sync.Mutex
	m map[string]cachedForecast
}{m: map[string]cachedForecast{}}

type cachedForecast struct {
	fc      metSeries
	expires time.Time
}

// maxCachedForecasts bounds the cache; past it, it starts again.
const maxCachedForecasts = 64

func metForecast(ctx context.Context, client *http.Client, lat, lon float64) (metSeries, error) {
	params := url.Values{"lat": {strconv.FormatFloat(lat, 'f', 2, 64)}, "lon": {strconv.FormatFloat(lon, 'f', 2, 64)}}
	key := params.Encode()
	forecastCache.Lock()
	have, ok := forecastCache.m[key]
	forecastCache.Unlock()
	if ok && time.Now().Before(have.expires) {
		return have.fc, nil
	}
	var raw json.RawMessage
	header, err := getJSONHeader(ctx, client, metForecastEndpoint, params, &raw)
	if err != nil {
		return metSeries{}, err
	}
	var fc metSeries
	if err := json.Unmarshal(raw, &fc); err != nil {
		return metSeries{}, errors.New("the forecast could not be read")
	}
	if expires, err := http.ParseTime(header.Get("Expires")); err == nil {
		forecastCache.Lock()
		if len(forecastCache.m) >= maxCachedForecasts {
			forecastCache.m = map[string]cachedForecast{}
		}
		forecastCache.m[key] = cachedForecast{fc: fc, expires: expires}
		forecastCache.Unlock()
	}
	return fc, nil
}

// forecastText is the forecast as the model reads it: now, then a line a day.
// Days are this computer's, and the text says which zone that is. "" when the
// answer holds nothing from now on.
func forecastText(name, at string, fc metSeries, now time.Time) string {
	type day struct {
		date     string
		lo, hi   float64
		rain     float64
		sky      map[string]int
		skyOrder []string
	}
	var days []*day
	var b strings.Builder
	for _, e := range fc.Properties.Timeseries {
		if e.Time.Before(now.Add(-time.Hour)) {
			continue
		}
		d := e.Data.Instant.Details
		// Hourly for the first days, then every six hours: each step is
		// counted once, over the hours until the next.
		ahead := e.Data.Next1
		if ahead == nil {
			ahead = e.Data.Next6
		}
		if b.Len() == 0 {
			fmt.Fprintf(&b, "Forecast for %s, at the point %s. For a state or a country this is one place in it: "+
				"search again with a city's name for that city.\n", name, at)
			fmt.Fprintf(&b, "Now (%s): %.0f°C", e.Time.In(now.Location()).Format("Mon 2 Jan 15:04 MST"), d.Temp)
			if ahead != nil {
				fmt.Fprintf(&b, ", %s", skyWords(ahead.Summary.Symbol))
			}
			fmt.Fprintf(&b, ", humidity %.0f%%, wind %.0f km/h\n", d.Humidity, d.Wind*3.6)
		}
		date := e.Time.In(now.Location()).Format("Mon 2 Jan")
		if len(days) == 0 || days[len(days)-1].date != date {
			if len(days) == weatherDays {
				break
			}
			days = append(days, &day{date: date, lo: d.Temp, hi: d.Temp, sky: map[string]int{}})
		}
		t := days[len(days)-1]
		t.lo, t.hi = math.Min(t.lo, d.Temp), math.Max(t.hi, d.Temp)
		if ahead != nil {
			t.rain += ahead.Details.Rain
			if sky := skyWords(ahead.Summary.Symbol); sky != "" {
				if t.sky[sky] == 0 {
					t.skyOrder = append(t.skyOrder, sky)
				}
				t.sky[sky]++
			}
		}
	}
	if b.Len() == 0 {
		return ""
	}
	today := now.Format("Mon 2 Jan")
	for _, d := range days {
		label := d.date
		if d.date == today {
			label += " (the rest of today)"
		}
		sky := ""
		for _, s := range d.skyOrder { // the commonest; the first of equals
			if sky == "" || d.sky[s] > d.sky[sky] {
				sky = s
			}
		}
		fmt.Fprintf(&b, "%s: %.0f to %.0f°C, rain %.1f mm", label, d.lo, d.hi, d.rain)
		if sky != "" {
			b.WriteString(", mostly " + sky)
		}
		b.WriteString("\n")
	}
	b.WriteString("Data: MET Norway, CC BY 4.0, summarised by Mochiii.")
	return b.String()
}

// skyWords is MET Norway's symbol code in words: "partlycloudy_day" is "partly
// cloudy", "heavyrainshowersandthunder_night" "heavy rain showers and thunder".
func skyWords(code string) string {
	code, _, _ = strings.Cut(code, "_")
	if code == "" || strings.Trim(code, "abcdefghijklmnopqrstuvwxyz") != "" {
		return "" // not a code; nothing the service sent is passed on as prose
	}
	code = strings.Replace(code, "lightss", "lights", 1) // the service's own spelling of two codes
	return normaliseSpace(strings.NewReplacer("clearsky", "clear sky", "partly", "partly ",
		"light", "light ", "heavy", "heavy ", "showers", " showers", "and", " and ").Replace(code))
}
