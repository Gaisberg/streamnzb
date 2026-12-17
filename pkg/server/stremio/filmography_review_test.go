package stremio

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tmdb"
)

// kinds are the two certification endpoints, with a body that says the title is
// restricted and one that says TMDB has no rating for it.
var kinds = []struct {
	name, media, endpoint, restricted string
}{
	{"movie", "movie", "release_dates", `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"R"}]}]}`},
	{"series", "tv", "content_ratings", `{"results":[{"iso_3166_1":"US","rating":"TV-MA"}]}`},
}

const noRatings = `{"results":[]}`

// cappedAllowingUnrated is the profile the findings are about: a 13+ cap that
// lets unrated titles through, so a restrictive rating read as "none" lists the
// title.
func cappedAllowingUnrated() config.MetadataProfileConfig {
	yes := true
	return config.MetadataProfileConfig{Name: "Default", MaxCertification: "13", AllowUnrated: &yes}
}

// A rating the decoder would repair into one nothing recognizes is not an
// answer: the title is not listed, the request fails as any provider failure
// does, and no IMDb lookup is made, even where unrated titles are allowed.
func TestFilmographyMalformedUnicodeRatingNeverListsATitle(t *testing.T) {
	for _, kind := range kinds {
		for _, bad := range map[string]string{
			"invalid byte":   "R\xff",
			"lone high":      `R\ud800`,
			"lone low":       `R\udc00`,
			"high then high": `R\ud800\ud800`,
		} {
			label := map[string]string{
				"movie":  `{"results":[{"iso_3166_1":"US","release_dates":[{"certification":"` + bad + `"}]}]}`,
				"series": `{"results":[{"iso_3166_1":"US","rating":"` + bad + `"}]}`,
			}[kind.name]
			api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Title", 9) + `]}`, certBody: func(string, string) (string, bool) { return label, true }}
			srv, stream := filmographyServer(t, api, cappedAllowingUnrated())
			rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
			if !errors.Is(err, errFilmographyProvider) || rows != nil || api.idCalls.Load() != 0 {
				t.Errorf("%s %q: rows %v, err %v, %d IMDb lookups", kind.name, bad, rowKeys(rows), err, api.idCalls.Load())
			}
		}
	}
}

// The catalogs read a certification as they always did: a response with an
// unrelated property twice (note and Note) still says R, and R is still
// refused, where unrated titles are allowed too. The filmography, which cannot
// tell what such a response means, refuses to list on it. The same body gives
// R on the base this change started from.
func TestCatalogCertificationKeepsHonouringARestrictiveRating(t *testing.T) {
	bodies := map[string]string{
		"movie":  `{"id":603,"results":[{"iso_3166_1":"US","note":"a","Note":"b","release_dates":[{"certification":"R","type":3}]}]}`,
		"series": `{"id":603,"results":[{"iso_3166_1":"US","note":"a","Note":"b","rating":"TV-MA"}]}`,
	}
	for _, kind := range kinds {
		api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Title", 9) + `]}`,
			certBody: func(string, string) (string, bool) { return bodies[kind.name], true }}
		srv, stream := filmographyServer(t, api, cappedAllowingUnrated())

		age, known := srv.tmdbCertAge(kind.media, 603)
		if !known || age < 17 {
			t.Errorf("%s: the catalog read age %d known=%v, want the restrictive rating", kind.name, age, known)
		}
		cap, _ := capForProfile(srv.metadataProfileFor(stream))
		results := []tmdb.SearchMultiResult{{ID: 603}}
		if got := srv.filterTMDBResults(kind.media, results, cap); len(got) != 0 {
			t.Errorf("%s: the catalog filter admitted a restricted title: %v", kind.name, got)
		}
		if _, _, err := srv.certs.lookup(context.Background(), srv.certs.epochFor(srv.tmdbClient, nil), srv.tmdbClient, kind.media, 603); !errors.Is(err, tmdb.ErrInvalidResponse) {
			t.Errorf("%s: the authority's read of an ambiguous answer: %v", kind.name, err)
		}
		if rows, err := srv.Filmography(context.Background(), stream, 7, true, true); !errors.Is(err, errFilmographyProvider) || rows != nil || api.idCalls.Load() != 0 {
			t.Errorf("%s: filmography rows %v, err %v, %d IMDb lookups: an ambiguous rating must not list a title", kind.name, rowKeys(rows), err, api.idCalls.Load())
		}
	}
}

// A filmography is judged and listed by the TMDB source epoch it began in. A
// reload that keeps the source (an equivalent client rebuilt, a profile edit)
// changes nothing for it. Any change of source, whichever way it comes back,
// ends the request with an error wherever it was paused: nothing is listed,
// not even a title its unrated answer would have let through, and nothing is
// asked of the provider after the change was seen. The epoch is not
// recovered by the source returning: A to B to A, or A to none to A, is two
// changes.
func TestFilmographyRetirementAtEveryPause(t *testing.T) {
	sameAs := func(base string, token string) *tmdb.Client {
		c := tmdb.NewClient(token)
		c.BaseURL = base
		return c
	}
	type transition struct {
		name    string
		keeps   bool
		clients func(base string) []*tmdb.Client // reloads in order; nil is "no TMDB"
		edit    bool
	}
	transitions := []transition{
		{"equivalent client", true, func(b string) []*tmdb.Client { return []*tmdb.Client{sameAs(b, "test-key")} }, false},
		{"profile-only reload", true, func(b string) []*tmdb.Client { return []*tmdb.Client{sameAs(b, "test-key")} }, true},
		{"A to B", false, func(b string) []*tmdb.Client { return []*tmdb.Client{sameAs(b, "another-key")} }, false},
		{"A to unavailable", false, func(b string) []*tmdb.Client { return []*tmdb.Client{nil} }, false},
		{"A to B to A", false, func(b string) []*tmdb.Client {
			return []*tmdb.Client{sameAs(b, "another-key"), sameAs(b, "test-key")}
		}, false},
		{"A to unavailable to A", false, func(b string) []*tmdb.Client { return []*tmdb.Client{nil, sameAs(b, "test-key")} }, false},
	}
	// where each pause is, and what the provider has been asked by then.
	pauses := []struct {
		name       string
		certs, ids int32
	}{
		{"credits", 0, 0},
		{"certified", 1, 0},
		{"identity", 1, 1},
		{"identified", 1, 1},
		{"mapping", 1, 1},
		{"complete", 1, 1},
	}
	for _, kind := range kinds {
		for _, pause := range pauses {
			for _, tr := range transitions {
				t.Run(kind.name+"/"+pause.name+"/"+tr.name, func(t *testing.T) {
					reached, proceed := make(chan struct{}), make(chan struct{})
					var once atomic.Bool
					hold := func() {
						if once.CompareAndSwap(false, true) {
							close(reached)
							<-proceed
						}
					}
					api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Title", 9) + `]}`,
						certBody: func(string, string) (string, bool) { return noRatings, true }} // unrated, and allowed
					srv, stream := filmographyServer(t, api, cappedAllowingUnrated())
					switch pause.name {
					case "credits":
						api.onCredits = func(context.Context) { hold() }
					case "identity":
						api.onIDs = func(context.Context, string) { hold() }
					default:
						srv.filmographyStage = func(stage string) {
							if stage == pause.name {
								hold()
							}
						}
					}
					base := srv.tmdbClient.BaseURL

					type result struct {
						rows []MetaPreview
						err  error
					}
					done := make(chan result, 1)
					go func() {
						rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
						done <- result{rows, err}
					}()
					<-reached
					cfg := srv.config
					if tr.edit {
						edited := *cfg
						edited.MetadataProfiles = append([]config.MetadataProfileConfig(nil), cfg.MetadataProfiles...)
						cfg = &edited
					}
					var last *tmdb.Client
					for _, c := range tr.clients(base) {
						srv.Reload(&ServerOptions{Config: cfg, TMDBClient: c})
						last = c
					}
					close(proceed)
					got := <-done

					if tr.keeps {
						if got.err != nil || len(got.rows) != 1 {
							t.Fatalf("rows %v, err %v: a reload that keeps the source must let the request finish", rowKeys(got.rows), got.err)
						}
						return
					}
					if !errors.Is(got.err, errFilmographyProvider) || got.rows != nil {
						t.Fatalf("rows %v, err %v: a retired source must end the request", rowKeys(got.rows), got.err)
					}
					if certs, ids := api.certCalls.Load(), api.idCalls.Load(); certs != pause.certs || ids != pause.ids {
						t.Fatalf("%d certification reads and %d identity reads, want %d and %d", certs, ids, pause.certs, pause.ids)
					}
					if last == nil {
						return
					}
					// The server goes on: a request that begins now is its own.
					rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
					if err != nil || len(rows) != 1 {
						t.Fatalf("a new request: rows %v, err %v", rowKeys(rows), err)
					}
				})
			}
		}
	}

	// Without a client there is no certification to read: an error, never "unrated".
	var bare Server
	if _, known, err := bare.certs.lookup(context.Background(), bare.certs.epochFor(nil, nil), nil, "movie", 1); !errors.Is(err, errNoCertificationSource) || known {
		t.Fatalf("no client: known=%v err=%v", known, err)
	}
	// And a request that began with no client is as it was.
	if _, err := metaTestServer(t, nil, nil, nil).Filmography(context.Background(), &auth.Stream{Username: "u", MetadataProfileName: "Default"}, 7, true, true); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("no TMDB: %v", err)
	}
}

// The handoff is the caller's last look before it commits an answer. It says
// the rows are of a current source while they are, and not once the source has
// been retired, a source that returned included; and the rows themselves are
// never returned from a retired epoch.
func TestFilmographyHandoff(t *testing.T) {
	for _, kind := range kinds {
		for _, back := range []bool{false, true} {
			name := kind.name + "/retired"
			if back {
				name = kind.name + "/retired and returned"
			}
			t.Run(name, func(t *testing.T) {
				api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Title", 9) + `]}`,
					certBody: func(string, string) (string, bool) { return noRatings, true }}
				srv, stream := filmographyServer(t, api, cappedAllowingUnrated())
				ctx, handoff := WithFilmographyHandoff(context.Background())
				if err := handoff.Check(); err != nil {
					t.Fatalf("a handoff nothing bound: %v", err)
				}
				rows, err := srv.Filmography(ctx, stream, 7, true, true)
				if err != nil || len(rows) != 1 {
					t.Fatalf("rows %v, err %v", rowKeys(rows), err)
				}
				if err := handoff.Check(); err != nil {
					t.Fatalf("the rows' source is current: %v", err)
				}
				base := srv.tmdbClient.BaseURL
				srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: nil})
				if back {
					c := tmdb.NewClient("test-key")
					c.BaseURL = base
					srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: c})
				}
				if err := handoff.Check(); !errors.Is(err, errCertificationRetired) || !errors.Is(err, errFilmographyProvider) {
					t.Fatalf("after the source was retired: %v", err)
				}
				srv.Shutdown()
				if err := handoff.Check(); err == nil {
					t.Fatal("after shutdown")
				}
			})
		}
	}
}

// The catalogs' certification gate still reads through the response cache, as
// it always did: a restrictive body the cache holds is honoured, and a body
// written after it replaces it (the latest write stands, memory first). The
// filmography does not read that cache at all: it asks TMDB, so what the cache
// holds, stale or restrictive, neither lists nor blocks a title for it.
func TestLegacyGateReadsTheCacheAndTheFilmographyDoesNot(t *testing.T) {
	keys := map[string]string{"movie": "/movie/603/release_dates?", "tv": "/tv/603/content_ratings?"}
	for _, kind := range kinds {
		api := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Title", 9) + `]}`,
			certBody: func(string, string) (string, bool) { return noRatings, true }} // TMDB says: unrated
		srv, stream := filmographyServer(t, api, cappedAllowingUnrated())
		cache := metacache.New(nil, "tmdb")
		client := tmdb.NewClientWithCache("test-key", cache)
		client.BaseURL = srv.tmdbClient.BaseURL
		srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: client})

		cache.Put(keys[kind.media], []byte(noRatings), time.Hour) // the older body
		cache.Put(keys[kind.media], []byte(kind.restricted), time.Hour)
		if age, known := srv.tmdbCertAge(kind.media, 603); !known || age < 17 {
			t.Fatalf("%s: the catalog gate read age %d known=%v from a cache holding a restrictive body", kind.name, age, known)
		}
		if api.certCalls.Load() != 0 {
			t.Fatalf("%s: the catalog gate went to TMDB past a cached answer", kind.name)
		}
		rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
		if err != nil || len(rows) != 1 || api.certCalls.Load() != 1 {
			t.Fatalf("%s: filmography rows %v, err %v, %d certification reads: it must ask TMDB, not the cache", kind.name, rowKeys(rows), err, api.certCalls.Load())
		}
		if body, _ := cache.Get(keys[kind.media]); string(body) != kind.restricted {
			t.Fatalf("%s: the filmography wrote to the response cache: %q", kind.name, body)
		}
	}
}

// "No such person" is the answer of the source the request began under, and of
// that source while it is current and the request is wanted. The credits 404
// of a source that has been retired (B lists the person, and would have listed
// them), or of a request that has ended or a server that has stopped, is an
// error and never ErrPersonNotFound; a genuine one from the current source
// still is. The epoch used is the one captured with the request's runtime.
func TestFilmographyMissingPersonDependsOnTheSource(t *testing.T) {
	type step func(srv *Server, a, b *tmdb.Client, cancel context.CancelFunc)
	same := func(base string) *tmdb.Client { c := tmdb.NewClient("test-key"); c.BaseURL = base; return c }
	cases := []struct {
		name    string
		change  step
		missing bool // ErrPersonNotFound is the right answer
	}{
		{"no change", func(*Server, *tmdb.Client, *tmdb.Client, context.CancelFunc) {}, true},
		{"equivalent client", func(srv *Server, a, _ *tmdb.Client, _ context.CancelFunc) {
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: same(a.BaseURL)})
		}, true},
		{"A to B", func(srv *Server, _, b *tmdb.Client, _ context.CancelFunc) {
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: b})
		}, false},
		{"A to B to A", func(srv *Server, a, b *tmdb.Client, _ context.CancelFunc) {
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: b})
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: same(a.BaseURL)})
		}, false},
		{"A to unavailable", func(srv *Server, _, _ *tmdb.Client, _ context.CancelFunc) {
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: nil})
		}, false},
		{"A to unavailable to A", func(srv *Server, a, _ *tmdb.Client, _ context.CancelFunc) {
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: nil})
			srv.Reload(&ServerOptions{Config: srv.config, TMDBClient: same(a.BaseURL)})
		}, false},
		{"request cancelled", func(_ *Server, _, _ *tmdb.Client, cancel context.CancelFunc) { cancel() }, false},
		{"server stopped", func(srv *Server, _, _ *tmdb.Client, _ context.CancelFunc) { srv.Shutdown() }, false},
	}
	for _, kind := range kinds {
		for _, c := range cases {
			t.Run(kind.name+"/"+c.name, func(t *testing.T) {
				reached, proceed := make(chan struct{}), make(chan struct{})
				var once atomic.Bool
				apiA := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[]}`}
				apiA.creditsMissing.Store(true)
				apiA.onCredits = func(context.Context) {
					if once.CompareAndSwap(false, true) {
						close(reached)
						<-proceed
					}
				}
				apiB := &filmographyAPI{credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Title", 9) + `]}`}
				srv, stream := filmographyServer(t, apiA, cappedAllowingUnrated())
				srvB, _ := filmographyServer(t, apiB, cappedAllowingUnrated())
				a, b := srv.tmdbClient, srvB.tmdbClient

				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				type result struct {
					rows []MetaPreview
					err  error
				}
				done := make(chan result, 1)
				go func() {
					rows, err := srv.Filmography(ctx, stream, 7, true, true)
					done <- result{rows, err}
				}()
				<-reached // A's credits request is held
				c.change(srv, a, b, cancel)
				close(proceed)
				got := <-done
				if got.rows != nil {
					t.Fatalf("rows %v", rowKeys(got.rows))
				}
				if c.missing {
					if !errors.Is(got.err, ErrPersonNotFound) {
						t.Fatalf("err %v, want an unknown person", got.err)
					}
					return
				}
				if got.err == nil || errors.Is(got.err, ErrPersonNotFound) {
					t.Fatalf("err %v: the answer of a retired source, a cancelled request or a stopped server is not an unknown person", got.err)
				}
				if strings.HasPrefix(c.name, "A to") && !strings.Contains(c.name, "B to A") && !strings.Contains(c.name, "unavailable") {
					// B does have the person: a request that begins now lists them.
					rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
					if err != nil || len(rows) != 1 {
						t.Fatalf("source B: rows %v, err %v", rowKeys(rows), err)
					}
				}
			})
		}
	}
}
