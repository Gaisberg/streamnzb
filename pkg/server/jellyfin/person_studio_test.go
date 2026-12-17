package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/server/stremio"
)

// countingCatalog counts every call that reaches the Catalog interface, so a
// listing that must not touch the catalog cannot slip one through that the
// fake's own counters (catalog pages, searches, metadata, playlists) miss:
// EnabledCatalogs, SearchCatalogs, Genres and PlaylistCached.
type countingCatalog struct {
	inner Catalog
	n     atomic.Int64
}

func (c *countingCatalog) EnabledCatalogs(s *auth.Stream) ([]stremio.CatalogDef, error) {
	c.n.Add(1)
	return c.inner.EnabledCatalogs(s)
}

func (c *countingCatalog) SearchCatalogs(s *auth.Stream) []stremio.CatalogDef {
	c.n.Add(1)
	return c.inner.SearchCatalogs(s)
}

func (c *countingCatalog) Genres(s *auth.Stream, contentType string) ([]stremio.Genre, error) {
	c.n.Add(1)
	return c.inner.Genres(s, contentType)
}

func (c *countingCatalog) VerifiedGenres(ctx context.Context, s *auth.Stream, contentType string) ([]stremio.Genre, error) {
	c.n.Add(1)
	return c.inner.VerifiedGenres(ctx, s, contentType)
}

func (c *countingCatalog) Catalog(ctx context.Context, s *auth.Stream, catalogID, contentType, search string, skip int) ([]stremio.MetaPreview, error) {
	c.n.Add(1)
	return c.inner.Catalog(ctx, s, catalogID, contentType, search, skip)
}

func (c *countingCatalog) Meta(ctx context.Context, s *auth.Stream, contentType, id string) (*stremio.MetaObject, error) {
	c.n.Add(1)
	return c.inner.Meta(ctx, s, contentType, id)
}

func (c *countingCatalog) Person(s *auth.Stream, tmdbID int) (*stremio.PersonDetails, error) {
	c.n.Add(1)
	return c.inner.Person(s, tmdbID)
}

func (c *countingCatalog) Playlist(ctx context.Context, s *auth.Stream, contentType, id string) (*stremio.PlaylistView, error) {
	c.n.Add(1)
	return c.inner.Playlist(ctx, s, contentType, id)
}

func (c *countingCatalog) PlaylistCached(s *auth.Stream, contentType, id string) (*stremio.PlaylistView, bool) {
	c.n.Add(1)
	return c.inner.PlaylistCached(s, contentType, id)
}

func (c *countingCatalog) ServePlay(w http.ResponseWriter, r *http.Request, s *auth.Stream, slotPath string, opts stremio.PlayServeOptions) {
	c.n.Add(1)
	c.inner.ServePlay(w, r, s, slotPath, opts)
}

func (c *countingCatalog) ReportClientPlayback(s *auth.Stream, report stremio.ClientPlayback) {
	c.n.Add(1)
	c.inner.ReportClientPlayback(s, report)
}

// countCatalog wraps the fixture's catalog in a countingCatalog, which
// backendCalls then reads.
func countCatalog(f *fixture) *fixture {
	f.server.opts.Catalog = &countingCatalog{inner: f.catalog}
	return f
}

// backendCalls counts every call the fakes saw that a listing could make:
// catalog pages and searches, metadata and playlist lookups, play-state reads
// and writes, and (catalogAPI) any call at all into the Catalog interface.
type backendCalls struct {
	catalog, searches, meta, playlist          int
	gets, lists, prefixReads, saves, favorites int
	likes                                      int
	catalogAPI                                 int64
}

func (f *fixture) backendCalls() backendCalls {
	f.catalog.mu.Lock()
	c := backendCalls{catalog: len(f.catalog.catalogCalls), searches: len(f.catalog.searches), meta: f.catalog.metaCalls, playlist: f.catalog.playlistCalls}
	f.catalog.mu.Unlock()
	c.catalogAPI = f.server.opts.Catalog.(*countingCatalog).n.Load()
	f.play.mu.Lock()
	c.gets, c.lists, c.prefixReads, c.saves, c.favorites, c.likes = f.play.gets, f.play.lists, f.play.prefixReads, f.play.saves, f.play.favWrites, f.play.likesWrites
	f.play.mu.Unlock()
	return c
}

var personStudioParams = []string{"PersonIds", "Person", "Studios", "StudioIds"}

// itemsPaths are both routes that reach handleItems.
var itemsPaths = []string{"/jellyfin/Items", "/jellyfin/Users/u/Items"}

func itemsQuery(pairs ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		q.Add(pairs[i], pairs[i+1])
	}
	return q.Encode()
}

func TestItemsPersonAndStudioFiltersAnswerEmpty(t *testing.T) {
	f, m1, m2, _, _ := selectorFixture(t)
	countCatalog(f)
	library := viewID("tmdb.trending.movie")
	seriesLibrary := viewID("tmdb.trending.series")
	ids := m1.encode() + "," + m2.encode()

	// Each variant is a request that, without the filter, reaches another
	// branch of handleItems: a listing, ids, search, favourites, resumable.
	variants := []struct {
		name  string
		pairs []string
		start int
	}{
		{"recursive", nil, 0},
		{"library parent", []string{"ParentId", library}, 0},
		{"series library parent", []string{"ParentId", seriesLibrary}, 0},
		{"ids", []string{"ids", ids}, 0},
		{"ids and parent", []string{"ids", ids, "ParentId", library}, 0},
		{"ids favourites", []string{"ids", ids, "IsFavorite", "true"}, 0},
		{"favourites filter", []string{"Filters", "IsFavorite"}, 0},
		{"favourites under parent", []string{"Filters", "IsFavorite", "ParentId", library}, 0},
		{"search", []string{"searchTerm", "Title"}, 0},
		{"resumable", []string{"Filters", "IsResumable"}, 0},
		{"genre", []string{"Genres", "Comedy"}, 0},
		{"second page", []string{"StartIndex", "20", "Limit", "10"}, 20},
		{"far page", []string{"StartIndex", "5000", "Limit", "60"}, 5000},
		{"negative start", []string{"StartIndex", "-7"}, 0},
		{"unparseable start", []string{"StartIndex", "soon"}, 0},
		{"person types as well", []string{"PersonTypes", "Actor,Director"}, 0},
	}
	for _, param := range personStudioParams {
		for _, typ := range []string{"Movie", "Series", "Episode"} {
			for _, v := range variants {
				for _, path := range itemsPaths {
					name := fmt.Sprintf("%s/%s/%s%s", param, typ, v.name, path[len("/jellyfin"):])
					t.Run(name, func(t *testing.T) {
						pairs := append([]string{param, "some-value", "IncludeItemTypes", typ, "Recursive", "true"}, v.pairs...)
						before := f.backendCalls()
						rec := f.do(http.MethodGet, path+"?"+itemsQuery(pairs...), "")
						if rec.Code != http.StatusOK {
							t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
						}
						want := fmt.Sprintf(`{"Items":[],"TotalRecordCount":0,"StartIndex":%d}`, v.start)
						if got := strings.TrimSpace(rec.Body.String()); got != want {
							t.Fatalf("body %s, want %s", got, want)
						}
						if after := f.backendCalls(); after != before {
							t.Fatalf("backend calls changed: %+v -> %+v", before, after)
						}
					})
				}
			}
		}
	}
}

// A value is "named" once it holds more than whitespace, whatever the case
// of the parameter, and the value itself is never interpreted.
func TestItemsPersonAndStudioFilterSpellings(t *testing.T) {
	f := countCatalog(genreFixture())
	for _, c := range []struct{ key, value string }{
		{"personids", "x"},
		{"PERSON", "x"},
		{"studios", "  x  "},
		{"StudioIds", ","},
		{"Studios", "Walt Disney Pictures|Pixar"},
	} {
		before := f.backendCalls()
		rec := f.do(http.MethodGet, "/jellyfin/Items?"+itemsQuery(c.key, c.value, "Recursive", "true", "StartIndex", "3"), "")
		if got, want := strings.TrimSpace(rec.Body.String()), `{"Items":[],"TotalRecordCount":0,"StartIndex":3}`; rec.Code != http.StatusOK || got != want {
			t.Fatalf("%s=%q: status %d, body %s", c.key, c.value, rec.Code, got)
		}
		if after := f.backendCalls(); after != before {
			t.Fatalf("%s=%q: backend calls changed: %+v -> %+v", c.key, c.value, before, after)
		}
	}
}

// Absent, empty and whitespace-only parameters, and PersonTypes alone, leave
// every answer exactly as it was without them.
func TestItemsPersonAndStudioAbsentOrBlankUnchanged(t *testing.T) {
	f, m1, m2, _, _ := selectorFixture(t)
	countCatalog(f)
	library := viewID("tmdb.trending.movie")
	requests := [][]string{
		{"IncludeItemTypes", "Movie", "Recursive", "true"},
		{"IncludeItemTypes", "Series", "Recursive", "true"},
		{"IncludeItemTypes", "Episode", "Recursive", "true"},
		{"ParentId", library, "StartIndex", "10", "Limit", "5"},
		{"ids", m1.encode() + "," + m2.encode()},
		{"Filters", "IsFavorite", "IncludeItemTypes", "Movie,Series"},
		{"searchTerm", "Title"},
		{"Filters", "IsResumable"},
	}
	blanks := []struct{ name, value string }{
		{"empty", ""},
		{"space", " "},
		{"spaces", "   "},
		{"tab", "\t"},
	}
	for _, pairs := range requests {
		for _, path := range itemsPaths {
			baseline := f.do(http.MethodGet, path+"?"+itemsQuery(pairs...), "")
			if baseline.Code != http.StatusOK {
				t.Fatalf("%v: baseline status %d: %s", pairs, baseline.Code, baseline.Body.String())
			}
			// Episode listings are empty by design; the rest must have rows,
			// or the comparison proves nothing.
			if !strings.Contains(strings.Join(pairs, " "), "Episode") && !strings.Contains(baseline.Body.String(), `"Name"`) {
				t.Fatalf("%v: baseline lists nothing: %s", pairs, baseline.Body.String())
			}
			check := func(label string, extra ...string) {
				t.Helper()
				rec := f.do(http.MethodGet, path+"?"+itemsQuery(append(append([]string{}, pairs...), extra...)...), "")
				if rec.Code != baseline.Code || rec.Body.String() != baseline.Body.String() {
					t.Fatalf("%s %v: answer changed\n got: %d %s\nwant: %d %s", label, pairs, rec.Code, rec.Body.String(), baseline.Code, baseline.Body.String())
				}
			}
			for _, param := range personStudioParams {
				for _, blank := range blanks {
					check(param+" "+blank.name, param, blank.value)
				}
			}
			check("PersonTypes alone", "PersonTypes", "Actor,Director")
			check("PersonTypes empty", "PersonTypes", "")
		}
	}
}

// The query parser keeps one value per key, so a filter named only by a later
// occurrence, or by another casing of the key, must still be seen.
func TestItemsPersonAndStudioDuplicateKeys(t *testing.T) {
	f, m1, m2, _, _ := selectorFixture(t)
	countCatalog(f)
	library := viewID("tmdb.trending.movie")
	selectors := []string{
		"IncludeItemTypes=Movie&Recursive=true",
		"ids=" + url.QueryEscape(m1.encode()+","+m2.encode()),
		"ParentId=" + library,
	}
	rejected := []struct{ name, query string }{
		{"blank then value", "PersonIds=&PersonIds=x"},
		{"value then blank", "PersonIds=x&PersonIds="},
		{"whitespace then value", "Studios=%20&Studios=x"},
		{"value between blanks", "StudioIds=&StudioIds=x&StudioIds=%20"},
		{"mixed case, blank first", "Person=&person=x"},
		{"mixed case, blank last", "personids=x&PERSONIDS="},
		{"mixed case, three spellings", "studios=&Studios=%20&STUDIOS=x"},
		{"other params blank, one named", "PersonIds=&Person=&Studios=&StudioIds=x"},
	}
	// Which spelling the scalar parser keeps depends on map order, so a
	// mixed-case case is repeated until that order cannot be lucky.
	const repeats = 40
	for _, c := range rejected {
		for _, sel := range selectors {
			t.Run(c.name+"/"+strings.SplitN(sel, "=", 2)[0], func(t *testing.T) {
				for range repeats {
					before := f.backendCalls()
					rec := f.do(http.MethodGet, "/jellyfin/Items?"+c.query+"&"+sel+"&StartIndex=7", "")
					want := `{"Items":[],"TotalRecordCount":0,"StartIndex":7}`
					if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
						t.Fatalf("status %d, body %s, want %s", rec.Code, got, want)
					}
					if after := f.backendCalls(); after != before {
						t.Fatalf("backend calls changed: %+v -> %+v", before, after)
					}
				}
			})
		}
	}

	// The counter is live: an unfiltered listing does reach the catalog.
	liveBefore := f.backendCalls().catalogAPI
	f.do(http.MethodGet, "/jellyfin/Items?"+selectors[0], "")
	if f.backendCalls().catalogAPI == liveBefore {
		t.Fatal("an unfiltered listing made no Catalog call: the counter is not counting")
	}

	// Duplicates that are all blank name nothing: the answer is the one
	// without them.
	for _, sel := range selectors {
		baseline := f.do(http.MethodGet, "/jellyfin/Items?"+sel, "")
		if baseline.Code != http.StatusOK || !strings.Contains(baseline.Body.String(), `"Name"`) {
			t.Fatalf("%s: baseline %d lists nothing: %s", sel, baseline.Code, baseline.Body.String())
		}
		for _, blank := range []string{
			"PersonIds=&PersonIds=",
			"PersonIds=%20&PersonIds=%09&personids=",
			"Studios=&studios=%20&STUDIOS=&Person=&StudioIds=&PersonTypes=Actor",
		} {
			for range repeats {
				rec := f.do(http.MethodGet, "/jellyfin/Items?"+blank+"&"+sel, "")
				if rec.Code != baseline.Code || rec.Body.String() != baseline.Body.String() {
					t.Fatalf("%s with %s: answer changed\n got: %d %s\nwant: %d %s", sel, blank, rec.Code, rec.Body.String(), baseline.Code, baseline.Body.String())
				}
			}
		}
	}
}

func (c *countingCatalog) Filmography(ctx context.Context, s *auth.Stream, tmdbID int, movies, series bool) ([]stremio.MetaPreview, error) {
	c.n.Add(1)
	return c.inner.Filmography(ctx, s, tmdbID, movies, series)
}
