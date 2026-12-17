package stremio_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/server/jellyfin"
	"streamnzb/pkg/server/stremio"
	"streamnzb/pkg/services/metadata/animelists"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tmdb"
)

// This file drives the real addon and the real Jellyfin layer end to end over
// stub providers: a title listed by a library and the same title listed by a
// person's filmography, each read through the public Jellyfin handlers, with
// the play state stored in the real store.

const e2eToken = "tok-living-room-0123456789abcdef"

type e2eStreams struct{}

func (e2eStreams) AuthenticateStream(string, string) (*auth.Stream, error) {
	return nil, errors.New("not used")
}

func (e2eStreams) AuthenticateToken(token, _, _ string) (*auth.Stream, error) {
	if token == e2eToken {
		return &auth.Stream{Username: "living-room", Token: e2eToken, MetadataProfileName: "Default"}, nil
	}
	return nil, errors.New("invalid token")
}

type e2e struct {
	t       *testing.T
	addon   *stremio.Server
	tmdbURL string
	handler http.Handler
	store   *persistence.JellyfinPlaystateStore
	cache   *persistence.MetadataCacheStore
	// source names this test's rows in the metadata cache, whose database the
	// process may share with other tests.
	source string
	// genres is the body the stub serves for the movie and series genre lists.
	genres atomic.Value
	// onCredits, when set, runs when the person's credits are requested,
	// before they are answered; creditsMissing makes that answer a 404.
	// afterFilmography runs when the addon's Filmography has returned, before
	// the Jellyfin layer has done anything with its result.
	onCredits        atomic.Value // func()
	creditsMissing   atomic.Bool
	afterFilmography atomic.Value // func(error)
	// requests lists every path the TMDB stub was asked for.
	reqMu    sync.Mutex
	requests []string
	// onGenre, when set, runs when a genre list is requested, before it is
	// answered; the filmography reads them while rendering its rows, after it
	// has judged them.
	onGenre atomic.Value // func()
	// genreReads counts requests for the genre lists.
	genreReads atomic.Int32
	// certs maps a certification path ("/movie/603/release_dates") to the body
	// the stub answers it with, a title not in it being answered with no
	// rating. idReads counts the requests for each title's external ids.
	certs   atomic.Value // map[string]string
	idReads sync.Map     // path -> *atomic.Int32
	// animeCredits adds the anime credits (e2eAnimeCredits) to the person's.
	// kitsuRatings maps a Kitsu id to the ageRating its record answers (absent
	// is G; "null" is none; "body:..." is the whole response body), kitsuFailing
	// makes its record a 500, and kitsuReads counts the reads of each record.
	animeCredits atomic.Bool
	kitsuRatings atomic.Value // map[string]string
	kitsuFailing atomic.Value // map[string]bool
	kitsuReads   sync.Map     // id -> *atomic.Int32
	lists        *animelists.Store
}

// e2eAnimeCredits are credits the anime lists map (e2eAnimeLists): Spirited
// Away, a film, to Kitsu 176; a series to Kitsu 1555; and a series whose IMDb
// id two Kitsu entries share.
const e2eAnimeCredits = `,
	{"id":129,"media_type":"movie","title":"Spirited Away","popularity":6,"release_date":"2001-07-20","genre_ids":[16]},
	{"id":5555,"media_type":"tv","name":"Mapped Anime","popularity":5,"first_air_date":"2010-04-01","genre_ids":[16]},
	{"id":6666,"media_type":"tv","name":"Ambiguous Anime","popularity":4,"first_air_date":"2012-01-01"}`

const e2eAnimeLists = `[
	{"type":"Movie","kitsu_id":176,"imdb_id":["tt0245429"],"themoviedb_id":{"movie":[129]}},
	{"type":"TV","kitsu_id":1555,"imdb_id":["tt7000001"],"themoviedb_id":{"tv":5555}},
	{"type":"TV","kitsu_id":300,"imdb_id":["tt7000002"],"themoviedb_id":{"tv":6666},"season":{"tvdb":1}},
	{"type":"TV","kitsu_id":301,"imdb_id":["tt7000002"],"themoviedb_id":{"tv":6666},"season":{"tvdb":2}}
]`

func (e *e2e) kitsuReadsOf(id string) int32 {
	if n, ok := e.kitsuReads.Load(id); ok {
		return n.(*atomic.Int32).Load()
	}
	return 0
}

func (e *e2e) record(path string) {
	e.reqMu.Lock()
	e.requests = append(e.requests, path)
	e.reqMu.Unlock()
}

// asked is every path the TMDB stub has been asked for so far.
func (e *e2e) asked() []string {
	e.reqMu.Lock()
	defer e.reqMu.Unlock()
	return slices.Clone(e.requests)
}

// pausingCatalog is the addon with a hook at the moment its Filmography has
// returned and the Jellyfin layer has not yet used the result.
type pausingCatalog struct {
	*stremio.Server
	e *e2e
}

func (c *pausingCatalog) Filmography(ctx context.Context, s *auth.Stream, tmdbID int, movies, series bool) ([]stremio.MetaPreview, error) {
	rows, err := c.Server.Filmography(ctx, s, tmdbID, movies, series)
	if hold, _ := c.e.afterFilmography.Load().(func(error)); hold != nil {
		hold(err)
	}
	return rows, err
}

func (e *e2e) idReadsOf(path string) int32 {
	if n, ok := e.idReads.Load(path); ok {
		return n.(*atomic.Int32).Load()
	}
	return 0
}

// newE2E stubs TMDB (a movie, a series, a person who is credited on both and
// on an anime) and Kitsu (the same anime, as its own library).
// e2eSources numbers the cache sources, so that no two servers of a process,
// repeats of a test included, read each other's cached responses.
var e2eSources atomic.Int32

func newE2E(t *testing.T) *e2e { return newE2EWith(t, config.MetadataProfileConfig{}) }

// newE2EWith is newE2E for a stream whose profile also carries rating's
// certification settings (its name and catalogs are the test's).
func newE2EWith(t *testing.T, rating config.MetadataProfileConfig) *e2e {
	t.Helper()
	e := &e2e{t: t, source: fmt.Sprintf("tmdb-%s-%d", t.Name(), e2eSources.Add(1))}
	e.genres.Store(`{"genres":[{"id":28,"name":"Action"},{"id":18,"name":"Drama"}]}`)
	e.certs.Store(map[string]string{})
	tmdbStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		e.record(p)
		if strings.HasSuffix(p, "/external_ids") {
			n, _ := e.idReads.LoadOrStore(p, new(atomic.Int32))
			n.(*atomic.Int32).Add(1)
		}
		switch {
		case strings.HasSuffix(p, "/release_dates"), strings.HasSuffix(p, "/content_ratings"):
			if body, ok := e.certs.Load().(map[string]string)[p]; ok {
				fmt.Fprint(w, body)
				return
			}
			fmt.Fprint(w, `{"results":[]}`)
		case p == "/person/7/combined_credits":
			if hold, _ := e.onCredits.Load().(func()); hold != nil {
				hold()
			}
			if e.creditsMissing.Load() {
				http.NotFound(w, r)
				return
			}
			anime := ""
			if e.animeCredits.Load() {
				anime = e2eAnimeCredits
			}
			fmt.Fprint(w, `{"id":7,"cast":[
				{"id":603,"media_type":"movie","title":"The Matrix","popularity":9,"release_date":"1999-03-30","genre_ids":[28]},
				{"id":1396,"media_type":"tv","name":"Breaking Bad","popularity":8,"first_air_date":"2008-01-20","genre_ids":[18]},
				{"id":4444,"media_type":"tv","name":"Your Name, the series","popularity":7,"first_air_date":"2016-08-26"}`+anime+`],"crew":[]}`)
		case p == "/movie/129/external_ids":
			fmt.Fprint(w, `{"id":129,"imdb_id":"tt0245429"}`)
		case p == "/tv/5555/external_ids":
			fmt.Fprint(w, `{"id":5555,"imdb_id":"tt7000001"}`)
		case p == "/tv/6666/external_ids":
			fmt.Fprint(w, `{"id":6666,"imdb_id":"tt7000002"}`)
		case p == "/movie/603/external_ids":
			fmt.Fprint(w, `{"id":603,"imdb_id":"tt0133093"}`)
		case p == "/tv/1396/external_ids":
			fmt.Fprint(w, `{"id":1396,"imdb_id":"tt0903747"}`)
		case p == "/tv/4444/external_ids":
			fmt.Fprint(w, `{"id":4444,"imdb_id":"tt5311514"}`)
		case strings.HasSuffix(p, "/external_ids"): // no such record (the other kind of a listed id)
			http.NotFound(w, r)
		case strings.HasPrefix(p, "/find/tt0245429"):
			fmt.Fprint(w, `{"movie_results":[{"id":129}],"tv_results":[]}`)
		case strings.HasPrefix(p, "/find/tt7000001"):
			fmt.Fprint(w, `{"movie_results":[],"tv_results":[{"id":5555}]}`)
		case strings.HasPrefix(p, "/find/tt7000002"):
			fmt.Fprint(w, `{"movie_results":[],"tv_results":[{"id":6666}]}`)
		case strings.HasPrefix(p, "/find/tt0133093"):
			fmt.Fprint(w, `{"movie_results":[{"id":603}]}`)
		case p == "/tv/1396":
			// Details with the appended seasons and ids, which the series page
			// reads in one or two requests.
			fmt.Fprint(w, `{"id":1396,"name":"Breaking Bad","overview":"A teacher.","first_air_date":"2008-01-20","last_air_date":"2013-09-29","status":"Ended","poster_path":"/bb.jpg",
				"external_ids":{"imdb_id":"tt0903747","tvdb_id":81189},
				"content_ratings":{"results":[{"iso_3166_1":"US","rating":"TV-MA"}]},
				"credits":{"cast":[{"id":7,"name":"Keanu Reeves","character":"Walter"}],"crew":[]},
				"seasons":[{"season_number":1}],
				"season/1":{"season_number":1,"episodes":[
					{"episode_number":1,"season_number":1,"name":"Pilot","air_date":"2008-01-20","runtime":58},
					{"episode_number":2,"season_number":1,"name":"Cat's in the Bag...","air_date":"2008-01-27","runtime":48}]}}`)
		case strings.HasPrefix(p, "/find/tt0903747"):
			fmt.Fprint(w, `{"tv_results":[{"id":1396}]}`)
		case p == "/movie/603":
			fmt.Fprint(w, `{"id":603,"title":"The Matrix","imdb_id":"tt0133093","release_date":"1999-03-30","credits":{"cast":[{"id":7,"name":"Keanu Reeves","character":"Neo"}],"crew":[]}}`)
		case strings.HasPrefix(p, "/genre/"):
			e.genreReads.Add(1)
			if hold, _ := e.onGenre.Load().(func()); hold != nil {
				hold()
			}
			fmt.Fprint(w, e.genres.Load().(string))
		case strings.HasPrefix(p, "/trending/movie"), strings.HasSuffix(p, "/movie/popular"), strings.Contains(p, "/movie/"):
			spirited := ""
			if e.animeCredits.Load() { // the TMDB movie library lists the anime film too
				spirited = `,{"id":129,"title":"Spirited Away","release_date":"2001-07-20","poster_path":"/sa.jpg"}`
			}
			fmt.Fprint(w, `{"page":1,"total_pages":1,"results":[{"id":603,"title":"The Matrix","release_date":"1999-03-30","poster_path":"/matrix.jpg"}`+spirited+`]}`)
		case strings.HasPrefix(p, "/trending/tv"), strings.Contains(p, "/tv/"):
			fmt.Fprint(w, `{"page":1,"total_pages":1,"results":[{"id":1396,"name":"Breaking Bad","first_air_date":"2008-01-20","poster_path":"/bb.jpg"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tmdbStub.Close)
	e.kitsuRatings.Store(map[string]string{})
	e.kitsuFailing.Store(map[string]bool{})
	kitsuRecords := map[string]string{"176": `"canonicalTitle":"Sen to Chihiro no Kamikakushi","titles":{"en":"Spirited Away"},"showType":"movie","startDate":"2001-07-20"`,
		"1555": `"canonicalTitle":"Mapped Anime","showType":"TV","startDate":"2010-04-01"`}
	kitsuRating := func(id string) string {
		rating, ok := e.kitsuRatings.Load().(map[string]string)[id]
		switch {
		case !ok:
			return `"G"`
		case rating == "null":
			return rating
		}
		return fmt.Sprintf("%q", rating)
	}
	kitsuStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, _ := strings.CutPrefix(r.URL.Path, "/anime/")
		id, episodes := strings.CutSuffix(rest, "/episodes")
		if record, ok := kitsuRecords[id]; ok {
			if episodes {
				if id == "1555" {
					fmt.Fprint(w, `{"data":[{"attributes":{"canonicalTitle":"Start","number":1}},{"attributes":{"canonicalTitle":"Next","number":2}}]}`)
				} else {
					fmt.Fprint(w, `{"data":[]}`)
				}
				return
			}
			n, _ := e.kitsuReads.LoadOrStore(id, new(atomic.Int32))
			n.(*atomic.Int32).Add(1)
			if e.kitsuFailing.Load().(map[string]bool)[id] {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if body, ok := strings.CutPrefix(e.kitsuRatings.Load().(map[string]string)[id], "body:"); ok {
				_, _ = io.WriteString(w, body)
				return
			}
			fmt.Fprintf(w, `{"data":{"id":%q,"type":"anime","attributes":{%s,"ageRating":%s,"nsfw":false}}}`, id, record, kitsuRating(id))
			return
		}
		// Every listing: the anime library.
		fmt.Fprintf(w, `{"data":[
			{"id":"9","attributes":{"canonicalTitle":"Your Name.","posterImage":{"original":"https://img.test/yn.jpg"}}},
			{"id":"176","attributes":{"canonicalTitle":"Sen to Chihiro no Kamikakushi","titles":{"en":"Spirited Away"},"posterImage":{"original":"https://img.test/sa.jpg"},"ageRating":%s}},
			{"id":"1555","attributes":{"canonicalTitle":"Mapped Anime","posterImage":{"original":"https://img.test/ma.jpg"},"ageRating":%s}}]}`, kitsuRating("176"), kitsuRating("1555"))
	}))
	t.Cleanup(kitsuStub.Close)

	mgr, err := persistence.GetManager("") // the package's shared database (TestMain); rows are told apart by source
	if err != nil {
		t.Fatal(err)
	}
	e.cache = mgr.MetadataCacheStore()
	tmdbClient := tmdb.NewClientWithCache("test-key", metacache.New(e.cache, e.source))
	tmdbClient.BaseURL = tmdbStub.URL
	kitsuClient := kitsu.NewClient(kitsuStub.Client())
	kitsuClient.BaseURL = kitsuStub.URL
	rating.Name = "Default"
	rating.Catalogs = []config.CatalogToggle{
		{ID: "tmdb.trending.movie", Enabled: true},
		{ID: "tmdb.trending.series", Enabled: true},
		{ID: "kitsu.trending.anime", Enabled: true},
	}
	addon := stremio.NewServerForTest([]config.MetadataProfileConfig{rating}, tmdbClient, kitsuClient)
	// The package's one anime-mappings table, replaced by every server built.
	e.lists = animelists.NewStore(mgr.AnimeMappingStore())
	if err := e.lists.Load(strings.NewReader(e2eAnimeLists)); err != nil {
		t.Fatal(err)
	}
	addon.SetAnimeListsForTest(e.lists)

	store := mgr.JellyfinPlaystateStore()
	srv := jellyfin.New(jellyfin.Options{
		ServerID:  func() string { return "srv-e2e" },
		BaseURL:   func() string { return "https://nzb.example" },
		Admin:     func() (string, string, string) { return "admin", "", "tok-admin" },
		Streams:   e2eStreams{},
		Catalog:   &pausingCatalog{Server: addon, e: e},
		Playstate: store,
		Version:   "test",
	})
	e.addon, e.tmdbURL = addon, tmdbStub.URL
	e.handler, e.store = srv.Handler(), store
	return e
}

func (e *e2e) do(method, path string, body ...string) *httptest.ResponseRecorder {
	return e.doCtx(context.Background(), method, path, body...)
}

// doCtx is do for a request that the caller may cancel.
func (e *e2e) doCtx(ctx context.Context, method, path string, body ...string) *httptest.ResponseRecorder {
	var reader io.Reader
	if len(body) > 0 {
		reader = strings.NewReader(body[0])
	}
	req := httptest.NewRequest(method, path, reader).WithContext(ctx)
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", `MediaBrowser Client="Swiftfin", Device="iPhone", DeviceId="dev-1", Version="1.3", Token="`+e2eToken+`"`)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *e2e) get(path string, v any) {
	e.t.Helper()
	rec := e.do(http.MethodGet, path)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		e.t.Fatalf("GET %s: %v: %s", path, err, rec.Body.String())
	}
}

type e2eItem struct {
	Name string
	ID   string
	Type string
}

type e2eList struct{ Items []e2eItem }

// library lists the first page of the library named name.
func (e *e2e) library(name string) []e2eItem {
	e.t.Helper()
	var views e2eList
	e.get("/jellyfin/UserViews", &views)
	for _, v := range views.Items {
		if v.Name == name {
			var list e2eList
			e.get("/jellyfin/Items?ParentId="+v.ID, &list)
			return list.Items
		}
	}
	e.t.Fatalf("no library %q among %v", name, views.Items)
	return nil
}

// person reads the id the movie's own page gives Keanu Reeves.
func (e *e2e) person(movieID string) string {
	e.t.Helper()
	var movie struct{ People []struct{ Name, ID string } }
	e.get("/jellyfin/Items/"+movieID, &movie)
	for _, p := range movie.People {
		if p.Name == "Keanu Reeves" {
			return p.ID
		}
	}
	e.t.Fatalf("the movie page lists no person: %+v", movie.People)
	return ""
}

func (e *e2e) filmography(person string) []e2eItem {
	e.t.Helper()
	var list e2eList
	e.get("/jellyfin/Items?Recursive=true&IncludeItemTypes=Movie,Series&PersonIds="+person, &list)
	return list.Items
}

func find(items []e2eItem, name string) *e2eItem {
	for i := range items {
		if items[i].Name == name {
			return &items[i]
		}
	}
	return nil
}

type e2eUserData struct {
	PlaybackPositionTicks int64
	IsFavorite            bool
	Played                bool
	UnplayedItemCount     int
}

func (e *e2e) userData(id string) e2eUserData {
	e.t.Helper()
	var ud e2eUserData
	e.get("/jellyfin/UserItems/"+id+"/UserData", &ud)
	return ud
}

// send performs a request through the public handler and fails the test on
// anything but a 2xx.
func (e *e2e) send(method, path string, body ...string) {
	e.t.Helper()
	if rec := e.do(method, path, body...); rec.Code/100 != 2 {
		e.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
	}
}

// progress reports a paused play position through the playback-report route,
// as a player does, which is how a resume position is stored.
func (e *e2e) progress(id string, seconds int) {
	e.t.Helper()
	e.send(http.MethodPost, "/jellyfin/Sessions/Playing/Progress",
		fmt.Sprintf(`{"ItemId":%q,"PositionTicks":%d,"IsPaused":true}`, id, int64(seconds)*10_000_000))
}

// favourites lists the ids of the user's favourites of a type.
func (e *e2e) favourites(itemType string) []string {
	e.t.Helper()
	var list e2eList
	e.get("/jellyfin/Items?Recursive=true&IsFavorite=true&IncludeItemTypes="+itemType, &list)
	var ids []string
	for _, item := range list.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func contains(ids []string, id string) bool {
	for _, have := range ids {
		if have == id {
			return true
		}
	}
	return false
}

// A movie reached from a person's filmography is the item the library lists:
// one GUID, so a favourite, a watched mark and a resume position written
// through either entry are read back through the other, by the public
// handlers over the real play-state store. Each write goes through the id the
// other entry gave, in turn.
func TestJellyfinFilmographyMovieIsTheLibraryItem(t *testing.T) {
	e := newE2E(t)
	libMovie := find(e.library("Trending Movies"), "The Matrix")
	if libMovie == nil {
		t.Fatal("the library lists no movie")
	}
	credits := e.filmography(e.person(libMovie.ID))
	filmMovie := find(credits, "The Matrix")
	if filmMovie == nil {
		t.Fatalf("the filmography lists no movie: %v", credits)
	}
	if filmMovie.ID != libMovie.ID || filmMovie.Type != libMovie.Type || filmMovie.Type != "Movie" {
		t.Fatalf("library %+v, filmography %+v", libMovie, filmMovie)
	}
	if fresh := e.userData(libMovie.ID); fresh != (e2eUserData{}) {
		t.Fatalf("a fresh movie has state: %+v", fresh)
	}
	same := func(step string, want e2eUserData) {
		t.Helper()
		fromLibrary, fromFilmography := e.userData(libMovie.ID), e.userData(filmMovie.ID)
		if fromLibrary != want || fromFilmography != want {
			t.Fatalf("%s: library %+v, filmography %+v, want %+v", step, fromLibrary, fromFilmography, want)
		}
	}

	// A resume position reported for the filmography's item shows on the library's.
	e.progress(filmMovie.ID, 90)
	same("resume", e2eUserData{PlaybackPositionTicks: 90 * 10_000_000})
	// A favourite set through the library's item shows on the filmography's, and
	// in the favourites listing.
	e.send(http.MethodPost, "/jellyfin/UserFavoriteItems/"+libMovie.ID)
	same("favourite", e2eUserData{PlaybackPositionTicks: 90 * 10_000_000, IsFavorite: true})
	if !contains(e.favourites("Movie"), filmMovie.ID) {
		t.Fatalf("the favourites listing lacks the movie: %v", e.favourites("Movie"))
	}
	// Watched, set through the filmography's item, clears the position on both.
	e.send(http.MethodPost, "/jellyfin/UserPlayedItems/"+filmMovie.ID)
	same("watched", e2eUserData{IsFavorite: true, Played: true})
	// And undone through the library's.
	e.send(http.MethodDelete, "/jellyfin/UserPlayedItems/"+libMovie.ID)
	e.send(http.MethodDelete, "/jellyfin/UserFavoriteItems/"+libMovie.ID)
	same("cleared", e2eUserData{})
	if contains(e.favourites("Movie"), filmMovie.ID) {
		t.Fatal("the favourites listing still has the movie")
	}
}

// The same for a series and its episodes: the series from either entry has one
// GUID, so has every episode listed under it, and an episode watched or paused
// through one entry is so through the other, as is the series' own favourite
// and its count of unwatched episodes.
func TestJellyfinFilmographySeriesIsTheLibraryItem(t *testing.T) {
	e := newE2E(t)
	libSeries := find(e.library("Trending Series"), "Breaking Bad")
	libMovie := find(e.library("Trending Movies"), "The Matrix")
	if libSeries == nil || libMovie == nil {
		t.Fatal("the libraries list no series or no movie")
	}
	filmSeries := find(e.filmography(e.person(libMovie.ID)), "Breaking Bad")
	if filmSeries == nil {
		t.Fatal("the filmography lists no series")
	}
	if filmSeries.ID != libSeries.ID || filmSeries.Type != libSeries.Type || filmSeries.Type != "Series" {
		t.Fatalf("library %+v, filmography %+v", libSeries, filmSeries)
	}

	episodes := func(seriesID string) []e2eItem {
		t.Helper()
		var list e2eList
		e.get("/jellyfin/Shows/"+seriesID+"/Episodes", &list)
		return list.Items
	}
	fromLibrary, fromFilmography := episodes(libSeries.ID), episodes(filmSeries.ID)
	if len(fromLibrary) != 2 || len(fromFilmography) != 2 {
		t.Fatalf("episodes: library %v, filmography %v", fromLibrary, fromFilmography)
	}
	for i := range fromLibrary {
		if fromLibrary[i] != fromFilmography[i] || fromLibrary[i].Type != "Episode" {
			t.Fatalf("episode %d: library %+v, filmography %+v", i, fromLibrary[i], fromFilmography[i])
		}
	}
	pilot, second := fromFilmography[0], fromLibrary[1]
	state := func(id string, a, b string) e2eUserData {
		t.Helper()
		x, y := e.userData(a), e.userData(b)
		if x != y {
			t.Fatalf("%s: %+v through the library, %+v through the filmography", id, x, y)
		}
		return x
	}

	// One episode watched through the filmography's list, another paused
	// through the library's.
	e.send(http.MethodPost, "/jellyfin/UserPlayedItems/"+pilot.ID)
	e.progress(second.ID, 120)
	if got := state("pilot", fromLibrary[0].ID, fromFilmography[0].ID); !got.Played || got.PlaybackPositionTicks != 0 {
		t.Fatalf("pilot: %+v", got)
	}
	if got := state("second", fromLibrary[1].ID, fromFilmography[1].ID); got.Played || got.PlaybackPositionTicks != 120*10_000_000 {
		t.Fatalf("second: %+v", got)
	}
	// The series carries the count from either entry, and its favourite.
	e.send(http.MethodPost, "/jellyfin/UserFavoriteItems/"+filmSeries.ID)
	got := state("series", libSeries.ID, filmSeries.ID)
	if !got.IsFavorite || got.UnplayedItemCount != 1 {
		t.Fatalf("series: %+v, want a favourite with 1 unwatched episode", got)
	}
	var page struct {
		UserData e2eUserData
	}
	e.get("/jellyfin/Items/"+libSeries.ID, &page)
	if page.UserData != got {
		t.Fatalf("series page through the library: %+v, want %+v", page.UserData, got)
	}
	e.get("/jellyfin/Items/"+filmSeries.ID, &page)
	if page.UserData != got {
		t.Fatalf("series page through the filmography: %+v, want %+v", page.UserData, got)
	}
	if !contains(e.favourites("Series"), libSeries.ID) {
		t.Fatalf("the favourites listing lacks the series: %v", e.favourites("Series"))
	}
}

// REMAINING LIMITATION, kept so it is not forgotten. An anime the anime lists
// do not map by its IMDb id (here "Your Name, the series", whose IMDb id no
// entry carries) is served by the filmography under that IMDb id, while the
// Kitsu library serves the show as "kitsu:9": two GUIDs. A miss in the lists
// is not proof a title is not anime (they are incomplete, and the import keeps
// one IMDb id per entry), and nothing else relates the two, so the divergence
// stays for unmapped titles. Mapped ones share the Kitsu item (below).
func TestJellyfinFilmographyAnimeDivergesFromTheKitsuLibrary(t *testing.T) {
	e := newE2E(t)
	anime := find(e.library("Trending Anime"), "Your Name.")
	person := e.person(find(e.library("Trending Movies"), "The Matrix").ID)
	credited := find(e.filmography(person), "Your Name, the series")
	if anime == nil || credited == nil {
		t.Fatalf("anime %v, credited %v", anime, credited)
	}
	if anime.ID == credited.ID {
		t.Fatal("the divergence is gone for an unmapped anime: update this test and the limitation it documents")
	}
}

// animeE2E is the harness with the anime credits on the person, and the id
// the movie page gives the person (the same on every server; read without a
// cap, which could hide the movie).
func animeE2E(t *testing.T, rating config.MetadataProfileConfig) (*e2e, string) {
	t.Helper()
	open := newE2E(t)
	person := open.person(find(open.library("Trending Movies"), "The Matrix").ID)
	e := newE2EWith(t, rating)
	e.animeCredits.Store(true)
	return e, person
}

func (e *e2e) filmographyOf(person, types string) []e2eItem {
	e.t.Helper()
	var list e2eList
	e.get("/jellyfin/Items?Recursive=true&IncludeItemTypes="+types+"&PersonIds="+person, &list)
	return list.Items
}

func (e *e2e) episodesOf(seriesID string) []e2eItem {
	e.t.Helper()
	var list e2eList
	e.get("/jellyfin/Shows/"+seriesID+"/Episodes", &list)
	return list.Items
}

// sharesState checks that favourite, watched and resume written through one
// GUID read back through the other, for a series and each of its episodes:
// writes alternate between the library's ids and the filmography's.
func (e *e2e) sharesState(libSeries, filmSeries string, libEps, filmEps []e2eItem) {
	t := e.t
	t.Helper()
	same := func(what, a, b string, want e2eUserData) {
		t.Helper()
		x, y := e.userData(a), e.userData(b)
		if x != y || x != want {
			t.Fatalf("%s: library %+v, filmography %+v, want %+v", what, x, y, want)
		}
	}
	last := len(filmEps) - 1
	// Resume through the filmography's last episode, then watched through the
	// library's first.
	e.progress(filmEps[last].ID, 90)
	same("resume", libEps[last].ID, filmEps[last].ID, e2eUserData{PlaybackPositionTicks: 90 * 10_000_000})
	e.send(http.MethodPost, "/jellyfin/UserPlayedItems/"+libEps[0].ID)
	same("watched", libEps[0].ID, filmEps[0].ID, e2eUserData{Played: true})
	if last > 0 {
		same("still paused", libEps[last].ID, filmEps[last].ID, e2eUserData{PlaybackPositionTicks: 90 * 10_000_000})
	}
	// The series' favourite, through the filmography's id.
	e.send(http.MethodPost, "/jellyfin/UserFavoriteItems/"+filmSeries)
	if x, y := e.userData(libSeries), e.userData(filmSeries); x != y || !x.IsFavorite {
		t.Fatalf("series: library %+v, filmography %+v", x, y)
	}
	if !contains(e.favourites("Series"), libSeries) {
		t.Fatalf("the favourites listing lacks the series: %v", e.favourites("Series"))
	}
}

// An anime film the anime lists map to exactly one Kitsu entry (Spirited Away:
// TMDB movie 129, IMDb tt0245429, Kitsu 176) is listed by a filmography as the
// item the Kitsu library lists: the same GUID, a series as the library shows
// it, the same generated episode, and one play state through either.
func TestJellyfinFilmographyAnimeFilmIsTheKitsuLibraryItem(t *testing.T) {
	e, person := animeE2E(t, config.MetadataProfileConfig{})
	lib := find(e.library("Trending Anime"), "Spirited Away")
	film := find(e.filmography(person), "Spirited Away")
	if lib == nil || film == nil {
		t.Fatalf("library %v, filmography %v", lib, film)
	}
	if film.ID != lib.ID || film.Type != "Series" || lib.Type != "Series" {
		t.Fatalf("library %+v, filmography %+v", lib, film)
	}
	libEps, filmEps := e.episodesOf(lib.ID), e.episodesOf(film.ID)
	if len(libEps) != 1 || !slices.Equal(libEps, filmEps) || libEps[0].Type != "Episode" {
		t.Fatalf("episodes: library %v, filmography %v", libEps, filmEps)
	}
	e.sharesState(lib.ID, film.ID, libEps, filmEps)
}

// The same for an anime series (TMDB tv 5555, Kitsu 1555, two episodes).
func TestJellyfinFilmographyAnimeSeriesIsTheKitsuLibraryItem(t *testing.T) {
	e, person := animeE2E(t, config.MetadataProfileConfig{})
	lib := find(e.library("Trending Anime"), "Mapped Anime")
	film := find(e.filmography(person), "Mapped Anime")
	if lib == nil || film == nil {
		t.Fatalf("library %v, filmography %v", lib, film)
	}
	if film.ID != lib.ID || film.Type != "Series" {
		t.Fatalf("library %+v, filmography %+v", lib, film)
	}
	libEps, filmEps := e.episodesOf(lib.ID), e.episodesOf(film.ID)
	if len(libEps) != 2 || !slices.Equal(libEps, filmEps) {
		t.Fatalf("episodes: library %v, filmography %v", libEps, filmEps)
	}
	e.sharesState(lib.ID, film.ID, libEps, filmEps)
}

// What a filmography lists of the anime credits: the mapped ones as Kitsu
// series, an IMDb id two entries share not at all (no entry is picked, and no
// IMDb row stands in), the unmapped anime and the ordinary titles as before.
// The types asked for are the types served: the anime film is a series.
func TestJellyfinFilmographyAnimeIdentitiesAndTypes(t *testing.T) {
	e, person := animeE2E(t, config.MetadataProfileConfig{})
	e.genres.Store(`{"genres":[{"id":28,"name":"Action"},{"id":18,"name":"Drama"},{"id":16,"name":"Animation"}]}`)
	anime := e.library("Trending Anime")
	kitsuID := func(name string) string { return find(anime, name).ID }
	movie := find(e.library("Trending Movies"), "The Matrix").ID
	cases := []struct {
		types string
		want  map[string]string // name -> type
	}{
		{"Movie,Series", map[string]string{"The Matrix": "Movie", "Breaking Bad": "Series", "Your Name, the series": "Series", "Spirited Away": "Series", "Mapped Anime": "Series"}},
		{"Series", map[string]string{"Breaking Bad": "Series", "Your Name, the series": "Series", "Spirited Away": "Series", "Mapped Anime": "Series"}},
		{"Movie", map[string]string{"The Matrix": "Movie"}},
	}
	for _, c := range cases {
		items := e.filmographyOf(person, c.types)
		got := map[string]string{}
		for _, item := range items {
			got[item.Name] = item.Type
		}
		if !maps.Equal(got, c.want) {
			t.Fatalf("%s: listed %v, want %v", c.types, got, c.want)
		}
		for _, name := range []string{"Spirited Away", "Mapped Anime"} {
			if item := find(items, name); item != nil && item.ID != kitsuID(name) {
				t.Fatalf("%s: %s is %s, not the Kitsu item %s", c.types, name, item.ID, kitsuID(name))
			}
		}
		if item := find(items, "The Matrix"); item != nil && item.ID != movie {
			t.Fatalf("%s: The Matrix is %s, not the library's %s", c.types, item.ID, movie)
		}
	}
	// The ambiguous credit was resolved (its IMDb id read) and dropped.
	if e.idReadsOf("/tv/6666/external_ids") == 0 {
		t.Fatal("the ambiguous credit was never looked up")
	}
	// A Kitsu row carries no TMDB genre, though TMDB names the credit's
	// (Animation, set before any list was read and cached); the IMDb rows do.
	var named struct {
		Items []struct {
			Name   string
			Genres []string
		}
	}
	e.get("/jellyfin/Items"+filmographyQuery+person, &named)
	hasGenres := map[string]bool{"The Matrix": true, "Breaking Bad": true}
	for _, item := range named.Items {
		if hasGenres[item.Name] != (len(item.Genres) > 0) {
			t.Fatalf("%s has genres %v", item.Name, item.Genres)
		}
	}
}

// CROSS-CATALOG LIMITATION. The TMDB movie library serves Spirited Away under
// its IMDb id, as a movie, and does not consult the anime lists; the
// filmography and the Kitsu library serve it as Kitsu 176. A unique mapping
// aligns the filmography with the anime catalogs only.
func TestJellyfinFilmographyAnimeFilmDivergesFromTheTMDBLibrary(t *testing.T) {
	e, person := animeE2E(t, config.MetadataProfileConfig{})
	tmdbLib := find(e.library("Trending Movies"), "Spirited Away")
	film := find(e.filmography(person), "Spirited Away")
	if tmdbLib == nil || film == nil {
		t.Fatalf("TMDB library %v, filmography %v", tmdbLib, film)
	}
	if tmdbLib.ID == film.ID || tmdbLib.Type != "Movie" {
		t.Fatal("the TMDB library now serves the anime film as the Kitsu item: update this test and the limitation it documents")
	}
}

// Until the anime lists are imported, a filmography that reaches a title
// fails: a miss then would list an anime under an IMDb id it may not keep.
func TestJellyfinFilmographyFailsBeforeTheAnimeListsAreImported(t *testing.T) {
	e, person := animeE2E(t, config.MetadataProfileConfig{})
	e.addon.SetAnimeListsForTest(animelists.NewStore(nil))
	rec := e.do(http.MethodGet, "/jellyfin/Items"+filmographyQuery+person)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "tt") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

// Under a cap a mapped anime is judged by TMDB first (a title it blocks costs
// no identity read, no mapping and no Kitsu read) and then by Kitsu's own
// rating, read as the anime catalogs read it; a Kitsu failure fails the page.
// Two caps on two servers each get their own answer.
func TestJellyfinFilmographyAnimeCertification(t *testing.T) {
	yes := true
	usPG := `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"PG"}]}]}`
	usR := `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]}`
	tv := func(r string) string { return `{"results":[{"iso_3166_1":"US","rating":"` + r + `"}]}` }
	allTMDB := map[string]string{"/movie/603/release_dates": usPG, "/tv/1396/content_ratings": tv("TV-PG"),
		"/tv/4444/content_ratings": tv("TV-PG"), "/movie/129/release_dates": usPG,
		"/tv/5555/content_ratings": tv("TV-PG"), "/tv/6666/content_ratings": tv("TV-PG")}
	with := func(over map[string]string) map[string]string {
		out := maps.Clone(allTMDB)
		maps.Copy(out, over)
		return out
	}
	cases := []struct {
		name       string
		profile    config.MetadataProfileConfig
		tmdb       map[string]string
		kitsu      map[string]string
		kitsuFail  bool
		status     int
		spirited   bool
		kitsuReads int32 // of Kitsu 176's record
		idReads    int32 // of TMDB 129's external ids
	}{
		{"both allow", config.MetadataProfileConfig{MaxCertification: "13"}, allTMDB, nil, false, 200, true, 1, 1},
		{"TMDB blocks", config.MetadataProfileConfig{MaxCertification: "13"}, with(map[string]string{"/movie/129/release_dates": usR}), nil, false, 200, false, 0, 0},
		{"Kitsu blocks", config.MetadataProfileConfig{MaxCertification: "13"}, allTMDB, map[string]string{"176": "R18"}, false, 200, false, 1, 1},
		{"a looser cap allows", config.MetadataProfileConfig{MaxCertification: "18"}, allTMDB, map[string]string{"176": "R"}, false, 200, true, 1, 1},
		{"Kitsu unrated, not allowed", config.MetadataProfileConfig{MaxCertification: "13"}, allTMDB, map[string]string{"176": "null"}, false, 200, false, 1, 1},
		{"Kitsu unrated, allowed", config.MetadataProfileConfig{MaxCertification: "13", AllowUnrated: &yes}, allTMDB, map[string]string{"176": "null"}, false, 200, true, 1, 1},
		{"Kitsu fails", config.MetadataProfileConfig{MaxCertification: "13", AllowUnrated: &yes}, allTMDB, nil, true, 502, false, 1, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, person := animeE2E(t, c.profile)
			e.certs.Store(c.tmdb)
			if c.kitsu != nil {
				e.kitsuRatings.Store(c.kitsu)
			}
			e.kitsuFailing.Store(map[string]bool{"176": c.kitsuFail})
			before := e.kitsuReadsOf("176") // the library above did not read it: listings carry ratings
			rec := e.do(http.MethodGet, "/jellyfin/Items"+filmographyQuery+person)
			if rec.Code != c.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if c.status == 200 {
				var list e2eList
				if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
					t.Fatal(err)
				}
				if got := find(list.Items, "Spirited Away") != nil; got != c.spirited {
					t.Fatalf("Spirited Away listed %v, want %v: %v", got, c.spirited, list.Items)
				}
				if find(list.Items, "Mapped Anime") == nil {
					t.Fatalf("the other mapped anime is missing: %v", list.Items)
				}
			}
			if got := e.kitsuReadsOf("176") - before; got != c.kitsuReads {
				t.Errorf("Kitsu 176 read %d times, want %d", got, c.kitsuReads)
			}
			if got := e.idReadsOf("/movie/129/external_ids"); got != c.idReads {
				t.Errorf("TMDB 129's ids read %d times, want %d", got, c.idReads)
			}
		})
	}
}

// The rows of a filmography are named with TMDB's genre names, so a genre list
// that is not a list of genres fails the page, on both routes, as any provider
// failure does; it is never cached, a cached copy is replaced by the next valid
// answer, and an empty list is an answer.
func TestJellyfinFilmographyGenreListMustBeValid(t *testing.T) {
	routes := []string{"/jellyfin/Items", "/jellyfin/Users/u/Items"}
	query := "?Recursive=true&IncludeItemTypes=Movie,Series&PersonIds="
	for _, bad := range []string{`{}`, `null`, `{"genres":null}`, `{"genres":[null]}`, `{"genres":[{"id":28}]}`, `{"genres":[]}x`} {
		e := newE2E(t)
		e.genres.Store(bad)
		person := e.person(find(e.library("Trending Movies"), "The Matrix").ID)
		for _, route := range routes {
			if rec := e.do(http.MethodGet, route+query+person); rec.Code != http.StatusBadGateway {
				t.Errorf("%s with the genre list %s: status %d, body %s", route, bad, rec.Code, rec.Body.String())
			}
		}
		if e.cache.Count() != 0 {
			// The libraries and the credits are cached; no genre list may be.
			if body, ok := e.cache.Get(e.source, "/genre/movie/list?"); ok {
				t.Errorf("genre list %s was cached: %s", bad, body)
			}
		}
	}

	e := newE2E(t)
	person := e.person(find(e.library("Trending Movies"), "The Matrix").ID)
	// A copy an earlier run cached, in the database: a miss, replaced by TMDB's answer.
	e.cache.Put(e.source, "/genre/movie/list?", []byte(`{}`), time.Hour)
	e.cache.Put(e.source, "/genre/tv/list?", []byte(`{"genres":null}`), time.Hour)
	for _, route := range routes {
		var list struct {
			Items []struct {
				Name   string
				Genres []string
			}
		}
		e.get(route+query+person, &list)
		if len(list.Items) != 3 || len(list.Items[0].Genres) != 1 || list.Items[0].Genres[0] != "Action" || len(list.Items[1].Genres) != 1 || list.Items[1].Genres[0] != "Drama" {
			t.Fatalf("%s: %+v", route, list.Items)
		}
	}
	if reads := e.genreReads.Load(); reads != 2 {
		t.Fatalf("%d genre list reads, want 2: one per type, then the cache", reads)
	}
	// An empty list is an answer: the rows come back unnamed, not as an error.
	empty := newE2E(t)
	empty.genres.Store(`{"genres":[]}`)
	for _, route := range routes {
		var list e2eList
		empty.get(route+query+empty.person(find(empty.library("Trending Movies"), "The Matrix").ID), &list)
		if len(list.Items) != 3 {
			t.Fatalf("%s with an empty genre list: %v", route, list.Items)
		}
	}
}

// A person's filmography under a rating cap lists the titles the cap allows,
// read through the public handlers, and a title it blocks costs no identity
// lookup, whichever way it is blocked: a rating over the cap, no rating at
// all, or an answer that cannot be told. An answer that cannot be told for any
// title fails the page rather than list a title without it.
func TestJellyfinFilmographyBlockedRatingsCostNoIMDbLookup(t *testing.T) {
	yes := true
	// The person's id is the same on every server: read it from one without a cap.
	person := func() string {
		open := newE2E(t)
		return open.person(find(open.library("Trending Movies"), "The Matrix").ID)
	}()
	const (
		matrix = "/movie/603/release_dates"
		bad    = "/tv/1396/content_ratings"
		anime  = "/tv/4444/content_ratings"
	)
	rated := func(rating string) string {
		return `{"results":[{"iso_3166_1":"US","rating":` + fmt.Sprintf("%q", rating) + `}]}`
	}
	cases := []struct {
		name    string
		profile config.MetadataProfileConfig
		certs   map[string]string
		want    []string
		blocked []string // external-ids paths that must never be read
		status  int
	}{
		{"restricted and unrated are blocked", config.MetadataProfileConfig{MaxCertification: "16"},
			map[string]string{matrix: `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"PG-13"}]}]}`, bad: rated("TV-MA"), anime: rated("TV-14")},
			[]string{"Your Name, the series", "The Matrix"}, []string{"/tv/1396/external_ids"}, 200},
		{"unrated passes where allowed", config.MetadataProfileConfig{MaxCertification: "16", AllowUnrated: &yes},
			map[string]string{matrix: `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]}`, bad: rated("TV-MA")},
			[]string{"Your Name, the series"}, []string{"/movie/603/external_ids", "/tv/1396/external_ids"}, 200},
		{"an answer that cannot be told fails the page", config.MetadataProfileConfig{MaxCertification: "16", AllowUnrated: &yes},
			map[string]string{matrix: `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}`}, nil, nil, 502},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newE2EWith(t, c.profile)
			e.certs.Store(c.certs)
			rec := e.do(http.MethodGet, "/jellyfin/Items?Recursive=true&IncludeItemTypes=Movie,Series&PersonIds="+person)
			if rec.Code != c.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if c.status == 200 {
				var list e2eList
				if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, item := range list.Items {
					got = append(got, item.Name)
				}
				slices.Sort(got)
				slices.Sort(c.want)
				if !slices.Equal(got, c.want) {
					t.Fatalf("listed %v, want %v", got, c.want)
				}
			}
			for _, path := range c.blocked {
				if n := e.idReadsOf(path); n != 0 {
					t.Errorf("%s read %d times for a blocked title", path, n)
				}
			}
			if c.status != 200 {
				// The title whose rating could not be told is never looked up.
				// Others that were already under way when it failed may have
				// been (the first failure stops only what has not started).
				if n := e.idReadsOf("/movie/603/external_ids"); n != 0 {
					t.Errorf("/movie/603/external_ids read %d times for a title whose rating could not be told", n)
				}
			}
		})
	}
}

// A response is built from rows judged under one TMDB source, and is not sent
// once that source has been retired: the page ends as any provider failure
// does, with no items. The retirement here lands while the rows are being
// rendered (the genre names are being read), after the filmography has
// returned them. A reload that keeps the source does not disturb the page. A
// response that has begun to be written cannot be recalled, and this does not
// claim it: see FilmographyHandoff.
func TestJellyfinFilmographyIsNotSentFromARetiredSource(t *testing.T) {
	person := func() string {
		open := newE2E(t)
		return open.person(find(open.library("Trending Movies"), "The Matrix").ID)
	}()
	yes := true
	cases := []struct {
		name   string
		reload func(e *e2e)
		status int
	}{
		{"an equivalent client", func(e *e2e) { e.addon.ReloadTMDBForTest(e.client("test-key")) }, http.StatusOK},
		{"the source changes", func(e *e2e) { e.addon.ReloadTMDBForTest(e.client("another-key")) }, http.StatusBadGateway},
		{"the source is dropped", func(e *e2e) { e.addon.ReloadTMDBForTest(nil) }, http.StatusBadGateway},
		{"the source changes and returns", func(e *e2e) {
			e.addon.ReloadTMDBForTest(e.client("another-key"))
			e.addon.ReloadTMDBForTest(e.client("test-key"))
		}, http.StatusBadGateway},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newE2EWith(t, config.MetadataProfileConfig{MaxCertification: "16", AllowUnrated: &yes})
			reached, proceed := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			e.onGenre.Store(func() {
				if once.CompareAndSwap(false, true) {
					close(reached)
					<-proceed
				}
			})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				done <- e.do(http.MethodGet, "/jellyfin/Items?Recursive=true&IncludeItemTypes=Movie,Series&PersonIds="+person)
			}()
			<-reached // the rows are judged and returned; their genre names are being read
			c.reload(e)
			close(proceed)
			rec := <-done
			if rec.Code != c.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if c.status != http.StatusOK && strings.Contains(rec.Body.String(), "The Matrix") {
				t.Fatalf("a title of a retired source was sent: %s", rec.Body.String())
			}
			if c.status == http.StatusOK && !strings.Contains(rec.Body.String(), "The Matrix") {
				t.Fatalf("the page lost its rows: %s", rec.Body.String())
			}
		})
	}
}

// client is a TMDB client for this server's stub with the given token.
func (e *e2e) client(token string) *tmdb.Client {
	c := tmdb.NewClientWithCache(token, metacache.New(e.cache, e.source))
	c.BaseURL = e.tmdbURL
	return c
}

// filmographyRoutes are the two item-list routes a person's filmography is
// asked on.
var filmographyRoutes = []string{"/jellyfin/Items", "/jellyfin/Users/u/Items"}

const filmographyQuery = "?Recursive=true&IncludeItemTypes=Movie,Series&PersonIds="

// retirements are the changes of the TMDB source a request can meet. retire
// says whether the old request is retired by them, and other is a second
// server whose source answers the person with a filmography.
func retirements(e, other *e2e) []struct {
	name   string
	reload func()
	retire bool
} {
	return []struct {
		name   string
		reload func()
		retire bool
	}{
		{"equivalent source rebuilt", func() { e.addon.ReloadTMDBForTest(e.client("test-key")) }, false},
		{"A to B", func() { e.addon.ReloadTMDBForTest(other.client("test-key")) }, true},
		{"A to B to A", func() {
			e.addon.ReloadTMDBForTest(other.client("test-key"))
			e.addon.ReloadTMDBForTest(e.client("test-key"))
		}, true},
		{"A to unavailable", func() { e.addon.ReloadTMDBForTest(nil) }, true},
		{"A to unavailable to A", func() {
			e.addon.ReloadTMDBForTest(nil)
			e.addon.ReloadTMDBForTest(e.client("test-key"))
		}, true},
	}
}

func personOf(t *testing.T) string {
	open := newE2E(t)
	return open.person(find(open.library("Trending Movies"), "The Matrix").ID)
}

// A credits answer of "no such person" belongs to the source it came from. One
// that arrives after the request's source was retired (source B has the
// person, and lists them) is not "unknown person": the page is an error, never
// an empty success, whichever way the source came back, on both routes. One
// from a source that is still the current one is the empty page it always
// was.
func TestJellyfinFilmographyMissingPersonAfterRetirement(t *testing.T) {
	person := personOf(t)
	for _, route := range filmographyRoutes {
		for _, name := range []string{"equivalent source rebuilt", "A to B", "A to B to A", "A to unavailable", "A to unavailable to A"} {
			t.Run(route+"/"+name, func(t *testing.T) {
				e, other := newE2E(t), newE2E(t) // B answers the person with a filmography
				reached, proceed := make(chan struct{}), make(chan struct{})
				var once atomic.Bool
				e.onCredits.Store(func() {
					if once.CompareAndSwap(false, true) {
						close(reached)
						<-proceed
						e.creditsMissing.Store(true) // A's answer, when it comes: 404
					}
				})
				var c struct {
					reload func()
					retire bool
				}
				for _, r := range retirements(e, other) {
					if r.name == name {
						c.reload, c.retire = r.reload, r.retire
					}
				}
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- e.do(http.MethodGet, route+filmographyQuery+person) }()
				<-reached // A's credits request is held
				c.reload()
				close(proceed)
				rec := <-done
				if c.retire {
					if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), `"Items"`) {
						t.Fatalf("status %d, body %s: a 404 from a retired source is not an unknown person", rec.Code, rec.Body.String())
					}
					if name == "A to B" {
						// B does have the person: a request that begins now lists them.
						if again := e.do(http.MethodGet, route+filmographyQuery+person); again.Code != http.StatusOK || !strings.Contains(again.Body.String(), "The Matrix") {
							t.Fatalf("source B: %d %s", again.Code, again.Body.String())
						}
					}
					return
				}
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
					t.Fatalf("status %d, body %s: a 404 from the current source is an empty page", rec.Code, rec.Body.String())
				}
			})
		}
	}
}

// The answer of "no such person" is committed through the same last look as a
// list: a source retired after the service returned it, before the page is
// written, is an error, on both routes; a reload that keeps the source, a
// cancelled request and a stopped server are handled as they are for a list.
func TestJellyfinFilmographyEmptyPageIsNotSentFromARetiredSource(t *testing.T) {
	person := personOf(t)
	for _, route := range filmographyRoutes {
		for _, name := range []string{"equivalent source rebuilt", "A to B", "A to B to A", "A to unavailable", "A to unavailable to A", "profile-only reload", "request cancelled", "server stopped"} {
			t.Run(route+"/"+name, func(t *testing.T) {
				e, other := newE2E(t), newE2E(t)
				e.creditsMissing.Store(true) // an unknown person, honestly
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				change, retire := func() {}, false
				switch name {
				case "profile-only reload":
					change = func() { e.addon.ReloadTMDBForTest(e.client("test-key")) }
				case "request cancelled":
					change, retire = cancel, true
				case "server stopped":
					change, retire = e.addon.Shutdown, true
				default:
					for _, r := range retirements(e, other) {
						if r.name == name {
							change, retire = r.reload, r.retire
						}
					}
				}
				reached, proceed := make(chan struct{}), make(chan struct{})
				e.afterFilmography.Store(func(err error) {
					if !errors.Is(err, stremio.ErrPersonNotFound) {
						t.Errorf("the service answered %v, want an unknown person", err)
					}
					close(reached)
					<-proceed
				})
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- e.doCtx(ctx, http.MethodGet, route+filmographyQuery+person) }()
				<-reached // the service has answered; the handler has not used it
				change()
				close(proceed)
				rec := <-done
				if retire {
					if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), `"Items"`) {
						t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
					}
					return
				}
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
					t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
				}
			})
		}
	}
}

// With nothing changing, a genuine 404 for the person is the empty page the
// route always answered: 200, no items, a total of zero, the StartIndex asked
// for, the same body an unsupported request is answered with, and nothing was
// asked of TMDB but the credits.
func TestJellyfinFilmographyUnknownPersonIsAnEmptyPage(t *testing.T) {
	person := personOf(t)
	for _, route := range filmographyRoutes {
		e := newE2E(t)
		e.creditsMissing.Store(true)
		rec := e.do(http.MethodGet, route+filmographyQuery+person+"&StartIndex=5&Limit=10")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", route, rec.Code, rec.Body.String())
		}
		var got struct {
			Items            []json.RawMessage
			TotalRecordCount int
			StartIndex       int
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Items) != 0 || got.TotalRecordCount != 0 || got.StartIndex != 5 {
			t.Fatalf("%s: %+v", route, got)
		}
		if rec.Body.String() != e.do(http.MethodGet, route+filmographyQuery+person+"&StartIndex=5&Limit=10&IsPlayed=true").Body.String() {
			t.Errorf("%s: the unknown person's page differs from the empty page of an unsupported request", route)
		}
		if asked := e.asked(); len(asked) != 1 || asked[0] != "/person/7/combined_credits" {
			t.Errorf("%s: TMDB was asked for %v", route, asked)
		}
	}
}

// A request the filmography does not support is answered, empty, before any
// backend is asked: no credits, catalog, identity or certification read, on
// both routes, whatever the rest of the server is doing.
func TestJellyfinFilmographyUnsupportedRequestsAskNothing(t *testing.T) {
	person := personOf(t)
	yes := true
	other := "&PersonIds=" + strings.Replace(person, person[:2], "ff", 1)
	for _, route := range filmographyRoutes {
		e := newE2EWith(t, config.MetadataProfileConfig{MaxCertification: "16", AllowUnrated: &yes})
		e.afterFilmography.Store(func(error) { t.Error("the addon was asked about an unsupported request") })
		for _, q := range []string{
			"&IsPlayed=true", "&Genres=Action", "&Studios=x", "&StudioIds=1", "&Person=x",
			"&StartIndex=1&startindex=2", "&Pers%zzonIds=1",
			other,
			"\x00episodes", // only a type a filmography does not hold
		} {
			target := route + filmographyQuery + person + q
			if q == "\x00episodes" {
				target = route + "?Recursive=true&IncludeItemTypes=Episode&PersonIds=" + person
			}
			rec := e.do(http.MethodGet, target)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
				t.Errorf("%s %s: %d %s", route, q, rec.Code, rec.Body.String())
			}
		}
		if asked := e.asked(); len(asked) != 0 {
			t.Errorf("%s: TMDB was asked for %v for requests the filmography does not support", route, asked)
		}
	}
}

// A mapped anime under a cap is listed only on a complete Kitsu record of the
// title: one that is incomplete, damaged or another record's fails the
// request, whatever the profile allows, for an anime film and an anime
// series alike, so it can never be listed as unrated. Only Kitsu's null
// rating reaches the allow-unrated choice; a label outside Kitsu's enum is an
// answer that cannot be placed, and blocks the title.
func TestJellyfinFilmographyKitsuRecordMustBeComplete(t *testing.T) {
	yes, no := true, false
	rec := func(id, attrs string) string {
		return `body:{"data":{"id":"` + id + `","type":"anime","attributes":` + attrs + `}}`
	}
	malformed := map[string]func(id string) string{
		"attributes null":    func(id string) string { return rec(id, `null`) },
		"attributes missing": func(id string) string { return `body:{"data":{"id":"` + id + `","type":"anime"}}` },
		"data null":          func(string) string { return `body:{"data":null}` },
		"another record":     func(string) string { return rec("1", `{"ageRating":"G","nsfw":false}`) },
		"rating missing":     func(id string) string { return rec(id, `{"nsfw":false}`) },
		"nsfw null":          func(id string) string { return rec(id, `{"ageRating":"G","nsfw":null}`) },
		"rating a number":    func(id string) string { return rec(id, `{"ageRating":0,"nsfw":false}`) },
		"duplicate rating":   func(id string) string { return rec(id, `{"ageRating":"R18","ageRating":"G","nsfw":false}`) },
		"invalid UTF-8":      func(id string) string { return rec(id, "{\"ageRating\":\"R\xff18\",\"nsfw\":false}") },
		"trailing garbage":   func(id string) string { return rec(id, `{"ageRating":"G","nsfw":false}`) + "x" },
		"malformed JSON":     func(id string) string { return `body:{"data":{"id":"` + id + `"` },
	}
	titles := map[string]string{"176": "Spirited Away", "1555": "Mapped Anime"} // a film, a series
	tmdbAllows := map[string]string{                                            // TMDB's side allows both, so Kitsu decides
		"/movie/129/release_dates": `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"PG"}]}]}`,
		"/tv/5555/content_ratings": `{"results":[{"iso_3166_1":"US","rating":"TV-PG"}]}`,
	}
	for _, allow := range []*bool{&yes, &no} {
		profile := config.MetadataProfileConfig{MaxCertification: "13", AllowUnrated: allow}
		for id, title := range titles {
			for name, body := range malformed {
				t.Run(fmt.Sprintf("%s/%s/allow unrated %v", title, name, *allow), func(t *testing.T) {
					e, person := animeE2E(t, profile)
					e.certs.Store(tmdbAllows)
					e.kitsuRatings.Store(map[string]string{id: body(id)})
					if rec := e.do(http.MethodGet, "/jellyfin/Items"+filmographyQuery+person); rec.Code != http.StatusBadGateway {
						t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
					}
				})
			}
			for rating, listed := range map[string]bool{"null": *allow, "X": false, "": false, "G": true} {
				t.Run(fmt.Sprintf("%s/rating %q/allow unrated %v", title, rating, *allow), func(t *testing.T) {
					e, person := animeE2E(t, profile)
					e.certs.Store(tmdbAllows)
					e.kitsuRatings.Store(map[string]string{id: rating})
					if rating == "" {
						e.kitsuRatings.Store(map[string]string{id: rec(id, `{"ageRating":"","nsfw":false}`)})
					}
					var list e2eList
					e.get("/jellyfin/Items"+filmographyQuery+person, &list)
					if got := find(list.Items, title) != nil; got != listed {
						t.Fatalf("%s listed %v, want %v: %v", title, got, listed, list.Items)
					}
				})
			}
		}
	}
}

// A Series-only filmography pages deterministically: one item per page, from
// the start, is the whole list in its order, with the same total on every
// page, and the series credits and anime (series and film) are all there.
func TestJellyfinFilmographySeriesOnlyPages(t *testing.T) {
	e, person := animeE2E(t, config.MetadataProfileConfig{})
	full := e.filmographyOf(person, "Series")
	var names []string
	for _, item := range full {
		names = append(names, item.Name)
	}
	if want := []string{"Breaking Bad", "Your Name, the series", "Spirited Away", "Mapped Anime"}; !slices.Equal(names, want) {
		t.Fatalf("series: %q, want %q", names, want)
	}
	for i := range len(full) + 1 {
		var page struct {
			Items            []e2eItem
			TotalRecordCount int
		}
		e.get(fmt.Sprintf("/jellyfin/Items?Recursive=true&IncludeItemTypes=Series&PersonIds=%s&StartIndex=%d&Limit=1", person, i), &page)
		if page.TotalRecordCount != len(full) {
			t.Fatalf("page %d: total %d, want %d", i, page.TotalRecordCount, len(full))
		}
		if i == len(full) {
			if len(page.Items) != 0 {
				t.Fatalf("past the end: %v", page.Items)
			}
			continue
		}
		if len(page.Items) != 1 || page.Items[0] != full[i] {
			t.Fatalf("page %d: %v, want %v", i, page.Items, full[i])
		}
	}
}
