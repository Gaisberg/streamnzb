package stremio

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/services/subtitles"
)

const subtitleKey = "KEY-sEcReT-123456"

// subtitleProvider stands in for a subtitle add-on: it records every request
// and answers one subtitle for any title, marking it cacheable (which nothing
// may rely on). While stall is set, requests wait for it to be closed.
type subtitleProvider struct {
	mu    sync.Mutex
	reqs  []*http.Request
	fail  bool
	stall chan struct{}
}

func (p *subtitleProvider) handler(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.reqs = append(p.reqs, r)
	fail, stall := p.fail, p.stall
	p.mu.Unlock()
	if stall != nil {
		select {
		case <-stall:
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Cache-Control", "max-age=300")
	switch {
	case strings.HasSuffix(r.URL.Path, "/manifest.json"):
		_, _ = w.Write([]byte(`{"resources":["subtitles"],"types":["movie","series","anime"]}`))
	case fail:
		http.Error(w, "down", http.StatusInternalServerError)
	default:
		_, _ = w.Write([]byte(`{"subtitles":[{"id":"7","url":"https://cdn.example.org/7.srt","lang":"pob","SubEncoding":"UTF-8"}]}`))
	}
}

func (p *subtitleProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reqs)
}

func (p *subtitleProvider) resourceRequests() []*http.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*http.Request
	for _, r := range p.reqs {
		if strings.Contains(r.URL.Path, "/subtitles/") {
			out = append(out, r)
		}
	}
	return out
}

// upstream records every call the metadata stubs receive, as "source path".
type upstream struct {
	mu       sync.Mutex
	seen     []string
	tmdbDown bool          // every TMDB request fails
	tmdbHold chan struct{} // TMDB find waits for this to close
}

func (u *upstream) note(source, path string) {
	u.mu.Lock()
	u.seen = append(u.seen, source+" "+path)
	u.mu.Unlock()
}

// count is the number of calls whose "source path" starts with prefix.
func (u *upstream) count(prefix string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, s := range u.seen {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func (u *upstream) all() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.seen...)
}

func (u *upstream) setTMDBDown(v bool) {
	u.mu.Lock()
	u.tmdbDown = v
	u.mu.Unlock()
}

func tmdbMovie(id int, cert string) string {
	return fmt.Sprintf(`{"id":%d,"results":[{"iso_3166_1":"US","release_dates":[{"certification":%q}]}]}`, id, cert)
}

func tmdbTV(id int, rating string) string {
	return fmt.Sprintf(`{"id":%d,"results":[{"iso_3166_1":"US","rating":%q}]}`, id, rating)
}

// cinemetaMeta is a Cinemeta meta object for the title it was asked for. typ is
// what it claims to be ("" claims nothing); id "" leaves the IMDb id out.
func cinemetaMeta(id, typ string) string {
	fields := `"name":"Title"`
	if id != "" {
		fields += `,"imdb_id":"` + id + `"`
	}
	if typ != "" {
		fields += `,"type":"` + typ + `"`
	}
	return `{"meta":{` + fields + `}}`
}

// subtitleServer wires a Server with one configured provider and these profiles,
// all but Default capped at 13 (PG-13):
//
//	Default            uncapped
//	Kids               TMDB for movies and series, Kitsu for anime; unrated denied
//	KidsUnrated        the same, unrated allowed
//	KidsTVDB           series from TVDB
//	KidsTVDBFirst      series from TVDB, then TMDB
//	KidsTMDBFirst      series from TMDB, then TVDB
//	KidsCinemetaStrict movies and series from Cinemeta, unrated denied
//	KidsCinemeta       the same, unrated allowed
//	KidsFallback       movies from TMDB, then Cinemeta
//	KidsCinemetaFirst  movies from Cinemeta, then TMDB, unrated denied
//	KidsAnimeTVDB      anime from TVDB (through the anime-lists mapping)
//
// TMDB knows: movies 603 PG-13, 604 R, 605 unrated, 606/607/608 answering with
// an empty body, null and another movie's id; TV 700 TV-PG, 701 and 1396 TV-MA,
// 709 answering with an empty body, and a harmless TV 603 and movie 700 (the traps
// for an id read as the wrong kind of title). IMDb tt…603/604/605/606/607/608/800
// are movies, tt…700/701/709 are TV. TVDB 7001 is TV-PG (TMDB: 1396, TV-MA); TVDB
// 8001 answers as 7001, and TMDB maps that id to a movie; TVDB 355480 is TV-PG and
// is Kitsu 49016. Kitsu 1 is G, 2 is R, 3 does not exist, 4 is unrated, 5 stalls.
// IMDb tt…720 and tt…721 are TV that TVDB's own IMDb mapping does not know: TMDB
// finds them as TV 720 (TV-PG) and 721 (TV-MA), and names TVDB 7201 (TV-MA) and
// 7211 (TV-PG) as their series, so TVDB and TMDB disagree about both.
// TVDB 7301 is TMDB TV 730, whose IMDb id tt…730 Cinemeta has as a series; TVDB
// 7302 is TMDB TV 731, whose IMDb id tt…731 Cinemeta does not have.
// Cinemeta has tt…603, tt…610, tt…614, tt…700 and tt…730 as themselves, and these traps:
// tt…611 names no IMDb id, tt…612 another one, tt…613 claims to be a series
// when asked as a movie, tt…615 a movie when asked as a series.
func subtitleServer(t *testing.T) (*Server, *subtitleProvider, *upstream) {
	t.Helper()
	up := &upstream{}
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		up.note("tmdb", path)
		up.mu.Lock()
		down, hold := up.tmdbDown, up.tmdbHold
		up.mu.Unlock()
		if down {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		write := func(s string) { _, _ = w.Write([]byte(s)) }
		switch {
		case strings.HasPrefix(path, "/find/"):
			if hold != nil {
				<-hold
			}
			switch r.URL.Query().Get("external_source") + ":" + strings.TrimPrefix(path, "/find/") {
			case "imdb_id:tt0000603", "imdb_id:tt0000800":
				write(`{"movie_results":[{"id":603}]}`)
			case "imdb_id:tt0000604":
				write(`{"movie_results":[{"id":604}]}`)
			case "imdb_id:tt0000605":
				write(`{"movie_results":[{"id":605}]}`)
			case "imdb_id:tt0000606":
				write(`{"movie_results":[{"id":606}]}`)
			case "imdb_id:tt0000607":
				write(`{"movie_results":[{"id":607}]}`)
			case "imdb_id:tt0000608":
				write(`{"movie_results":[{"id":608}]}`)
			case "imdb_id:tt0000700":
				write(`{"tv_results":[{"id":700}]}`)
			case "imdb_id:tt0000701":
				write(`{"tv_results":[{"id":701}]}`)
			case "imdb_id:tt0000720":
				write(`{"tv_results":[{"id":720}]}`)
			case "imdb_id:tt0000721":
				write(`{"tv_results":[{"id":721}]}`)
			case "imdb_id:tt0000709":
				write(`{"tv_results":[{"id":709}]}`)
			case "tvdb_id:7001":
				write(`{"tv_results":[{"id":1396}]}`)
			case "tvdb_id:8001":
				write(`{"movie_results":[{"id":604}]}`)
			case "tvdb_id:7301":
				write(`{"tv_results":[{"id":730}]}`)
			case "tvdb_id:7302":
				write(`{"tv_results":[{"id":731}]}`)
			case "imdb_id:tt0000500":
				http.Error(w, "unavailable", http.StatusInternalServerError)
			default:
				write(`{}`)
			}
		case path == "/movie/603/release_dates":
			write(tmdbMovie(603, "PG-13"))
		case path == "/movie/604/release_dates":
			write(tmdbMovie(604, "R"))
		case path == "/movie/605/release_dates":
			write(`{"id":605,"results":[]}`)
		case path == "/movie/606/release_dates":
			write(`{}`)
		case path == "/movie/607/release_dates":
			write(`null`)
		case path == "/movie/608/release_dates":
			write(tmdbMovie(999, "PG"))
		case path == "/movie/700/release_dates":
			write(tmdbMovie(700, "PG"))
		case path == "/tv/700/content_ratings":
			write(tmdbTV(700, "TV-PG"))
		case path == "/tv/720/content_ratings":
			write(tmdbTV(720, "TV-PG"))
		case path == "/tv/721/content_ratings":
			write(tmdbTV(721, "TV-MA"))
		case path == "/tv/720/external_ids":
			write(`{"id":720,"tvdb_id":7201}`)
		case path == "/tv/721/external_ids":
			write(`{"id":721,"tvdb_id":7211}`)
		case path == "/tv/701/content_ratings":
			write(tmdbTV(701, "TV-MA"))
		case path == "/tv/1396/content_ratings":
			write(tmdbTV(1396, "TV-MA"))
		case path == "/tv/603/content_ratings":
			write(tmdbTV(603, "TV-Y"))
		case path == "/tv/709/content_ratings":
			write(`{}`)
		case path == "/movie/603/external_ids":
			write(`{"id":603,"imdb_id":"tt0000603"}`)
		case path == "/tv/700/external_ids":
			write(`{"id":700,"tvdb_id":7001}`)
		case path == "/tv/730/external_ids":
			write(`{"id":730,"imdb_id":"tt0000730"}`)
		case path == "/tv/731/external_ids":
			write(`{"id":731,"imdb_id":"tt0000731"}`)
		default:
			http.Error(w, "unavailable", http.StatusInternalServerError)
		}
	}, nil, func(w http.ResponseWriter, r *http.Request) {
		up.note("kitsu", r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, "/anime/1"):
			_, _ = w.Write([]byte(`{"data":{"id":"1","attributes":{"canonicalTitle":"A","ageRating":"G","showType":"TV"}}}`))
		case strings.HasSuffix(r.URL.Path, "/anime/2"):
			_, _ = w.Write([]byte(`{"data":{"id":"2","attributes":{"canonicalTitle":"A","ageRating":"R","showType":"TV"}}}`))
		case strings.HasSuffix(r.URL.Path, "/anime/4"):
			_, _ = w.Write([]byte(`{"data":{"id":"4","attributes":{"canonicalTitle":"A","showType":"TV"}}}`))
		case strings.HasSuffix(r.URL.Path, "/anime/5"):
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})

	tvdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.note("tvdb", r.URL.Path)
		switch r.URL.Path {
		case "/login":
			_, _ = w.Write([]byte(`{"status":"success","data":{"token":"t"}}`))
		case "/series/7001/extended":
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":7001,"name":"S","contentRatings":[{"name":"TV-PG","country":"usa"}]}}`))
		case "/series/8001/extended": // some other record than the one asked for
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":7001,"name":"S","contentRatings":[{"name":"TV-PG","country":"usa"}]}}`))
		case "/series/7201/extended":
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":7201,"name":"S","contentRatings":[{"name":"TV-MA","country":"usa"}]}}`))
		case "/series/7211/extended":
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":7211,"name":"S","contentRatings":[{"name":"TV-PG","country":"usa"}]}}`))
		case "/series/355480/extended":
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":355480,"name":"S","contentRatings":[{"name":"TV-PG","country":"usa"}]}}`))
		case "/search/remoteid/tt0000700":
			_, _ = w.Write([]byte(`{"status":"success","data":[{"series":{"id":7001}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tvdbSrv.Close)
	srv.tvdbClient = tvdb.NewClient("test-key", t.TempDir())
	srv.tvdbClient.BaseURL = tvdbSrv.URL
	withCinemetaStub(t, srv, func(w http.ResponseWriter, r *http.Request) {
		up.note("cinemeta", r.URL.Path)
		switch r.URL.Path {
		case "/meta/movie/tt0000603.json", "/meta/movie/tt0000610.json":
			_, _ = w.Write([]byte(cinemetaMeta(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/meta/movie/"), ".json"), "movie")))
		case "/meta/movie/tt0000614.json":
			_, _ = w.Write([]byte(cinemetaMeta("tt0000614", "")))
		case "/meta/series/tt0000700.json":
			_, _ = w.Write([]byte(cinemetaMeta("tt0000700", "series")))
		case "/meta/series/tt0000730.json":
			_, _ = w.Write([]byte(cinemetaMeta("tt0000730", "series")))
		case "/meta/movie/tt0000611.json":
			_, _ = w.Write([]byte(cinemetaMeta("", "movie")))
		case "/meta/movie/tt0000612.json":
			_, _ = w.Write([]byte(cinemetaMeta("tt0000999", "movie")))
		case "/meta/movie/tt0000613.json":
			_, _ = w.Write([]byte(cinemetaMeta("tt0000613", "series")))
		case "/meta/series/tt0000615.json":
			_, _ = w.Write([]byte(cinemetaMeta("tt0000615", "movie")))
		default:
			http.NotFound(w, r)
		}
	})
	srv.animeLists = animeListsStore(t)

	provider := &subtitleProvider{}
	ts := httptest.NewTLSServer(http.HandlerFunc(provider.handler))
	t.Cleanup(ts.Close)
	addr := ts.Listener.Addr().String()
	srv.subtitles.HTTPClient = func() *http.Client {
		return &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		}}
	}
	yes := true
	cap13 := func(name string, allowUnrated bool) config.MetadataProfileConfig {
		p := config.MetadataProfileConfig{Name: name, MaxCertification: "13", SeriesSources: []string{"tmdb"}, AnimeSources: []string{"kitsu"}}
		if allowUnrated {
			p.AllowUnrated = &yes
		}
		return p
	}
	with := func(p config.MetadataProfileConfig, edit func(*config.MetadataProfileConfig)) config.MetadataProfileConfig {
		edit(&p)
		return p
	}
	srv.config.SubtitleProviders = []config.SubtitleProvider{{Name: "Subs", URL: "https://subs.example.com/apikey=" + subtitleKey + "/manifest.json"}}
	srv.config.MetadataProfiles = []config.MetadataProfileConfig{
		{Name: "Default"},
		cap13("Kids", false),
		cap13("KidsUnrated", true),
		with(cap13("KidsTVDB", true), func(p *config.MetadataProfileConfig) { p.SeriesSources = []string{"tvdb"} }),
		with(cap13("KidsTVDBFirst", true), func(p *config.MetadataProfileConfig) { p.SeriesSources = []string{"tvdb", "tmdb"} }),
		with(cap13("KidsTMDBFirst", true), func(p *config.MetadataProfileConfig) { p.SeriesSources = []string{"tmdb", "tvdb"} }),
		with(cap13("KidsCinemetaStrict", false), func(p *config.MetadataProfileConfig) {
			p.MovieSources, p.SeriesSources = []string{"cinemeta"}, []string{"cinemeta"}
		}),
		with(cap13("KidsCinemeta", true), func(p *config.MetadataProfileConfig) {
			p.MovieSources, p.SeriesSources = []string{"cinemeta"}, []string{"cinemeta"}
		}),
		with(cap13("KidsFallback", true), func(p *config.MetadataProfileConfig) { p.MovieSources = []string{"tmdb", "cinemeta"} }),
		with(cap13("KidsCinemetaFirst", false), func(p *config.MetadataProfileConfig) { p.MovieSources = []string{"cinemeta", "tmdb"} }),
		with(cap13("KidsAnimeTVDB", true), func(p *config.MetadataProfileConfig) { p.AnimeSources = []string{"tvdb"} }),
	}
	return srv, provider, up
}

func subtitleRequestCtx(ctx context.Context, srv *Server, stream *auth.Stream, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer inbound-secret")
	req.Header.Set("Cookie", "session=inbound-secret")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if stream != nil {
		req = req.WithContext(auth.ContextWithStream(req.Context(), stream))
	}
	rec := httptest.NewRecorder()
	srv.handleSubtitles(rec, req)
	return rec
}

func subtitleRequest(srv *Server, stream *auth.Stream, target string) *httptest.ResponseRecorder {
	return subtitleRequestCtx(context.Background(), srv, stream, target)
}

func profileStream(profile string) *auth.Stream {
	return &auth.Stream{Username: strings.ToLower(profile), MetadataProfileName: profile}
}

var (
	openStream      = profileStream("Default")
	kidsStream      = profileStream("Kids")
	unratedStream   = profileStream("KidsUnrated")
	kidsTVDBStream  = profileStream("KidsTVDB")
	noProfileStream = &auth.Stream{Username: "bare"}
)

func assertNoStore(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", what, cc)
	}
}

func TestHandleSubtitlesWithoutProvidersIs404(t *testing.T) {
	srv, provider, _ := subtitleServer(t)
	srv.config.SubtitleProviders = nil
	rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	assertNoStore(t, rec, "no providers")
	if provider.calls() != 0 {
		t.Fatal("a provider was contacted")
	}
}

func TestHandleSubtitlesServesProviderResults(t *testing.T) {
	srv, provider, _ := subtitleServer(t)
	rec := subtitleRequest(srv, openStream,
		"/subtitles/movie/tt0000603/videoHash=8e245d9679d31e12&videoSize=1234&filename=My%20Movie%20%26%20Co.mkv&evil=1.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Subtitles []map[string]any `json:"subtitles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Subtitles) != 1 {
		t.Fatalf("body = %s (%v)", rec.Body.String(), err)
	}
	got := body.Subtitles[0]
	id, _ := got["id"].(string)
	if len(id) != 32 || got["url"] != "https://cdn.example.org/7.srt" || got["lang"] != "pob" || len(got) != 3 {
		t.Fatalf("subtitle = %v, want only a local id, url and the provider's own language code", got)
	}
	assertNoStore(t, rec, "success")
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("missing CORS header")
	}
	if strings.Contains(rec.Body.String(), subtitleKey) {
		t.Fatal("response exposes the configured provider URL")
	}

	reqs := provider.resourceRequests()
	if len(reqs) != 1 {
		t.Fatalf("provider requests = %d", len(reqs))
	}
	want := "/apikey=" + subtitleKey + "/subtitles/movie/tt0000603/videoHash=8e245d9679d31e12&videoSize=1234&filename=My%20Movie%20%26%20Co.mkv.json"
	if reqs[0].URL.EscapedPath() != want {
		t.Fatalf("provider path = %s, want %s (unknown extras dropped, values encoded)", reqs[0].URL.EscapedPath(), want)
	}
	for _, seen := range provider.reqs {
		for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-For"} {
			if seen.Header.Get(h) != "" {
				t.Errorf("provider received inbound %s", h)
			}
		}
	}
}

// F4: nothing is kept between requests, so every eligible request asks the
// provider again, whatever the provider said about caching.
func TestHandleSubtitlesAsksTheProviderEveryTime(t *testing.T) {
	srv, provider, _ := subtitleServer(t)
	for range 3 {
		if rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	if n := len(provider.resourceRequests()); n != 3 {
		t.Fatalf("resource requests = %d, want 3", n)
	}
	if n := provider.calls(); n != 6 {
		t.Fatalf("provider requests = %d, want a manifest and a lookup each time", n)
	}
	// The client is told the same in every case.
	rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json")
	assertNoStore(t, rec, "provider cache headers must not reach the client")

	// A removed and re-added provider starts from nothing.
	saved := srv.config.SubtitleProviders
	srv.config.SubtitleProviders = nil
	if rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusNotFound {
		t.Fatalf("removed provider: %d", rec.Code)
	}
	before := provider.calls()
	srv.config.SubtitleProviders = saved
	if rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK || provider.calls() != before+2 {
		t.Fatalf("re-added provider: %d, %d new requests", rec.Code, provider.calls()-before)
	}
}

// The id sent to providers is rebuilt from the validated parts.
func TestHandleSubtitlesForwardsTheCanonicalID(t *testing.T) {
	for target, want := range map[string]string{
		"/subtitles/series/tt0944947:1:2.json":    "series/tt0944947:1:2",
		"/subtitles/series/tt0944947:01:002.json": "series/tt0944947:1:2",
		"/subtitles/movie/tmdb:0603.json":         "movie/tmdb:603",
		"/subtitles/series/tmdb:1399:2:3.json":    "series/tmdb:1399:2:3",
		"/subtitles/series/tvdb:121361:1:1.json":  "series/tvdb:121361:1:1",
		"/subtitles/anime/kitsu:0486:07.json":     "anime/kitsu:486:7",
		"/subtitles/anime/kitsu:486.json":         "anime/kitsu:486",
	} {
		srv, provider, _ := subtitleServer(t)
		if rec := subtitleRequest(srv, openStream, target); rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		reqs := provider.resourceRequests()
		if len(reqs) != 1 || !strings.HasSuffix(reqs[0].URL.EscapedPath(), "/subtitles/"+want+".json") {
			t.Errorf("%s: provider saw %v, want …/subtitles/%s.json", target, reqs, want)
		}
	}
}

func TestHandleSubtitlesRejectsBadRequests(t *testing.T) {
	srv, provider, up := subtitleServer(t)
	for _, target := range []string{
		"/subtitles/movie/tt1", "/subtitles/movie.json", "/subtitles/movie/.json", "/subtitles//tt1.json",
		"/subtitles/MOVIE!/tt1.json", "/subtitles/unknown/tt1.json",
		"/subtitles/movie/tvdb:123.json",   // a TVDB id is never a movie id
		"/subtitles/movie/tt1:1:2.json",    // movies have no episodes
		"/subtitles/movie/kitsu:1.json",    // kitsu is episodic
		"/subtitles/movie/603.json",        // bare numbers name no id space
		"/subtitles/series/603.json",       //
		"/subtitles/series/tt1:1.json",     // an episode needs season and episode
		"/subtitles/series/tt1:a:b.json",   //
		"/subtitles/series/tt1:1:2:3.json", //
		"/subtitles/series/tmdb:1:2.json",  //
		"/subtitles/series/kitsu:1:2:3.json",
		"/subtitles/series/tt1:99999:1.json",
		"/subtitles/movie/tmdb:0.json",
		"/subtitles/movie/tmdb:-1.json",
		"/subtitles/movie/tmdb:99999999999.json",
		"/subtitles/movie/tt1%2Fx.json", // encoded separator
		"/subtitles/movie/tt1%3A1%3A2.json",
		"/subtitles/movie/tt1%00.json",
		"/subtitles/movie/tt١.json",
		"/subtitles/movie/tt1/" + strings.Repeat("a", maxExtrasLen+1) + ".json", // oversized extras: rejected before parsing
	} {
		req, err := http.NewRequest(http.MethodGet, "http://x"+target, nil)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		req = req.WithContext(auth.ContextWithStream(context.Background(), kidsStream))
		rec := httptest.NewRecorder()
		srv.handleSubtitles(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%.80s: status %d, want 404", target, rec.Code)
		}
		assertNoStore(t, rec, target)
	}
	if n := len(up.all()); provider.calls() != 0 || n != 0 {
		t.Fatalf("%d provider and %d metadata calls for malformed requests", provider.calls(), n)
	}
	rec := subtitleRequest(srv, nil, "/subtitles/movie/tt0000603.json")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no stream: status = %d, want 401", rec.Code)
	}
	assertNoStore(t, rec, "no stream")
}

func TestCanonicalVideoID(t *testing.T) {
	for _, tc := range []struct{ typ, in, want string }{
		{"movie", "tt0133093", "tt0133093"},
		{"movie", "tmdb:603", "tmdb:603"},
		{"movie", "tmdb:0603", "tmdb:603"},
		{"series", "tt0944947", "tt0944947"},
		{"series", "tt0944947:1:2", "tt0944947:1:2"},
		{"series", "tt0944947:0:1", "tt0944947:0:1"},
		{"series", "tmdb:1399", "tmdb:1399"},
		{"series", "tmdb:1399:1:2", "tmdb:1399:1:2"},
		{"series", "tvdb:121361:1:2", "tvdb:121361:1:2"},
		{"tv", "tvdb:121361", "tvdb:121361"},
		{"anime", "kitsu:5", "kitsu:5"},
		{"anime", "kitsu:5:12", "kitsu:5:12"},
		{"movie", "tvdb:5", ""},
		{"movie", "kitsu:5", ""},
		{"movie", "tt1:1:1", ""},
		{"series", "kitsu:5:1:1", ""},
		{"series", "tmdb:5:1", ""},
		{"series", "tt1:1", ""},
		{"series", "tmdb:0", ""},
		{"series", "tmdb:x", ""},
		{"series", "TT1", ""},
		{"series", "tt", ""},
		{"series", "", ""},
		{"series", "tt1:1:2:", ""},
		{"channel", "tt1", ""},
		{"", "tt1", ""},
	} {
		got, ok := canonicalVideoID(tc.typ, tc.in)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("canonicalVideoID(%q, %q) = %q, %v; want %q", tc.typ, tc.in, got, ok, tc.want)
		}
	}
}

func TestHandleSubtitlesProviderFailureIsAnEmptyList(t *testing.T) {
	srv, provider, _ := subtitleServer(t)
	provider.fail = true
	rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"subtitles":[]}` {
		t.Fatalf("status = %d body = %s, want 200 with an empty list", rec.Code, rec.Body.String())
	}
	assertNoStore(t, rec, "provider failure")
	provider.fail = false // no failure outlives its request
	if rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json"); !strings.Contains(rec.Body.String(), "cdn.example.org") {
		t.Fatalf("no recovery: %s", rec.Body.String())
	}
}

// F3: the parental cap follows the profile's own metadata policy for the title
// the id names, and a title no source identifies is never served.
func TestHandleSubtitlesCertificationCap(t *testing.T) {
	ok, no := http.StatusOK, http.StatusNotFound
	cases := []struct {
		name    string
		profile string // "" is a stream bound to none
		target  string
		want    int
	}{
		{"uncapped profile, R movie", "Default", "movie/tt0000604", ok},
		{"no profile bound", "", "movie/tt0000604", ok},

		{"movie within the cap", "Kids", "movie/tt0000603", ok},
		{"movie over the cap", "Kids", "movie/tt0000604", no},
		{"TMDB movie id within the cap", "Kids", "movie/tmdb:603", ok},
		{"TMDB movie id over the cap", "Kids", "movie/tmdb:604", no},
		{"TMDB id with leading zeros is the same title", "Kids", "movie/tmdb:0604", no},
		{"identified but unrated, unrated denied", "Kids", "movie/tt0000605", no},
		{"identified but unrated, unrated allowed", "KidsUnrated", "movie/tt0000605", ok},

		{"empty answer, unrated allowed", "KidsUnrated", "movie/tt0000606", no},
		{"null answer, unrated allowed", "KidsUnrated", "movie/tt0000607", no},
		{"answer for another title, unrated allowed", "KidsUnrated", "movie/tt0000608", no},
		{"empty series answer, unrated allowed", "KidsUnrated", "series/tt0000709", no},
		{"unresolvable IMDb id, unrated allowed", "KidsUnrated", "movie/tt0000999", no},
		{"unresolvable TMDB id, unrated allowed", "KidsUnrated", "movie/tmdb:999", no},
		{"metadata lookup failing, unrated allowed", "KidsUnrated", "movie/tt0000500", no},

		{"series episode within the cap", "Kids", "series/tt0000700:1:2", ok},
		{"series episode over the cap", "Kids", "series/tt0000701:1:2", no},
		{"series title over the cap", "Kids", "series/tt0000701", no},
		{"TMDB series episode within the cap", "Kids", "series/tmdb:700:1:2", ok},
		{"TMDB series episode over the cap", "Kids", "series/tmdb:701:3:4", no},
		{"TMDB series id is a series, not the movie of that number", "Kids", "series/tmdb:603", ok},

		{"movie id requested as a series", "KidsUnrated", "series/tt0000603", no},
		{"series id requested as a movie", "KidsUnrated", "movie/tt0000700", no},

		{"TVDB id, TMDB policy: TV-MA", "Kids", "series/tvdb:7001:1:1", no},
		{"TVDB id, TVDB policy: TV-PG", "KidsTVDB", "series/tvdb:7001:1:1", ok},
		{"TVDB source answers for another record", "KidsTVDB", "series/tvdb:8001:1:1", no},
		{"TVDB id that no TVDB series has", "KidsTVDB", "series/tvdb:603:1:1", no},
		{"IMDb id, TVDB policy", "KidsTVDB", "series/tt0000700:1:1", ok},
		{"TMDB id, TVDB policy", "KidsTVDB", "series/tmdb:700:1:1", ok},
		{"TMDB id TMDB cannot map to TVDB", "KidsTVDB", "series/tmdb:701:1:1", no},
		{"TVDB first: TV-PG decides", "KidsTVDBFirst", "series/tvdb:7001:1:1", ok},
		{"TMDB first: TV-MA decides", "KidsTMDBFirst", "series/tvdb:7001:1:1", no},

		{"kitsu episode within the cap", "Kids", "anime/kitsu:1:3", ok},
		{"kitsu episode over the cap", "Kids", "anime/kitsu:2:1", no},
		{"kitsu title that does not exist", "KidsUnrated", "anime/kitsu:3:1", no},
		{"kitsu unrated, unrated denied", "Kids", "anime/kitsu:4:1", no},
		{"kitsu unrated, unrated allowed", "KidsUnrated", "anime/kitsu:4:1", ok},
		{"kitsu through TVDB", "KidsAnimeTVDB", "anime/kitsu:49016:1", ok},
		{"kitsu TVDB cannot place", "KidsAnimeTVDB", "anime/kitsu:1:1", no},

		{"Cinemeta only, unrated denied", "KidsCinemetaStrict", "movie/tt0000603", no},
		{"Cinemeta only, title exists", "KidsCinemeta", "movie/tt0000603", ok},
		{"Cinemeta only, TMDB id", "KidsCinemeta", "movie/tmdb:603", ok},
		{"Cinemeta only, no such title", "KidsCinemeta", "movie/tt0000999", no},
		{"Cinemeta series", "KidsCinemeta", "series/tt0000700:1:1", ok},
		{"TMDB then Cinemeta: TMDB identifies", "KidsFallback", "movie/tt0000605", ok},
		{"TMDB then Cinemeta: only Cinemeta identifies", "KidsFallback", "movie/tt0000610", ok},
		{"TMDB then Cinemeta: nobody identifies", "KidsFallback", "movie/tt0000999", no},
		{"TMDB then Cinemeta: over the cap is final", "KidsFallback", "movie/tt0000604", no},

		{"Cinemeta names the title and a type, as asked", "KidsCinemeta", "movie/tt0000610", ok},
		{"Cinemeta names the title and no type", "KidsCinemeta", "movie/tt0000614", ok},
		{"Cinemeta answers with no IMDb id", "KidsCinemeta", "movie/tt0000611", no},
		{"Cinemeta answers with another IMDb id", "KidsCinemeta", "movie/tt0000612", no},
		{"Cinemeta claims a series when a movie is asked", "KidsCinemeta", "movie/tt0000613", no},
		{"Cinemeta claims a movie when a series is asked", "KidsCinemeta", "series/tt0000615:1:1", no},
		{"Cinemeta answers wrongly, TMDB then Cinemeta", "KidsFallback", "movie/tt0000612", no},

		{"TVDB misses the IMDb id, TMDB names a TV-MA series: TVDB decides", "KidsTVDBFirst", "series/tt0000720:1:1", no},
		{"the same with TVDB as the only source", "KidsTVDB", "series/tt0000720:1:1", no},
		{"TVDB misses the IMDb id, the series it names is within the cap", "KidsTVDBFirst", "series/tt0000721:1:1", ok},
		{"the same with TVDB as the only source, though TMDB says TV-MA", "KidsTVDB", "series/tt0000721:1:1", ok},
		{"an IMDb movie asked as a series is no TVDB series", "KidsTVDB", "series/tt0000603", no},

		{"Cinemeta only, TVDB id: TMDB's TV result names the IMDb id Cinemeta confirms", "KidsCinemeta", "series/tvdb:7301:1:1", ok},
		{"Cinemeta only, TVDB id: Cinemeta does not have the IMDb id TMDB names", "KidsCinemeta", "series/tvdb:7302:1:1", no},
		{"Cinemeta only, TVDB id TMDB knows only as a movie", "KidsCinemeta", "series/tvdb:8001:1:1", no},
		{"Cinemeta only, TVDB id nobody knows", "KidsCinemeta", "series/tvdb:9999:1:1", no},
		{"Cinemeta only, TVDB id, unrated denied", "KidsCinemetaStrict", "series/tvdb:7301:1:1", no},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, provider, _ := subtitleServer(t)
			stream := noProfileStream
			if tc.profile != "" {
				stream = profileStream(tc.profile)
			}
			rec := subtitleRequest(srv, stream, "/subtitles/"+tc.target+".json")
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			assertNoStore(t, rec, tc.name)
			if tc.want == http.StatusNotFound && provider.calls() != 0 {
				t.Fatalf("a denied request reached a provider (%d requests)", provider.calls())
			}
		})
	}
}

// F3: the source policy decides how much is asked and of whom.
func TestSubtitleAuthorizationFollowsTheSourcePolicy(t *testing.T) {
	check := func(t *testing.T, up *upstream, want map[string]int) {
		t.Helper()
		for prefix, n := range want {
			if got := up.count(prefix); got != n {
				t.Errorf("%q calls = %d, want %d (all: %v)", prefix, got, n, up.all())
			}
		}
	}
	t.Run("an over-cap title from the first source is final", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsFallback"), "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"cinemeta": 0})
	})
	// The meta resource blocks before the Cinemeta lookup too, and a certification
	// block is never a reason to try the next source: a title is not handed to a
	// source that has no rating data because the first one cannot rate it.
	t.Run("Cinemeta first without unrated settles the verdict, as the meta resource does", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsCinemetaFirst"), "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"cinemeta": 0, "tmdb": 0})
		if provider.calls() != 0 {
			t.Fatal("a denied request reached a provider")
		}
	})
	t.Run("Cinemeta without unrated is settled without a request", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsCinemetaStrict"), "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"cinemeta": 0, "tmdb": 0})
	})
	t.Run("TVDB policy never asks TMDB for a TVDB or IMDb id", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		for _, target := range []string{"series/tvdb:7001:1:1", "series/tt0000700:1:1"} {
			if rec := subtitleRequest(srv, profileStream("KidsTVDB"), "/subtitles/"+target+".json"); rec.Code != http.StatusOK {
				t.Fatalf("%s: status %d", target, rec.Code)
			}
		}
		check(t, up, map[string]int{"tmdb": 0})
	})
	t.Run("a TVDB id no TVDB series has is not read as a TMDB movie", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsTVDB"), "/subtitles/series/tvdb:603:1:1.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"tmdb": 0, "tvdb /series/603": 1})
	})
	t.Run("TMDB find failing does not deny a title TVDB identifies", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		up.setTMDBDown(true)
		for _, target := range []string{"series/tvdb:7001:1:1", "series/tt0000700:1:1"} {
			if rec := subtitleRequest(srv, profileStream("KidsTVDB"), "/subtitles/"+target+".json"); rec.Code != http.StatusOK {
				t.Fatalf("%s: status %d", target, rec.Code)
			}
		}
		if rec := subtitleRequest(srv, profileStream("KidsTVDBFirst"), "/subtitles/series/tvdb:7001:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("TVDB first, TMDB down: status %d", rec.Code)
		}
		if rec := subtitleRequest(srv, kidsStream, "/subtitles/series/tvdb:7001:1:1.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("a TMDB-only profile with TMDB down: status %d", rec.Code)
		}
		if provider.calls() == 0 {
			t.Fatal("the authorized requests never reached the provider")
		}
	})
	t.Run("a title the first source cannot place falls to the next", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsTMDBFirst"), "/subtitles/series/tt0000700:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		if up.count("tmdb /tv/700/content_ratings") != 1 || up.count("tvdb") != 0 {
			t.Fatalf("TMDB, the first source, should have decided alone: %v", up.all())
		}
	})
	t.Run("TMDB down: the next source decides", func(t *testing.T) {
		// A fresh fixture with TMDB down before the first request: the TMDB client
		// caches what it has answered, so a repeated request would never reach the
		// outage, and passing would prove nothing about the fallback.
		srv, _, up := subtitleServer(t)
		up.setTMDBDown(true)
		if rec := subtitleRequest(srv, profileStream("KidsTMDBFirst"), "/subtitles/series/tt0000700:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("TMDB down, TVDB identifies: status %d", rec.Code)
		}
		if up.count("tmdb /find/") == 0 {
			t.Fatalf("TMDB, the first source, was never tried: %v", up.all())
		}
		if up.count("tmdb /tv/") != 0 {
			t.Fatalf("TMDB rated the title during its outage: %v", up.all())
		}
		if up.count("tvdb /series/7001/extended") != 1 {
			t.Fatalf("TVDB, the next source, did not rate the series: %v", up.all())
		}
	})
}

// B1: when TVDB's own IMDb mapping misses, TMDB identifies the TVDB series by
// its typed external ids, as the meta resource does, and TVDB's rating decides.
func TestSubtitleAuthorizationTVDBExternalIDFallback(t *testing.T) {
	check := func(t *testing.T, up *upstream, want map[string]int) {
		t.Helper()
		for prefix, n := range want {
			if got := up.count(prefix); got != n {
				t.Errorf("%q calls = %d, want %d (all: %v)", prefix, got, n, up.all())
			}
		}
	}
	t.Run("a direct hit needs no TMDB", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsTVDBFirst"), "/subtitles/series/tt0000700:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"tmdb": 0, "tvdb /series/7001": 1})
	})
	t.Run("a direct hit with TMDB down is allowed", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		up.setTMDBDown(true)
		if rec := subtitleRequest(srv, profileStream("KidsTVDBFirst"), "/subtitles/series/tt0000700:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	})
	t.Run("the fallback asks only for the series' ids and TVDB's rating", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsTVDBFirst"), "/subtitles/series/tt0000720:1:1.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d: TMDB's TV-PG must not outvote TVDB's TV-MA", rec.Code)
		}
		check(t, up, map[string]int{
			"tvdb /search/remoteid/tt0000720": 1, "tmdb /find/tt0000720": 1, "tmdb /tv/720/external_ids": 1,
			"tvdb /series/7201": 1, "tmdb /tv/720/content_ratings": 0,
		})
		if provider.calls() != 0 {
			t.Fatal("a denied request reached a provider")
		}
	})
	t.Run("a title TVDB identifies is not handed to the next source", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsTVDBFirst"), "/subtitles/series/tt0000721:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"tmdb /tv/721/content_ratings": 0, "tvdb /series/7211": 1})
	})
	t.Run("a title TMDB knows only as a movie is not a TVDB series", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		if rec := subtitleRequest(srv, profileStream("KidsTVDB"), "/subtitles/series/tt0000603.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"tmdb /find/tt0000603": 1, "tmdb /movie": 0, "tmdb /tv": 0, "tvdb /series": 0})
	})
	t.Run("no further lookup starts after the request is canceled", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		hold := make(chan struct{})
		up.tmdbHold = hold
		go func() { time.Sleep(400 * time.Millisecond); close(hold) }()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if rec := subtitleRequestCtx(ctx, srv, profileStream("KidsTVDBFirst"), "/subtitles/series/tt0000720:1:1.json"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		check(t, up, map[string]int{"tmdb /find": 1, "tmdb /tv": 0, "tvdb /series": 0})
		if provider.calls() != 0 {
			t.Fatal("a canceled request reached a provider")
		}
	})
}

// F3: only the small rating lookups are made: no seasons, episodes, translations
// or artwork.
func TestSubtitleAuthorizationReadsOnlyRatings(t *testing.T) {
	srv, _, up := subtitleServer(t)
	for _, c := range []struct{ profile, target string }{
		{"Kids", "movie/tt0000603"}, {"Kids", "movie/tmdb:603"}, {"Kids", "series/tt0000700:2:3"}, {"Kids", "series/tmdb:700:2:3"},
		{"Kids", "anime/kitsu:1:3"}, {"KidsTVDB", "series/tvdb:7001:1:1"}, {"KidsTVDB", "series/tt0000700:1:1"},
		{"KidsTVDB", "series/tmdb:700:1:1"}, {"KidsAnimeTVDB", "anime/kitsu:49016:1"}, {"KidsCinemeta", "movie/tmdb:603"},
		{"Kids", "movie/tt0000604"}, {"Kids", "series/tvdb:7001:1:1"},
	} {
		subtitleRequest(srv, profileStream(c.profile), "/subtitles/"+c.target+".json")
	}
	allowed := regexp.MustCompile(`^(tmdb /(find/\w+|movie/\d+/(release_dates|external_ids)|tv/\d+/(content_ratings|external_ids))|` +
		`tvdb /(login|series/\d+/extended|search/remoteid/\w+)|kitsu /anime/\d+|cinemeta /meta/(movie|series)/tt\d+\.json)$`)
	seen := up.all()
	if len(seen) == 0 {
		t.Fatal("nothing was looked up")
	}
	for _, call := range seen {
		if !allowed.MatchString(call) {
			t.Errorf("authorization made a call beyond the rating lookups: %s", call)
		}
	}
}

// F3: a stream bound to a profile the request's configuration lacks is denied,
// not served as if it had no profile, including while a rename is half applied.
func TestHandleSubtitlesProfileResolution(t *testing.T) {
	srv, provider, up := subtitleServer(t)
	if rec := subtitleRequest(srv, profileStream("Gone"), "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusNotFound {
		t.Fatalf("a stream bound to a missing profile: status %d", rec.Code)
	}
	if rec := subtitleRequest(srv, noProfileStream, "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
		t.Fatalf("an unbound stream stays uncapped: status %d", rec.Code)
	}
	if provider.calls() != 2 || up.count("tmdb") != 0 {
		t.Fatalf("provider calls %d, tmdb calls %d", provider.calls(), up.count("tmdb"))
	}

	// The rename lands in the configuration before the streams that name it.
	for i := range srv.config.MetadataProfiles {
		if srv.config.MetadataProfiles[i].Name == "Kids" {
			srv.config.MetadataProfiles[i].Name = "Children"
		}
	}
	if rec := subtitleRequest(srv, kidsStream, "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusNotFound {
		t.Fatalf("stream still bound to the old name: status %d, want 404", rec.Code)
	}
	if rec := subtitleRequest(srv, profileStream("Children"), "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusNotFound {
		t.Fatalf("renamed profile over the cap: status %d", rec.Code)
	}
	if rec := subtitleRequest(srv, profileStream("Children"), "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
		t.Fatalf("renamed profile within the cap: status %d", rec.Code)
	}

}

// The global metadata switch turns metadata presentation off; it does not lift a
// parental cap an administrator bound to a stream, and a binding that cannot be
// resolved still gets nothing. Streams with no cap are unaffected and cost no lookups.
func TestSubtitleCapsSurviveTheMetadataSwitch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream *auth.Stream
		target string
		want   int
	}{
		{"capped binding, over the cap", kidsStream, "movie/tt0000604", http.StatusNotFound},
		{"capped binding, within the cap", kidsStream, "movie/tt0000603", http.StatusOK},
		{"capped binding, title nobody identifies", kidsStream, "movie/tt0000999", http.StatusNotFound},
		{"capped binding, anime over the cap", kidsStream, "anime/kitsu:2:1", http.StatusNotFound},
		{"binding to a missing profile", profileStream("Gone"), "movie/tt0000603", http.StatusNotFound},
		{"uncapped profile", openStream, "movie/tt0000604", http.StatusOK},
		{"no binding", noProfileStream, "movie/tt0000604", http.StatusOK},
	} {
		for _, enabled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, metadata enabled=%v", tc.name, enabled), func(t *testing.T) {
				srv, provider, up := subtitleServer(t)
				srv.config.Metadata.Enabled = &enabled
				rec := subtitleRequest(srv, tc.stream, "/subtitles/"+tc.target+".json")
				if rec.Code != tc.want {
					t.Fatalf("status %d, want %d", rec.Code, tc.want)
				}
				if tc.want == http.StatusNotFound && provider.calls() != 0 {
					t.Fatalf("a denied request reached a provider (%d requests)", provider.calls())
				}
				if tc.stream == openStream || tc.stream == noProfileStream {
					if n := len(up.all()); n != 0 {
						t.Fatalf("an uncapped stream cost %d metadata lookups: %v", n, up.all())
					}
				}
			})
		}
	}
}

// The shared profile resolution keeps its behaviour for every other caller.
func TestMetadataProfileIn(t *testing.T) {
	cfg := &config.Config{MetadataProfiles: []config.MetadataProfileConfig{{Name: "Default"}, {Name: "Kids"}}}
	for _, tc := range []struct {
		name       string
		stream     *auth.Stream
		want       string
		unresolved bool
	}{
		{"bound", &auth.Stream{Username: "u", MetadataProfileName: " Kids "}, "Kids", false},
		{"bound to a missing profile", &auth.Stream{Username: "u", MetadataProfileName: "Gone"}, "", true},
		{"unbound", &auth.Stream{Username: "u"}, "", false},
		{"no stream", nil, "", false},
	} {
		p, unresolved := metadataProfileIn(cfg, tc.stream)
		if unresolved != tc.unresolved || (p == nil) != (tc.want == "") || p != nil && p.Name != tc.want {
			t.Errorf("%s: got %v, %v", tc.name, p, unresolved)
		}
	}
	if p, unresolved := metadataProfileIn(nil, &auth.Stream{MetadataProfileName: "Kids"}); p != nil || unresolved {
		t.Error("a missing config must resolve to nothing, without a verdict")
	}
}

// F7: a burst against a stalled provider is bounded, shed with 503 and
// no-store, and capacity returns when the stall ends.
func TestHandleSubtitlesAdmission(t *testing.T) {
	srv, provider, _ := subtitleServer(t)
	provider.stall = make(chan struct{})
	const burst = 60
	recs := make(chan *httptest.ResponseRecorder, burst)
	var wg sync.WaitGroup
	for range burst {
		wg.Go(func() { recs <- subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json") })
	}
	// Everything beyond the active and waiting bounds is shed while the stall holds.
	deadline := time.Now().Add(5 * time.Second)
	for len(recs) < burst/2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := provider.calls(); n > 8 {
		t.Errorf("%d provider requests in flight against a stalled provider, want at most the outbound bound", n)
	}
	close(provider.stall)
	wg.Wait()
	close(recs)
	busy, served := 0, 0
	for rec := range recs {
		assertNoStore(t, rec, "burst")
		switch rec.Code {
		case http.StatusServiceUnavailable:
			busy++
			if rec.Header().Get("Retry-After") == "" {
				t.Error("503 without Retry-After")
			}
		case http.StatusOK:
			served++
		default:
			t.Errorf("unexpected status %d", rec.Code)
		}
	}
	if busy == 0 || served == 0 || busy+served != burst {
		t.Fatalf("busy=%d served=%d of %d: the burst was not bounded", busy, served, burst)
	}
	if rec := subtitleRequest(srv, openStream, "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
		t.Fatalf("capacity did not recover: %d", rec.Code)
	}
}

// F7: cancellation never starts new work, and never frees capacity that a
// started lookup is still using.
func TestHandleSubtitlesCancellation(t *testing.T) {
	t.Run("a canceled request takes no capacity and starts nothing", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for range 40 { // more than active and waiting together
			if rec := subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d", rec.Code)
			}
		}
		if provider.calls() != 0 || len(up.all()) != 0 {
			t.Fatalf("work started for canceled requests: %d provider calls, %v", provider.calls(), up.all())
		}
		if rec := subtitleRequest(srv, kidsStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
			t.Fatalf("capacity lost to canceled requests: %d", rec.Code)
		}
	})
	t.Run("while waiting for admission", func(t *testing.T) {
		srv, provider, _ := subtitleServer(t)
		provider.stall = make(chan struct{})
		defer close(provider.stall)
		for range 8 { // occupy every active slot
			go subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json")
		}
		for provider.calls() == 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		rec := subtitleRequestCtx(ctx, srv, openStream, "/subtitles/movie/tt0000603.json")
		if rec.Code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
			t.Fatalf("status %d after %v", rec.Code, time.Since(start))
		}
	})
	t.Run("during a context-aware lookup", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		start := time.Now()
		rec := subtitleRequestCtx(ctx, srv, unratedStream, "/subtitles/anime/kitsu:5:1.json") // Kitsu 5 stalls
		if rec.Code != http.StatusNotFound || time.Since(start) > 3*time.Second {
			t.Fatalf("status %d after %v", rec.Code, time.Since(start))
		}
		if provider.calls() != 0 || up.count("kitsu") == 0 {
			t.Fatalf("provider calls %d, kitsu calls %d", provider.calls(), up.count("kitsu"))
		}
		if rec := subtitleRequest(srv, unratedStream, "/subtitles/anime/kitsu:1:1.json"); rec.Code != http.StatusOK {
			t.Fatalf("capacity not released: %d", rec.Code)
		}
	})
	t.Run("during a lookup that takes no context", func(t *testing.T) {
		srv, provider, up := subtitleServer(t)
		hold := make(chan struct{})
		up.tmdbHold = hold
		go func() { time.Sleep(400 * time.Millisecond); close(hold) }()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		rec := subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/movie/tt0000603.json")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
		if took := time.Since(start); took < 350*time.Millisecond {
			t.Fatalf("returned after %v: the started lookup was abandoned while it still held its slot", took)
		}
		if n := up.count("tmdb"); n != 1 {
			t.Fatalf("%d TMDB calls: a stage began after the cancellation (%v)", n, up.all())
		}
		if provider.calls() != 0 {
			t.Fatal("a canceled request reached a provider")
		}
	})
	t.Run("capacity stays taken until abandoned lookups finish", func(t *testing.T) {
		srv, _, up := subtitleServer(t)
		hold := make(chan struct{})
		up.tmdbHold = hold
		// The stub ignores request cancellation while it waits, so an assertion that
		// fails must still let it go before the server's cleanup waits for it.
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(hold) }) }
		t.Cleanup(release)
		var wg sync.WaitGroup
		cancels := make([]context.CancelFunc, 0, 8)
		for range 8 { // fill every active slot with lookups that then stop caring
			ctx, cancel := context.WithCancel(context.Background())
			cancels = append(cancels, cancel)
			wg.Go(func() { subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/movie/tt0000603.json") })
		}
		// Each worker is at the stalled TMDB lookup once the stub has seen its request;
		// none is canceled before all eight are, so none can be turned away on the way.
		deadline := time.Now().Add(10 * time.Second)
		for up.count("tmdb /find/") < 8 {
			if time.Now().After(deadline) {
				t.Fatalf("only %d of 8 lookups reached TMDB: %v", up.count("tmdb /find/"), up.all())
			}
			time.Sleep(time.Millisecond)
		}
		for _, cancel := range cancels { // every one of them is canceled now, and still running
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var queued sync.WaitGroup
		for range 16 {
			queued.Go(func() { subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/movie/tt0000603.json") })
		}
		time.Sleep(150 * time.Millisecond)
		start := time.Now()
		if rec := subtitleRequest(srv, kidsStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusServiceUnavailable || time.Since(start) > time.Second {
			t.Fatalf("status %d after %v: slots held by canceled lookups were given away", rec.Code, time.Since(start))
		}
		release()
		wg.Wait()
		queued.Wait()
		if rec := subtitleRequest(srv, kidsStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
			t.Fatalf("capacity did not recover: %d", rec.Code)
		}
	})
}

func TestParseSubtitlesRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/subtitles/series/tt1:1:1/filename=a%2Fb%26c.mkv&videoSize=9.json", nil)
	got, ok := parseSubtitlesRequest(req)
	if !ok || got != (subtitles.Request{Type: "series", ID: "tt1:1:1", Filename: "a/b&c.mkv", VideoSize: "9"}) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestManifestAdvertisesSubtitlesOnlyWithProviders(t *testing.T) {
	resources := func(cfg *config.Config, stream *auth.Stream) []string {
		srv := &Server{config: cfg, manifest: NewManifest("1.0.0")}
		req := httptest.NewRequest(http.MethodGet, "/manifest.json", nil)
		if stream != nil {
			req = req.WithContext(auth.ContextWithStream(req.Context(), stream))
		}
		rec := httptest.NewRecorder()
		srv.handleManifest(rec, req)
		var m struct {
			Resources []string `json:"resources"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("manifest: %v", err)
		}
		return m.Resources
	}
	providers := []config.SubtitleProvider{{Name: "A", URL: "https://subs.example.com/manifest.json"}}

	if got := resources(&config.Config{}, nil); strings.Join(got, ",") != "stream" {
		t.Fatalf("no providers: resources = %v, want the unchanged [stream]", got)
	}
	if got := resources(&config.Config{SubtitleProviders: providers}, nil); strings.Join(got, ",") != "stream,subtitles" {
		t.Fatalf("with providers: resources = %v", got)
	}
	withProfile := &config.Config{SubtitleProviders: providers, MetadataProfiles: []config.MetadataProfileConfig{{Name: "Default"}}}
	if got := resources(withProfile, &auth.Stream{Username: "u", MetadataProfileName: "Default"}); strings.Join(got, ",") != "stream,catalog,meta,subtitles" {
		t.Fatalf("with a profile: resources = %v", got)
	}
}

func TestWithSubtitlesLeavesTheBaseManifestAlone(t *testing.T) {
	base := NewManifest("1.0.0")
	_ = base.WithSubtitles()
	_ = base.ForProfile(&config.MetadataProfileConfig{}, nil).WithSubtitles()
	if got := strings.Join(base.Resources, ","); got != "stream" {
		t.Fatalf("base manifest mutated: %v", got)
	}
}

// CR8: a TVDB alias is resolved through TMDB's typed TV result and its external
// ids, and no further once the request is done.
func TestSubtitleTVDBAliasForCinemetaStopsWhenCanceled(t *testing.T) {
	srv, provider, up := subtitleServer(t)
	hold := make(chan struct{})
	up.tmdbHold = hold // TMDB find waits, and takes no context
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	time.AfterFunc(300*time.Millisecond, release)
	rec := subtitleRequestCtx(ctx, srv, profileStream("KidsCinemeta"), "/subtitles/series/tvdb:7301:1:1.json")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	if up.count("tmdb /tv/") != 0 || up.count("cinemeta") != 0 || provider.calls() != 0 {
		t.Fatalf("a stage began after the cancellation: %v (provider calls %d)", up.all(), provider.calls())
	}
}

// CR6: an administrator saving a stream's metadata profile while its subtitle
// requests are authorized. The stored stream is written under the manager's lock,
// so the binding must be read under it too; run with -race.
func TestSubtitleAuthorizationReadsTheBindingUnderTheManagerLock(t *testing.T) {
	srv, _, _ := subtitleDispatch(t)
	srv.config.LoadedPath = filepath.Join(t.TempDir(), "config.json") // saves go to a temp file
	stream, err := srv.streamManager.AuthenticateToken("tok-kids", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			name := "Kids"
			if i%2 == 1 {
				name = "Default"
			}
			if err := srv.streamManager.UpdateStreamConfig("kids", &auth.Stream{MetadataProfileName: name}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	req := subtitles.Request{Type: "movie", ID: "tt0000603"}
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 50 {
				srv.subtitlesAllowed(context.Background(), srv.runtime(), stream, req) // either binding allows this title
			}
		})
	}
	readers.Wait()
	close(stop)
	wg.Wait()
}

// CR6: an administrator renaming a stream writes its Username (and re-keys it)
// under the manager's lock while its subtitle requests are authorized. Capped
// authorization must neither race with that write nor give a wrong answer: a
// title over the cap stays denied, with no provider asked, whatever the name is
// at that moment. Run with -race.
func TestSubtitleAuthorizationSurvivesConcurrentRenames(t *testing.T) {
	srv, _, provider := subtitleDispatch(t)
	srv.config.LoadedPath = filepath.Join(t.TempDir(), "config.json") // saves go to a temp file
	stream, err := srv.streamManager.AuthenticateToken("tok-kids", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Go(func() {
		from, to := "kids", "kids-renamed"
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := srv.streamManager.RenameStream(from, to, "admin"); err != nil {
				t.Error(err)
				return
			}
			from, to = to, from
		}
	})
	var allowed atomic.Int32
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 100 { // the authorization path itself, in a tight loop
				rt := srv.runtime()
				if srv.subtitlesAllowed(context.Background(), rt, stream, subtitles.Request{Type: "movie", ID: "tt0000604"}) {
					t.Error("a title over the cap was allowed")
				}
				if !srv.subtitlesAllowed(context.Background(), rt, stream, subtitles.Request{Type: "movie", ID: "tt0000603"}) {
					t.Error("a title within the cap was denied")
				}
			}
			for range 10 { // and the whole handler, for what reaches the provider
				if rec := subtitleRequest(srv, stream, "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusNotFound {
					t.Errorf("a title over the cap: status %d", rec.Code)
				}
				if rec := subtitleRequest(srv, stream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
					t.Errorf("a title within the cap: status %d", rec.Code)
				} else {
					allowed.Add(1)
				}
			}
		})
	}
	readers.Wait()
	close(stop)
	writer.Wait()
	// Only the allowed requests reached the provider, and each reached it once.
	if got := len(provider.resourceRequests()); got != int(allowed.Load()) {
		t.Fatalf("%d provider resource requests for %d allowed requests: a denied request reached the provider", got, allowed.Load())
	}
}

// CR6: a stream the manager no longer holds is denied, but the admin token's own
// stream, which was never a record, is judged by the admin's profile as before.
func TestSubtitleAuthorizationNeedsAStoredStream(t *testing.T) {
	srv, _, provider := subtitleDispatch(t)
	srv.config.LoadedPath = filepath.Join(t.TempDir(), "config.json")
	rt := srv.runtime()
	req := subtitles.Request{Type: "movie", ID: "tt0000603"}
	stored, err := srv.streamManager.AuthenticateToken("tok-open", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	if !srv.subtitlesAllowed(context.Background(), rt, stored, req) {
		t.Fatal("a stored stream bound to an uncapped profile was denied")
	}
	if err := srv.streamManager.DeleteStream("open"); err != nil {
		t.Fatal(err)
	}
	if srv.subtitlesAllowed(context.Background(), rt, stored, req) {
		t.Fatal("a stream deleted since it authenticated was allowed")
	}
	if srv.subtitlesAllowed(context.Background(), rt, &auth.Stream{Username: "ghost", Token: "tok-ghost"}, req) {
		t.Fatal("a stream that is no record was allowed")
	}
	admin, err := srv.streamManager.AuthenticateToken("admin-token-0123456789", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	if !srv.subtitlesAllowed(context.Background(), rt, admin, req) {
		t.Fatal("the admin token's stream was denied")
	}
	if provider.calls() != 0 {
		t.Fatal("authorization alone reached a provider")
	}
}
