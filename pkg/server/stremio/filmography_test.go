package stremio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/services/metadata/tmdb"
)

// filmographyAPI is a stub TMDB for one person (id 7): their combined credits,
// a title's external ids and its certification, with counters on every kind of
// request and hooks a test can hold a request open with.
type filmographyAPI struct {
	credits string
	// imdb maps "movie/603" to the IMDb id its external ids answer; a title
	// not in it answers tt plus its number. noIMDb answers success with no id,
	// missing a 404, failing a 500. ratings maps a title to its US
	// certification, a title not in it is answered with no rating.
	imdb    map[string]string
	noIMDb  map[string]bool
	missing map[string]bool
	failing map[string]bool
	ratings map[string]string
	// certFail makes a certification read fail: "500", "malformed" (a body
	// that does not decode) or "reset" (the connection is dropped).
	certFail map[string]string
	// onIDs and onCert run at the start of the matching request, with its
	// context, and may hold it open.
	onIDs  func(ctx context.Context, key string)
	onCert func(ctx context.Context, key string)
	// onCredits runs at the start of the credits request. certBody, when it
	// answers ok, is the body a certification read gets instead of the usual
	// (kind is the endpoint, "release_dates" or "content_ratings"); it may
	// block, which holds that request open.
	onCredits func(ctx context.Context)
	certBody  func(key, kind string) (body string, ok bool)

	// creditsMissing answers the credits request 404, after onCredits.
	creditsMissing atomic.Bool

	// findFail makes /find of an IMDb id answer 500; extraFind names records
	// (keys "movie/9") the fake knows of besides the credits and imdb's.
	findFail map[string]bool
	// findHidden keeps records (keys "movie/1") out of every /find answer.
	findHidden map[string]bool
	extraFind  map[string][]string

	creditCalls, idCalls, certCalls atomic.Int32
	findCalls                       atomic.Int32
	inflight, peak                  atomic.Int32
	handlers                        sync.WaitGroup
}

func (a *filmographyAPI) handler(w http.ResponseWriter, r *http.Request) {
	a.handlers.Add(1)
	defer a.handlers.Done()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/person/7/combined_credits":
		a.creditCalls.Add(1)
		if a.onCredits != nil {
			a.onCredits(r.Context())
		}
		if a.creditsMissing.Load() {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(a.credits))
	case len(parts) == 3 && parts[2] == "external_ids":
		key := parts[0] + "/" + parts[1]
		a.idCalls.Add(1)
		n := a.inflight.Add(1)
		defer a.inflight.Add(-1)
		for {
			p := a.peak.Load()
			if n <= p || a.peak.CompareAndSwap(p, n) {
				break
			}
		}
		if a.onIDs != nil {
			a.onIDs(r.Context(), key)
		}
		switch {
		case a.failing[key]:
			w.WriteHeader(http.StatusInternalServerError)
		case a.missing[key]:
			http.NotFound(w, r)
		case a.noIMDb[key]:
			_, _ = fmt.Fprintf(w, `{"id":%s,"imdb_id":null}`, parts[1])
		case a.imdb[key] != "":
			_, _ = fmt.Fprintf(w, `{"id":%s,"imdb_id":%q}`, parts[1], a.imdb[key])
		default:
			_, _ = fmt.Fprintf(w, `{"id":%s,"imdb_id":"tt%07s"}`, parts[1], parts[1])
		}
	case len(parts) == 3 && (parts[2] == "release_dates" || parts[2] == "content_ratings"):
		key := parts[0] + "/" + parts[1]
		a.certCalls.Add(1)
		if a.onCert != nil {
			a.onCert(r.Context(), key)
		}
		if a.certBody != nil {
			if body, ok := a.certBody(key, parts[2]); ok {
				_, _ = w.Write([]byte(body))
				return
			}
		}
		switch a.certFail[key] {
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			return
		case "reset":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		if body, bad := badCertBodies[a.certFail[key]]; bad {
			_, _ = w.Write([]byte(body))
			return
		}
		rating, ok := a.ratings[key]
		switch {
		case !ok:
			_, _ = w.Write([]byte(`{"results":[]}`))
		case parts[2] == "release_dates":
			_, _ = fmt.Fprintf(w, `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":%q}]}]}`, rating)
		default:
			_, _ = fmt.Fprintf(w, `{"results":[{"iso_3166_1":"US","rating":%q}]}`, rating)
		}
	case len(parts) == 2 && parts[0] == "find":
		a.findCalls.Add(1)
		if a.findFail[parts[1]] {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(a.findBody(parts[1])))
	default:
		http.NotFound(w, r)
	}
}

// badCertBodies are 200 answers that are not an answer: each one reads as "no
// rating" if the response's shape is not checked.
var badCertBodies = map[string]string{
	"malformed":    `{"results":[{"iso_3166_1":`,
	"null":         `null`,
	"empty object": `{}`,
	"null results": `{"results":null}`,
	"trailing":     `{"results":[]}garbage`,
	// Shapes a loose decode reads as "no rating": a null where the list or the
	// label is, and a later empty field that erases a restrictive one.
	"nested null":      `{"results":[{"iso_3166_1":"US","release_dates":[null],"rating":null}]}`,
	"duplicate fields": `{"results":[{"iso_3166_1":"US","rating":"TV-MA","rating":"","release_dates":[{"certification":"R","certification":""}]}]}`,
	"duplicate list":   `{"results":[{"iso_3166_1":"US","rating":"TV-MA","release_dates":[{"certification":"R"}]}],"results":[]}`,
}

func credit(mediaType string, id int, name string, popularity float64) string {
	field := "title"
	if mediaType == "tv" {
		field = "name"
	}
	return fmt.Sprintf(`{"id":%d,"media_type":%q,%q:%q,"popularity":%v,"poster_path":"/p%d.jpg","release_date":"2001-02-03"}`, id, mediaType, field, name, popularity, id)
}

func filmographyServer(t *testing.T, api *filmographyAPI, profiles ...config.MetadataProfileConfig) (*Server, *auth.Stream) {
	t.Helper()
	srv := metaTestServer(t, api.handler, nil, nil)
	srv.animeLists = animeListsStore(t) // imported, and mapping none of these titles
	if len(profiles) > 0 {
		srv.config.MetadataProfiles = profiles
	}
	return srv, &auth.Stream{Username: "test-stream", MetadataProfileName: "Default"}
}

func rowKeys(rows []MetaPreview) []string {
	out := []string{}
	for _, row := range rows {
		out = append(out, row.Type+":"+row.ID)
	}
	return out
}

// The filmography is the person's movies and series, each title once, as the
// rows the catalogs serve it under (its IMDb id), most popular first. A credit
// TMDB has no IMDb id (or no record) for is skipped, never listed under a
// tmdb: id.
func TestFilmographyListsCanonicalRows(t *testing.T) {
	api := &filmographyAPI{
		credits: `{"id":7,"cast":[` + strings.Join([]string{
			credit("movie", 603, "The Matrix", 50),
			credit("tv", 1396, "Breaking Bad", 60),
			credit("movie", 700, "No IMDb", 70),
			credit("movie", 701, "No record", 65),
			credit("movie", 800, "Adult", 99),
			`{"id":900,"media_type":"movie","popularity":98}`,
			`{"id":0,"media_type":"movie","title":"Zero","popularity":97}`,
			`{"id":-4,"media_type":"tv","name":"Negative","popularity":96}`,
			`{"id":5,"media_type":"person","name":"Not a title","popularity":95}`,
			credit("movie", 604, "Equal 2", 10),
			credit("movie", 602, "Equal 1", 10),
		}, ",") + `],"crew":[` + strings.Join([]string{
			credit("movie", 603, "The Matrix", 50),
			credit("tv", 1396, "Breaking Bad", 60),
		}, ",") + `]}`,
		noIMDb:  map[string]bool{"movie/700": true},
		missing: map[string]bool{"movie/701": true},
		imdb:    map[string]string{"movie/603": "tt0133093", "tv/1396": "tt0903747"},
	}
	api.credits = strings.Replace(api.credits, `"popularity":99,`, `"popularity":99,"adult":true,`, 1)
	srv, stream := filmographyServer(t, api)

	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"series:tt0903747", "movie:tt0133093", "movie:tt0000602", "movie:tt0000604"}
	if got := rowKeys(rows); !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v (ties by id, nothing under tmdb:)", got, want)
	}
	if rows[1].Name != "The Matrix" || rows[1].ReleaseInfo != "2001" || rows[1].Poster != tmdbPosterURL+"/p603.jpg" {
		t.Fatalf("row is not rendered as a catalog row: %+v", rows[1])
	}
	// One lookup per title however often it is credited, none for the nameless,
	// adult, invalid or non-title records.
	if got := api.idCalls.Load(); got != 6 {
		t.Fatalf("identity lookups %d, want 6 (603, 1396, 700, 701, 604, 602 once each)", got)
	}
	// Asked again, the provider is not: every answer was definitive, so cached.
	before := api.creditCalls.Load() + api.idCalls.Load()
	again, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil || !slices.Equal(rowKeys(again), want) {
		t.Fatalf("second answer %v, %v", rowKeys(again), err)
	}
	// The one thing asked again is the record TMDB answered 404 for: only
	// answers with a body are cached.
	if after := api.creditCalls.Load() + api.idCalls.Load(); after-before != 1 {
		t.Fatalf("a repeated filmography made %d provider requests, want 1 (the 404)", after-before)
	}
}

func TestFilmographyAsksOnlyForWantedTypes(t *testing.T) {
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 1, "M", 5) + `,` + credit("tv", 2, "S", 4) + `]}`}
	srv, stream := filmographyServer(t, api)
	cases := []struct {
		movies, series bool
		want           []string
	}{
		{true, true, []string{"movie:tt0000001", "series:tt0000002"}},
		{true, false, []string{"movie:tt0000001"}},
		{false, true, []string{"series:tt0000002"}},
		{false, false, []string{}},
	}
	for _, c := range cases {
		rows, err := srv.Filmography(context.Background(), stream, 7, c.movies, c.series)
		if err != nil || !slices.Equal(rowKeys(rows), c.want) {
			t.Fatalf("movies=%v series=%v: %v, %v", c.movies, c.series, rowKeys(rows), err)
		}
	}
	if got := api.idCalls.Load(); got != 2 {
		t.Fatalf("%d identity lookups over all four asks, want 2: a series credit is never looked at for movies alone, a cached one costs nothing", got)
	}
	// Series alone looks at movie credits too (one could be an anime film,
	// served as a series); movies alone never at series credits.
	fresh := &filmographyAPI{credits: api.credits}
	srv, stream = filmographyServer(t, fresh)
	if rows, err := srv.Filmography(context.Background(), stream, 7, false, true); err != nil || !slices.Equal(rowKeys(rows), []string{"series:tt0000002"}) || fresh.idCalls.Load() != 2 {
		t.Fatalf("series only: %v, %v, %d identity lookups, want 2", rowKeys(rows), err, fresh.idCalls.Load())
	}
	fresh = &filmographyAPI{credits: api.credits}
	srv, stream = filmographyServer(t, fresh)
	if rows, err := srv.Filmography(context.Background(), stream, 7, true, false); err != nil || !slices.Equal(rowKeys(rows), []string{"movie:tt0000001"}) || fresh.idCalls.Load() != 1 {
		t.Fatalf("movies only: %v, %v, %d identity lookups, want 1", rowKeys(rows), err, fresh.idCalls.Load())
	}
}

// The stream's certification cap applies to a credit as it does to a catalog
// row: over the cap, or unrated without allow_unrated, is not listed, and
// costs no identity lookup. Only a certification TMDB answered "none" for is
// unrated.
func TestFilmographyHonoursTheCertificationCap(t *testing.T) {
	newAPI := func() *filmographyAPI {
		return &filmographyAPI{
			credits: `{"id":7,"crew":[],"cast":[` + strings.Join([]string{
				credit("movie", 603, "PG-13", 9),
				credit("movie", 604, "R", 8),
				credit("movie", 605, "Unrated", 7),
				credit("tv", 1396, "TV-14 series", 6),
				credit("tv", 1397, "TV-MA series", 5),
				credit("tv", 1398, "Unrated series", 4),
			}, ",") + `]}`,
			ratings: map[string]string{"movie/603": "PG-13", "movie/604": "R", "tv/1396": "TV-14", "tv/1397": "TV-MA"},
		}
	}
	yes := true
	cases := []struct {
		name    string
		profile config.MetadataProfileConfig
		want    []string
		lookups int32
	}{
		{"no cap", config.MetadataProfileConfig{Name: "Default"}, []string{"movie:tt0000603", "movie:tt0000604", "movie:tt0000605", "series:tt0001396", "series:tt0001397", "series:tt0001398"}, 6},
		{"cap fails closed on unrated", config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"}, []string{"movie:tt0000603"}, 1},
		{"cap 16 admits a TV-14 series", config.MetadataProfileConfig{Name: "Default", MaxCertification: "16"}, []string{"movie:tt0000603", "series:tt0001396"}, 2},
		{"allow unrated admits only the unrated", config.MetadataProfileConfig{Name: "Default", MaxCertification: "13", AllowUnrated: &yes}, []string{"movie:tt0000603", "movie:tt0000605", "series:tt0001398"}, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			api := newAPI()
			srv, stream := filmographyServer(t, api, c.profile)
			rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
			if err != nil || !slices.Equal(rowKeys(rows), c.want) {
				t.Fatalf("rows %v, %v, want %v", rowKeys(rows), err, c.want)
			}
			if got := api.idCalls.Load(); got != c.lookups {
				t.Fatalf("identity lookups %d, want %d: a blocked credit must not pay for one", got, c.lookups)
			}
		})
	}
}

// A certification the provider could not be asked for is not an unrated one:
// whatever the profile allows, the request ends with an error and the title is
// never listed, for movies and for series, whichever way the read failed, and
// no external-ids read is made for it.
func TestFilmographyCertificationFailureNeverAllowsATitle(t *testing.T) {
	yes := true
	no := false
	profiles := map[string]config.MetadataProfileConfig{
		"cap":                  {Name: "Default", MaxCertification: "13"},
		"cap, allow unrated":   {Name: "Default", MaxCertification: "13", AllowUnrated: &yes},
		"cap, unrated refused": {Name: "Default", MaxCertification: "13", AllowUnrated: &no},
	}
	for name, profile := range profiles {
		for _, mediaType := range []string{"movie", "tv"} {
			for _, failure := range []string{"500", "malformed", "null", "empty object", "null results", "trailing", "nested null", "duplicate fields", "duplicate list", "reset"} {
				t.Run(name+"/"+mediaType+"/"+failure, func(t *testing.T) {
					api := &filmographyAPI{
						credits:  `{"id":7,"crew":[],"cast":[` + credit(mediaType, 603, "Restricted", 9) + `]}`,
						ratings:  map[string]string{mediaType + "/603": "NC-17"},
						certFail: map[string]string{mediaType + "/603": failure},
					}
					srv, stream := filmographyServer(t, api, profile)
					rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
					if !errors.Is(err, errFilmographyProvider) || rows != nil {
						t.Fatalf("rows %v, err %v: a failed certification read must end the request", rowKeys(rows), err)
					}
					if api.idCalls.Load() != 0 {
						t.Fatalf("%d external-id reads for a title whose certification is unknown", api.idCalls.Load())
					}
					// A dropped connection is retried once by net/http itself,
					// which is not the filmography's doing.
					if limit := int32(1); api.certCalls.Load() > limit+boolInt(failure == "reset") {
						t.Fatalf("%d certification reads: the filmography must not retry", api.certCalls.Load())
					}
				})
			}
		}
	}
	// A certification that is simply absent, and a title TMDB has no record of,
	// are definitive: the credit is out (fail closed) or in (allow unrated), and
	// the request goes on to the others.
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 1, "Unrated", 9) + `,` + credit("movie", 2, "Fine", 8) + `,` + credit("tv", 3, "Unrated series", 7) + `]}`,
		ratings: map[string]string{"movie/2": "G"}}
	srv, stream := filmographyServer(t, api, config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"})
	if rows, err := srv.Filmography(context.Background(), stream, 7, true, true); err != nil || !slices.Equal(rowKeys(rows), []string{"movie:tt0000002"}) {
		t.Fatalf("absent certifications: %v, %v", rowKeys(rows), err)
	}
	srv, stream = filmographyServer(t, api, config.MetadataProfileConfig{Name: "Default", MaxCertification: "13", AllowUnrated: &yes})
	if rows, err := srv.Filmography(context.Background(), stream, 7, true, true); err != nil || !slices.Equal(rowKeys(rows), []string{"movie:tt0000001", "movie:tt0000002", "series:tt0000003"}) {
		t.Fatalf("absent certifications, allow unrated: %v, %v", rowKeys(rows), err)
	}
}

// The certification catalogs rely on keeps its meaning: a failed read is an
// unrated title, which only the profile's allow_unrated lets through. The
// filmography does not share that fold.
func TestTMDBCertAgeKeepsTheCatalogFold(t *testing.T) {
	api := &filmographyAPI{certFail: map[string]string{"movie/1": "500", "tv/2": "500"}, ratings: map[string]string{"movie/3": "PG"}}
	srv, _ := filmographyServer(t, api)
	for _, c := range []struct {
		mediaType string
		id        int
		known     bool
		err       bool
	}{{"movie", 1, false, true}, {"tv", 2, false, true}, {"movie", 3, true, false}, {"movie", 4, false, false}} {
		age, known := srv.tmdbCertAge(c.mediaType, c.id)
		_, knownCtx, err := srv.certs.lookup(context.Background(), srv.certs.epochFor(srv.runtime().tmdbClient, srv.runtime().tvdbClient), srv.runtime().tmdbClient, c.mediaType, c.id)
		if known != c.known || knownCtx != c.known || (err != nil) != c.err || (!c.known && age != 0) {
			t.Errorf("%s/%d: tmdbCertAge known=%v age=%d, context variant known=%v err=%v", c.mediaType, c.id, known, age, knownCtx, err)
		}
	}
}

// No metadata for the stream, an unknown person and a provider failure are
// three different answers.
func TestFilmographyErrors(t *testing.T) {
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 1, "M", 5) + `]}`}
	srv, stream := filmographyServer(t, api)
	if _, err := srv.Filmography(context.Background(), nil, 7, true, true); !errors.Is(err, ErrMetadataDisabled) {
		t.Fatalf("no stream: %v", err)
	}
	if _, err := srv.Filmography(context.Background(), stream, 404, true, true); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("unknown person: %v", err)
	}
	if _, err := srv.Filmography(context.Background(), stream, 0, true, true); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("person 0: %v", err)
	}
	if _, err := metaTestServer(t, nil, nil, nil).Filmography(context.Background(), stream, 7, true, true); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("no TMDB: %v", err)
	}
	down := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }, nil, nil)
	if _, err := down.Filmography(context.Background(), stream, 7, true, true); err == nil || errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("a credits failure must be an error, not a missing person: %v", err)
	}
}

func manyCredits(n int) string {
	items := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		// Popularity falls with the number, so the first credits are the ones
		// the budget keeps.
		items = append(items, credit("movie", i, "Movie "+strconv.Itoa(i), float64(1000-i)))
	}
	return `{"id":7,"crew":[],"cast":[` + strings.Join(items, ",") + `]}`
}

// The identity budget and the concurrency cap hold however long the
// filmography is, and the part that is kept is the most popular, the same on
// every request. Under a cap each candidate costs one certification read and
// one external-ids read, no more.
func TestFilmographyIsBounded(t *testing.T) {
	api := &filmographyAPI{credits: manyCredits(300), ratings: map[string]string{}}
	for i := 1; i <= 300; i++ {
		api.ratings["movie/"+strconv.Itoa(i)] = "PG"
	}
	// Hold every request open until a full set is in flight, so the peak is
	// the concurrency cap, not luck.
	var gate sync.WaitGroup
	gate.Add(externalIDConcurrency)
	var admitted atomic.Int32
	api.onCert = func(ctx context.Context, key string) {
		if admitted.Add(1) <= externalIDConcurrency {
			gate.Done()
			gate.Wait()
		}
	}
	srv, stream := filmographyServer(t, api, config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"})
	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := api.idCalls.Load(); got != filmographyLookups || api.certCalls.Load() != filmographyLookups || len(rows) != filmographyLookups {
		t.Fatalf("%d identity reads, %d certification reads, %d rows, want %d each", got, api.certCalls.Load(), len(rows), filmographyLookups)
	}
	if peak := api.peak.Load(); peak > externalIDConcurrency {
		t.Fatalf("peak identity concurrency %d, want at most %d", peak, externalIDConcurrency)
	}
	if rows[0].ID != "tt0000001" || rows[len(rows)-1].ID != fmt.Sprintf("tt%07d", filmographyLookups) {
		t.Fatalf("kept %v..%v, want the %d most popular", rows[0].ID, rows[len(rows)-1].ID, filmographyLookups)
	}
}

// A request that was cancelled before it began makes no provider request at
// all, however warm the cache: ending is an error, not an answer.
func TestFilmographyPreCancelledMakesNoProviderCalls(t *testing.T) {
	api := &filmographyAPI{credits: manyCredits(10)}
	srv, stream := filmographyServer(t, api, config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"})
	// Warm the cache first, to show that even cached answers are not served.
	api.ratings = map[string]string{}
	for i := 1; i <= 10; i++ {
		api.ratings["movie/"+strconv.Itoa(i)] = "G"
	}
	if _, err := srv.Filmography(context.Background(), stream, 7, true, true); err != nil {
		t.Fatal(err)
	}
	calls := func() int32 { return api.creditCalls.Load() + api.certCalls.Load() + api.idCalls.Load() }
	warm := calls()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rows, err := srv.Filmography(ctx, stream, 7, true, true); !errors.Is(err, context.Canceled) || rows != nil || calls() != warm {
		t.Fatalf("warm: rows %v, err %v, %d new calls", rows, err, calls()-warm)
	}
	cold := &filmographyAPI{credits: manyCredits(10)}
	srv, stream = filmographyServer(t, cold, config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"})
	if rows, err := srv.Filmography(ctx, stream, 7, true, true); !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatalf("cold: rows %v, err %v", rows, err)
	}
	if n := cold.creditCalls.Load() + cold.certCalls.Load() + cold.idCalls.Load(); n != 0 {
		t.Fatalf("a pre-cancelled request made %d provider calls", n)
	}
}

// Cancelling after a title's certification was read, and before its identity
// was asked for, prevents the second read.
func TestFilmographyCancelBetweenCertificationAndIdentity(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 1, "A", 9) + `]}`, ratings: map[string]string{"movie/1": "G"}}
	api.onCert = func(context.Context, string) { cancel() } // the answer is still delivered
	srv, stream := filmographyServer(t, api, config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"})
	rows, err := srv.Filmography(ctx, stream, 7, true, true)
	if !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatalf("rows %v, err %v: a cancelled request is not a partial success", rowKeys(rows), err)
	}
	if api.idCalls.Load() != 0 {
		t.Fatalf("%d identity reads after the cancel", api.idCalls.Load())
	}
}

// Admission is cancellation-aware: with every slot held by a request that is
// in flight, a cancel ends the call without a ninth identity read being
// started, however many credits are waiting, and no read is left running. The
// answer is the cancellation, though a few credits had been resolved.
func TestFilmographyCancelWhileSlotsAreHeld(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api := &filmographyAPI{credits: manyCredits(300)}
	arrived := make(chan struct{}, 1000)
	release := make(chan struct{})
	var started atomic.Int32
	api.onIDs = func(rctx context.Context, key string) {
		// The first two answer at once: some credits are resolved before the
		// rest block.
		if started.Add(1) <= 2 {
			return
		}
		arrived <- struct{}{}
		select {
		case <-release:
		case <-rctx.Done():
		}
	}
	srv, stream := filmographyServer(t, api)
	type outcome struct {
		rows []MetaPreview
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		rows, err := srv.Filmography(ctx, stream, 7, true, true)
		done <- outcome{rows, err}
	}()
	// Every slot is held once two credits answered and the rest are blocked.
	for range externalIDConcurrency {
		<-arrived
	}
	// The call is still running, with its admission loop waiting for a slot.
	select {
	case out := <-done:
		t.Fatalf("returned before the cancel: %v, %v", rowKeys(out.rows), out.err)
	default:
	}
	cancel()
	out := <-done
	close(release)
	api.handlers.Wait()
	if !errors.Is(out.err, context.Canceled) || out.rows != nil {
		t.Fatalf("rows %v, err %v", rowKeys(out.rows), out.err)
	}
	// 2 answered at once, the rest of the 8 slots were held: nothing more began.
	if got := api.idCalls.Load(); got < externalIDConcurrency || got > externalIDConcurrency+2 {
		t.Fatalf("%d identity reads, want %d..%d: a slot freed by the cancel must not admit more credits", got, externalIDConcurrency, externalIDConcurrency+2)
	}
	if api.inflight.Load() != 0 {
		t.Fatalf("%d reads still running", api.inflight.Load())
	}
}

// A provider failure, unlike an unrated title, ends the request: the first
// failed read is its error, nothing is retried, and no candidate starts after
// it beyond the reads already in flight.
func TestFilmographyProviderFailureEndsTheRequest(t *testing.T) {
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 1, "A", 9) + `,` + credit("movie", 2, "B", 8) + `,` + credit("movie", 3, "C", 7) + `]}`,
		failing: map[string]bool{"movie/2": true}}
	srv, stream := filmographyServer(t, api)
	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if !errors.Is(err, errFilmographyProvider) || rows != nil {
		t.Fatalf("one failure: %v, %v", rowKeys(rows), err)
	}
	if got := api.idCalls.Load(); got > 3 {
		t.Fatalf("%d lookups for 3 credits: a failed one must not be retried", got)
	}
	// Asked again, the reads that finished are cached; at most the three
	// credits are read once more, never more.
	before := api.idCalls.Load()
	_, _ = srv.Filmography(context.Background(), stream, 7, true, true)
	if got := api.idCalls.Load() - before; got > 3 {
		t.Fatalf("a repeat made %d identity reads for 3 credits", got)
	}

	all := &filmographyAPI{credits: manyCredits(300), failing: map[string]bool{}}
	for i := 1; i <= 300; i++ {
		all.failing["movie/"+strconv.Itoa(i)] = true
	}
	srv, stream = filmographyServer(t, all)
	rows, err = srv.Filmography(context.Background(), stream, 7, true, true)
	if !errors.Is(err, errFilmographyProvider) || rows != nil {
		t.Fatalf("a failing provider: %v, %v", rowKeys(rows), err)
	}
	if got := all.idCalls.Load(); got > 2*externalIDConcurrency {
		t.Fatalf("%d lookups against a failing provider, want at most what was in flight (%d)", got, 2*externalIDConcurrency)
	}
}

// Two TMDB records that share an IMDb id are one item.
func TestFilmographyListsAnItemOnce(t *testing.T) {
	api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit("movie", 1, "A", 9) + `,` + credit("movie", 2, "A again", 8) + `]}`,
		imdb: map[string]string{"movie/1": "tt0000042", "movie/2": "tt0000042"}}
	srv, stream := filmographyServer(t, api)
	rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
	if err != nil || !slices.Equal(rowKeys(rows), []string{"movie:tt0000042"}) {
		t.Fatalf("%v, %v", rowKeys(rows), err)
	}
}

func boolInt(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// findBody is TMDB's /find answer for imdbID, consistent with the external
// ids: each record the fake knows of (the credits, a.imdb's, a.extraFind's)
// that its external ids answer with imdbID.
func (a *filmographyAPI) findBody(imdbID string) string {
	known := slices.Collect(maps.Keys(a.imdb))
	var credits struct{ Cast, Crew []tmdb.SearchMultiResult }
	_ = json.Unmarshal([]byte(a.credits), &credits)
	for _, c := range append(credits.Cast, credits.Crew...) {
		known = append(known, c.MediaType+"/"+strconv.Itoa(c.ID))
	}
	known = append(known, a.extraFind[imdbID]...)
	slices.Sort(known)
	var movies, series []string
	for _, key := range slices.Compact(known) {
		kind, id, _ := strings.Cut(key, "/")
		ext := a.imdb[key]
		if ext == "" {
			ext = fmt.Sprintf("tt%07s", id)
		}
		if ext != imdbID || a.missing[key] || a.noIMDb[key] || a.findHidden[key] {
			continue
		}
		if kind == "movie" {
			movies = append(movies, `{"id":`+id+`}`)
		} else {
			series = append(series, `{"id":`+id+`}`)
		}
	}
	return `{"movie_results":[` + strings.Join(movies, ",") + `],"tv_results":[` + strings.Join(series, ",") + `],"person_results":[]}`
}
