package stremio

import (
	"context"
	"errors"
	"fmt"
	"net"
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
)

var filmographyStream = &auth.Stream{Username: "test-stream", MetadataProfileName: "Default"}

// filmographyCredits credits person 500 with, most popular first:
//   - 603, a movie, as cast and again as crew;
//   - 88046, an anime series the anime lists place by its TVDB id (355480 ->
//     Kitsu 49016);
//   - 1396, a series whose TVDB id the lists do not carry;
//   - 129, an anime film the lists carry, which keeps its IMDb id;
//   - 700, a movie TMDB knows no IMDb id for;
//   - 701, a movie whose external ids cannot be read;
//   - 702, an adult movie; 703, a movie with no title; 0, no id.
const filmographyCredits = `{
	"cast":[
		{"id":603,"media_type":"movie","title":"The Matrix","release_date":"1999-03-31","poster_path":"/m.jpg","popularity":90},
		{"id":88046,"media_type":"tv","name":"Fire Force","first_air_date":"2019-07-06","poster_path":"/ff.jpg","popularity":80},
		{"id":1396,"media_type":"tv","name":"Breaking Bad","first_air_date":"2008-01-20","poster_path":"/bb.jpg","popularity":70},
		{"id":129,"media_type":"movie","title":"Spirited Away","release_date":"2001-07-20","poster_path":"/sa.jpg","popularity":60},
		{"id":702,"media_type":"movie","title":"Adult","adult":true,"popularity":99},
		{"id":703,"media_type":"movie","popularity":98},
		{"id":0,"media_type":"movie","title":"No id","popularity":97}],
	"crew":[
		{"id":603,"media_type":"movie","title":"The Matrix","release_date":"1999-03-31","poster_path":"/m.jpg","popularity":90,"job":"Producer"},
		{"id":700,"media_type":"movie","title":"Indie","release_date":"2010-01-01","poster_path":"/i.jpg","popularity":50},
		{"id":701,"media_type":"movie","title":"Unreadable","release_date":"2011-01-01","poster_path":"/u.jpg","popularity":40}]}`

// filmographyTMDB answers the credits above, their ids and their ratings, and
// counts what it is asked.
func filmographyTMDB(paths *sync.Map) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, _ := paths.LoadOrStore(r.URL.Path, new(atomic.Int32))
		n.(*atomic.Int32).Add(1)
		switch r.URL.Path {
		case "/person/500/combined_credits":
			_, _ = w.Write([]byte(filmographyCredits))
		case "/movie/603/external_ids":
			_, _ = w.Write([]byte(`{"id":603,"imdb_id":"tt0133093"}`))
		case "/tv/88046/external_ids":
			_, _ = w.Write([]byte(`{"id":88046,"imdb_id":"tt9307686","tvdb_id":355480}`))
		case "/tv/1396/external_ids":
			_, _ = w.Write([]byte(`{"id":1396,"imdb_id":"tt0903747","tvdb_id":81189}`))
		case "/movie/129/external_ids":
			_, _ = w.Write([]byte(`{"id":129,"imdb_id":"tt0245429"}`))
		case "/movie/700/external_ids":
			_, _ = w.Write([]byte(`{"id":700,"imdb_id":null}`))
		case "/movie/603/release_dates":
			_, _ = w.Write([]byte(`{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]}`))
		case "/movie/129/release_dates":
			_, _ = w.Write([]byte(`{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"PG"}]}]}`))
		case "/movie/700/release_dates":
			_, _ = w.Write([]byte(`{"results":[]}`))
		case "/tv/1396/content_ratings":
			_, _ = w.Write([]byte(`{"results":[{"iso_3166_1":"US","rating":"TV-MA"}]}`))
		case "/person/404/combined_credits":
			http.NotFound(w, r)
		default:
			http.Error(w, "unavailable", http.StatusInternalServerError)
		}
	}
}

// filmographyKitsu rates Kitsu 49016 PG.
func filmographyKitsu(calls *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/anime/49016" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"id":"49016","type":"anime","attributes":{"canonicalTitle":"Enen no Shouboutai","ageRating":"PG"}}}`))
	}
}

func hits(paths *sync.Map, path string) int32 {
	if n, ok := paths.Load(path); ok {
		return n.(*atomic.Int32).Load()
	}
	return 0
}

func filmographyServer(t *testing.T, paths *sync.Map, kitsuCalls *atomic.Int32) *Server {
	t.Helper()
	srv := metaTestServer(t, filmographyTMDB(paths), nil, filmographyKitsu(kitsuCalls))
	srv.animeLists = animeListsStore(t)
	return srv
}

func rowKeys(rows []MetaPreview) []string {
	var keys []string
	for _, row := range rows {
		keys = append(keys, row.Type+"/"+row.ID)
	}
	return keys
}

// Each credit carries the id its catalogs serve it with, most popular first,
// once; a credit whose ids could not be read is left out, never given a
// tmdb: id. An uncapped profile reads no rating.
func TestFilmographyIdentities(t *testing.T) {
	var paths sync.Map
	var kitsuCalls atomic.Int32
	srv := filmographyServer(t, &paths, &kitsuCalls)

	rows, err := filmographyAll(srv, context.Background(), filmographyStream, 500, true, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"movie/tt0133093", "anime/kitsu:49016", "series/tt0903747", "movie/tt0245429", "movie/tmdb:700"}
	if got := rowKeys(rows); !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	if rows[0].Name != "The Matrix" || rows[0].ReleaseInfo != "1999" || !strings.HasSuffix(rows[0].Poster, "/m.jpg") {
		t.Fatalf("row not rendered as a TMDB catalog row: %+v", rows[0])
	}
	for _, path := range []string{"/movie/702/external_ids", "/movie/703/external_ids", "/movie/0/external_ids"} {
		if hits(&paths, path) != 0 {
			t.Fatalf("%s looked up for a credit with nothing to list", path)
		}
	}
	if hits(&paths, "/movie/603/external_ids") != 1 {
		t.Fatal("a title credited twice must be identified once")
	}
	paths.Range(func(key, _ any) bool {
		if p := key.(string); strings.HasSuffix(p, "/release_dates") || strings.HasSuffix(p, "/content_ratings") {
			t.Errorf("uncapped profile read %s", p)
		}
		return true
	})
	if kitsuCalls.Load() != 0 {
		t.Error("uncapped profile read Kitsu")
	}

	movies, _ := filmographyAll(srv, context.Background(), filmographyStream, 500, true, false)
	series, _ := filmographyAll(srv, context.Background(), filmographyStream, 500, false, true)
	if got := rowKeys(movies); !slices.Equal(got, []string{"movie/tt0133093", "movie/tt0245429", "movie/tmdb:700"}) {
		t.Fatalf("movies %v", got)
	}
	if got := rowKeys(series); !slices.Equal(got, []string{"anime/kitsu:49016", "series/tt0903747"}) {
		t.Fatalf("series %v", got)
	}
}

// Before the anime lists load, an anime series keeps the IMDb id the series
// catalogs serve it with.
func TestFilmographyUnmappedAnimeKeepsSeriesIdentity(t *testing.T) {
	var paths sync.Map
	var kitsuCalls atomic.Int32
	srv := filmographyServer(t, &paths, &kitsuCalls)
	srv.animeLists = emptyAnimeLists(t)
	rows, err := filmographyAll(srv, context.Background(), filmographyStream, 500, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowKeys(rows); !slices.Equal(got, []string{"series/tt9307686", "series/tt0903747"}) {
		t.Fatalf("rows %v", got)
	}
}

// Under a cap, a row is kept exactly when the catalogs' own gate keeps it:
// Kitsu's rating for a Kitsu row, TMDB's for the credit's own TMDB id
// otherwise, unrated rows only when the profile allows them.
func TestFilmographyCertificationMatchesCatalogGate(t *testing.T) {
	for _, allowUnrated := range []bool{false, true} {
		var paths sync.Map
		var kitsuCalls atomic.Int32
		srv := filmographyServer(t, &paths, &kitsuCalls)
		all, err := filmographyAll(srv, context.Background(), filmographyStream, 500, true, true)
		if err != nil {
			t.Fatal(err)
		}
		srv.config.MetadataProfiles[0].MaxCertification = "13"
		srv.config.MetadataProfiles[0].AllowUnrated = &allowUnrated
		got, err := filmographyAll(srv, context.Background(), filmographyStream, 500, true, true)
		if err != nil {
			t.Fatal(err)
		}

		cap, _ := capForProfile(&srv.config.MetadataProfiles[0])
		var want []string
		for _, row := range all {
			contentType := "series"
			if row.Type == "movie" {
				contentType = "movie"
			}
			if cap.Allows(srv.previewCertAge(context.Background(), row, contentType, true)) {
				want = append(want, row.Type+"/"+row.ID)
			}
		}
		if !slices.Equal(rowKeys(got), want) {
			t.Fatalf("allowUnrated=%v: rows %v, catalog gate keeps %v", allowUnrated, rowKeys(got), want)
		}
		// R and TV-MA go; Kitsu's PG and TMDB's PG stay; the unrated movie
		// stays only when unrated is allowed.
		expect := []string{"anime/kitsu:49016", "movie/tt0245429"}
		if allowUnrated {
			expect = append(expect, "movie/tmdb:700")
		}
		if !slices.Equal(want, expect) {
			t.Fatalf("allowUnrated=%v: gate keeps %v, want %v", allowUnrated, want, expect)
		}
		if kitsuCalls.Load() == 0 || hits(&paths, "/find/tt0133093") != 0 {
			t.Fatal("Kitsu rows rate through Kitsu, and TMDB rows by their own id without a Find")
		}
	}
}

// At most filmographyCandidates credits are identified, never more than
// externalIDConcurrency at once, and a type not asked for costs nothing.
func TestFilmographyBoundsLookups(t *testing.T) {
	var credits strings.Builder
	credits.WriteString(`{"cast":[`)
	for i := 1; i <= 100; i++ {
		if i > 1 {
			credits.WriteString(",")
		}
		fmt.Fprintf(&credits, `{"id":%d,"media_type":"movie","title":"M%d","poster_path":"/p.jpg","popularity":%d},{"id":%d,"media_type":"tv","name":"S%d","poster_path":"/p.jpg","popularity":%d}`, i, i, 1000-i, i, i, 2000-i)
	}
	credits.WriteString(`]}`)
	var lookups, inflight, peak atomic.Int32
	var tvLookups atomic.Int32
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/person/500/combined_credits":
			_, _ = w.Write([]byte(credits.String()))
		case strings.HasPrefix(r.URL.Path, "/tv/"):
			tvLookups.Add(1)
			http.NotFound(w, r)
		case strings.HasSuffix(r.URL.Path, "/external_ids"):
			lookups.Add(1)
			n := inflight.Add(1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(5 * time.Millisecond)
			inflight.Add(-1)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/movie/"), "/external_ids")
			fmt.Fprintf(w, `{"imdb_id":"tt9%s"}`, id)
		default:
			http.NotFound(w, r)
		}
	}, nil, nil)

	rows, err := filmographyAll(srv, context.Background(), filmographyStream, 500, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != filmographyCandidates || lookups.Load() != filmographyCandidates {
		t.Fatalf("%d rows from %d lookups, want %d", len(rows), lookups.Load(), filmographyCandidates)
	}
	if rows[0].Name != "M1" || rows[len(rows)-1].Name != "M60" {
		t.Fatalf("not the most popular: first %s last %s", rows[0].Name, rows[len(rows)-1].Name)
	}
	if p := peak.Load(); p > externalIDConcurrency {
		t.Fatalf("%d lookups at once, limit %d", p, externalIDConcurrency)
	}
	if tvLookups.Load() != 0 {
		t.Fatal("series credits looked up for a movies-only filmography")
	}
}

func TestFilmographyFailures(t *testing.T) {
	var paths sync.Map
	var kitsuCalls atomic.Int32
	srv := filmographyServer(t, &paths, &kitsuCalls)
	if _, err := filmographyAll(srv, context.Background(), filmographyStream, 404, true, true); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("unknown person: %v", err)
	}
	if _, err := filmographyAll(srv, context.Background(), filmographyStream, 9, true, true); err == nil || errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("failed credits read: %v", err)
	}
	if _, err := filmographyAll(srv, context.Background(), &auth.Stream{Username: "nobody"}, 500, true, true); !errors.Is(err, ErrMetadataDisabled) {
		t.Fatalf("no profile: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A free slot and an ended request are both ready to select, which picks
	// at random: repeated, a dispatcher that ever takes the slot is caught.
	for range 64 {
		if _, err := filmographyAll(srv, ctx, filmographyStream, 500, true, true); err == nil {
			t.Fatal("an ended request must not answer with a partial filmography")
		}
	}
	paths.Range(func(key, _ any) bool {
		if strings.HasSuffix(key.(string), "/external_ids") {
			t.Errorf("an ended request looked up %s", key)
		}
		return true
	})
}

// The profile's catalog filters apply: a title scheduled past the unreleased
// window and, when incomplete rows are hidden, a row with no poster.
func TestFilmographyAppliesCatalogFilters(t *testing.T) {
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/person/500/combined_credits":
			_, _ = w.Write([]byte(`{"cast":[
				{"id":1,"media_type":"movie","title":"Out","release_date":"2001-01-01","poster_path":"/1.jpg","popularity":3},
				{"id":2,"media_type":"movie","title":"Announced","release_date":"2099-01-01","poster_path":"/2.jpg","popularity":2},
				{"id":3,"media_type":"movie","title":"Bare","release_date":"2002-01-01","popularity":1}]}`))
		default:
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/movie/"), "/external_ids")
			fmt.Fprintf(w, `{"imdb_id":"tt000000%s"}`, id)
		}
	}, nil, nil)
	window := config.DefaultUnreleasedWindowDays
	srv.config.MetadataProfiles[0].UnreleasedWindowDays = &window
	show := false
	srv.config.MetadataProfiles[0].HideIncompleteMetadata = &show
	rows, err := filmographyAll(srv, context.Background(), filmographyStream, 500, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := rowKeys(rows); !slices.Equal(got, []string{"movie/tt0000001", "movie/tt0000003"}) {
		t.Fatalf("rows %v", got)
	}
	hide := true
	srv.config.MetadataProfiles[0].HideIncompleteMetadata = &hide
	rows, _ = filmographyAll(srv, context.Background(), filmographyStream, 500, true, false)
	if got := rowKeys(rows); !slices.Equal(got, []string{"movie/tt0000001"}) {
		t.Fatalf("hiding incomplete rows: %v", got)
	}
}

// filmographyAll is the whole filmography: every candidate in one window.
func filmographyAll(srv *Server, ctx context.Context, stream *auth.Stream, personID int, movies, series bool) ([]MetaPreview, error) {
	rows, _, err := srv.Filmography(ctx, stream, personID, movies, series, 0, filmographyCandidates)
	return rows, err
}

// A count reads the credits alone: no title is identified or rated, so a
// title the cap blocks still counts.
func TestFilmographyCountReadsCreditsOnly(t *testing.T) {
	var paths sync.Map
	var kitsuCalls atomic.Int32
	srv := filmographyServer(t, &paths, &kitsuCalls)
	srv.config.MetadataProfiles[0].MaxCertification = "13"
	for _, c := range []struct {
		movies, series bool
		want           int
	}{{true, false, 4}, {false, true, 2}, {true, true, 6}} {
		rows, total, err := srv.Filmography(context.Background(), filmographyStream, 500, c.movies, c.series, 0, 0)
		if err != nil || rows != nil || total != c.want {
			t.Fatalf("movies=%v series=%v: rows %v total %d err %v, want %d", c.movies, c.series, rowKeys(rows), total, err, c.want)
		}
	}
	paths.Range(func(key, _ any) bool {
		if p := key.(string); p != "/person/500/combined_credits" {
			t.Errorf("a count read %s", p)
		}
		return true
	})
	if kitsuCalls.Load() != 0 {
		t.Error("a count read Kitsu")
	}

	// A page under the cap rates only its own titles: The Matrix (R) is the
	// first position, so that page comes back short and the total stays.
	rows, total, err := srv.Filmography(context.Background(), filmographyStream, 500, true, true, 0, 1)
	if err != nil || len(rows) != 0 || total != 6 {
		t.Fatalf("capped first page: rows %v total %d err %v", rowKeys(rows), total, err)
	}
	if hits(&paths, "/movie/603/release_dates") != 1 || hits(&paths, "/tv/1396/content_ratings") != 0 || hits(&paths, "/movie/129/external_ids") != 0 {
		t.Fatal("a page must identify and rate its own titles only")
	}
}

// A lookup that fails costs its own position only: a later page is the same
// titles whatever failed before it, and is read without the earlier ones.
func TestFilmographyPagesByCandidatePosition(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	var paths sync.Map
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		n, _ := paths.LoadOrStore(r.URL.Path, new(atomic.Int32))
		n.(*atomic.Int32).Add(1)
		switch {
		case r.URL.Path == "/person/500/combined_credits":
			_, _ = w.Write([]byte(`{"cast":[` +
				`{"id":1,"media_type":"movie","title":"M1","poster_path":"/p.jpg","popularity":5},` +
				`{"id":2,"media_type":"movie","title":"M2","poster_path":"/p.jpg","popularity":4},` +
				`{"id":3,"media_type":"movie","title":"M3","poster_path":"/p.jpg","popularity":3},` +
				`{"id":4,"media_type":"movie","title":"M4","poster_path":"/p.jpg","popularity":2},` +
				`{"id":5,"media_type":"movie","title":"M5","poster_path":"/p.jpg","popularity":1}]}`))
		case r.URL.Path == "/movie/2/external_ids" && failing.Load():
			http.Error(w, "unavailable", http.StatusInternalServerError)
		default:
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/movie/"), "/external_ids")
			fmt.Fprintf(w, `{"imdb_id":"tt000000%s"}`, id)
		}
	}, nil, nil)
	pageOf := func(start int) []string {
		t.Helper()
		rows, total, err := srv.Filmography(context.Background(), filmographyStream, 500, true, false, start, 2)
		if err != nil || total != 5 {
			t.Fatalf("page %d: total %d err %v", start, total, err)
		}
		return rowKeys(rows)
	}

	if got := pageOf(0); !slices.Equal(got, []string{"movie/tt0000001"}) {
		t.Fatalf("first page while M2 fails: %v", got)
	}
	before := hits(&paths, "/movie/2/external_ids")
	if got := pageOf(2); !slices.Equal(got, []string{"movie/tt0000003", "movie/tt0000004"}) {
		t.Fatalf("second page shifted by the failure: %v", got)
	}
	if hits(&paths, "/movie/2/external_ids") != before || hits(&paths, "/movie/5/external_ids") != 0 {
		t.Fatal("a page looked up titles outside its window")
	}

	failing.Store(false)
	if got := pageOf(0); !slices.Equal(got, []string{"movie/tt0000001", "movie/tt0000002"}) {
		t.Fatalf("first page after recovery: %v", got)
	}
	if got := pageOf(4); !slices.Equal(got, []string{"movie/tt0000005"}) {
		t.Fatalf("last page: %v", got)
	}
}

// Once the deadline passes, no lookup waits for a slot and starts: only the
// externalIDConcurrency already sent run, though they cannot be cancelled.
func TestFilmographySlotWaitEndsAtDeadline(t *testing.T) {
	var credits strings.Builder
	credits.WriteString(`{"cast":[`)
	for i := 1; i <= 20; i++ {
		if i > 1 {
			credits.WriteString(",")
		}
		fmt.Fprintf(&credits, `{"id":%d,"media_type":"movie","title":"M%d","popularity":%d}`, i, i, 100-i)
	}
	credits.WriteString(`]}`)
	entered := make(chan struct{}, 20)
	release := make(chan struct{})
	var started atomic.Int32
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/person/500/combined_credits" {
			_, _ = w.Write([]byte(credits.String()))
			return
		}
		started.Add(1)
		entered <- struct{}{}
		<-release
		_, _ = w.Write([]byte(`{"imdb_id":null}`))
	}, nil, nil)
	// Registered after metaTestServer's cleanup, so it runs first: a test
	// failing before the release never leaves Close waiting on handlers.
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := srv.Filmography(ctx, filmographyStream, 500, true, false, 0, 20)
		done <- err
	}()
	// Every slot is taken, so the dispatcher is waiting for one.
	for range externalIDConcurrency {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("lookups never filled the slots")
		}
	}
	// The deadline passes, then the slots free: a dispatcher that still
	// takes a freed slot would start a ninth lookup.
	cancel()
	releaseAll()
	if err := <-done; err == nil {
		t.Fatal("a filmography past its deadline must not answer")
	}
	if n := started.Load(); n != externalIDConcurrency {
		t.Fatalf("%d lookups started, want the %d in flight at the deadline", n, externalIDConcurrency)
	}
}

// Rows get the profile's poster overlay as catalog rows do: an IMDb-keyed row
// takes the overlay the service has, keeps its own poster when the service
// has none, and a tmdb: row is never probed. A count probes nothing.
func TestFilmographyAppliesPosterOverlays(t *testing.T) {
	var probes atomic.Int32
	overlays := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		if strings.Contains(r.URL.Path, "tt0133093") || strings.Contains(r.URL.Path, "tt0903747") {
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(overlays.Close)
	previous := externalHTTPClient
	externalHTTPClient = func([]*net.IPNet) *http.Client { return overlays.Client() }
	t.Cleanup(func() { externalHTTPClient = previous })

	var paths sync.Map
	var kitsuCalls atomic.Int32
	srv := filmographyServer(t, &paths, &kitsuCalls)
	srv.config.MetadataProfiles[0].PosterURLPattern = overlays.URL + "/poster/{imdb_id}.jpg"
	rows, err := filmographyAll(srv, context.Background(), filmographyStream, 500, true, true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"tt0133093":   overlays.URL + "/poster/tt0133093.jpg",
		"tt0903747":   overlays.URL + "/poster/tt0903747.jpg",
		"tt0245429":   "https://image.tmdb.org/t/p/w500/sa.jpg", // the service has none
		"kitsu:49016": "https://image.tmdb.org/t/p/w500/ff.jpg", // nor for its series' IMDb id
		"tmdb:700":    "https://image.tmdb.org/t/p/w500/i.jpg",  // no IMDb id to ask with
	}
	if len(rows) != len(want) {
		t.Fatalf("rows %v", rowKeys(rows))
	}
	for _, row := range rows {
		if row.Poster != want[row.ID] {
			t.Errorf("%s poster %q, want %q", row.ID, row.Poster, want[row.ID])
		}
	}
	if n := probes.Load(); n != 4 {
		t.Fatalf("%d overlay probes, want one per IMDb-keyed row (4)", n)
	}

	probes.Store(0)
	if _, total, err := srv.Filmography(context.Background(), filmographyStream, 500, true, true, 0, 0); err != nil || total == 0 {
		t.Fatalf("count: total %d err %v", total, err)
	}
	if probes.Load() != 0 {
		t.Fatal("a count probed the overlay service")
	}
}
