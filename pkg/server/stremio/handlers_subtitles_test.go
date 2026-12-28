package stremio

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/services/subtitles"

	sqlite "modernc.org/sqlite"
)

const subtitleKey = "KEY-sEcReT-123456"

// adminToken is the administrator token subtitleDispatch configures.
const adminToken = "admin-token-0123456789"

// subtitleProvider stands in for a subtitle add-on: it records every request
// and answers one subtitle for any title, marking it cacheable (which nothing
// may rely on). While stall is set, requests wait for it to be closed.
type subtitleProvider struct {
	mu      sync.Mutex
	reqs    []*http.Request
	fail    bool
	stall   chan struct{}
	arrived chan struct{} // told of each request that reaches the stall
}

func (p *subtitleProvider) handler(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.reqs = append(p.reqs, r)
	fail, stall, arrived := p.fail, p.stall, p.arrived
	p.mu.Unlock()
	if stall != nil {
		select {
		case arrived <- struct{}{}: // never blocks a test that does not listen
		default:
		}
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
	mu         sync.Mutex
	seen       []string
	tmdbDown   bool          // every TMDB request fails
	tmdbHold   chan struct{} // TMDB requests under tmdbHoldAt wait for this to close
	tmdbHoldAt string        // path prefix held; "/find/" when empty
	held       chan struct{} // receives once for every request that starts waiting (buffered, never blocks the stub)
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

// subtitleServer wires a Server with one configured provider and these profiles,
// all but Default capped at 13 (PG-13):
//
//	Default      uncapped
//	Kids         unrated titles denied
//	KidsUnrated  unrated titles allowed
//
// TMDB knows: movies 603 PG-13, 604 R, 605 unrated, 606/607/608 answering with an
// empty body, null and another movie's id; TV 700 TV-PG, 701 and 1396 TV-MA, 709
// answering with an empty body. IMDb tt…603/604/605/606/607/608 are movies, tt…700/701/709
// are TV. TVDB 7001 is TMDB TV 1396 (TV-MA); TVDB 355480 is TV-PG and unknown to TMDB.
// Kitsu 49016 maps to TMDB TV 88046 (TV-PG). Kitsu 1 is G, 2 is R, 3 does not exist, 4 is unrated.
func subtitleServer(t *testing.T) (*Server, *subtitleProvider, *upstream) {
	t.Helper()
	up := &upstream{}
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		up.note("tmdb", path)
		up.mu.Lock()
		down, hold, holdAt, held := up.tmdbDown, up.tmdbHold, up.tmdbHoldAt, up.held
		up.mu.Unlock()
		if holdAt == "" {
			holdAt = "/find/"
		}
		if down {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		write := func(s string) { _, _ = w.Write([]byte(s)) }
		if hold != nil && strings.HasPrefix(path, holdAt) {
			if held != nil {
				select {
				case held <- struct{}{}:
				default:
				}
			}
			<-hold
		}
		switch {
		case strings.HasPrefix(path, "/find/"):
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
			case "imdb_id:tt0000709":
				write(`{"tv_results":[{"id":709}]}`)
			case "tvdb_id:7001":
				write(`{"tv_results":[{"id":1396}]}`)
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
		case path == "/tv/701/content_ratings":
			write(tmdbTV(701, "TV-MA"))
		case path == "/tv/1396/content_ratings":
			write(tmdbTV(1396, "TV-MA"))
		case path == "/tv/603/content_ratings":
			write(tmdbTV(603, "TV-Y"))
		case path == "/tv/88046/content_ratings": // what the anime-lists fixture maps Kitsu 49016 to
			write(tmdbTV(88046, "TV-PG"))
		case path == "/tv/709/content_ratings":
			write(`{}`)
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
		case "/series/355480/extended":
			_, _ = w.Write([]byte(`{"status":"success","data":{"id":355480,"name":"S","contentRatings":[{"name":"TV-PG","country":"usa"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tvdbSrv.Close)
	srv.tvdbClient = tvdb.NewClient("test-key", t.TempDir())
	srv.tvdbClient.BaseURL = tvdbSrv.URL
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
	srv.config.SubtitleProviders = []config.SubtitleProvider{{Name: "Subs", URL: "https://subs.example.com/apikey=" + subtitleKey + "/manifest.json"}}
	srv.config.MetadataProfiles = []config.MetadataProfileConfig{
		{Name: "Default"},
		cap13("Kids", false),
		cap13("KidsUnrated", true),
	}
	return srv, provider, up
}

func subtitleRequestCtx(ctx context.Context, srv *Server, stream *auth.Stream, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer inbound-secret")
	req.Header.Set("Cookie", "session=inbound-secret")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	token := ""
	if stream != nil {
		token = stream.Token // fixtures here are not stored records, so it cannot change
	}
	rec := httptest.NewRecorder()
	srv.handleSubtitles(rec, req, stream, token)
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
		rec := httptest.NewRecorder()
		srv.handleSubtitles(rec, req, kidsStream, kidsStream.Token)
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

// A capped stream gets subtitles exactly when playback would let it stream the
// title: the same profile resolution and the same certification lookup
// (buildSearchParamsBase, resolveSearchCertification, Cap.Allows), including
// what each does with a title no source identifies.
func TestHandleSubtitlesFollowPlaybackCertification(t *testing.T) {
	ok, no := http.StatusOK, http.StatusNotFound
	for _, tc := range []struct {
		name    string
		profile string // "" is a stream bound to none
		target  string
		want    int
	}{
		{"uncapped profile, R movie", "Default", "movie/tt0000604", ok},
		{"no profile bound", "", "movie/tt0000604", ok},
		{"binding to a profile that does not exist", "Gone", "movie/tt0000604", ok},

		{"movie within the cap", "Kids", "movie/tt0000603", ok},
		{"movie over the cap", "Kids", "movie/tt0000604", no},
		{"TMDB movie id within the cap", "Kids", "movie/tmdb:603", ok},
		{"TMDB movie id over the cap", "Kids", "movie/tmdb:604", no},
		{"identified but unrated, unrated denied", "Kids", "movie/tt0000605", no},
		{"identified but unrated, unrated allowed", "KidsUnrated", "movie/tt0000605", ok},

		{"unknown title, unrated denied", "Kids", "movie/tt0000999", no},
		{"unknown title, unrated allowed", "KidsUnrated", "movie/tt0000999", ok},
		{"unknown TMDB id, unrated allowed", "KidsUnrated", "movie/tmdb:998", ok},
		{"empty answer, unrated allowed", "KidsUnrated", "movie/tt0000606", ok},
		{"empty answer, unrated denied", "Kids", "movie/tt0000606", no},
		{"answer for another title, unrated allowed", "KidsUnrated", "movie/tt0000608", ok},

		{"series episode within the cap", "Kids", "series/tt0000700:1:2", ok},
		{"series episode over the cap", "Kids", "series/tt0000701:1:2", no},
		{"TMDB series over the cap", "Kids", "series/tmdb:701:3:4", no},
		{"TVDB id TMDB maps to a TV-MA series", "KidsUnrated", "series/tvdb:7001:1:1", no},
		{"TVDB id only TVDB knows", "Kids", "series/tvdb:355480:1:1", ok},

		{"kitsu within the cap", "Kids", "anime/kitsu:1:3", ok},
		{"kitsu over the cap", "Kids", "anime/kitsu:2:1", no},
		{"kitsu unrated, unrated denied", "Kids", "anime/kitsu:4:1", no},
		{"kitsu unrated, unrated allowed", "KidsUnrated", "anime/kitsu:4:1", ok},
		{"kitsu mapped to a TMDB series", "Kids", "anime/kitsu:49016:1", ok},
	} {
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
			if tc.want == no && provider.calls() != 0 {
				t.Fatalf("a denied request reached a provider (%d requests)", provider.calls())
			}
		})
	}
}

// With metadata switched off playback applies no cap, so subtitles do not either.
func TestHandleSubtitlesWithMetadataOffAreUncapped(t *testing.T) {
	srv, _, up := subtitleServer(t)
	off := false
	srv.config.Metadata.Enabled = &off
	if rec := subtitleRequest(srv, kidsStream, "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if n := len(up.all()); n != 0 {
		t.Fatalf("%d metadata lookups for a stream with no cap: %v", n, up.all())
	}
}

// An uncapped stream costs no certification lookups at all.
func TestHandleSubtitlesUncappedStreamsLookNothingUp(t *testing.T) {
	srv, provider, up := subtitleServer(t)
	for _, stream := range []*auth.Stream{openStream, noProfileStream} {
		if rec := subtitleRequest(srv, stream, "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
	}
	if n := len(up.all()); n != 0 || len(provider.resourceRequests()) != 2 {
		t.Fatalf("%d metadata lookups, %d provider lookups: %v", n, len(provider.resourceRequests()), up.all())
	}
}

// A profile renamed in the configuration before the streams that name it: the
// old name no longer resolves, which playback reads as "no profile".
func TestHandleSubtitlesProfileRenamed(t *testing.T) {
	srv, _, _ := subtitleServer(t)
	for i := range srv.config.MetadataProfiles {
		if srv.config.MetadataProfiles[i].Name == "Kids" {
			srv.config.MetadataProfiles[i].Name = "Children"
		}
	}
	if rec := subtitleRequest(srv, profileStream("Children"), "/subtitles/movie/tt0000604.json"); rec.Code != http.StatusNotFound {
		t.Fatalf("renamed profile over the cap: status %d", rec.Code)
	}
	if rec := subtitleRequest(srv, profileStream("Children"), "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
		t.Fatalf("renamed profile within the cap: status %d", rec.Code)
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
		provider.stall, provider.arrived = make(chan struct{}), make(chan struct{}, 8)
		var wg sync.WaitGroup
		t.Cleanup(func() { close(provider.stall); wg.Wait() })
		for range 8 { // occupy every active slot
			wg.Go(func() { subtitleRequest(srv, openStream, "/subtitles/movie/tt0000603.json") })
		}
		arrival := time.After(5 * time.Second) // inside the provider timeout
		for n := range 8 {
			select {
			case <-provider.arrived:
			case <-arrival:
				t.Fatalf("only %d of 8 lookups reached the provider", n)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		rec := subtitleRequestCtx(ctx, srv, openStream, "/subtitles/movie/tt0000603.json")
		if rec.Code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
			t.Fatalf("status %d after %v", rec.Code, time.Since(start))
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
		// One request more than the queue holds: exactly one is turned away while
		// its own context is still live, and only once the other sixteen are queued.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		codes := make(chan int, 17)
		var queued sync.WaitGroup
		t.Cleanup(func() { release(); queued.Wait(); wg.Wait() })
		for range 17 {
			queued.Go(func() { codes <- subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/movie/tt0000603.json").Code })
		}
		select {
		case code := <-codes:
			if code != http.StatusServiceUnavailable {
				t.Fatalf("status %d: slots held by canceled lookups were given away", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("seventeen requests behind eight held slots and none was turned away")
		}
		probe, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		start := time.Now()
		if rec := subtitleRequestCtx(probe, srv, kidsStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusServiceUnavailable || time.Since(start) > time.Second {
			t.Fatalf("status %d after %v, want an immediate refusal from a full queue", rec.Code, time.Since(start))
		}
		if len(codes) != 0 {
			t.Fatalf("%d queued requests finished while every slot was held", len(codes))
		}
		release()
		wg.Wait()
		queued.Wait()
		for range 16 {
			if code := <-codes; code != http.StatusOK {
				t.Fatalf("a queued request ended with %d after the release", code)
			}
		}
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
				srv.subtitlesAllowed(context.Background(), srv.runtime(), stream, "tok-kids", req) // either binding allows this title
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
				if srv.subtitlesAllowed(context.Background(), rt, stream, "tok-kids", subtitles.Request{Type: "movie", ID: "tt0000604"}) {
					t.Error("a title over the cap was allowed")
				}
				if !srv.subtitlesAllowed(context.Background(), rt, stream, "tok-kids", subtitles.Request{Type: "movie", ID: "tt0000603"}) {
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
	if !srv.subtitlesAllowed(context.Background(), rt, stored, "tok-open", req) {
		t.Fatal("a stored stream bound to an uncapped profile was denied")
	}
	if err := srv.streamManager.DeleteStream("open"); err != nil {
		t.Fatal(err)
	}
	if srv.subtitlesAllowed(context.Background(), rt, stored, "tok-open", req) {
		t.Fatal("a stream deleted since it authenticated was allowed")
	}
	if srv.subtitlesAllowed(context.Background(), rt, &auth.Stream{Username: "ghost", Token: "tok-ghost"}, "tok-ghost", req) {
		t.Fatal("a stream that is no record was allowed")
	}
	admin, err := srv.streamManager.AuthenticateToken("admin-token-0123456789", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	if !srv.subtitlesAllowed(context.Background(), rt, admin, adminToken, req) {
		t.Fatal("the admin token's stream was denied")
	}
	if provider.calls() != 0 {
		t.Fatal("authorization alone reached a provider")
	}
}

// CR26: a configuration reload replaces every stream record. A request that
// authenticated against the old record is still a valid stream and is judged by
// the current one; a rotated token is not.
func TestSubtitleAuthorizationSurvivesRecordReplacementAndNotRotation(t *testing.T) {
	srv, _, _ := subtitleDispatch(t)
	srv.config.LoadedPath = filepath.Join(t.TempDir(), "config.json")
	rt := srv.runtime()
	over := subtitles.Request{Type: "movie", ID: "tt0000604"}
	within := subtitles.Request{Type: "movie", ID: "tt0000603"}
	kids, err := srv.streamManager.AuthenticateToken("tok-kids", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	srv.streamManager.SetConfig(srv.config, nil) // the reload: new records for every stream
	if cur, _ := srv.streamManager.AuthenticateToken("tok-kids", "admin", "admin-token-0123456789"); cur == kids {
		t.Fatal("the reload kept the old record")
	}
	if !srv.subtitlesAllowed(context.Background(), rt, kids, "tok-kids", within) {
		t.Error("a valid stream was denied because a reload replaced its record")
	}
	if srv.subtitlesAllowed(context.Background(), rt, kids, "tok-kids", over) {
		t.Error("the replacement record's cap was not applied")
	}
	if _, err := srv.streamManager.RegenerateToken("kids"); err != nil {
		t.Fatal(err)
	}
	if srv.subtitlesAllowed(context.Background(), rt, kids, "tok-kids", within) {
		t.Error("a rotated token was still accepted")
	}
}

// The administrator's token has no record: it is judged by the Default profile,
// as for playback.
func TestSubtitleAuthorizationAdminUsesTheDefaultProfile(t *testing.T) {
	srv, _, _ := subtitleDispatch(t)
	rt := srv.runtime()
	admin, err := srv.streamManager.AuthenticateToken("admin-token-0123456789", "admin", "admin-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	over := subtitles.Request{Type: "movie", ID: "tt0000604"}
	if !srv.subtitlesAllowed(context.Background(), rt, admin, adminToken, over) {
		t.Fatal("the uncapped Default profile denied the admin")
	}
	for i := range srv.config.MetadataProfiles {
		if srv.config.MetadataProfiles[i].Name == "Default" {
			srv.config.MetadataProfiles[i].MaxCertification = "13"
		}
	}
	if srv.subtitlesAllowed(context.Background(), srv.runtime(), admin, adminToken, over) {
		t.Fatal("the capped Default profile did not apply to the admin")
	}
	if !srv.subtitlesAllowed(context.Background(), srv.runtime(), admin, adminToken, subtitles.Request{Type: "movie", ID: "tt0000603"}) {
		t.Fatal("the capped Default profile denied a title within the cap")
	}
}

// B2: RegenerateToken rewrites Token on the very record AuthenticateToken handed
// out. A request that authenticated with the old token must stay on it: it is
// denied once that token is gone, without ever reading the new one, and the new
// token authorizes as usual. rec is the stored record itself, not a replacement.
func TestSubtitleAuthorizationDeniesATokenRotatedInPlace(t *testing.T) {
	srv, _, provider := subtitleDispatch(t)
	srv.config.LoadedPath = filepath.Join(t.TempDir(), "config.json")
	rec, err := srv.streamManager.AuthenticateToken("tok-open", "admin", adminToken)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := srv.streamManager.RegenerateToken("open")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Token != fresh {
		t.Fatalf("the fixture must rotate the stored record the request holds: Token = %q", rec.Token)
	}
	serve := func(stream *auth.Stream, token string) int {
		req := httptest.NewRequest(http.MethodGet, "/subtitles/movie/tt0000603.json", nil)
		w := httptest.NewRecorder()
		srv.handleSubtitles(w, req, stream, token)
		return w.Code
	}
	if code := serve(rec, "tok-open"); code != http.StatusNotFound {
		t.Fatalf("the request authenticated with the rotated-away token: status %d, want 404", code)
	}
	if provider.calls() != 0 {
		t.Fatalf("a denied request reached a provider (%d requests)", provider.calls())
	}
	again, err := srv.streamManager.AuthenticateToken(fresh, "admin", adminToken)
	if err != nil {
		t.Fatal(err)
	}
	if code := serve(again, fresh); code != http.StatusOK {
		t.Fatalf("the new token: status %d, want 200", code)
	}
	if len(provider.resourceRequests()) != 1 {
		t.Fatalf("the new token's lookup reached the provider %d times", len(provider.resourceRequests()))
	}
}

// B2: rotating a token while requests are authorized must not race with them
// (run with -race): the request's own token is all authorization reads.
func TestSubtitleAuthorizationSurvivesConcurrentRotation(t *testing.T) {
	srv, _, _ := subtitleDispatch(t)
	srv.config.LoadedPath = filepath.Join(t.TempDir(), "config.json")
	rec, err := srv.streamManager.AuthenticateToken("tok-kids", "admin", adminToken)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := srv.streamManager.RegenerateToken("kids"); err != nil {
				t.Error(err)
				return
			}
		}
	})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 100 {
				if srv.subtitlesAllowed(context.Background(), srv.runtime(), rec, "tok-kids", subtitles.Request{Type: "movie", ID: "tt0000604"}) {
					t.Error("a title over the cap was allowed")
				}
			}
		})
	}
	readers.Wait()
	close(stop)
	writer.Wait()
}

// B4: a lookup that takes no context runs to its own end, but once the request is
// canceled no further metadata stage may start: what the held request goes on to
// name (a movie, a series) is not looked up. The held lookups are released only
// after the cancellation, and the admission slot comes back once the request is out.
func TestHandleSubtitlesCancellationStartsNoFurtherMetadataStage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		holdAt string // the TMDB path prefix held
		parked int    // requests that wait there
		want   []string
		never  string // a request that must never be made
	}{
		{"movie, held in Find", "movie/tt0000603", "", 1, []string{"tmdb /find/tt0000603"}, "tmdb /movie/603"},
		{"series, held in Find", "series/tt0000700:1:2", "", 1, []string{"tmdb /find/tt0000700"}, "tmdb /tv/700"},
		{"movie, held in the detail batch", "movie/tt0000603", "/movie/603/", 3, nil, "tmdb /movie/603/release_dates"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, provider, up := subtitleServer(t)
			hold := make(chan struct{})
			up.tmdbHold, up.tmdbHoldAt, up.held = hold, tc.holdAt, make(chan struct{}, 8)
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(hold) }) }
			t.Cleanup(release) // the stub ignores cancellation, so a failed assertion must still let it go
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/"+tc.target+".json") }()
			for range tc.parked {
				select {
				case <-up.held:
				case <-time.After(10 * time.Second):
					t.Fatalf("the lookup never reached the held stage: %v", up.all())
				}
			}
			cancel()
			release()
			var rec *httptest.ResponseRecorder
			select {
			case rec = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the request did not finish after the held lookups were released")
			}
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status %d", rec.Code)
			}
			for _, call := range up.all() {
				if call == tc.never {
					t.Errorf("a metadata stage began after the cancellation: %s (trace %v)", call, up.all())
				}
				if tc.want != nil && !slices.Contains(tc.want, call) {
					t.Errorf("unexpected request %s (trace %v)", call, up.all())
				}
			}
			if tc.want != nil && len(up.all()) != len(tc.want) {
				t.Errorf("trace %v, want exactly %v", up.all(), tc.want)
			}
			if provider.calls() != 0 {
				t.Fatalf("a canceled request reached a provider (%d requests)", provider.calls())
			}
			if rec := subtitleRequest(srv, kidsStream, "/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
				t.Fatalf("an uncancelled request after it: status %d, capacity not recovered", rec.Code)
			}
		})
	}
}

// sqlProbe lets a test watch, and hold, the production stores' SQL. The function
// is registered before the package's database opens (every connection needs it)
// and does nothing unless a test installs a probe and views that call it.
var sqlProbe atomic.Pointer[func(tag string)]

func init() {
	sqlite.MustRegisterScalarFunction("sn_probe", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if fn := sqlProbe.Load(); fn != nil {
			(*fn)(args[0].(string))
		}
		return int64(1), nil
	})
}

// installProbe puts a view named like table over it, so every row the production
// query reads from it passes through sn_probe(tag). It does both steps or
// neither.
func installProbe(db *sql.DB, table, tag string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	for _, stmt := range []string{
		"ALTER TABLE " + table + " RENAME TO " + table + "_real",
		"CREATE VIEW " + table + " AS SELECT * FROM " + table + "_real WHERE sn_probe('" + tag + "', rowid) = 1",
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return tx.Commit()
}

// probeTable installs a probe for the rest of the test.
func probeTable(t *testing.T, db *sql.DB, table, tag string) {
	t.Helper()
	if err := installProbe(db, table, tag); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, stmt := range []string{"DROP VIEW " + table, "ALTER TABLE " + table + "_real RENAME TO " + table} {
			if _, err := db.Exec(stmt); err != nil {
				t.Errorf("%s: %v", stmt, err) // the package's shared database would stay broken
			}
		}
	})
}

// The probe changes a database that other tests share: it is installed whole or
// not at all, and removed when its test ends.
func TestProbeTableLeavesNothingBehind(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec("CREATE TABLE things (v TEXT)"); err != nil {
		t.Fatal(err)
	}
	onlyTheTable := func(when string) {
		t.Helper()
		var got string
		if err := db.QueryRow("SELECT group_concat(type || ' ' || name) FROM sqlite_master").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "table things" {
			t.Fatalf("%s the schema is %q, want only the table", when, got)
		}
	}
	if err := installProbe(db, "things", "'"); err == nil { // the quote breaks CREATE VIEW, after the rename
		t.Fatal("a broken view was accepted")
	}
	onlyTheTable("after a failed setup")
	t.Run("installed", func(t *testing.T) { probeTable(t, db, "things", "ok") })
	onlyTheTable("after cleanup")
}

// B4: the anime-lists lookup and Kitsu's persistent cache are SQL reads that take
// no context. When the request is canceled while the lookup is held, the
// request must not go on to start the cache read (or anything after it); the
// lookup still finishes, the slot comes back, and an uncancelled anime request
// still resolves through both reads.
func TestHandleSubtitlesCancellationAfterTheAnimeMappingQueryStartsNoCacheQuery(t *testing.T) {
	srv, provider, up := subtitleServer(t)
	mgr, err := persistence.GetManager(testDataDir)
	if err != nil {
		t.Fatal(err)
	}
	store := mgr.MetadataCacheStore()
	metacache.New(store, "kitsu").Put("/anime/49016?include=mappings", []byte(`{"data":{"id":"49016","attributes":{"canonicalTitle":"A","ageRating":"G","showType":"TV"}}}`), time.Hour)
	// A cache of its own: the seeding one holds the body in memory and would never read it back.
	srv.kitsuClient = kitsu.NewClientWithCache(&http.Client{}, metacache.New(store, "kitsu"))
	srv.kitsuClient.BaseURL = "http://127.0.0.1:1" // unreachable: any request that gets this far fails the counts below

	db, err := sql.Open("sqlite", filepath.Join(testDataDir, "streamnzb.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	probeTable(t, db, "metadata_cache", "cache")
	probeTable(t, db, "anime_mappings", "mapping")

	var mu sync.Mutex
	var seen []string
	started := make(chan struct{})
	hold := make(chan struct{})
	var holdOnce, startOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release) // a failed assertion must still let the held query go
	probe := func(tag string) {
		mu.Lock()
		seen = append(seen, tag)
		mu.Unlock()
		if tag == "mapping" {
			holdOnce.Do(func() {
				startOnce.Do(func() { close(started) })
				<-hold
			})
		}
	}
	sqlProbe.Store(&probe)
	t.Cleanup(func() { sqlProbe.Store(nil) })
	queries := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(seen) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- subtitleRequestCtx(ctx, srv, kidsStream, "/subtitles/anime/kitsu:49016:1.json") }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatalf("the request never reached the anime mapping query: %v", queries())
	}
	cancel()
	release()
	var rec *httptest.ResponseRecorder
	select {
	case rec = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not finish after the held query was released")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d", rec.Code)
	}
	if got := queries(); !slices.Equal(got, []string{"mapping"}) {
		t.Errorf("SQL reads %v, want only the mapping query: nothing may start after the cancellation", got)
	}
	if calls := up.all(); len(calls) != 0 {
		t.Errorf("metadata requests after the cancellation: %v", calls)
	}
	if provider.calls() != 0 {
		t.Fatalf("a canceled request reached a provider (%d requests)", provider.calls())
	}

	// Capacity is back, and an uncancelled request still reads the mapping, then the cache.
	srv.kitsuClient = kitsu.NewClientWithCache(&http.Client{}, metacache.New(store, "kitsu")) // an empty memory layer again
	srv.kitsuClient.BaseURL = "http://127.0.0.1:1"
	mu.Lock()
	seen = nil
	mu.Unlock()
	if rec := subtitleRequest(srv, kidsStream, "/subtitles/anime/kitsu:49016:1.json"); rec.Code != http.StatusOK {
		t.Fatalf("an uncancelled anime request: status %d", rec.Code)
	}
	if got := queries(); !slices.Equal(got, []string{"mapping", "cache"}) {
		t.Errorf("SQL reads %v, want the mapping query then the cache query", got)
	}
}

// F3: a context canceled during the last movie metadata batch is an error, not
// a set of parameters.
func TestSearchParamsReportCancellationDuringTheFinalMovieBatch(t *testing.T) {
	srv, _, up := subtitleServer(t)
	hold := make(chan struct{})
	up.tmdbHold, up.tmdbHoldAt, up.held = hold, "/movie/603/", make(chan struct{}, 8)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := srv.buildSearchParamsBaseCtx(ctx, "movie", "tt0000603", nil)
		done <- err
	}()
	select {
	case <-up.held:
	case <-time.After(10 * time.Second):
		t.Fatalf("the lookup never reached the detail batch: %v", up.all())
	}
	cancel()
	release()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the lookup did not finish")
	}
}
