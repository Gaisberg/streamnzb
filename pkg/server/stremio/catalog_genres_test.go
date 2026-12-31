package stremio

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/tmdb"
)

// genreStubTMDB serves the genre lists and one-row listings, recording every
// listing request it gets.
func genreStubTMDB(t *testing.T) (*tmdb.Client, func() []*url.URL) {
	t.Helper()
	var mu sync.Mutex
	var seen []*url.URL
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/genre/movie/list"):
			fmt.Fprint(w, `{"genres":[{"id":28,"name":"Action"},{"id":35,"name":"Comedy"}]}`)
		case strings.HasPrefix(r.URL.Path, "/genre/tv/list"):
			fmt.Fprint(w, `{"genres":[{"id":18,"name":"Drama"}]}`)
		case strings.HasSuffix(r.URL.Path, "/external_ids"):
			fmt.Fprint(w, `{}`)
		default:
			mu.Lock()
			u := *r.URL
			seen = append(seen, &u)
			mu.Unlock()
			fmt.Fprint(w, `{"page":1,"total_pages":1,"total_results":1,"results":[{"id":7,"title":"Row","poster_path":"/row.jpg"}]}`)
		}
	}))
	t.Cleanup(ts.Close)
	client := tmdb.NewClient("test-key")
	client.BaseURL = ts.URL
	return client, func() []*url.URL {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func genreStubKitsu(t *testing.T) (*kitsu.Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"1","attributes":{"canonicalTitle":"Row"}}]}`)
	}))
	t.Cleanup(ts.Close)
	c := kitsu.NewClient(ts.Client())
	c.BaseURL = ts.URL
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func catalogExtra(cat Catalog, name string) (CatalogExtra, bool) {
	for _, extra := range cat.Extra {
		if extra.Name == name {
			return extra, true
		}
	}
	return CatalogExtra{}, false
}

// The reported gap: a client's discover page offers a genre picker only for
// catalogs whose manifest entry declares the genre extra with options.
func TestManifestDeclaresGenreOptions(t *testing.T) {
	logger.Init("ERROR")
	tmdbClient, _ := genreStubTMDB(t)
	kitsuClient, _ := genreStubKitsu(t)
	srv := &Server{tmdbClient: tmdbClient, kitsuClient: kitsuClient}
	profile := &config.MetadataProfileConfig{Catalogs: []config.CatalogToggle{
		{ID: "tmdb.popular.movie", Enabled: true},
		{ID: "tmdb.trending.series", Enabled: true},
		{ID: "tmdb.now_playing.movie", Enabled: true},
		{ID: "kitsu.trending.anime", Enabled: true},
	}}

	want := map[string][]string{
		"tmdb.popular.movie":     {"Action", "Comedy"},
		"tmdb.trending.series":   {"Drama"},
		"tmdb.now_playing.movie": nil,
	}
	for _, cat := range NewManifest("1.0.0").ForProfile(profile, srv.catalogGenreOptions(profile)).Catalogs {
		extra, ok := catalogExtra(cat, "genre")
		if cat.ID == "kitsu.trending.anime" {
			if !ok || !slices.Contains(extra.Options, "Slice of Life") {
				t.Errorf("%s genre extra = %+v, want the Kitsu categories", cat.ID, extra)
			}
			continue
		}
		if strings.Contains(cat.ID, ".search.") {
			if ok {
				t.Errorf("search carrier %s declares a genre extra", cat.ID)
			}
			continue
		}
		if !slices.Equal(extra.Options, want[cat.ID]) || ok != (want[cat.ID] != nil) {
			t.Errorf("%s genre extra = %+v (declared %v), want options %v", cat.ID, extra, ok, want[cat.ID])
		}
		if extra.IsRequired {
			t.Errorf("%s genre extra is required; the row would vanish from the board", cat.ID)
		}
	}
}

func TestManifestOmitsGenreExtraWithoutTMDB(t *testing.T) {
	srv := &Server{}
	profile := &config.MetadataProfileConfig{Catalogs: []config.CatalogToggle{{ID: "tmdb.popular.movie", Enabled: true}}}
	for _, cat := range NewManifest("1.0.0").ForProfile(profile, srv.catalogGenreOptions(profile)).Catalogs {
		if _, ok := catalogExtra(cat, "genre"); ok {
			t.Errorf("%s declares a genre extra with no TMDB client to name the genres", cat.ID)
		}
	}
}

func TestParseCatalogPathReadsGenre(t *testing.T) {
	cases := []struct {
		path        string
		id          string
		genre, srch string
		skip        int
	}{
		{"/catalog/movie/tmdb.popular.movie/genre=Science%20Fiction&skip=20.json", "tmdb.popular.movie", "Science Fiction", "", 20},
		// TMDB's own series genres: an encoded "&" belongs to the value.
		{"/catalog/series/tmdb.trending.series/genre=Action%20%26%20Adventure&skip=20.json", "tmdb.trending.series", "Action & Adventure", "", 20},
		// An encoded "/" must not split the extra off from the id.
		{"/catalog/movie/tmdb.popular.movie/genre=Sci%2FFi.json", "tmdb.popular.movie", "Sci/Fi", "", 0},
		{"/catalog/movie/tmdb.search.movie/search=tom%20%26%20jerry.json", "tmdb.search.movie", "", "tom & jerry", 0},
	}
	for _, tc := range cases {
		req, ok := parseCatalogPath(tc.path)
		if !ok || req.ID != tc.id || req.Genre != tc.genre || req.Search != tc.srch || req.Skip != tc.skip {
			t.Errorf("parseCatalogPath(%q) = %+v, %v", tc.path, req, ok)
		}
	}
}

func TestStripTokenSegmentKeepsEscapedForm(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/tok123/catalog/series/x/genre=Action%20%26%20Adventure.json", nil)
	stripTokenSegment(r.URL)
	if r.URL.Path != "/catalog/series/x/genre=Action & Adventure.json" {
		t.Errorf("Path = %q", r.URL.Path)
	}
	if got := r.URL.EscapedPath(); got != "/catalog/series/x/genre=Action%20%26%20Adventure.json" {
		t.Errorf("EscapedPath = %q; the encoded & was lost with the token", got)
	}
	r = httptest.NewRequest(http.MethodGet, "/tok123", nil)
	stripTokenSegment(r.URL)
	if r.URL.Path != "/" || r.URL.EscapedPath() != "/" {
		t.Errorf("token-only path stripped to %q / %q, want /", r.URL.Path, r.URL.EscapedPath())
	}
}

// End to end through the handler: the token is stripped the way SetupRoutes
// strips it, and the "&" genre reaches TMDB discover as its id.
func TestCatalogHandlerServesAmpersandGenre(t *testing.T) {
	var mu sync.Mutex
	var discover []string
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/genre/tv/list":
			fmt.Fprint(w, `{"genres":[{"id":10759,"name":"Action & Adventure"},{"id":28,"name":"Action"}]}`)
		case r.URL.Path == "/discover/tv":
			mu.Lock()
			discover = append(discover, r.URL.Query().Get("with_genres"))
			mu.Unlock()
			fmt.Fprint(w, `{"page":1,"total_pages":1,"results":[{"id":1,"name":"Show","poster_path":"/p.jpg"}]}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}, nil, nil)
	req := streamTestRequest(http.MethodGet, "/tok123/catalog/series/tmdb.trending.series/genre=Action%20%26%20Adventure.json")
	stripTokenSegment(req.URL)
	rec := httptest.NewRecorder()
	srv.handleCatalog(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(discover, []string{"10759"}) {
		t.Fatalf("discover with_genres = %v, want [10759] (Action & Adventure)", discover)
	}
}

// A slow TMDB must not hold the manifest hostage: past the budget the rows
// are declared without a genre picker, and the manifest is still prompt.
func TestManifestGenreOptionsBoundedBySlowTMDB(t *testing.T) {
	logger.Init("ERROR")
	old := manifestGenreBudget
	manifestGenreBudget = 20 * time.Millisecond
	t.Cleanup(func() { manifestGenreBudget = old })

	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		fmt.Fprint(w, `{"genres":[{"id":28,"name":"Action"}]}`)
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(release) }) // runs before ts.Close
	client := tmdb.NewClient("test-key")
	client.BaseURL = ts.URL
	srv := &Server{tmdbClient: client}
	profile := &config.MetadataProfileConfig{Catalogs: []config.CatalogToggle{
		{ID: "tmdb.popular.movie", Enabled: true},
		{ID: "tmdb.popular.series", Enabled: true},
	}}

	start := time.Now()
	catalogs := NewManifest("1.0.0").ForProfile(profile, srv.catalogGenreOptions(profile)).Catalogs
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("manifest took %v waiting on TMDB genre lists", elapsed)
	}
	for _, cat := range catalogs {
		if _, ok := catalogExtra(cat, "genre"); ok {
			t.Errorf("%s declares a genre extra the slow TMDB never delivered", cat.ID)
		}
	}
}

func TestResolveCatalogDefRejectsGenreOnRowWithoutOne(t *testing.T) {
	profile := &config.MetadataProfileConfig{Catalogs: []config.CatalogToggle{
		{ID: "tmdb.now_playing.movie", Enabled: true},
		{ID: "tmdb.popular.movie", Enabled: true},
	}}
	if _, ok := resolveCatalogDef(profile, catalogRequest{Type: "movie", ID: "tmdb.now_playing.movie", Genre: "Action"}); ok {
		t.Error("a genre request on a row without a genre extra was accepted; it would repeat the unfiltered row")
	}
	if _, ok := resolveCatalogDef(profile, catalogRequest{Type: "movie", ID: "tmdb.popular.movie", Genre: "Action"}); !ok {
		t.Error("a genre request on a genre-capable row was rejected")
	}
}

func TestTMDBGenrePageUsesDiscover(t *testing.T) {
	logger.Init("ERROR")
	cases := []struct {
		catalog string
		want    url.Values
	}{
		{"tmdb.trending.movie", url.Values{"with_genres": {"35"}, "sort_by": {"popularity.desc"}}},
		{"tmdb.top_rated.movie", url.Values{"with_genres": {"35"}, "sort_by": {"vote_average.desc"}, "vote_count.gte": {"200"}}},
		// A genre picked on a purpose-built row narrows it, never escapes it.
		{"tmdb.family.movie", url.Values{"with_genres": {"10751,35"}}},
	}
	for _, tc := range cases {
		t.Run(tc.catalog, func(t *testing.T) {
			client, seen := genreStubTMDB(t)
			srv := &Server{tmdbClient: client}
			def, _ := catalogDefByID(tc.catalog)
			metas, err := srv.buildCatalog(context.Background(), def, catalogRequest{Type: "movie", ID: def.ID, Genre: "comedy", Skip: 20, Profile: &config.MetadataProfileConfig{}})
			if err != nil || len(metas) != 1 {
				t.Fatalf("buildCatalog = %d rows, %v", len(metas), err)
			}
			reqs := seen()
			if len(reqs) != 1 || reqs[0].Path != "/discover/movie" {
				t.Fatalf("listing requests = %v, want one /discover/movie", reqs)
			}
			q := reqs[0].Query()
			if q.Get("page") != "2" {
				t.Errorf("page = %q, want 2", q.Get("page"))
			}
			for key, val := range tc.want {
				if q.Get(key) != val[0] {
					t.Errorf("%s = %q, want %q (query %s)", key, q.Get(key), val[0], reqs[0].RawQuery)
				}
			}
		})
	}
}

func TestTMDBUnknownGenreServesEmptyPage(t *testing.T) {
	logger.Init("ERROR")
	client, seen := genreStubTMDB(t)
	srv := &Server{tmdbClient: client}
	def, _ := catalogDefByID("tmdb.popular.movie")
	metas, err := srv.buildCatalog(context.Background(), def, catalogRequest{Type: "movie", ID: def.ID, Genre: "Komedia", Profile: &config.MetadataProfileConfig{}})
	if err != nil || len(metas) != 0 || len(seen()) != 0 {
		t.Fatalf("unknown genre: %d rows, err %v, %d listing calls; want an empty page and no listing call", len(metas), err, len(seen()))
	}
}

func TestKitsuGenrePageFiltersByCategory(t *testing.T) {
	logger.Init("ERROR")
	client, seen := genreStubKitsu(t)
	srv := &Server{kitsuClient: client}
	def, _ := catalogDefByID("kitsu.top_rated.anime")
	metas, err := srv.buildCatalog(context.Background(), def, catalogRequest{Type: "anime", ID: def.ID, Genre: "Slice of Life", Profile: &config.MetadataProfileConfig{}})
	if err != nil || len(metas) != 1 {
		t.Fatalf("buildCatalog = %d rows, %v", len(metas), err)
	}
	reqs := seen()
	if len(reqs) != 1 {
		t.Fatalf("kitsu requests = %v, want one", reqs)
	}
	q, _ := url.ParseQuery(reqs[0])
	if q.Get("filter[categories]") != "slice-of-life" || q.Get("sort") != "-averageRating" {
		t.Errorf("kitsu query = %s, want the slice-of-life category sorted by rating", reqs[0])
	}
}
