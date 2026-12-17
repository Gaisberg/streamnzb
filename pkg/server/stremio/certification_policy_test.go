package stremio

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tvdb"
)

// streamAnswer runs /stream/anime/kitsu:1001.json through the public handler
// from any goroutine: its status and the number of streams it answered with.
func streamAnswer(srv *Server, stream *auth.Stream) (int, int) {
	req := httptest.NewRequest(http.MethodGet, "/stream/anime/kitsu:1001.json", nil)
	req = req.WithContext(auth.ContextWithStream(req.Context(), stream))
	rec := httptest.NewRecorder()
	srv.handleStream(rec, req, stream)
	return rec.Code, strings.Count(rec.Body.String(), `"url"`)
}

// sharedTVDB builds TVDB clients for tv as the app does on every reload: a new
// client and memory layer each time, over the one persistent response cache.
// The key is unique to the test, so no rows from earlier runs are read.
func sharedTVDB(t *testing.T, tv *tvdbRatingSource) func(key string) *tvdb.Client {
	store := testCacheStore(t)
	uniq := t.Name() + time.Now().Format(time.RFC3339Nano)
	return func(key string) *tvdb.Client {
		c := tvdb.NewClientWithCache(key+uniq, t.TempDir(), metacache.New(store, "tvdb"))
		c.BaseURL = tv.url
		return c
	}
}

// The TVDB source is retired, and comes back (A, B, A again), while a /stream
// request is reading the anime's TVDB rating under A. That request dispatches
// no indexer search for what the retired epoch decided, and the rating it
// read, which arrives after the source changed, is not what the request of
// the returning source decides on: A now rates the series TV-MA, and that is
// what blocks it, through the persistent cache the app's clients share.
func TestRetiredTVDBRatingNeitherSearchesNorIsReused(t *testing.T) {
	tv := newTVDBRatingSource(t, 0, tvdbPG)
	srv, stream, idx, _ := playbackServer(t, &animeKitsu{}, tv, "tvdb", "kitsu")
	client := sharedTVDB(t, tv)
	srv.tvdbClient = client("a")
	srv.runtimeEpoch()
	reload := func(key string) {
		srv.Reload(&ServerOptions{Config: srv.config, Indexer: idx, TMDBClient: srv.tmdbClient, TVDBClient: client(key)})
	}

	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	tv.onRating.Store(func(context.Context) {
		once.Do(func() {
			close(entered)
			<-proceed
		})
	})
	done := make(chan int, 1)
	go func() {
		_, n := streamAnswer(srv, stream)
		done <- n
	}()
	<-entered // the rating read of epoch A is in flight
	reload("b")
	reload("a")
	close(proceed)
	if n := <-done; n != 0 || idx.searches.Load() != 0 {
		t.Errorf("retired during certification: %d streams, %d indexer searches; want none", n, idx.searches.Load())
	}

	idx.searches.Store(0)
	tv.set(0, tvdbMA)
	if code, n := streamAnswer(srv, stream); code != http.StatusOK || n != 0 || idx.searches.Load() != 0 {
		t.Fatalf("A again, now TV-MA: status %d, %d streams, %d searches; the late answer of the retired epoch decided", code, n, idx.searches.Load())
	}
}

// The TVDB source is retired during the last read of a certification that
// reads nothing after it (Kitsu's rating, for an anime with no TMDB record):
// the decision is complete and allows the title, and it is the check before
// the indexers are asked that keeps it from dispatching a search.
func TestRetiredAfterTheDecisionDispatchesNoSearch(t *testing.T) {
	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var armed atomic.Bool // by the gate's TVDB rating read: the Kitsu read after it is the decision's last
	k := &animeKitsu{hold: func(context.Context) {
		if armed.Load() {
			once.Do(func() {
				close(entered)
				<-proceed
			})
		}
	}}
	tv := newTVDBRatingSource(t, 0, tvdbPG)
	tv.onRating.Store(func(context.Context) { armed.Store(true) })
	srv, stream, idx, api := playbackServer(t, k, tv, "tvdb", "kitsu")
	api.missing["movie/1"] = true // no TMDB record: nothing is read after Kitsu
	srv.runtimeEpoch()
	done := make(chan int, 1)
	go func() {
		_, n := streamAnswer(srv, stream)
		done <- n
	}()
	<-entered
	srv.Reload(&ServerOptions{Config: srv.config, Indexer: idx, TMDBClient: srv.tmdbClient, TVDBClient: tv.client(t, "key-b")})
	close(proceed)
	if n := <-done; n != 0 || idx.searches.Load() != 0 {
		t.Fatalf("retired after the decision: %d streams, %d indexer searches; want none", n, idx.searches.Load())
	}
}

// tightenCap is a reload that changes only the profile's cap: the same TMDB
// and TVDB clients, so the source epoch stays.
func tightenCap(t *testing.T, srv *Server, maxCert string) {
	t.Helper()
	_, before := srv.runtimeEpoch()
	edited := *srv.config
	edited.MetadataProfiles = slices.Clone(srv.config.MetadataProfiles)
	edited.MetadataProfiles[0].MaxCertification = maxCert
	srv.Reload(&ServerOptions{Config: &edited, Indexer: srv.indexer, TMDBClient: srv.tmdbClient, TVDBClient: srv.tvdbClient})
	if _, after := srv.runtimeEpoch(); after != before {
		t.Fatalf("the cap change moved the source epoch %d to %d", before, after)
	}
}

const tvdb14 = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-14"}]}}`

// A cap tightened with the providers unchanged takes back what the looser cap
// authorized: the playlist /stream cached is neither offered nor played, the
// session /play opened is re-certified against the current profile before it
// plays again, and failover from a failed slot does not move to the next
// release of the cached playlist. None of it searches or downloads anything.
func TestTightenedCapRecertifiesSessionsAndFailover(t *testing.T) {
	for _, failover := range []bool{false, true} {
		name := map[bool]string{false: "open session", true: "failover"}[failover]
		t.Run(name, func(t *testing.T) {
			tv := newTVDBRatingSource(t, 0, tvdb14)
			srv, stream, idx, _ := playbackServer(t, &animeKitsu{}, tv, "tvdb", "kitsu")
			srv.config.MetadataProfiles[0].MaxCertification = "18"
			key := StreamSlotKey{StreamID: streamID(stream), ContentType: "anime", ID: "kitsu:1001"}
			if code, n := streamAnswer(srv, stream); code != http.StatusOK || n < 2 {
				t.Fatalf("cap 18, TV-14: status %d, %d streams; want both releases", code, n)
			}
			if _, err := srv.resolveStreamSlot(context.Background(), key, 0, stream); err != nil {
				t.Fatalf("session under cap 18: %v", err)
			}

			tightenCap(t, srv, "13")
			idx.searches.Store(0)
			if _, ok := srv.PlaylistCached(stream, "anime", "kitsu:1001"); ok {
				t.Error("PlaylistCached offered the playlist the looser cap allowed")
			}
			if failover { // slot 0 failed during playback, so /play moves to the next one
				srv.sessionManager.SetSlotFailedDuringPlayback(key.SlotPath(0))
				req := httptest.NewRequest(http.MethodGet, "/play/"+key.SlotPath(0), nil)
				req = req.WithContext(auth.ContextWithStream(req.Context(), stream))
				rec := httptest.NewRecorder()
				srv.handlePlay(rec, req, stream)
				if loc := rec.Header().Get("Location"); strings.Contains(loc, "/play/") {
					t.Errorf("failover under cap 13 moved on to %s", loc)
				}
				if srv.sessionManager.PeekSession(key.SlotPath(1)) != nil {
					t.Error("failover opened a session for the next release")
				}
			} else if code := playRequest(t, srv, stream); code == http.StatusOK || code == http.StatusPartialContent {
				t.Errorf("/play of the open session under cap 13 answered %d", code)
			}
			if s, d := idx.searches.Load(), idx.downloads.Load(); s != 0 || d != 0 {
				t.Fatalf("under cap 13: %d searches, %d NZB downloads; want none", s, d)
			}
			if code, n := streamAnswer(srv, stream); code != http.StatusOK || n != 0 || idx.searches.Load() != 0 {
				t.Fatalf("/stream under cap 13: status %d, %d streams, %d searches", code, n, idx.searches.Load())
			}
		})
	}
}

// filmographyLists runs the filmography of person 7 (TMDB movie 1, the
// anime) and reports whether it lists the anime.
func filmographyLists(t *testing.T, srv *Server, stream *auth.Stream) bool {
	t.Helper()
	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil {
		t.Fatalf("filmography: %v", err)
	}
	return slices.Contains(rowKeys(rows), "anime:kitsu:1001")
}

// An anime mapped to one TMDB record is decided alike by its filmography
// listing, its page, /stream and /play: TMDB's rating restricts in every one
// of them, whichever anime source serves the title. TMDB R with TVDB TV-PG and
// Kitsu G under cap 13 is blocked everywhere, with no indexer search and no
// download, and so is no TMDB rating (unrated, as a filmography has always
// judged it); TMDB PG with the same is allowed everywhere.
func TestTMDBRestrictsAnAnimeEverywhere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tmdb    string
		sources []string
		allowed bool
	}{
		{"TMDB R, TVDB first", "R", []string{"tvdb", "kitsu"}, false},
		{"TMDB R, Kitsu first", "R", []string{"kitsu", "tvdb"}, false},
		{"TMDB R, TVDB only", "R", []string{"tvdb"}, false},
		{"TMDB unrated, TVDB first", "", []string{"tvdb", "kitsu"}, false},
		{"TMDB PG, TVDB first", "PG", []string{"tvdb", "kitsu"}, true},
		{"TMDB PG, Kitsu first", "PG", []string{"kitsu", "tvdb"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, stream, idx, api := playbackServer(t, &animeKitsu{}, newTVDBRatingSource(t, 0, tvdbPG), tc.sources...)
			api.ratings["movie/1"] = tc.tmdb
			if tc.tmdb == "" {
				delete(api.ratings, "movie/1") // TMDB has no rating: unrated, which cap 13 does not allow
			}
			srv.config.MetadataProfiles[0].AnimeSources = tc.sources
			stream.MetadataProfileName = "Default"

			sameEverywhere(t, srv, stream, idx, tc.allowed)
		})
	}
}

// A capped stream whose library answers first plays the library's releases
// under the decision the gate made, without asking an indexer: the result is
// stamped like a searched one, so it is neither refused nor searched again.
func TestCappedLibraryFirstPlaysTheLibrary(t *testing.T) {
	srv, stream, idx, _ := playbackServer(t, &animeKitsu{}, newTVDBRatingSource(t, 0, tvdbPG), "tvdb", "kitsu")
	mgr, err := persistence.GetManager(testDataDir)
	if err != nil {
		t.Fatal(err)
	}
	srv.attemptRecorder = mgr
	srv.config.LibrarySearchMode = "library_first"
	title := "A1001.1080p.BluRay.x264-LIB" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := mgr.LibraryStore().StoreItem(&persistence.LibraryItem{
		ID: title, ContentType: "anime", ContentID: "kitsu:1001", KitsuID: "1001",
		ReleaseTitle: title, DetailsURL: "https://example.invalid/" + title, SizeBytes: 4 << 30, NZBData: []byte("<nzb/>"),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.LibraryStore().DeleteItem(title) })
	for i := range 2 { // built, then from the cache
		if code, n := streamAnswer(srv, stream); code != http.StatusOK || n == 0 || idx.searches.Load() != 0 {
			t.Fatalf("request %d: status %d, %d streams, %d searches; want the library's release", i+1, code, n, idx.searches.Load())
		}
	}
}

// sameEverywhere checks that kitsu:1001 is allowed, or not, alike by its
// filmography listing, its page, /stream and /play; a blocked title makes no
// indexer search and downloads nothing.
func sameEverywhere(t *testing.T, srv *Server, stream *auth.Stream, idx *countingIndexer, allowed bool) {
	t.Helper()
	got := map[string]bool{"page": metaAnswered(t, srv)} // first: nothing rests on a filmography
	_, n := streamAnswer(srv, stream)
	got["stream"] = n > 0 && idx.searches.Load() > 0
	if allowed {
		got["play"] = got["stream"]
	} else {
		code := playRequest(t, srv, stream)
		got["play"] = code == http.StatusOK || code == http.StatusPartialContent || idx.searches.Load() > 0 || idx.downloads.Load() > 0
	}
	got["filmography"] = filmographyLists(t, srv, stream)
	for path, ok := range got {
		if ok != allowed {
			t.Errorf("%s allowed=%v, want %v (all: %v; %d searches, %d downloads)", path, ok, allowed, got, idx.searches.Load(), idx.downloads.Load())
		}
	}
}

// TMDB records that disagree about an anime (its IMDb id tt0000001, its
// filmography credit film 1) are resolved the same way on every path: TMDB's
// evidence is every record carrying the IMDb id, whatever record the anime
// lists name and whichever the credit is, and an IMDb id that more records
// carry than can be told apart restricts. Each case is under cap 13 with TVDB
// TV-PG and Kitsu G.
func TestConflictingTMDBRecordsDecideAnAnimeAlike(t *testing.T) {
	for _, tc := range []struct {
		name    string
		listed  string            // the anime lists' TMDB id for the entry
		ratings map[string]string // the records carrying the IMDb id, and their US ratings
		hidden  string            // a record of them TMDB's find does not return
		unrated bool              // the profile allows unrated titles
		allowed bool
	}{
		// The lists name series 1 (TV-PG) and the credit is film 1 (R).
		{"credit restricts, listed series allows", "1", map[string]string{"movie/1": "R", "tv/1": "TV-PG"}, "", false, false},
		// The credit is film 1 (PG), and series 1, which the lists name, is TV-MA.
		{"credit allows, listed series restricts", "1", map[string]string{"movie/1": "PG", "tv/1": "TV-MA"}, "", false, false},
		// The lists name film 2, another title; film 1 (R) carries the IMDb id.
		{"lists name another record", "2", map[string]string{"movie/1": "R"}, "", false, false},
		// A film, a series and another film carry the IMDb id: unresolved.
		{"three records", "1", map[string]string{"movie/1": "PG", "tv/1": "TV-PG", "movie/9": "PG"}, "", false, false},
		// Find omits the film the lists name (the credit, R): it still counts.
		{"find omits the listed film, restricting", "1", map[string]string{"movie/1": "R", "tv/1": "TV-PG"}, "movie/1", false, false},
		{"find omits the listed film, allowing", "1", map[string]string{"movie/1": "PG"}, "movie/1", false, true},
		// Find omits the series of the id the lists name (TV-MA): it counts.
		{"find omits the listed series", "1", map[string]string{"movie/1": "PG", "tv/1": "TV-MA"}, "tv/1", false, false},
		// The lists name film 2, which TMDB gives another IMDb id: unresolved.
		{"lists name a record of another title", "2", map[string]string{"movie/1": "PG"}, "", false, false},
		// Both records allow: allowed everywhere.
		{"film and series both allow", "1", map[string]string{"movie/1": "PG", "tv/1": "TV-PG"}, "", false, true},
		// Series 1 has no rating: unrated, decided by the profile's choice.
		{"a record unrated, unrated not allowed", "1", map[string]string{"movie/1": "PG", "tv/1": ""}, "", false, false},
		{"a record unrated, unrated allowed", "1", map[string]string{"movie/1": "PG", "tv/1": ""}, "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, stream, idx, api := playbackServer(t, &animeKitsu{}, newTVDBRatingSource(t, 0, tvdbPG), "tvdb", "kitsu")
			srv.config.MetadataProfiles[0].AllowUnrated = &tc.unrated
			rows := []persistence.AnimeMapping{{KitsuID: 1001, IMDbID: "tt0000001", TMDBID: tc.listed, TVDBID: "4242", EntryType: "TV"}}
			if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
				t.Fatal(err)
			}
			api.missing = nil
			api.ratings, api.imdb = map[string]string{}, map[string]string{}
			for key, rating := range tc.ratings {
				api.imdb[key] = "tt0000001"
				if rating != "" {
					api.ratings[key] = rating
				}
			}
			if _, ok := tc.ratings["tv/1"]; !ok {
				api.missing = map[string]bool{"tv/1": true}
			}
			api.findHidden = map[string]bool{tc.hidden: true}
			sameEverywhere(t, srv, stream, idx, tc.allowed)
		})
	}
}

// A filmography credit that neither TMDB's find of its IMDb id nor the anime
// lists name is not tied to the anime the lists give that id: it is not
// listed, whatever the records found say.
func TestFilmographyCreditTMDBDoesNotFindIsNotListed(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		srv, stream, _, api := playbackServer(t, &animeKitsu{}, newTVDBRatingSource(t, 0, tvdbPG), "tvdb", "kitsu")
		delete(api.missing, "tv/1")
		api.imdb = map[string]string{"tv/1": "tt0000001"}
		api.ratings["tv/1"] = "TV-PG"
		api.findHidden = map[string]bool{"movie/1": hidden}
		rows := []persistence.AnimeMapping{{KitsuID: 1001, IMDbID: "tt0000001", TVDBID: "4242", EntryType: "Movie"}} // no TMDB id
		if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
			t.Fatal(err)
		}
		if listed := filmographyLists(t, srv, stream); listed == hidden {
			t.Fatalf("credit hidden from find=%v: listed=%v", hidden, listed)
		}
	}
}

// A capped anime page is handed off only while the source it was decided
// under is current and its request is still waiting: a TVDB source change,
// or the request ending, while the page is built (here during its episode
// read, whose failure the page otherwise serves as no episodes) leaves it
// unserved, through the public /meta handler.
func TestAnimeMetaIsNotHandedOffAfterRetirement(t *testing.T) {
	for _, ending := range []string{"source changed", "request ended"} {
		t.Run(ending, func(t *testing.T) {
			entered, proceed := make(chan struct{}), make(chan struct{})
			var once sync.Once
			k := &animeKitsu{showType: "TV"}
			k.answerID = func(id string) string {
				if strings.HasSuffix(id, "/episodes") {
					once.Do(func() {
						close(entered)
						<-proceed
					})
				}
				return id
			}
			tv := newTVDBRatingSource(t, 0, tvdbPG)
			srv, _, idx, _ := playbackServer(t, k, tv, "kitsu", "tvdb")
			srv.runtimeEpoch()
			req := streamTestRequest(http.MethodGet, "/meta/anime/kitsu:1001.json")
			ctx, cancel := context.WithCancel(req.Context())
			defer cancel()
			req = req.WithContext(ctx)
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				srv.handleMeta(rec, req)
			}()
			<-entered // decided and allowed; the page is being built
			if ending == "source changed" {
				srv.Reload(&ServerOptions{Config: srv.config, Indexer: idx, TMDBClient: srv.tmdbClient, TVDBClient: tv.client(t, "key-b")})
			} else {
				cancel()
			}
			close(proceed)
			<-done
			if rec.Code == http.StatusOK {
				t.Fatalf("%s while the page was built: status 200, %s", ending, rec.Body.String())
			}
			if code := func() int {
				r := httptest.NewRecorder()
				srv.handleMeta(r, streamTestRequest(http.MethodGet, "/meta/anime/kitsu:1001.json"))
				return r.Code
			}(); code != http.StatusOK {
				t.Fatalf("the next request: status %d, want the page", code)
			}
		})
	}
}
