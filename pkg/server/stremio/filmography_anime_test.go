package stremio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/animelists"
	"streamnzb/pkg/services/metadata/kitsu"
)

// animeKitsu is a stub Kitsu answering /anime/<id> with a G-rated record of
// that id, counting reads and the peak in flight; hold, when set, runs first
// with the request's context, and answerID replaces the id answered.
type animeKitsu struct {
	reads, inflight, peak atomic.Int32
	hold                  func(ctx context.Context)
	answerID              func(id string) string
	notFound              bool   // answer 404
	ageRating             string // the rating it answers; G when empty
	showType              string // the show type it answers; movie when empty
}

func (k *animeKitsu) client(t *testing.T) *kitsu.Client {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.reads.Add(1)
		n := k.inflight.Add(1)
		defer k.inflight.Add(-1)
		for p := k.peak.Load(); n > p && !k.peak.CompareAndSwap(p, n); p = k.peak.Load() {
		}
		if k.hold != nil {
			k.hold(r.Context())
		}
		if k.notFound {
			http.NotFound(w, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/anime/")
		if k.answerID != nil {
			id = k.answerID(id)
		}
		rating := k.ageRating
		if rating == "" {
			rating = "G"
		}
		showType := k.showType
		if showType == "" {
			showType = "movie"
		}
		fmt.Fprintf(w, `{"data":{"id":%q,"type":"anime","attributes":{"canonicalTitle":"A%s","ageRating":%q,"nsfw":false,"showType":%q}}}`, id, id, rating, showType)
	}))
	t.Cleanup(ts.Close)
	c := kitsu.NewClient(ts.Client())
	c.BaseURL = ts.URL
	return c
}

// mappedServer is a filmography server whose person has n movie credits,
// popularity descending, each rated PG by TMDB and mapped by the anime lists
// (by its IMDb id tt<id>) to Kitsu 1000+id, which k serves.
func mappedServer(t *testing.T, n int, k *animeKitsu, profiles ...config.MetadataProfileConfig) (*Server, *auth.Stream, *filmographyAPI) {
	t.Helper()
	api := &filmographyAPI{ratings: map[string]string{}}
	var credits []string
	var rows []persistence.AnimeMapping
	for id := 1; id <= n; id++ {
		credits = append(credits, credit("movie", id, fmt.Sprintf("Film %d", id), float64(1000-id)))
		api.ratings[fmt.Sprintf("movie/%d", id)] = "PG"
		rows = append(rows, persistence.AnimeMapping{KitsuID: 1000 + id, IMDbID: fmt.Sprintf("tt%07d", id), EntryType: "Movie"})
	}
	api.credits = `{"id":7,"crew":[],"cast":[` + strings.Join(credits, ",") + `]}`
	srv, stream := filmographyServer(t, api, profiles...)
	store := mappingStoreForTest(t) // replaces the import filmographyServer made
	if err := store.Replace(rows, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.animeLists, srv.kitsuClient = animelists.NewStore(store), k.client(t)
	return srv, stream, api
}

func capped13() config.MetadataProfileConfig {
	return config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"}
}

// The budget with every candidate an anime under a cap: one credits read, and
// per candidate a TMDB certification, its external ids, TMDB's find by its
// IMDb id and one Kitsu record, 241 reads for 60 candidates; the 61st credit costs nothing and is not
// listed. Kitsu reads run inside the request's eight slots.
func TestFilmographyAnimeBudget(t *testing.T) {
	k := &animeKitsu{hold: func(context.Context) { time.Sleep(5 * time.Millisecond) }}
	srv, stream, api := mappedServer(t, filmographyLookups+1, k, capped13())

	rows, err := srv.Filmography(context.Background(), stream, 7, false, true) // series only
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != filmographyLookups || rows[0].ID != "kitsu:1001" || rows[0].Type != "anime" || rows[0].GenreIDs != nil {
		t.Fatalf("%d rows, first %+v", len(rows), rows)
	}
	reads := api.creditCalls.Load() + api.certCalls.Load() + api.idCalls.Load() + api.findCalls.Load() + k.reads.Load()
	if reads != 1+4*filmographyLookups || k.reads.Load() != filmographyLookups {
		t.Fatalf("%d provider reads (%d Kitsu), want %d (%d)", reads, k.reads.Load(), 1+4*filmographyLookups, filmographyLookups)
	}
	for _, row := range rows {
		if row.ID == fmt.Sprintf("kitsu:%d", 1001+filmographyLookups) {
			t.Fatal("the 61st credit was listed")
		}
	}
	if p := k.peak.Load(); p > externalIDConcurrency {
		t.Fatalf("%d Kitsu reads in flight, want at most %d", p, externalIDConcurrency)
	}

	// Movies alone: an anime film is a series, so nothing is listed.
	rows, err = srv.Filmography(context.Background(), stream, 7, true, false)
	if err != nil || len(rows) != 0 {
		t.Fatalf("movies only: %v, %v", rowKeys(rows), err)
	}
}

// The request ending while a Kitsu record is being read ends the read and
// the request, with the request's error and no rows.
func TestFilmographyCancelDuringKitsuRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var ended atomic.Int32
	k := &animeKitsu{hold: func(rctx context.Context) {
		cancel()
		<-rctx.Done()
		ended.Add(1)
	}}
	srv, stream, _ := mappedServer(t, 3, k, capped13())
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
	for ended.Load() != k.reads.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if ended.Load() == 0 || ended.Load() != k.reads.Load() {
		t.Fatalf("%d of %d Kitsu reads saw the cancellation", ended.Load(), k.reads.Load())
	}
}

// A Kitsu answer for another record is not a rating of this one: the request
// fails, as for any provider failure, even where unrated would be allowed.
func TestFilmographyKitsuAnswerMustBeTheRecordAsked(t *testing.T) {
	yes := true
	profile := capped13()
	profile.AllowUnrated = &yes
	k := &animeKitsu{answerID: func(string) string { return "" }}
	srv, stream, _ := mappedServer(t, 1, k, profile)
	if rows, err := srv.Filmography(context.Background(), stream, 7, true, true); !errors.Is(err, errFilmographyProvider) || len(rows) != 0 {
		t.Fatalf("rows %v, err %v", rowKeys(rows), err)
	}
}

// Without a cap no Kitsu record is read: the mapping alone sets the identity.
func TestFilmographyAnimeUncappedReadsNoKitsu(t *testing.T) {
	k := &animeKitsu{}
	srv, stream, api := mappedServer(t, 2, k)
	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil || strings.Join(rowKeys(rows), ",") != "anime:kitsu:1001,anime:kitsu:1002" {
		t.Fatalf("rows %v, err %v", rowKeys(rows), err)
	}
	if k.reads.Load() != 0 || api.certCalls.Load() != 0 {
		t.Fatalf("%d Kitsu, %d certification reads without a cap", k.reads.Load(), api.certCalls.Load())
	}
}
