package tmdb

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/metacache"
)

// persistentClient is a client whose response cache is backed by a real
// database in a temporary directory, so what reaches the persistent layer can
// be counted.
func persistentClient(t *testing.T, baseURL string) (*Client, *persistence.MetadataCacheStore, string) {
	t.Helper()
	dir := t.TempDir()
	mgr, err := persistence.GetManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	store := mgr.MetadataCacheStore()
	c := NewClientWithCache("key", metacache.New(store, "tmdb"))
	c.BaseURL = baseURL
	return c, store, dir
}

// certReads are the two certification reads, keyed by what they are called.
func certReads(c *Client, id int) map[string]func(context.Context) (n int, err error) {
	return map[string]func(context.Context) (int, error){
		"movie": func(ctx context.Context) (int, error) {
			r, err := c.FetchMovieCertifications(ctx, id)
			if err != nil {
				return 0, err
			}
			return len(r.Certifications()), nil
		},
		"tv": func(ctx context.Context) (int, error) {
			r, err := c.FetchTVCertifications(ctx, id)
			if err != nil {
				return 0, err
			}
			return len(r.Certifications()), nil
		},
	}
}

const (
	movieRated = `{"id":7,"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]}`
	tvRated    = `{"id":7,"results":[{"iso_3166_1":"US","rating":"TV-MA"}]}`
)

// A 200 whose body is not a complete answer in the endpoint's shape is an
// error, never "no rating": a valid empty list is the only way TMDB says a
// title is unrated. Nothing invalid reaches either cache layer.
func TestCertificationPayloadMustBeAnAnswer(t *testing.T) {
	commonInvalid := map[string]string{
		"null":                  `null`,
		"empty object":          `{}`,
		"null results":          `{"results":null}`,
		"id only":               `{"id":7}`,
		"results not a list":    `{"results":{}}`,
		"array":                 `[]`,
		"string":                `"results"`,
		"empty body":            ``,
		"truncated":             `{"results":[{"iso_3166_1":"US"`,
		"garbage after":         `{"results":[]}garbage`,
		"garbage after content": movieRated + `}`,
		"second value":          `{"results":[]} {"results":[]}`,
		"null entry":            `{"results":[null]}`,
		"scalar entry":          `{"results":["US"]}`,
		"array entry":           `{"results":[[]]}`,
	}
	for kind := range certReads(nil, 0) {
		rated := map[string]string{"movie": movieRated, "tv": tvRated}[kind]
		// The nested shapes that a loose decode turns into "no rating", and
		// the repeated fields that let a later empty value erase a restrictive
		// one.
		nested := map[string]map[string]string{
			"movie": {
				"release dates null element": `{"results":[{"iso_3166_1":"US","release_dates":[null]}]}`,
				"release dates null":         `{"results":[{"iso_3166_1":"US","release_dates":null}]}`,
				"release dates missing":      `{"results":[{"iso_3166_1":"US"}]}`,
				"release dates not a list":   `{"results":[{"iso_3166_1":"US","release_dates":{}}]}`,
				"release date not an object": `{"results":[{"iso_3166_1":"US","release_dates":["R"]}]}`,
				"certification missing":      `{"results":[{"iso_3166_1":"US","release_dates":[{}]}]}`,
				"certification null":         `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":null}]}]}`,
				"certification a number":     `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":17}]}]}`,
				"country null":               `{"results":[{"iso_3166_1":null,"release_dates":[{"certification":"R"}]}]}`,
				"duplicate certification":    `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R","certification":""}]}]}`,
				"duplicate, other casing":    `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R","Certification":""}]}]}`,
				"duplicate release dates":    `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}],"release_dates":[]}]}`,
				"duplicate results":          `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}],"results":[]}`,
				"duplicate, long s":          `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}],"reſults":[]}`,
			},
			"tv": {
				"rating null":             `{"results":[{"iso_3166_1":"US","rating":null}]}`,
				"rating missing":          `{"results":[{"iso_3166_1":"US"}]}`,
				"rating a number":         `{"results":[{"iso_3166_1":"US","rating":17}]}`,
				"rating a list":           `{"results":[{"iso_3166_1":"US","rating":["TV-MA"]}]}`,
				"country null":            `{"results":[{"iso_3166_1":null,"rating":"TV-MA"}]}`,
				"duplicate rating":        `{"results":[{"iso_3166_1":"US","rating":"TV-MA","rating":""}]}`,
				"duplicate, other casing": `{"results":[{"iso_3166_1":"US","rating":"TV-MA","Rating":""}]}`,
				"duplicate, upper":        `{"results":[{"iso_3166_1":"US","rating":"TV-MA","RATING":""}]}`,
				"duplicate results":       `{"results":[{"iso_3166_1":"US","rating":"TV-MA"}],"results":[]}`,
				"duplicate country":       `{"results":[{"iso_3166_1":"US","iso_3166_1":"DE","rating":"TV-MA"}]}`,
			},
		}[kind]
		invalid := maps.Clone(commonInvalid)
		for name, raw := range nested {
			invalid[name] = raw
		}
		// One label in this kind's shape. The decoder repairs bytes that are not
		// UTF-8 and escapes of an unpaired surrogate into U+FFFD, which no rating
		// table knows: a restrictive label would then read as an unrecognized one.
		withLabel := func(label string) string {
			if kind == "movie" {
				return `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"` + label + `"}]}]}`
			}
			return `{"results":[{"iso_3166_1":"US","rating":"` + label + `"}]}`
		}
		for name, label := range map[string]string{
			"unicode: invalid byte after R":     "R\xff",
			"unicode: invalid byte after TV-MA": "TV-MA\xc0",
			"unicode: truncated sequence":       "R\xe2\x82",
			"unicode: encoded surrogate":        "R\xed\xa0\x80",
			"unicode: lone high surrogate":      `R\ud800`,
			"unicode: lone low surrogate":       `R\udc00`,
			"unicode: high, then a letter":      `R\ud800A`,
			"unicode: high, then high":          `R\ud800\ud800`,
			"unicode: reversed pair":            `R\udc00\ud800`,
			"unicode: high at the end":          `TV-MA\ud83d`,
			"unicode: truncated escape":         `R\ud8`,
			"unicode: escape not hex":           `R\uzzzz`,
		} {
			invalid[name] = withLabel(label)
		}
		// A key is text too.
		invalid["unicode: invalid byte in a key"] = "{\"re\xffsults\":[]}"
		invalid["unicode: lone surrogate in a key"] = `{"re\ud800sults":[]}`
		valid := map[string]string{
			"empty list":          `{"id":7,"results":[]}`,
			"empty list no id":    `{"results":[]}`,
			"trailing whitespace": "{\"results\":[]}\n\t ",
			"rated":               rated,
			// Well-formed Unicode is kept as it is: a valid pair, U+FFFD itself
			// (literal or escaped), accents, and an escaped backslash that only
			// looks like the start of an escape.
			"unicode: valid pair":      withLabel(`R😀`),
			"unicode: literal U+FFFD":  withLabel("R�"),
			"unicode: escaped U+FFFD":  withLabel(`R�`),
			"unicode: accents":         withLabel("Déconseillé"),
			"unicode: escaped accents": withLabel(`Déconseillé`),
			"unicode: escaped slash":   withLabel(`R\\ud800`),
			"empty certification": map[string]string{
				"movie": `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":""}]},{"iso_3166_1":"DE","release_dates":[]}]}`,
				"tv":    `{"results":[{"iso_3166_1":"US","rating":""}]}`,
			}[kind],
		}
		t.Run(kind, func(t *testing.T) {
			var body atomic.Value
			var calls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, body.Load().(string))
			}))
			defer ts.Close()
			c, store, _ := persistentClient(t, ts.URL)
			read := certReads(c, 7)[kind]

			for name, raw := range invalid {
				body.Store(raw)
				before := calls.Load()
				if _, err := read(context.Background()); !errors.Is(err, ErrInvalidResponse) {
					t.Errorf("%s: err %v, want ErrInvalidResponse", name, err)
				}
				if calls.Load() != before+1 {
					t.Errorf("%s: %d requests", name, calls.Load()-before)
				}
				if n := store.Count(); n != 0 {
					t.Fatalf("%s: an invalid response reached the persistent cache (%d rows)", name, n)
				}
			}
			// A rejected answer is not remembered in memory either: asking again asks TMDB.
			body.Store(`{}`)
			before := calls.Load()
			_, _ = read(context.Background())
			_, _ = read(context.Background())
			if calls.Load() != before+2 {
				t.Errorf("a rejected answer was served from memory: %d requests for 2 reads", calls.Load()-before)
			}

			id := 100
			for name, raw := range valid {
				id++ // each answer is cached under its own title
				body.Store(raw)
				got, err := certReads(c, id)[kind](context.Background())
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				if (got > 0) != (name == "rated" || strings.HasPrefix(name, "unicode: ")) {
					t.Errorf("%s: %d certifications", name, got)
				}
			}
			// Even a valid answer is kept by no cache layer.
			if n := store.Count(); n != 0 {
				t.Fatalf("%d rows in the response cache after certification reads", n)
			}
		})
	}
}

// eofSignal runs fn once the response body has been read to its end, which is
// the moment before the client vets the body and writes it to its cache.
type eofSignal struct {
	io.ReadCloser
	once sync.Once
	fn   func()
}

func (e *eofSignal) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	if err == io.EOF {
		e.once.Do(e.fn)
	}
	return n, err
}

type afterBody struct {
	base http.RoundTripper
	fn   func()
}

func (a afterBody) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := a.base.RoundTrip(r)
	if err == nil {
		resp.Body = &eofSignal{ReadCloser: resp.Body, fn: a.fn}
	}
	return resp, err
}

// The persistent cache write is part of the request: while another handle
// holds the database's write lock, a request cancelled once TMDB has answered
// returns with its context's error instead of waiting out the database's lock
// timeout (5s) and then reporting success. The abandoned write leaves no row,
// and the next request, with a live context, gets its answer. The cancel
// arrives as the response completes, which is the last moment before the write
// (the wait inside the database itself is the persistence package's test, on
// a timeout no test could outlast).
func TestRequestWaitingOnTheCacheLockEndsWhenCancelled(t *testing.T) {
	var served atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		_, _ = io.WriteString(w, `{"id":5,"imdb_id":"tt0000005"}`)
	}))
	defer ts.Close()
	c, store, dir := persistentClient(t, ts.URL)

	// Another handle takes the database's write lock and keeps it.
	holder, err := sql.Open("sqlite", filepath.Join(dir, "streamnzb.db")+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	lock, err := holder.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Skipf("no SQLite writer lock to hold: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.client.Transport = afterBody{base: c.client.Transport, fn: cancel}
	_, err = c.GetExternalIDsVerifiedCtx(ctx, 5, "movie")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled (not a success after the database's lock timeout)", err)
	}
	if _, err := lock.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if n := store.Count(); n != 0 {
		t.Fatalf("the abandoned request wrote %d rows", n)
	}

	c.client.Transport = c.client.Transport.(afterBody).base
	got, err := c.GetExternalIDsVerifiedCtx(context.Background(), 5, "movie")
	if err != nil || got.IMDbID != "tt0000005" {
		t.Fatalf("next request: %+v, %v", got, err)
	}
	// A cancelled request published nothing, in memory either, so this one
	// asked TMDB again and its answer is the one now cached.
	if served.Load() != 2 || store.Count() != 1 {
		t.Fatalf("TMDB asked %d times, %d rows cached: the cancelled request published, or the next did not", served.Load(), store.Count())
	}
}

// A genre list is a list of genres, an empty one included; anything else is an
// error, is never cached, and a cached copy of it is replaced by the next valid
// answer.
func TestGenreListMustBeAList(t *testing.T) {
	good := `{"genres":[{"id":28,"name":"Action"},{"id":35,"name":"Comedy"}]}`
	invalid := map[string]string{
		"empty object": `{}`, "null": `null`, "null genres": `{"genres":null}`, "not a list": `{"genres":{}}`,
		"null entry": `{"genres":[null]}`, "string id": `{"genres":[{"id":"28","name":"Action"}]}`,
		"fractional id": `{"genres":[{"id":28.5,"name":"Action"}]}`, "no name": `{"genres":[{"id":28}]}`,
		"null name": `{"genres":[{"id":28,"name":null}]}`, "no id": `{"genres":[{"name":"Action"}]}`,
		"duplicate genres": good[:len(good)-1] + `,"genres":[]}`, "duplicate name": `{"genres":[{"id":28,"name":"Action","name":""}]}`,
		"garbage after": `{"genres":[]}x`, "truncated": `{"genres":[{"id":28`, "empty body": ``,
	}
	var body atomic.Value
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer ts.Close()
	c, store, _ := persistentClient(t, ts.URL)
	for name, raw := range invalid {
		body.Store(raw)
		if _, err := c.GenreListVerifiedCtx(context.Background(), "movie", ""); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("%s: err %v, want ErrInvalidResponse", name, err)
		}
		if store.Count() != 0 {
			t.Fatalf("%s: an invalid genre list reached the persistent cache", name)
		}
	}
	for _, raw := range []string{`{"genres":[]}`, good} {
		body.Store(raw)
		c2 := NewClientWithCache("key", metacache.New(nil, "tmdb"))
		c2.BaseURL = ts.URL
		if _, err := c2.GenreListVerifiedCtx(context.Background(), "tv", ""); err != nil {
			t.Errorf("%s: %v", raw, err)
		}
	}

	// A cached invalid list, in either layer, is a miss that the next valid answer replaces.
	store.Put("tmdb", "source/"+c.Source()+"/genre/movie/list?", []byte(`{}`), time.Hour)
	body.Store(good)
	before := calls.Load()
	got, err := c.GenreListVerifiedCtx(context.Background(), "movie", "")
	if err != nil || len(got) != 2 || calls.Load() != before+1 {
		t.Fatalf("recovery: %v, %v, %d requests", got, err, calls.Load()-before)
	}
	if got, err := c.GenreListVerifiedCtx(context.Background(), "movie", ""); err != nil || len(got) != 2 || calls.Load() != before+1 {
		t.Fatalf("repeat: %v, %v, %d requests (want a cache hit)", got, err, calls.Load()-before)
	}
}

// A certification is read from TMDB every time it is asked for and is not
// kept by the response cache: neither layer is read, so an entry that sits
// there, valid-looking or not, decides nothing, and neither is written, so a
// failing database cannot change the answer.
func TestCertificationReadsBypassTheResponseCache(t *testing.T) {
	cases := map[string]struct{ key, cached, served string }{
		"movie": {"/movie/7/release_dates?", movieRated, `{"results":[]}`},
		"tv":    {"/tv/7/content_ratings?", tvRated, `{"results":[]}`},
	}
	for kind, tc := range cases {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, tc.served)
			}))
			defer ts.Close()
			c, store, _ := persistentClient(t, ts.URL)
			// The cache holds a restrictive answer, in both layers; TMDB says unrated now.
			store.Put("tmdb", tc.key, []byte(tc.cached), time.Hour)
			c.cache.Put(tc.key, []byte(tc.cached), time.Hour)
			read := certReads(c, 7)[kind]
			for i := 1; i <= 2; i++ {
				if n, err := read(context.Background()); err != nil || n != 0 || int(calls.Load()) != i {
					t.Fatalf("read %d: %d certifications, %v, %d requests: the cache must neither answer nor be asked", i, n, err, calls.Load())
				}
			}
			if body, _ := store.Get("tmdb", tc.key); string(body) != tc.cached {
				t.Fatalf("a certification read wrote to the database: %q", body)
			}
			if body, _ := c.cache.Get(tc.key); string(body) != tc.cached {
				t.Fatalf("a certification read wrote to memory: %q", body)
			}
			// Unavailable, not found and refused answers are errors, never "unrated".
			for status, want := range map[int]string{http.StatusNotFound: "not found", http.StatusInternalServerError: "status", http.StatusTooManyRequests: "status"} {
				bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
				c.BaseURL = bad.URL
				_, err := read(context.Background())
				bad.Close()
				if err == nil || (status == http.StatusNotFound) != errors.Is(err, ErrNotFound) {
					t.Errorf("%s: %v (%s)", http.StatusText(status), err, want)
				}
			}
			// An answer past the bound is invalid, not buffered whole.
			big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"results":[],"pad":"`+strings.Repeat("x", maxVerifiedBody)+`"}`)
			}))
			defer big.Close()
			c.BaseURL = big.URL
			if _, err := read(context.Background()); !errors.Is(err, ErrInvalidResponse) {
				t.Errorf("oversized answer: %v", err)
			}
			// A context that is done makes no request.
			c.BaseURL = ts.URL
			before := calls.Load()
			done, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := read(done); !errors.Is(err, context.Canceled) || calls.Load() != before {
				t.Errorf("ended context: %v, %d requests", err, calls.Load()-before)
			}
		})
	}
}

// Clients of one account and endpoint have one source, whatever else about
// them differs; another token or endpoint is another source; and neither
// credential nor address can be read back from it.
func TestClientSourceIdentifiesAccountAndEndpoint(t *testing.T) {
	a := NewClient("token-a")
	a.BaseURL = "https://tmdb.example/3"
	same := NewClient("token-a")
	same.BaseURL = "https://tmdb.example/3"
	otherToken := NewClient("token-b")
	otherToken.BaseURL = a.BaseURL
	otherURL := NewClient("token-a")
	otherURL.BaseURL = "https://mirror.example/3"
	if a.Source() != same.Source() || a.Source() == otherToken.Source() || a.Source() == otherURL.Source() {
		t.Fatal("source does not follow the token and the endpoint")
	}
	if (*Client)(nil).Source() != "" {
		t.Fatal("no client has no source")
	}
	for _, secret := range []string{"token-a", "tmdb.example"} {
		if strings.Contains(a.Source(), secret) {
			t.Fatalf("source %q reveals %q", a.Source(), secret)
		}
	}
}

// The catalogs read genre lists as they always did: an answer that is not a
// list of genres is "no genres", not an error. Only a caller that names rows
// with them (GenreListVerifiedCtx) is strict.
func TestGenreListKeepsTheLenientReadForCatalogs(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer ts.Close()
	c := NewClient("key")
	c.BaseURL = ts.URL
	if got, err := c.GenreList("movie", ""); err != nil || len(got) != 0 {
		t.Fatalf("lenient read of {}: %v, %v", got, err)
	}
	if _, err := c.GenreListVerifiedCtx(context.Background(), "tv", ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("verified read of {}: %v", err)
	}
}

// A certification read does not depend on the database: with the response
// cache's database closed, it is answered all the same, restrictive ratings
// included.
func TestCertificationReadsDoNotNeedTheDatabase(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]}`)
	}))
	defer ts.Close()
	mgr, err := persistence.GetManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := NewClientWithCache("key", metacache.New(mgr.MetadataCacheStore(), "tmdb"))
	c.BaseURL = ts.URL
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := c.FetchMovieCertifications(context.Background(), 1)
	if err != nil || len(got.Results) != 1 || got.Results[0].ReleaseDates[0].Certification != "R" {
		t.Fatalf("%+v, %v", got, err)
	}
}

// A read that has to be written to the response cache ends with its context
// when the database holds the write up, and is an error, never a success the
// caller may act on; a certification read at the same moment, which touches
// no cache, is answered. (SQLite: the lock is its writer lock.)
func TestCancelledCacheWriteIsNotASuccessAndCertificationsDoNotWaitForIt(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/external_ids") {
			_, _ = io.WriteString(w, `{"imdb_id":"tt0000009"}`)
			return
		}
		_, _ = io.WriteString(w, `{"results":[]}`)
	}))
	defer ts.Close()
	c, _, dir := persistentClient(t, ts.URL)
	holder, err := sql.Open("sqlite", filepath.Join(dir, "streamnzb.db")+"?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	lock, err := holder.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Skipf("no SQLite writer lock to hold: %v", err)
	}
	defer lock.ExecContext(context.Background(), "ROLLBACK")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	got, err := c.GetExternalIDsVerifiedCtx(ctx, 9, "movie")
	if err == nil || got != nil {
		t.Fatalf("a read whose cache write was abandoned succeeded: %+v, %v", got, err)
	}
	if waited := time.Since(began); waited > 3*time.Second {
		t.Fatalf("the read waited %v for the database after its context ended", waited)
	}
	for name, read := range certReads(c, 9) {
		if n, err := read(context.Background()); err != nil || n != 0 {
			t.Fatalf("%s certification read with the database held: %d, %v", name, n, err)
		}
	}
}

// A find by IMDb id that a decision rests on is two lists of records with
// whole, positive ids; anything else is an error and is never cached, and a
// valid answer is cached bound to its source.
func TestFindIMDbMustListRecords(t *testing.T) {
	good := `{"movie_results":[{"id":1}],"tv_results":[{"id":2}],"person_results":[]}`
	invalid := map[string]string{
		"empty object": `{}`, "null": `null`, "no series list": `{"movie_results":[]}`, "no film list": `{"tv_results":[]}`,
		"null list": `{"movie_results":null,"tv_results":[]}`, "null record": `{"movie_results":[null],"tv_results":[]}`,
		"string id": `{"movie_results":[{"id":"1"}],"tv_results":[]}`, "no id": `{"movie_results":[],"tv_results":[{}]}`,
		"zero id": `{"movie_results":[{"id":0}],"tv_results":[]}`, "fractional id": `{"movie_results":[{"id":1.5}],"tv_results":[]}`,
		"duplicate list": `{"movie_results":[{"id":1}],"tv_results":[],"movie_results":[]}`,
		"garbage after":  good + `x`, "truncated": `{"movie_results":[{"id":1`,
	}
	var body atomic.Value
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer ts.Close()
	c, store, _ := persistentClient(t, ts.URL)
	for name, raw := range invalid {
		body.Store(raw)
		if _, err := c.FindIMDbVerifiedCtx(context.Background(), "tt0000001"); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("%s: err %v, want ErrInvalidResponse", name, err)
		}
		if store.Count() != 0 {
			t.Fatalf("%s: an invalid answer reached the persistent cache", name)
		}
	}
	body.Store(good)
	before := calls.Load()
	for range 2 {
		got, err := c.FindIMDbVerifiedCtx(context.Background(), "tt0000001")
		if err != nil || len(got.MovieResults) != 1 || got.MovieResults[0].ID != 1 || len(got.TVResults) != 1 || got.TVResults[0].ID != 2 {
			t.Fatalf("valid answer: %+v, %v", got, err)
		}
	}
	if calls.Load() != before+1 || store.Count() != 1 {
		t.Fatalf("%d requests, %d rows: want one request, cached once", calls.Load()-before, store.Count())
	}
}
