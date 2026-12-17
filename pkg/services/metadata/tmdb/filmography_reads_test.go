package tmdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/metacache"
)

// openCacheStore is a persistent response-cache store in a temporary
// directory: on SQLite, or, when STREAMNZB_TEST_POSTGRES_DSN is set, in a
// throwaway schema on that server. pg says which.
func openCacheStore(t *testing.T) (store *persistence.MetadataCacheStore, dir string, pg bool) {
	t.Helper()
	dir = t.TempDir()
	if base := strings.TrimSpace(os.Getenv("STREAMNZB_TEST_POSTGRES_DSN")); base != "" {
		admin, err := sql.Open("pgx", base)
		if err != nil {
			t.Fatal(err)
		}
		schema := fmt.Sprintf("snzb_tmdb_%d_%d", time.Now().UnixNano(), os.Getpid())
		if _, err := admin.Exec(`CREATE SCHEMA "` + schema + `"`); err != nil {
			admin.Close()
			t.Fatalf("create schema on STREAMNZB_TEST_POSTGRES_DSN: %v", err)
		}
		t.Cleanup(func() {
			_, _ = admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
			admin.Close()
		})
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		persistence.Configure(persistence.Settings{Backend: persistence.BackendPostgres, DSN: base + sep + "search_path=" + schema})
		t.Cleanup(func() { persistence.Configure(persistence.Settings{}) }) // after Close: later tests open SQLite again
		pg = true
	}
	mgr, err := persistence.GetManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if got := mgr.Backend(); (got == persistence.BackendPostgres) != pg {
		t.Fatalf("backend %q, want postgres=%v", got, pg)
	}
	return mgr.MetadataCacheStore(), dir, pg
}

// stub is a TMDB endpoint that serves whatever body (and status) is set for
// a path, and counts the requests for each.
type stub struct {
	*httptest.Server
	bodies map[string]*atomic.Value // path -> [2]any{status, body}
	calls  map[string]*atomic.Int32
	delay  atomic.Int64 // nanoseconds
}

func newStub(t *testing.T, paths ...string) *stub {
	s := &stub{bodies: map[string]*atomic.Value{}, calls: map[string]*atomic.Int32{}}
	for _, p := range paths {
		s.bodies[p], s.calls[p] = &atomic.Value{}, &atomic.Int32{}
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, ok := s.bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.calls[r.URL.Path].Add(1)
		if d := time.Duration(s.delay.Load()); d > 0 {
			select {
			case <-time.After(d):
			case <-r.Context().Done():
				return
			}
		}
		set := v.Load().([2]any)
		w.WriteHeader(set[0].(int))
		_, _ = io.WriteString(w, set[1].(string))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *stub) serve(path string, status int, body string) {
	s.bodies[path].Store([2]any{status, body})
}
func (s *stub) n(path string) int32 { return s.calls[path].Load() }

// verifiedRead is one of the filmography's checked reads, by what it reads.
type verifiedRead struct {
	path    string // the stub path it requests
	key     string // its path relative to BaseURL, as cached
	valid   string
	empty   string // a valid answer that has nothing in it
	invalid map[string]string
	read    func(context.Context, *Client) (string, error) // a digest of the answer
}

func verifiedReads() map[string]verifiedRead {
	credits := func(ctx context.Context, c *Client) (string, error) {
		r, err := c.GetPersonCredits(ctx, 7, "")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%d cast %d crew %v", len(r.Cast), len(r.Crew), append(r.Cast, r.Crew...)), nil
	}
	external := func(kind string) func(context.Context, *Client) (string, error) {
		return func(ctx context.Context, c *Client) (string, error) {
			r, err := c.GetExternalIDsVerifiedCtx(ctx, 5, kind)
			if err != nil {
				return "", err
			}
			return "imdb " + r.IMDbID, nil
		}
	}
	externalInvalid := map[string]string{
		"empty object": `{}`, "no imdb_id": `{"id":5}`, "no id": `{"imdb_id":"tt0000005"}`,
		"another record": `{"id":6,"imdb_id":"tt0000006"}`, "string id": `{"id":"5","imdb_id":"tt0000005"}`,
		"malformed imdb id": `{"id":5,"imdb_id":"nm0000005"}`, "short imdb id": `{"id":5,"imdb_id":"tt123"}`,
		"imdb id a number": `{"id":5,"imdb_id":5}`, "duplicate imdb id": `{"id":5,"imdb_id":"tt0000005","imdb_id":null}`,
		"duplicate, other casing": `{"id":5,"imdb_id":"tt0000005","IMDB_ID":""}`,
		"truncated":               `{"id":5,"imdb_id":"tt00`, "trailing data": `{"id":5,"imdb_id":"tt0000005"}{}`,
		"not an object": `[]`, "null": `null`, "empty body": ``, "bad unicode": "{\"id\":5,\"imdb_id\":\"tt0000005\",\"x\":\"\xff\"}",
	}
	return map[string]verifiedRead{
		"credits": {
			path: "/person/7/combined_credits", key: "/person/7/combined_credits?",
			valid: `{"id":7,"cast":[{"id":603,"media_type":"movie","title":"The Matrix","popularity":9,"poster_path":null}],"crew":[{"id":1396,"media_type":"tv","name":"Breaking Bad","adult":false}]}`,
			empty: `{"id":7,"cast":[],"crew":[]}`,
			invalid: map[string]string{
				"empty object": `{}`, "no crew": `{"id":7,"cast":[]}`, "null cast": `{"id":7,"cast":null,"crew":[]}`,
				"cast not a list": `{"id":7,"cast":{},"crew":[]}`, "no id": `{"cast":[],"crew":[]}`,
				"another person": `{"id":8,"cast":[],"crew":[]}`, "null credit": `{"id":7,"cast":[null],"crew":[]}`,
				"credit without id":    `{"id":7,"cast":[{"media_type":"movie","title":"X"}],"crew":[]}`,
				"credit id a string":   `{"id":7,"cast":[{"id":"603","media_type":"movie","title":"X"}],"crew":[]}`,
				"credit id fractional": `{"id":7,"cast":[{"id":60.5,"media_type":"movie","title":"X"}],"crew":[]}`,
				"no media type":        `{"id":7,"cast":[{"id":603,"title":"X"}],"crew":[]}`,
				"null media type":      `{"id":7,"cast":[{"id":603,"media_type":null,"title":"X"}],"crew":[]}`,
				"null adult":           `{"id":7,"cast":[{"id":603,"media_type":"movie","title":"X","adult":null}],"crew":[]}`,
				"popularity a string":  `{"id":7,"cast":[{"id":603,"media_type":"movie","title":"X","popularity":"9"}],"crew":[]}`,
				"duplicate cast":       `{"id":7,"cast":[{"id":603,"media_type":"movie","title":"X"}],"crew":[],"cast":[]}`,
				"duplicate media type": `{"id":7,"cast":[{"id":603,"media_type":"movie","Media_Type":"tv","title":"X"}],"crew":[]}`,
				"truncated":            `{"id":7,"cast":[{"id":603,"media_ty`, "trailing data": `{"id":7,"cast":[],"crew":[]}x`,
				"not an object": `[]`, "null": `null`, "empty body": ``, "lone surrogate": `{"id":7,"cast":[{"id":603,"media_type":"movie","title":"\ud800"}],"crew":[]}`,
			},
			read: credits,
		},
		"movie external ids": {
			path: "/movie/5/external_ids", key: "/movie/5/external_ids?",
			valid: `{"id":5,"imdb_id":"tt0000005","wikidata_id":null}`, empty: `{"id":5,"imdb_id":null}`,
			invalid: externalInvalid, read: external("movie"),
		},
		"tv external ids": {
			path: "/tv/5/external_ids", key: "/tv/5/external_ids?",
			valid: `{"id":5,"imdb_id":"tt0000005","tvdb_id":81189}`, empty: `{"id":5,"imdb_id":""}`,
			invalid: externalInvalid, read: external("tv"),
		},
	}
}

// A checked read's answer is complete and of the record asked for, or it is
// an error that nothing caches: neither layer keeps it, and the provider's
// next valid answer is used at once, not after the 24-hour TTL. A cached copy
// that is not valid, in either layer, is a miss. 404 is ErrNotFound, never
// cached; other failures are errors.
func TestFilmographyReadsAreValidatedBeforeTheCache(t *testing.T) {
	for name, tc := range verifiedReads() {
		t.Run(name, func(t *testing.T) {
			s := newStub(t, tc.path)
			store, _, _ := openCacheStore(t)
			c := NewClientWithCache("key", metacache.New(store, "tmdb"))
			c.BaseURL = s.URL
			ctx := context.Background()
			calls := int32(0)
			for what, body := range tc.invalid {
				s.serve(tc.path, http.StatusOK, body)
				if got, err := tc.read(ctx, c); !errors.Is(err, ErrInvalidResponse) {
					t.Fatalf("%s: %q, %v, want ErrInvalidResponse", what, got, err)
				}
				if calls++; s.n(tc.path) != calls {
					t.Fatalf("%s: %d requests, want %d", what, s.n(tc.path), calls)
				}
				if store.Count() != 0 {
					t.Fatalf("%s: an invalid answer was cached", what)
				}
			}

			// The valid answer is used at once, then cached.
			s.serve(tc.path, http.StatusOK, tc.valid)
			want, err := tc.read(ctx, c)
			if err != nil || s.n(tc.path) != calls+1 {
				t.Fatalf("recovery: %v, %d requests", err, s.n(tc.path)-calls)
			}
			calls++
			s.serve(tc.path, http.StatusOK, `{}`)
			if got, err := tc.read(ctx, c); err != nil || got != want || s.n(tc.path) != calls {
				t.Fatalf("reuse: %q, %v, %d requests", got, err, s.n(tc.path)-calls)
			}

			// An invalid copy in the persistent layer, or in memory, is a miss.
			key := "source/" + c.Source() + tc.key
			for layer, poisoned := range map[string]*Client{
				"persistent": func() *Client {
					store.Put("tmdb", key, []byte(`{}`), time.Hour)
					fresh := NewClientWithCache("key", metacache.New(store, "tmdb"))
					fresh.BaseURL = s.URL
					return fresh
				}(),
				"memory": func() *Client {
					mem := metacache.New(nil, "tmdb")
					mem.Put(key, []byte(tc.invalid["truncated"]), time.Hour)
					fresh := NewClientWithCache("key", mem)
					fresh.BaseURL = s.URL
					return fresh
				}(),
			} {
				s.serve(tc.path, http.StatusOK, tc.valid)
				if got, err := tc.read(ctx, poisoned); err != nil || got != want || s.n(tc.path) != calls+1 {
					t.Fatalf("%s: %q, %v, %d requests", layer, got, err, s.n(tc.path)-calls)
				}
				calls++
			}

			// A valid answer with nothing in it is an answer.
			s.serve(tc.path, http.StatusOK, tc.empty)
			empty := NewClient("key")
			empty.BaseURL = s.URL
			if got, err := tc.read(ctx, empty); err != nil || strings.Contains(got, "tt") {
				t.Fatalf("valid empty answer: %q, %v", got, err)
			}
			calls++

			// 404 is ErrNotFound and not cached; 500 and a timeout are errors.
			for status, want := range map[int]error{http.StatusNotFound: ErrNotFound, http.StatusInternalServerError: nil} {
				s.serve(tc.path, status, `{"status_code":34}`)
				for range 2 {
					fresh := NewClientWithCache("key", metacache.New(nil, "tmdb"))
					fresh.BaseURL = s.URL
					_, err := tc.read(ctx, fresh)
					if err == nil || (want != nil) != errors.Is(err, ErrNotFound) {
						t.Fatalf("status %d: %v", status, err)
					}
					calls++
				}
			}
			if s.n(tc.path) != calls {
				t.Fatalf("%d requests, want %d", s.n(tc.path), calls)
			}
			s.serve(tc.path, http.StatusOK, tc.valid)
			s.delay.Store(int64(time.Second))
			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			fresh := NewClient("key")
			fresh.BaseURL = s.URL
			if _, err := tc.read(short, fresh); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("timeout: %v", err)
			}
		})
	}
}

// A checked answer belongs to the source it came from: a client for another
// endpoint, or another token at the same endpoint, never reads it, while an
// equivalent rebuilt client does, and a source that comes back finds its own
// answers. Entries cached before answers were bound to a source (path-only
// keys) are not read by checked reads. The lenient reads keep their shared
// path-only entries.
func TestFilmographyReadsAreBoundToTheirSource(t *testing.T) {
	reads := verifiedReads()
	reads["genres"] = verifiedRead{
		path: "/genre/movie/list", key: "/genre/movie/list?",
		read: func(ctx context.Context, c *Client) (string, error) {
			g, err := c.GenreListVerifiedCtx(ctx, "movie", "")
			return fmt.Sprint(g), err
		},
	}
	answers := map[string][2]string{ // endpoint A's, endpoint B's
		"credits": {`{"id":7,"cast":[{"id":1,"media_type":"movie","title":"From A"}],"crew":[]}`,
			`{"id":7,"cast":[{"id":2,"media_type":"tv","name":"From B"}],"crew":[]}`},
		"movie external ids": {`{"id":5,"imdb_id":"tt1111111"}`, `{"id":5,"imdb_id":"tt2222222"}`},
		"tv external ids":    {`{"id":5,"imdb_id":"tt3333333"}`, `{"id":5,"imdb_id":"tt4444444"}`},
		"genres":             {`{"genres":[{"id":1,"name":"A genre"}]}`, `{"genres":[{"id":1,"name":"B genre"}]}`},
	}
	store, _, _ := openCacheStore(t)
	for _, layer := range []string{"memory only", "persistent"} {
		for name, tc := range reads {
			t.Run(layer+"/"+name, func(t *testing.T) {
				a, b := newStub(t, tc.path), newStub(t, tc.path)
				a.serve(tc.path, http.StatusOK, answers[name][0])
				b.serve(tc.path, http.StatusOK, answers[name][1])
				shared := metacache.New(nil, "tmdb") // one memory layer for every client
				client := func(base, token string) *Client {
					cache := shared
					if layer == "persistent" { // each rebuilt client gets a new memory layer, as on reload
						cache = metacache.New(store, "tmdb")
					}
					c := NewClientWithCache(token, cache)
					c.BaseURL = base
					return c
				}
				ctx := context.Background()
				read := func(c *Client) string {
					t.Helper()
					got, err := tc.read(ctx, c)
					if err != nil {
						t.Fatal(err)
					}
					return got
				}
				// Old unscoped entries hold B's answer; A's checked read ignores it.
				if layer == "persistent" {
					store.Put("tmdb", tc.key, []byte(answers[name][1]), time.Hour)
				} else {
					shared.Put(tc.key, []byte(answers[name][1]), time.Hour)
				}
				fromA := read(client(a.URL, "token-"+layer))
				if a.n(tc.path) != 1 {
					t.Fatalf("A asked %d times", a.n(tc.path))
				}
				fromB := read(client(b.URL, "token-"+layer))
				if fromA == fromB || b.n(tc.path) != 1 {
					t.Fatalf("B's client read %q (A's %q) asking B %d times", fromB, fromA, b.n(tc.path))
				}
				// Same endpoint, another token: its own answer.
				if read(client(a.URL, "other-"+layer)); a.n(tc.path) != 2 {
					t.Fatalf("a changed token reused the old token's answer (A asked %d times)", a.n(tc.path))
				}
				// A rebuilt, equivalent client, after B: A's answer, from the cache.
				if got := read(client(a.URL, "token-"+layer)); got != fromA || a.n(tc.path) != 2 {
					t.Fatalf("A again: %q, A asked %d times", got, a.n(tc.path))
				}
				// The lenient read of external ids still shares its path-only entry.
				if strings.Contains(name, "external") {
					kind, _, _ := strings.Cut(name, " ")
					old, err := client(a.URL, "token-"+layer).GetExternalIDs(5, kind)
					if err != nil || !strings.Contains(answers[name][1], old.IMDbID) || a.n(tc.path) != 2 {
						t.Fatalf("lenient read: %+v, %v", old, err)
					}
				}
			})
		}
	}
}

// Language is part of a checked answer's key: one source's answers in two
// languages are two entries.
func TestFilmographyReadsKeepLanguagesApart(t *testing.T) {
	s := newStub(t, "/person/7/combined_credits")
	s.serve("/person/7/combined_credits", http.StatusOK, `{"id":7,"cast":[],"crew":[]}`)
	store, _, _ := openCacheStore(t)
	c := NewClientWithCache("key", metacache.New(store, "tmdb"))
	c.BaseURL = s.URL
	for i, lang := range []string{"", "de-DE", "", "de-DE"} {
		if _, err := c.GetPersonCredits(context.Background(), 7, lang); err != nil {
			t.Fatal(err)
		}
		if want := int32(min(i+1, 2)); s.n("/person/7/combined_credits") != want {
			t.Fatalf("read %d: %d requests, want %d", i, s.n("/person/7/combined_credits"), want)
		}
	}
}
