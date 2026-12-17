package stremio

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/animelists"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tmdb"
)

// usePostgresIfConfigured points the package's database (TestMain) at a
// throwaway schema on the server STREAMNZB_TEST_POSTGRES_DSN names, when it is
// set, and returns what drops it. Unset, the database is SQLite.
func usePostgresIfConfigured() (cleanup func()) {
	base := strings.TrimSpace(os.Getenv("STREAMNZB_TEST_POSTGRES_DSN"))
	if base == "" {
		return func() {}
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		panic(err)
	}
	schema := fmt.Sprintf("snzb_stremio_%d_%d", time.Now().UnixNano(), os.Getpid())
	if _, err := admin.Exec(`CREATE SCHEMA "` + schema + `"`); err != nil {
		panic("create schema on STREAMNZB_TEST_POSTGRES_DSN: " + err.Error())
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	persistence.Configure(persistence.Settings{Backend: persistence.BackendPostgres, DSN: base + sep + "search_path=" + schema})
	return func() {
		_, _ = admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
		admin.Close()
	}
}

// testCacheStore is the package database's response cache, as the app's
// clients share it.
func testCacheStore(t *testing.T) *persistence.MetadataCacheStore {
	t.Helper()
	mgr, err := persistence.GetManager(testDataDir)
	if err != nil {
		t.Fatal(err)
	}
	if want := os.Getenv("STREAMNZB_TEST_POSTGRES_DSN") != ""; (mgr.Backend() == persistence.BackendPostgres) != want {
		t.Fatalf("backend %q, want postgres=%v", mgr.Backend(), want)
	}
	return mgr.MetadataCacheStore()
}

// A filmography is built from the answers of the source its request runs
// under, through the persistent response cache the app's clients share: a
// client for another endpoint, or another token, never reads the old
// source's credits or identities, while a rebuilt equivalent client and a
// profile-only reload reuse them. A source that comes back is a new epoch:
// it reads afresh, never what it answered before it left.
func TestFilmographySourceIsolationAcrossReloads(t *testing.T) {
	store := testCacheStore(t)
	token := "isolation-" + t.Name() + time.Now().Format(time.RFC3339Nano) // no rows from earlier runs
	apiA := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 603, "From A", 9) + `]}`}
	apiB := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("tv", 604, "From B", 9) + `]}`,
		imdb: map[string]string{"tv/604": "tt0000777"}}
	srv, stream := filmographyServer(t, apiA)
	srvB, _ := filmographyServer(t, apiB)
	baseA, baseB := srv.tmdbClient.BaseURL, srvB.tmdbClient.BaseURL
	client := func(base, token string) *tmdb.Client { // as the app builds one on every reload
		c := tmdb.NewClientWithCache(token, metacache.New(store, "tmdb"))
		c.BaseURL = base
		return c
	}
	reload := func(c *tmdb.Client, editProfile bool) {
		cfg := srv.config
		if editProfile {
			edited := *cfg
			edited.MetadataProfiles = slices.Clone(cfg.MetadataProfiles)
			cfg = &edited
		}
		srv.Reload(&ServerOptions{Config: cfg, TMDBClient: c})
	}
	list := func(want string, creditsA, idsA, creditsB, idsB int32) {
		t.Helper()
		rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
		if err != nil || strings.Join(rowKeys(rows), ",") != want {
			t.Fatalf("rows %v, err %v, want %s", rowKeys(rows), err, want)
		}
		if got := []int32{apiA.creditCalls.Load(), apiA.idCalls.Load(), apiB.creditCalls.Load(), apiB.idCalls.Load()}; !slices.Equal(got, []int32{creditsA, idsA, creditsB, idsB}) {
			t.Fatalf("A credits/ids, B credits/ids read %v times, want %v", got, []int32{creditsA, idsA, creditsB, idsB})
		}
	}
	rowA, rowB := "movie:tt0000603", "series:tt0000777"

	reload(client(baseA, token), false)
	list(rowA, 1, 1, 0, 0)
	reload(client(baseB, token), false) // another endpoint
	list(rowB, 1, 1, 1, 1)
	reload(client(baseA, token), false) // A again: a new epoch, read afresh
	list(rowA, 2, 2, 1, 1)
	reload(client(baseA, token), false) // rebuilt equivalent: the same epoch, from the cache
	list(rowA, 2, 2, 1, 1)
	reload(client(baseA, token), true) // a profile-only reload
	list(rowA, 2, 2, 1, 1)
	reload(client(baseA, token+"-rotated"), false) // the same endpoint, another token
	list(rowA, 3, 3, 1, 1)
}

// A request whose source is retired while it waits on a Kitsu rating ends
// with an error and lists nothing: neither the old source's credits nor its
// identities are combined with whatever is current afterwards.
func TestFilmographyRetiredWhileRatingAnAnime(t *testing.T) {
	for _, tr := range []struct {
		name  string
		token string
		keeps bool
	}{{"equivalent client", "test-key", true}, {"another token", "another-key", false}} {
		t.Run(tr.name, func(t *testing.T) {
			entered, proceed := make(chan struct{}), make(chan struct{})
			k := &animeKitsu{hold: func(ctx context.Context) {
				close(entered)
				select {
				case <-proceed:
				case <-ctx.Done():
				}
			}}
			srv, stream, _ := mappedServer(t, 1, k, capped13())
			done := make(chan error, 1)
			var rows []MetaPreview
			go func() {
				var err error
				rows, err = srv.Filmography(context.Background(), stream, 7, true, true)
				done <- err
			}()
			<-entered // blocked inside the Kitsu read
			c := tmdb.NewClient(tr.token)
			c.BaseURL = srv.tmdbClient.BaseURL
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: c})
			close(proceed)
			err := <-done
			if tr.keeps {
				if err != nil || strings.Join(rowKeys(rows), ",") != "anime:kitsu:1001" {
					t.Fatalf("rows %v, err %v", rowKeys(rows), err)
				}
				return
			}
			if !errors.Is(err, errFilmographyProvider) || rows != nil {
				t.Fatalf("rows %v, err %v: a retired source must end the request", rowKeys(rows), err)
			}
		})
	}
}

// seriesOnly is a filmography server whose person has the given credits
// (popularity descending in the order given, so the first is the most
// popular), with the anime lists mapping IMDb ids to Kitsu ids as listed. It
// is uncapped: rows are decided by identity alone.
func seriesOnly(t *testing.T, credits []string, mappings ...persistence.AnimeMapping) (*Server, *auth.Stream, *filmographyAPI) {
	t.Helper()
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + strings.Join(credits, ",") + `]}`}
	srv, stream := filmographyServer(t, api)
	store := mappingStoreForTest(t)
	if len(mappings) == 0 { // an imported list that maps none of these
		mappings = []persistence.AnimeMapping{{KitsuID: 1, IMDbID: "tt9999999", EntryType: "TV"}}
	}
	if err := store.Replace(mappings, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.animeLists = animelists.NewStore(store)
	return srv, stream, api
}

// credits builds n credits of one media type with ids from first, each less
// popular than the last, starting at popularity top.
func creditsOf(media string, first, n int, top float64) []string {
	var out []string
	for i := range n {
		out = append(out, credit(media, first+i, fmt.Sprintf("%s %d", media, first+i), top-float64(i)))
	}
	return out
}

// animeFilms maps movie ids first..first+n-1 (IMDb tt<id>) to Kitsu 5000+id.
func animeFilms(first, n int) []persistence.AnimeMapping {
	var out []persistence.AnimeMapping
	for id := first; id < first+n; id++ {
		out = append(out, persistence.AnimeMapping{KitsuID: 5000 + id, IMDbID: fmt.Sprintf("tt%07d", id), EntryType: "Movie"})
	}
	return out
}

// A request for series alone gives the person's series credits the first
// claim on the 60 lookups and fills what is left with movie credits, which
// list only when they resolve to an anime series: popular films cannot crowd
// out the series. Rows keep the popularity order; requests for movies, alone
// or with series, choose as before.
func TestFilmographySeriesOnlyCandidates(t *testing.T) {
	tvKeys := func(first, n int) []string {
		var out []string
		for id := first; id < first+n; id++ {
			out = append(out, fmt.Sprintf("series:tt%07d", id))
		}
		return out
	}
	animeKeys := func(first, n int) []string {
		var out []string
		for id := first; id < first+n; id++ {
			out = append(out, fmt.Sprintf("anime:kitsu:%d", 5000+id))
		}
		return out
	}
	cases := []struct {
		name     string
		credits  []string
		mappings []persistence.AnimeMapping
		want     []string
		ids      int32 // external-id reads
	}{
		{"60 popular films, one series below them",
			append(creditsOf("movie", 1, 60, 1000), credit("tv", 500, "The series", 1)), nil,
			[]string{"series:tt0000500"}, 60},
		{"59 series and several anime films above them",
			append(creditsOf("movie", 1, 5, 1000), creditsOf("tv", 100, 59, 500)...), animeFilms(1, 5),
			append([]string{"anime:kitsu:5001"}, tvKeys(100, 59)...), 60},
		{"60 series and anime films above them",
			append(creditsOf("movie", 1, 5, 1000), creditsOf("tv", 100, 60, 500)...), animeFilms(1, 5),
			tvKeys(100, 60), 60},
		{"more than 60 series",
			creditsOf("tv", 100, 65, 500), nil,
			tvKeys(100, 60), 60},
		{"no series, anime and ordinary films",
			append(creditsOf("movie", 1, 3, 1000), creditsOf("movie", 10, 2, 900)...), animeFilms(1, 3),
			animeKeys(1, 3), 5},
		{"mixed, duplicated and ambiguous",
			[]string{
				credit("movie", 1, "Anime film", 100), credit("movie", 2, "Ordinary film", 90),
				credit("tv", 3, "Series", 80), credit("tv", 3, "Series again", 80),
				credit("movie", 4, "Ambiguous film", 70), credit("tv", 5, "Anime series", 60),
			},
			[]persistence.AnimeMapping{
				{KitsuID: 5001, IMDbID: "tt0000001", EntryType: "Movie"},
				{KitsuID: 5004, IMDbID: "tt0000004", EntryType: "Movie"}, {KitsuID: 6004, IMDbID: "tt0000004", EntryType: "Movie"},
				{KitsuID: 5005, IMDbID: "tt0000005", EntryType: "TV"},
			},
			[]string{"anime:kitsu:5001", "series:tt0000003", "anime:kitsu:5005"}, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, stream, api := seriesOnly(t, c.credits, c.mappings...)
			for range 2 { // the same answer, from the cache the second time
				rows, err := srv.Filmography(context.Background(), stream, 7, false, true)
				if err != nil || !slices.Equal(rowKeys(rows), c.want) {
					t.Fatalf("rows %v, err %v, want %v", rowKeys(rows), err, c.want)
				}
			}
			if api.idCalls.Load() != c.ids || api.creditCalls.Load() != 1 {
				t.Fatalf("%d external-id reads and %d credits reads, want %d and 1", api.idCalls.Load(), api.creditCalls.Load(), c.ids)
			}
		})
	}

	// Movies alone, and movies with series, choose by popularity as before:
	// the 60 films; an anime film is a series row, so never a movie.
	credits := append(creditsOf("movie", 1, 60, 1000), credit("tv", 500, "The series", 1))
	srv, stream, api := seriesOnly(t, credits, animeFilms(1, 1)...)
	rows, err := srv.Filmography(context.Background(), stream, 7, true, false)
	if err != nil || len(rows) != 59 || slices.Contains(rowKeys(rows), "anime:kitsu:5001") || slices.Contains(rowKeys(rows), "series:tt0000500") {
		t.Fatalf("movies alone: %d rows %v, %v", len(rows), rowKeys(rows), err)
	}
	both, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil || len(both) != 60 || rowKeys(both)[0] != "anime:kitsu:5001" || slices.Contains(rowKeys(both), "series:tt0000500") {
		t.Fatalf("movies and series: %d rows %v, %v", len(both), rowKeys(both), err)
	}
	if api.idCalls.Load() != 60 {
		t.Fatalf("%d external-id reads, want the 60 films once", api.idCalls.Load())
	}
}

// A TMDB answer that arrives after its source was retired is not reused when
// the source comes back (A, B, A again): the request it belonged to fails, and
// the returning source's request reads TMDB again, through the persistent
// cache the app's clients share, rather than the identity stored late.
func TestFilmographyLateTMDBAnswerIsNotReused(t *testing.T) {
	store := testCacheStore(t)
	token := "late-" + t.Name() + time.Now().Format(time.RFC3339Nano)
	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 603, "From A", 9) + `]}`}
	api.onIDs = func(context.Context, string) {
		once.Do(func() {
			close(entered)
			<-proceed
		})
	}
	srv, stream := filmographyServer(t, api)
	base := srv.tmdbClient.BaseURL
	reload := func(token string) {
		c := tmdb.NewClientWithCache(token, metacache.New(store, "tmdb"))
		c.BaseURL = base
		srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: c})
	}
	reload(token)
	done := make(chan error, 1)
	go func() {
		_, err := srv.Filmography(context.Background(), stream, 7, true, true)
		done <- err
	}()
	<-entered // A's identity read is in flight
	reload(token + "-b")
	reload(token)
	close(proceed)
	if err := <-done; err == nil {
		t.Fatal("the retired request listed its rows")
	}
	api.handlers.Wait()

	api.imdb = map[string]string{"movie/603": "tt0000999"} // what A answers now
	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil || strings.Join(rowKeys(rows), ",") != "movie:tt0000999" {
		t.Fatalf("A again: rows %v, err %v; want what A answers now, not the late answer", rowKeys(rows), err)
	}
}
