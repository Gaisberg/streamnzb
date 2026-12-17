package stremio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/search/query"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/tvdb"
)

// An anime is listed only if the page it opens would be served: the
// profile's anime sources are followed in their order, as the page follows
// them, and the first that can serve decides by its rating; when TVDB
// serves and the profile also names Kitsu, a Kitsu rating over the cap still
// blocks. TVDB cannot serve
// without a key, a mapped series, or a record (404); Kitsu cannot without a
// record (404). No source left means no page, so the title is not listed, and
// Kitsu is never assumed as a fallback the profile does not name. TMDB PG and
// Kitsu G pass a cap of 13; TVDB TV-MA does not.
func TestFilmographyAnimeTVDBRating(t *testing.T) {
	const (
		tvMA = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-MA"}]}}`
		tvPG = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-PG"}]}}`
	)
	yes, no := true, false
	profile := func(allowUnrated *bool, sources ...string) config.MetadataProfileConfig {
		p := capped13()
		p.AnimeSources = sources
		p.AllowUnrated = allowUnrated
		return p
	}
	tvdbFirst := func(allowUnrated *bool) config.MetadataProfileConfig {
		return profile(allowUnrated, "tvdb", "kitsu")
	}
	tvdbOnly := profile(nil, "tvdb")
	// outcome: listed, blocked (by a rating), unservable (no source), fails.
	cases := []struct {
		name         string
		profile      config.MetadataProfileConfig
		status       int
		body         string
		noMapping    bool
		noKey        bool
		kitsu404     bool
		kitsuRating  string
		outcome      string
		tvdb, kitsus int32
	}{
		{name: "TVDB first: TV-MA blocks", profile: tvdbFirst(nil), body: tvMA, outcome: "blocked", tvdb: 1, kitsus: 1},
		{name: "TVDB first: TV-PG lists", profile: tvdbFirst(nil), body: tvPG, outcome: "listed", tvdb: 1, kitsus: 1},
		{name: "TVDB first: unrated, not allowed", profile: tvdbFirst(&no), body: `{"status":"success","data":{"id":4242,"contentRatings":[]}}`, outcome: "blocked", tvdb: 1, kitsus: 1},
		{name: "TVDB first: unrated, allowed", profile: tvdbFirst(&yes), body: `{"status":"success","data":{"id":4242,"contentRatings":null}}`, outcome: "listed", tvdb: 1, kitsus: 1},
		{name: "TVDB first: Kitsu's R18 still blocks", profile: tvdbFirst(nil), body: tvPG, kitsuRating: "R18", outcome: "blocked", tvdb: 1, kitsus: 1},
		{name: "TVDB first: Kitsu 404 leaves TVDB's rating", profile: tvdbFirst(nil), body: tvPG, kitsu404: true, outcome: "listed", tvdb: 1, kitsus: 1},
		{name: "TVDB only: Kitsu's R18 is not asked", profile: tvdbOnly, body: tvPG, kitsuRating: "R18", outcome: "listed", tvdb: 1},
		{name: "TVDB first: incomplete answer fails", profile: tvdbFirst(&yes), body: `{"status":"success","data":{"id":4242}}`, outcome: "fails", tvdb: 1},
		{name: "TVDB first: empty object fails", profile: tvdbFirst(&yes), body: `{}`, outcome: "fails", tvdb: 1},
		{name: "TVDB first: another series fails", profile: tvdbFirst(&yes), body: `{"status":"success","data":{"id":1,"contentRatings":[]}}`, outcome: "fails", tvdb: 1},
		{name: "TVDB first: server error fails", profile: tvdbFirst(&yes), status: http.StatusInternalServerError, outcome: "fails", tvdb: 1},
		{name: "TVDB first: 404 leaves it to Kitsu", profile: tvdbFirst(nil), status: http.StatusNotFound, outcome: "listed", tvdb: 1, kitsus: 1},
		{name: "TVDB first: 404 and Kitsu 404", profile: tvdbFirst(nil), status: http.StatusNotFound, kitsu404: true, outcome: "unservable", tvdb: 1, kitsus: 1},
		{name: "TVDB first: no mapping leaves it to Kitsu", profile: tvdbFirst(nil), body: tvMA, noMapping: true, outcome: "listed", kitsus: 1},
		{name: "TVDB first: no key leaves it to Kitsu", profile: tvdbFirst(nil), body: tvMA, noKey: true, outcome: "listed", kitsus: 1},
		{name: "TVDB only: TV-PG lists", profile: tvdbOnly, body: tvPG, outcome: "listed", tvdb: 1},
		{name: "TVDB only: TV-MA blocks", profile: tvdbOnly, body: tvMA, outcome: "blocked", tvdb: 1},
		{name: "TVDB only: 404", profile: tvdbOnly, status: http.StatusNotFound, outcome: "unservable", tvdb: 1},
		{name: "TVDB only: no mapping", profile: tvdbOnly, body: tvPG, noMapping: true, outcome: "unservable"},
		{name: "TVDB only: no key", profile: tvdbOnly, body: tvPG, noKey: true, outcome: "unservable"},
		{name: "Kitsu first: TVDB not read", profile: capped13(), body: tvMA, outcome: "listed", kitsus: 1},
		{name: "Kitsu first: 404 leaves it to TVDB", profile: capped13(), body: tvMA, kitsu404: true, outcome: "blocked", tvdb: 1, kitsus: 1},
		{name: "Kitsu only: 404", profile: profile(nil, "kitsu"), body: tvPG, kitsu404: true, outcome: "unservable", kitsus: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := &animeKitsu{notFound: tc.kitsu404, ageRating: tc.kitsuRating}
			srv, stream, _ := mappedServer(t, 1, k, tc.profile)
			tvdbID := "4242"
			if tc.noMapping {
				tvdbID = ""
			}
			rows := []persistence.AnimeMapping{{KitsuID: 1001, IMDbID: "tt0000001", TVDBID: tvdbID, EntryType: "Movie"}}
			if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int32
			withTVDBStub(t, srv, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login":
					_, _ = io.WriteString(w, `{"status":"success","data":{"token":"t"}}`)
				case "/series/4242/extended":
					reads.Add(1)
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
					_, _ = io.WriteString(w, tc.body)
				default:
					http.NotFound(w, r)
				}
			})
			if tc.noKey {
				srv.tvdbClient = tvdb.NewClient("", t.TempDir())
			}

			got, err := srv.Filmography(context.Background(), stream, 7, true, true)
			listed := strings.Join(rowKeys(got), ",") == "anime:kitsu:1001"
			switch {
			case tc.outcome == "fails":
				if !errors.Is(err, errFilmographyProvider) || len(got) != 0 {
					t.Fatalf("rows %v, err %v; want the request to fail", rowKeys(got), err)
				}
			case err != nil:
				t.Fatal(err)
			case listed != (tc.outcome == "listed"):
				t.Fatalf("rows %v, want %s", rowKeys(got), tc.outcome)
			}
			if reads.Load() != tc.tvdb || k.reads.Load() != tc.kitsus {
				t.Fatalf("%d TVDB, %d Kitsu reads; want %d and %d", reads.Load(), k.reads.Load(), tc.tvdb, tc.kitsus)
			}
			// The title's page, from the same answers, agrees.
			if tc.outcome != "fails" {
				_, err := srv.buildMeta(context.Background(), &tc.profile, "anime", "kitsu:1001")
				page := "listed"
				if errors.Is(err, errCertificationBlocked) {
					page = "blocked"
				} else if err != nil {
					page = "unservable"
				}
				if page != tc.outcome {
					t.Fatalf("page %s (%v), filmography %s", page, err, tc.outcome)
				}
			}
		})
	}
}

// tvdbLeadingServer is mappedServer with every entry also naming TVDB series
// 5000+id and TVDB leading the anime sources; the TVDB stub rates each series
// TV-PG (or answers 404 once tv.notFound is set) after hold (when set) and counts reads and the peak in flight.
func tvdbLeadingServer(t *testing.T, n int, hold func(context.Context)) (*Server, *auth.Stream, *filmographyAPI, *animeKitsu, *animeKitsu) {
	t.Helper()
	profile := capped13()
	profile.AnimeSources = []string{"tvdb", "kitsu"}
	k := &animeKitsu{}
	srv, stream, api := mappedServer(t, n, k, profile)
	var rows []persistence.AnimeMapping
	for id := 1; id <= n; id++ {
		rows = append(rows, persistence.AnimeMapping{KitsuID: 1000 + id, IMDbID: fmt.Sprintf("tt%07d", id), TVDBID: strconv.Itoa(5000 + id), EntryType: "Movie"})
	}
	if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
		t.Fatal(err)
	}
	tv := &animeKitsu{} // reuses its counters
	withTVDBStub(t, srv, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			_, _ = io.WriteString(w, `{"status":"success","data":{"token":"t"}}`)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/series/"), "/extended")
		tv.reads.Add(1)
		in := tv.inflight.Add(1)
		defer tv.inflight.Add(-1)
		for p := tv.peak.Load(); in > p && !tv.peak.CompareAndSwap(p, in); p = tv.peak.Load() {
		}
		if hold != nil {
			hold(r.Context())
		}
		if tv.notFound {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":{"id":%s,"contentRatings":[{"country":"usa","name":"TV-PG"}]}}`, id)
	})
	return srv, stream, api, k, tv
}

// With TVDB leading and Kitsu named too, a candidate costs one TVDB and one
// Kitsu read whether TVDB serves it (Kitsu's restriction still holds) or has
// no record of it (Kitsu serves), and TMDB's find of its IMDb id: 301 for 60
// candidates; 361, the most a candidate can cost, when a series shares each
// IMDb id with the film credited (its rating is read too), or when the anime
// lists name each film's id, whose series is then checked. The rating reads run
// within the request's eight workers, and the 61st credit costs nothing.
func TestFilmographyAnimeTVDBBudget(t *testing.T) {
	for _, tc := range []struct{ tvdb404, second, listed bool }{{false, false, false}, {true, false, false}, {false, true, false}, {false, false, true}} {
		t.Run(fmt.Sprintf("tvdb404=%v second=%v listed=%v", tc.tvdb404, tc.second, tc.listed), func(t *testing.T) {
			srv, stream, api, k, tv := tvdbLeadingServer(t, filmographyLookups+1, func(context.Context) { time.Sleep(5 * time.Millisecond) })
			tv.notFound = tc.tvdb404
			perCandidate := int32(5)
			if tc.listed {
				perCandidate++
				api.missing = map[string]bool{}
				var rows []persistence.AnimeMapping
				for id := 1; id <= filmographyLookups+1; id++ {
					api.missing[fmt.Sprintf("tv/%d", id)] = true // the series checked is not there
					rows = append(rows, persistence.AnimeMapping{KitsuID: 1000 + id, IMDbID: fmt.Sprintf("tt%07d", id), TMDBID: strconv.Itoa(id), TVDBID: strconv.Itoa(5000 + id), EntryType: "Movie"})
				}
				if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.second {
				perCandidate++
				api.imdb = map[string]string{}
				for id := 1; id <= filmographyLookups+1; id++ {
					api.imdb[fmt.Sprintf("tv/%d", id)] = fmt.Sprintf("tt%07d", id)
					api.ratings[fmt.Sprintf("tv/%d", id)] = "TV-PG"
				}
			}
			rows, err := srv.Filmography(context.Background(), stream, 7, false, true)
			if err != nil || len(rows) != filmographyLookups {
				t.Fatalf("%d rows, %v", len(rows), err)
			}
			kitsus := int32(filmographyLookups)
			reads := api.creditCalls.Load() + api.certCalls.Load() + api.idCalls.Load() + api.findCalls.Load() + k.reads.Load() + tv.reads.Load()
			if reads != 1+perCandidate*filmographyLookups || tv.reads.Load() != filmographyLookups || k.reads.Load() != kitsus {
				t.Fatalf("%d provider reads (%d TVDB, %d Kitsu), want %d (%d, %d)", reads, tv.reads.Load(), k.reads.Load(), 1+perCandidate*filmographyLookups, filmographyLookups, kitsus)
			}
			if p := max(tv.peak.Load(), k.peak.Load()); p > externalIDConcurrency {
				t.Fatalf("%d rating reads in flight, want at most %d", p, externalIDConcurrency)
			}
		})
	}
}

// The request ending while a TVDB rating is being read ends the read and the
// request, with the request's error and no rows.
func TestFilmographyCancelDuringTVDBRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var ended atomic.Int32
	srv, stream, _, _, tv := tvdbLeadingServer(t, 3, func(rctx context.Context) {
		cancel()
		<-rctx.Done()
		ended.Add(1)
	})
	done := make(chan error, 1)
	go func() {
		rows, err := srv.Filmography(ctx, stream, 7, true, true)
		if len(rows) != 0 {
			err = fmt.Errorf("rows %v", rowKeys(rows))
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the request outlived its cancellation")
	}
	deadline := time.Now().Add(5 * time.Second)
	for ended.Load() != tv.reads.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if ended.Load() == 0 || ended.Load() != tv.reads.Load() {
		t.Fatalf("%d of %d TVDB reads saw the cancellation", ended.Load(), tv.reads.Load())
	}
}

// tvdbRatedServer is a one-anime filmography server under profile whose entry
// (Kitsu 1001, rated G) maps to TVDB series 4242, answered with body (or
// status) by a stub whose ratings request runs hold first.
func tvdbRatedServer(t *testing.T, profile config.MetadataProfileConfig, status int, body string, hold func()) (*Server, *auth.Stream) {
	t.Helper()
	srv, stream, _ := mappedServer(t, 1, &animeKitsu{}, profile)
	rows := []persistence.AnimeMapping{{KitsuID: 1001, IMDbID: "tt0000001", TVDBID: "4242", EntryType: "Movie"}}
	if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
		t.Fatal(err)
	}
	withTVDBStub(t, srv, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			_, _ = io.WriteString(w, `{"status":"success","data":{"token":"t"}}`)
		case "/series/4242/extended":
			if hold != nil {
				hold()
			}
			if status != 0 {
				w.WriteHeader(status)
			}
			_, _ = io.WriteString(w, body)
		default:
			http.NotFound(w, r)
		}
	})
	return srv, stream
}

// Playback is gated as the page is: with TVDB leading the anime sources, an
// anime Kitsu rates G but TVDB rates TV-MA is over a cap of 13 for playback
// too. With Kitsu leading, Kitsu's inline rating decides, as before, and
// TVDB is not asked. A TVDB read that fails is an error, which blocks.
func TestPlaybackAnimeCertificationFollowsAnimeSources(t *testing.T) {
	const tvMA = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-MA"}]}}`
	params := func() *query.SearchParams {
		p := &query.SearchParams{Metadata: &query.ResolvedSearchMetadata{KitsuDetails: &kitsu.AnimeDetails{ID: "1001", AgeRating: "G"}}}
		p.Req.KitsuID = "1001"
		return p
	}
	tvdbFirst := capped13()
	tvdbFirst.AnimeSources = []string{"tvdb", "kitsu"}
	cases := []struct {
		name    string
		profile config.MetadataProfileConfig
		status  int
		allowed bool
		fails   bool
	}{
		{name: "TVDB first: TV-MA blocks", profile: tvdbFirst},
		{name: "Kitsu first: Kitsu's G allows", profile: capped13(), allowed: true},
		{name: "TVDB first: 404 leaves it to Kitsu", profile: tvdbFirst, status: http.StatusNotFound, allowed: true},
		{name: "TVDB first: a failed read blocks", profile: tvdbFirst, status: http.StatusInternalServerError, fails: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := tvdbRatedServer(t, tc.profile, tc.status, tvMA, nil)
			ev, err := srv.resolveSearchCertification(context.Background(), &tc.profile, "anime", params())
			if (err != nil) != tc.fails {
				t.Fatalf("err %v", err)
			}
			cap, _ := capForProfile(&tc.profile)
			if allowed := err == nil && ev.decide(cap) == certAllowed; allowed != tc.allowed {
				t.Fatalf("%v allowed=%v, want %v", ev.decide(cap), allowed, tc.allowed)
			}
		})
	}
}

// A filmography that rests on a TVDB rating belongs to the TVDB source too: a
// change of TVDB key or endpoint while the rating is being read ends the
// request with an error and no rows, even when the source comes back (A to B
// to A), and even though the rating read would allow the title. A reload
// that keeps the TVDB source (an equivalent client) changes nothing.
func TestFilmographyRetiredWhenTVDBChanges(t *testing.T) {
	const tvPG = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-PG"}]}}`
	client := func(base, key string) *tvdb.Client {
		c := tvdb.NewClient(key, t.TempDir())
		c.BaseURL = base
		return c
	}
	transitions := []struct {
		name  string
		keeps bool
		steps func(base string) []*tvdb.Client
	}{
		{"equivalent client", true, func(b string) []*tvdb.Client { return []*tvdb.Client{client(b, "test-key")} }},
		{"A to B key", false, func(b string) []*tvdb.Client { return []*tvdb.Client{client(b, "other-key")} }},
		{"A to B endpoint", false, func(b string) []*tvdb.Client { return []*tvdb.Client{client(b+"/v4", "test-key")} }},
		{"A to none", false, func(b string) []*tvdb.Client { return []*tvdb.Client{nil} }},
		{"A to B to A", false, func(b string) []*tvdb.Client {
			return []*tvdb.Client{client(b, "other-key"), client(b, "test-key")}
		}},
	}
	for _, tr := range transitions {
		t.Run(tr.name, func(t *testing.T) {
			profile := capped13()
			profile.AnimeSources = []string{"tvdb", "kitsu"}
			reached, proceed := make(chan struct{}), make(chan struct{})
			var once atomic.Bool
			srv, stream := tvdbRatedServer(t, profile, 0, tvPG, func() {
				if once.CompareAndSwap(false, true) {
					close(reached)
					<-proceed
				}
			})
			base := srv.tvdbClient.BaseURL
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: srv.tmdbClient, TVDBClient: srv.tvdbClient}) // A, registered

			done := make(chan error, 1)
			var rows []MetaPreview
			go func() {
				var err error
				rows, err = srv.Filmography(context.Background(), stream, 7, true, true)
				done <- err
			}()
			<-reached // the TVDB rating is being read
			for _, c := range tr.steps(base) {
				srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: srv.tmdbClient, TVDBClient: c})
			}
			close(proceed)
			err := <-done
			if tr.keeps {
				if err != nil || strings.Join(rowKeys(rows), ",") != "anime:kitsu:1001" {
					t.Fatalf("rows %v, err %v: a reload that keeps the TVDB source must let the request finish", rowKeys(rows), err)
				}
				return
			}
			if !errors.Is(err, errFilmographyProvider) || !errors.Is(err, errCertificationRetired) || rows != nil {
				t.Fatalf("rows %v, err %v: a retired TVDB source must end the request", rowKeys(rows), err)
			}
		})
	}
}

// A candidate whose decision needs two TMDB reads after the find (a second
// record's rating, and a check of the series of the id the anime lists name)
// is not listed: the request stays within its 361 reads.
func TestFilmographyAnimeOverBudgetIsNotListed(t *testing.T) {
	srv, stream, api, k, tv := tvdbLeadingServer(t, filmographyLookups, nil)
	api.imdb, api.missing = map[string]string{}, map[string]bool{}
	var rows []persistence.AnimeMapping
	for id := 1; id <= filmographyLookups; id++ {
		api.imdb[fmt.Sprintf("tv/%d", 1000+id)] = fmt.Sprintf("tt%07d", id) // a second record
		api.ratings[fmt.Sprintf("tv/%d", 1000+id)] = "TV-PG"
		api.missing[fmt.Sprintf("tv/%d", id)] = true
		rows = append(rows, persistence.AnimeMapping{KitsuID: 1000 + id, IMDbID: fmt.Sprintf("tt%07d", id), TMDBID: strconv.Itoa(id), TVDBID: strconv.Itoa(5000 + id), EntryType: "Movie"})
	}
	if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
		t.Fatal(err)
	}
	listed, err := srv.Filmography(context.Background(), stream, 7, false, true)
	reads := api.creditCalls.Load() + api.certCalls.Load() + api.idCalls.Load() + api.findCalls.Load() + k.reads.Load() + tv.reads.Load()
	if err != nil || len(listed) != 0 || reads > 1+6*filmographyLookups {
		t.Fatalf("%d rows, %v, %d reads; want none listed within %d", len(listed), err, reads, 1+6*filmographyLookups)
	}
}
