package jellyfin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"streamnzb/pkg/server/stremio"
)

func filmographyRows(contentType string, n int) []stremio.MetaPreview {
	return previews(contentType, "tt", n)
}

func (f *fixture) items(t *testing.T, pairs ...string) queryResult {
	t.Helper()
	var out queryResult
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items?"+itemsQuery(pairs...), ""), &out)
	return out
}

func itemNames(r queryResult) []string {
	out := []string{}
	for _, item := range r.Items {
		out = append(out, item.Name)
	}
	return out
}

// A title opened from a person's filmography is the item the catalogs list:
// the same GUID, and so the same watched state, favourite and resume position,
// for a movie and for a series.
func TestFilmographyTitlesAreTheCatalogItems(t *testing.T) {
	f, m1, m2, s1, _ := selectorFixture(t)
	var played userData
	decodeInto(t, f.do(http.MethodPost, "/jellyfin/UserPlayedItems/"+m2.encode(), ""), &played)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{
		7: {
			{ID: "tt0000001", Type: "movie", Name: "Title 1"},
			{ID: "tt0000002", Type: "movie", Name: "Title 2"},
			{ID: "tt0000001", Type: "series", Name: "Title 1"},
		},
	}
	person := personID(7)

	catalog := map[string]*baseItem{}
	for _, view := range []string{"tmdb.trending.movie", "tmdb.trending.series"} {
		for _, item := range f.items(t, "ParentId", viewID(view), "Limit", "50").Items {
			catalog[item.ID] = item
		}
	}
	filmography := f.items(t, "PersonIds", person, "Recursive", "true", "IncludeItemTypes", "Movie,Series")
	if len(filmography.Items) != 3 {
		t.Fatalf("filmography: %v", itemNames(filmography))
	}
	for _, want := range []itemID{m1, m2, s1} {
		var row *baseItem
		for _, item := range filmography.Items {
			if item.ID == want.encode() {
				row = item
			}
		}
		if row == nil || catalog[want.encode()] == nil {
			t.Fatalf("%s: in filmography %v, in catalog %v", want.encode(), row != nil, catalog[want.encode()] != nil)
		}
		if row.Type != catalog[row.ID].Type || row.IsFolder != catalog[row.ID].IsFolder {
			t.Errorf("%s: filmography row is a %s, the catalog's a %s", row.ID, row.Type, catalog[row.ID].Type)
		}
		// Opening either is one request for one id, so the stored state is
		// the same; it must also be the state the fixture stored.
		var open struct{ UserData *userData }
		decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items/"+row.ID, ""), &open)
		opened := open.UserData
		if opened == nil || !opened.IsFavorite {
			t.Fatalf("%s: favourite lost: %+v", row.ID, opened)
		}
		if want == m1 && opened.PlaybackPositionTicks != 60*ticksPerSecond {
			t.Errorf("%s: resume position %d", row.ID, opened.PlaybackPositionTicks)
		}
		if want == m2 && !opened.Played {
			t.Errorf("%s: watched state lost", row.ID)
		}
	}
}

// Only one TMDB person id is a filmography; every other person or studio
// filter keeps answering nothing, at no catalog cost.
func TestFilmographyFilterMatrix(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{
		7: append(filmographyRows("movie", 5), filmographyRows("series", 2)...),
		8: filmographyRows("movie", 1),
	}
	countCatalog(f)
	person, other := personID(7), personID(8)
	dashed := person[:8] + "-" + person[8:12] + "-" + person[12:16] + "-" + person[16:20] + "-" + person[20:]
	library := viewID("tmdb.trending.movie")
	m1, _ := itemIDFor("movie", "tt0000001")

	type call struct{ movies, series bool }
	cases := []struct {
		name  string
		pairs []string
		want  []string // names, nil for an empty answer
		total int
		start int
		asked *call // the Filmography call it makes, nil for none
	}{
		{"valid", []string{"PersonIds", person}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5", "Title 1", "Title 2"}, 7, 0, &call{true, true}},
		{"key casing", []string{"personids", person}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5", "Title 1", "Title 2"}, 7, 0, &call{true, true}},
		{"hyphenated guid", []string{"PersonIds", dashed, "IncludeItemTypes", "Movie"}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5"}, 5, 0, &call{true, false}},
		{"the same person twice", []string{"PersonIds", person + "," + dashed, "IncludeItemTypes", "Movie"}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5"}, 5, 0, &call{true, false}},
		{"blank entries", []string{"PersonIds", " , " + person + ",", "IncludeItemTypes", "Movie"}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5"}, 5, 0, &call{true, false}},
		{"movies only", []string{"PersonIds", person, "IncludeItemTypes", "Movie"}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5"}, 5, 0, &call{true, false}},
		{"series only", []string{"PersonIds", person, "IncludeItemTypes", "Series"}, []string{"Title 1", "Title 2"}, 2, 0, &call{false, true}},
		{"episodes only", []string{"PersonIds", person, "IncludeItemTypes", "Episode"}, nil, 0, 0, nil},
		{"people only", []string{"PersonIds", person, "IncludeItemTypes", "Person"}, nil, 0, 0, nil},
		{"person types would narrow", []string{"PersonIds", person, "PersonTypes", "Director", "IncludeItemTypes", "Series"}, nil, 0, 0, nil},
		{"blank first include types", []string{"PersonIds", person, "IncludeItemTypes", "", "IncludeItemTypes", "Series"}, []string{"Title 1", "Title 2"}, 2, 0, &call{false, true}},
		{"include types in two spellings", []string{"PersonIds", person, "includeitemtypes", "Movie", "IncludeItemTypes", "Series"}, []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5", "Title 1", "Title 2"}, 7, 0, &call{true, true}},
		{"second page", []string{"PersonIds", person, "StartIndex", "2", "Limit", "3"}, []string{"Title 3", "Title 4", "Title 5"}, 7, 2, &call{true, true}},
		{"last page", []string{"PersonIds", person, "StartIndex", "6", "Limit", "3"}, []string{"Title 2"}, 7, 6, &call{true, true}},
		{"past the end", []string{"PersonIds", person, "StartIndex", "50"}, nil, 7, 50, &call{true, true}},
		{"limit one", []string{"PersonIds", person, "Limit", "1", "SortBy", "Random"}, []string{"Title 1"}, 7, 0, &call{true, true}},
		{"unknown person", []string{"PersonIds", personID(999), "StartIndex", "4"}, nil, 0, 4, &call{true, true}},
		{"two people", []string{"PersonIds", person + "," + other}, nil, 0, 0, nil},
		{"two people, two keys", []string{"PersonIds", person, "personids", other}, nil, 0, 0, nil},
		{"malformed", []string{"PersonIds", "not-a-guid"}, nil, 0, 0, nil},
		{"short hex", []string{"PersonIds", person[:30]}, nil, 0, 0, nil},
		{"legacy name hash", []string{"PersonIds", userID("person:Tim Robbins")}, nil, 0, 0, nil},
		{"a title id", []string{"PersonIds", m1.encode()}, nil, 0, 0, nil},
		{"a view id", []string{"PersonIds", library}, nil, 0, 0, nil},
		{"valid and malformed", []string{"PersonIds", person + ",zzz"}, nil, 0, 0, nil},
		{"person name", []string{"Person", "Tim Robbins"}, nil, 0, 0, nil},
		{"person and name", []string{"PersonIds", person, "Person", "Tim Robbins"}, nil, 0, 0, nil},
		{"studios", []string{"Studios", "Pixar"}, nil, 0, 0, nil},
		{"studio ids", []string{"StudioIds", person}, nil, 0, 0, nil},
		{"person and studios", []string{"PersonIds", person, "Studios", "Pixar"}, nil, 0, 0, nil},
		{"person and studio ids", []string{"PersonIds", person, "StudioIds", person}, nil, 0, 0, nil},
		{"with a library", []string{"PersonIds", person, "ParentId", library}, nil, 0, 0, nil},
		{"with ids", []string{"PersonIds", person, "ids", m1.encode()}, nil, 0, 0, nil},
		{"with a search", []string{"PersonIds", person, "searchTerm", "Title"}, nil, 0, 0, nil},
		{"with favourites", []string{"PersonIds", person, "IsFavorite", "true"}, nil, 0, 0, nil},
		{"with a filter", []string{"PersonIds", person, "Filters", "IsResumable"}, nil, 0, 0, nil},
		{"with a genre", []string{"PersonIds", person, "Genres", "Comedy"}, nil, 0, 0, nil},
		{"with genre ids", []string{"PersonIds", person, "GenreIds", genreID("movie", "Comedy")}, nil, 0, 0, nil},
	}
	for _, c := range cases {
		for _, path := range itemsPaths {
			t.Run(c.name+path[len("/jellyfin"):], func(t *testing.T) {
				before := f.backendCalls()
				callsBefore := len(f.catalog.filmographyCalls)
				var got queryResult
				decodeInto(t, f.do(http.MethodGet, path+"?"+itemsQuery(append([]string{"Recursive", "true"}, c.pairs...)...), ""), &got)
				names := itemNames(got)
				if strings.Join(names, "|") != strings.Join(c.want, "|") || got.TotalRecordCount != c.total || got.StartIndex != c.start {
					t.Fatalf("got %v total %d start %d, want %v total %d start %d", names, got.TotalRecordCount, got.StartIndex, c.want, c.total, c.start)
				}
				calls := f.catalog.filmographyCalls[callsBefore:]
				switch {
				case c.asked == nil && len(calls) != 0:
					t.Fatalf("made backend calls it must not: %+v", calls)
				case c.asked != nil && (len(calls) != 1 || calls[0].movies != c.asked.movies || calls[0].series != c.asked.series):
					t.Fatalf("filmography calls %+v, want one asking %+v", calls, *c.asked)
				}
				// The catalog, metadata and play state are never read: no
				// unfiltered fallback, and no per-title work.
				after := f.backendCalls()
				if c.asked == nil && after != before {
					t.Fatalf("backend calls changed: %+v -> %+v", before, after)
				}
				after.catalogAPI = before.catalogAPI
				if after != before {
					t.Fatalf("a filmography read the catalog, metadata or play state: %+v -> %+v", before, after)
				}
			})
		}
	}
}

// Whitespace-only PersonIds name nothing, and the same page comes back with
// and without the person's rows when they are asked twice.
func TestFilmographyBlankFilterAndRepeatableAnswer(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 4)}
	baseline := f.items(t, "Recursive", "true", "IncludeItemTypes", "Movie")
	for _, blank := range []string{"", "%20", "%20%09"} {
		rec := f.do(http.MethodGet, "/jellyfin/Items?Recursive=true&IncludeItemTypes=Movie&PersonIds="+blank, "")
		var got queryResult
		decodeInto(t, rec, &got)
		if strings.Join(itemNames(got), "|") != strings.Join(itemNames(baseline), "|") || len(f.catalog.filmographyCalls) != 0 {
			t.Fatalf("blank %q changed the listing or asked for a filmography", blank)
		}
	}
	first := f.items(t, "PersonIds", personID(7), "StartIndex", "1", "Limit", "2")
	second := f.items(t, "PersonIds", personID(7), "StartIndex", "1", "Limit", "2")
	if fmt.Sprint(itemNames(first)) != fmt.Sprint(itemNames(second)) || len(first.Items) != 2 || first.TotalRecordCount != 4 {
		t.Fatalf("paging is not repeatable: %v / %v", itemNames(first), itemNames(second))
	}
}

// A provider failure is an error, never an empty filmography a client would
// keep; a stream without metadata or an unknown person is an empty one.
func TestFilmographyFailureIsNotAnEmptyAnswer(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 2)}
	f.catalog.filmographyErr = errors.New("TMDB is down")
	rec := f.do(http.MethodGet, "/jellyfin/Items?"+url.Values{"PersonIds": {personID(7)}}.Encode(), "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	f.catalog.filmographyErr = nil
	f.catalog.disabled = true
	if got := f.items(t, "PersonIds", personID(7)); len(got.Items) != 0 {
		t.Fatalf("no metadata: %v", itemNames(got))
	}
}

// Every occurrence of a selector counts, in any casing, so a blank first value
// cannot hide a later one, and each narrowing parameter beside a person answers
// empty with no filmography read.
func TestFilmographyEveryOccurrenceOfASelectorCounts(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 3)}
	person := personID(7)
	library := viewID("tmdb.trending.movie")
	m1, _ := itemIDFor("movie", "tt0000001")
	selectors := map[string]string{
		"ParentId": library, "ids": m1.encode(), "SearchTerm": "Title", "IsFavorite": "true", "IsFavorite ": "false",
		"IsPlayed": "false", "Filters": "IsUnplayed", "Genres": "Comedy", "GenreIds": genreID("movie", "Comedy"),
		"PersonTypes": "Actor", "ExcludeItemTypes": "Series", "Years": "1999", "Tags": "x", "OfficialRatings": "PG",
		"MediaTypes": "Video", "NameStartsWith": "T", "HasThemeSong": "true",
	}
	for key, value := range selectors {
		key = strings.TrimSpace(key)
		for _, route := range itemsPaths {
			for name, query := range map[string]string{
				"blank first":     "PersonIds=" + person + "&" + key + "=&" + key + "=" + url.QueryEscape(value),
				"blank first, 2":  "PersonIds=" + person + "&" + key + "=%20&" + strings.ToLower(key) + "=" + url.QueryEscape(value),
				"blank last":      "PersonIds=" + person + "&" + key + "=" + url.QueryEscape(value) + "&" + key + "=",
				"only":            "PersonIds=" + person + "&" + key + "=" + url.QueryEscape(value),
				"person occurs 2": "PersonIds=&" + key + "=" + url.QueryEscape(value) + "&PersonIds=" + person,
			} {
				before := len(f.catalog.filmographyCalls)
				rec := f.do(http.MethodGet, route+"?"+query, "")
				var got queryResult
				decodeInto(t, rec, &got)
				if len(got.Items) != 0 || got.TotalRecordCount != 0 || len(f.catalog.filmographyCalls) != before {
					t.Errorf("%s %s (%s): %d items, %d filmography reads, want an empty answer with none", route, key, name, len(got.Items), len(f.catalog.filmographyCalls)-before)
				}
			}
		}
	}
	// A blank value of any of them is nothing: the filmography is answered.
	for key := range selectors {
		key = strings.TrimSpace(key)
		before := len(f.catalog.filmographyCalls)
		got := f.items(t, "PersonIds", person, key, "", strings.ToLower(key), " ")
		if len(got.Items) != 3 || len(f.catalog.filmographyCalls) != before+1 {
			t.Errorf("blank %s: %d items, %d reads", key, len(got.Items), len(f.catalog.filmographyCalls)-before)
		}
	}
}

// A raw query the parser rejects never falls back to an ordinary listing when
// a person or studio could have been what it dropped, and costs an ordinary
// request with a malformed pair of another name nothing.
func TestFilmographyMalformedQueries(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 3)}
	countCatalog(f)
	person := personID(7)
	library := viewID("tmdb.trending.movie")
	empty := `{"Items":[],"TotalRecordCount":0,"StartIndex":0}`
	for _, c := range []struct{ name, raw string }{
		{"bad person id escape", "PersonIds=%zz&Recursive=true"},
		{"bad escape after a good id", "PersonIds=" + person + "%zz&Recursive=true"},
		{"bad escape in another pair", "PersonIds=" + person + "&ParentId=%zz&Recursive=true"},
		{"bad escape in an unrelated pair", "PersonIds=" + person + "&Fields=%zz&Recursive=true"},
		{"semicolon joins a selector", "PersonIds=" + person + ";ParentId=" + library + "&Recursive=true"},
		{"semicolon after a selector", "Recursive=true;PersonIds=" + person},
		{"malformed key", "Recursive=true&Pers%zzonIds=" + person},
		{"malformed key, first", "Pers%zzonIds=" + person + "&Recursive=true"},
		{"malformed key after a semicolon", "Recursive=true;Pers%zzonIds=" + person + "&Recursive=true"},
		{"malformed key, no value", "Recursive=true&%zz"},
		{"malformed key of an unrelated name", "Recursive=true&Fie%zzlds=Overview"},
		{"escaped key after a semicolon", "Recursive=true;%50erson%49ds=" + person + "&Recursive=true"},
		{"escaped key, one bad escape elsewhere in the piece", "Recursive=true;%50erson%49ds=" + person + "%zz&Recursive=true"},
		{"escaped studio after a semicolon", "Recursive=true;%53tudios=Pixar&Recursive=true"},
		{"escaped person name after a semicolon", "Recursive=true;%50erson=Tim&Recursive=true"},
		{"escaped key, bad value", "%50ersonIds=%zz&Recursive=true"},
		{"studio with a bad value", "Studios=%zz&Recursive=true"},
		{"person with a bad value", "Person=%zz&Recursive=true"},
		{"bad person id, then a library", "PersonIds=%zz&ParentId=" + library},
	} {
		for _, route := range itemsPaths {
			before := f.backendCalls()
			rec := f.do(http.MethodGet, route+"?"+c.raw, "")
			if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != empty {
				t.Errorf("%s %s: status %d, body %s", route, c.name, rec.Code, got)
			}
			if f.backendCalls() != before {
				t.Errorf("%s %s: backend calls changed", route, c.name)
			}
		}
	}
	// No person or studio named: the malformed pair changes nothing.
	for _, route := range itemsPaths {
		plain := f.do(http.MethodGet, route+"?Recursive=true&IncludeItemTypes=Movie", "")
		for _, raw := range []string{
			"Recursive=true&IncludeItemTypes=Movie&Fields=%zz", "Recursive=true&IncludeItemTypes=Movie&PersonTypes=%zz", "Recursive=true;IncludeItemTypes=Movie",
			// A recognizable key with a malformed value is that key, whatever the value says.
			"Recursive=true&IncludeItemTypes=Movie&Fields=productionstudio%zz", "Recursive=true&IncludeItemTypes=Movie&Fields=personids%zz",
			"Recursive=true&IncludeItemTypes=Movie&Fields=person=%zz", "Recursive=true&IncludeItemTypes=Movie&SortBy=studios%zz",
		} {
			rec := f.do(http.MethodGet, route+"?"+raw, "")
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Name"`) {
				t.Errorf("%s %q: an ordinary request changed: %d %s", route, raw, rec.Code, rec.Body.String())
			}
			_ = plain
		}
	}
}

// Many or hostile PersonIds are read in one pass: each entry is decoded once,
// at most, against the one id remembered so far (there is no list of ids to
// search), and the pass stops at the first entry that is not the person. That
// is asserted in decodes, exactly, rather than in time: an implementation
// that collected and deduplicated the ids first would decode every distinct
// one, not two.
func TestFilmographyPersonIDsAreReadOnce(t *testing.T) {
	person := personID(7)
	const n = 200000
	distinct := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		distinct = append(distinct, personID(i))
	}
	junk := strings.Repeat("a1,", n)
	cases := []struct {
		name    string
		values  url.Values
		decodes int  // exact
		ok      bool // one person
	}{
		{"two people, then many", url.Values{"PersonIds": {person + "," + personID(8) + "," + strings.Join(distinct, ",")}}, 2, false},
		{"many distinct people", url.Values{"PersonIds": {strings.Join(distinct, ",")}}, 2, false},
		{"many distinct people, one key each", url.Values{"PersonIds": distinct}, 2, false},
		{"junk first", url.Values{"PersonIds": {junk + person}}, 1, false},
		{"junk last", url.Values{"PersonIds": {person + "," + junk}}, 2, false},
		{"one huge value", url.Values{"PersonIds": {strings.Repeat("x", 1<<20)}}, 0, false},
		{"one person many times", url.Values{"PersonIds": {strings.Repeat(person+",", n)}}, n, true},
		{"one person in many values", url.Values{"PersonIds": slicesRepeat(person, n)}, n, true},
		{"one person under many casings", url.Values{"PersonIds": {person}, "personids": {person}, "PERSONIDS": {person}}, 3, true},
		{"blank entries", url.Values{"PersonIds": {strings.Repeat(" , ,", n) + person}}, 1, true},
		{"nothing", url.Values{"PersonIds": {strings.Repeat(" ,", n)}}, 0, false},
	}
	for _, c := range cases {
		decodes := 0
		id, ok := personFrom(c.values, func(raw string) (itemID, error) {
			decodes++
			return decodeItemID(raw)
		})
		if ok != c.ok || (ok && id != 7) {
			t.Errorf("%s: person %d, %v; want one person %v", c.name, id, ok, c.ok)
		}
		if decodes != c.decodes {
			t.Errorf("%s: %d decodes, want exactly %d", c.name, decodes, c.decodes)
		}
	}

	// The request path is the same function; an authenticated request is
	// answered, and an unauthenticated one is refused before any filter is
	// looked at, however large it is.
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 3)}
	if got := f.items(t, "PersonIds", strings.Repeat(person+",", 1000)); len(got.Items) != 3 {
		t.Errorf("one person many times: %d items", len(got.Items))
	}
	if got := f.items(t, "PersonIds", junk); len(got.Items) != 0 {
		t.Errorf("junk: %d items", len(got.Items))
	}
	calls := len(f.catalog.filmographyCalls)
	req := httptest.NewRequest(http.MethodGet, "/jellyfin/Items?PersonIds="+url.QueryEscape(junk), nil)
	rec := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || len(f.catalog.filmographyCalls) != calls {
		t.Errorf("unauthenticated: status %d, %d filmography reads", rec.Code, len(f.catalog.filmographyCalls)-calls)
	}
}

func slicesRepeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// The deadline of a filmography covers its rows' genre names, and the request
// ending there is an error, not rows without genres.
func TestFilmographyDeadlineCoversGenreNames(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	rows := filmographyRows("movie", 2)
	rows[0].GenreIDs = []int{35}
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: rows}
	var seen context.Context
	f.catalog.onGenres = func(ctx context.Context) error {
		f.catalog.mu.Lock()
		seen = ctx
		f.catalog.mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	// Shrink the deadline for the test through the request: a client that goes
	// away ends it the same way.
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/jellyfin/Items?PersonIds="+personID(7), nil).WithContext(ctx)
	req.Header.Set("Authorization", `MediaBrowser Client="Swiftfin", Device="iPhone", DeviceId="dev-1", Version="1.3", Token="`+testToken+`"`)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		f.server.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	for {
		f.catalog.mu.Lock()
		blocked := seen != nil
		f.catalog.mu.Unlock()
		if blocked {
			break
		}
		runtime.Gosched()
	}
	cancel()
	<-done
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, body %s: a request that ended while naming genres must be an error", rec.Code, rec.Body.String())
	}
	if _, ok := seen.Deadline(); !ok {
		t.Fatal("the genre read ran outside the filmography deadline")
	}
}

// A person's filmography answers a closed list of parameters. Anything else
// with a value, in any occurrence, casing or percent-encoding, is a selector
// the credits cannot apply, so the answer is empty rather than the unnarrowed
// credits; blank values and the parameters of a real client's request are not.
func TestFilmographyAcceptsOnlyItsParameters(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 3)}
	countCatalog(f)
	person := personID(7)

	unsupported := map[string]string{
		"IsMovie=false": "IsMovie=false", "IsMovie=true": "IsMovie=true", "IsSeries": "IsSeries=true",
		"MinWidth": "MinWidth=1920", "AudioLanguages": "AudioLanguages=deu", "SubtitleLanguages": "SubtitleLanguages=eng",
		"unknown": "TotallyUnknown=1", "unknown, lower": "totallyunknown=1", "HasSubtitles": "HasSubtitles=true",
		"MaxOfficialRating": "MaxOfficialRating=PG", "IsHD": "IsHD=true", "Is4K": "Is4K=true", "Years": "Years=1999",
		"NameStartsWith": "NameStartsWith=T", "NameLessThan": "NameLessThan=A", "SeriesStatus": "SeriesStatus=Ended",
		"IsMissing=true":             "IsMissing=true",
		"ExcludeLocationTypes=other": "ExcludeLocationTypes=FileSystem",
		"ExcludeLocationTypes, list": "ExcludeLocationTypes=Virtual,FileSystem",
		"CollapseBoxSetItems=true":   "CollapseBoxSetItems=true",
		"ExcludeItemTypes":           "ExcludeItemTypes=Movie", "PersonTypes": "PersonTypes=Actor", "IsPlayed": "IsPlayed=false",
		"IsFavorite": "IsFavorite=true", "Filters": "Filters=IsUnplayed", "Genres": "Genres=Drama", "ParentId": "ParentId=" + viewID("tmdb.trending.movie"),
		"SearchTerm": "SearchTerm=a", "Ids": "Ids=" + person,
		"percent-encoded name":      "%49sMovie=false",
		"percent-encoded, mixed":    "min%57idth=1920",
		"blank first, then a value": "IsMovie=&IsMovie=false",
		"blank first, other casing": "ismovie=&ISMOVIE=false",
		"blank then spaces then v":  "MinWidth=%20&minwidth=1920",
		"long value":                "TotallyUnknown=" + strings.Repeat("x", 4096),
	}
	for name, extra := range unsupported {
		for _, route := range itemsPaths {
			before, calls := f.backendCalls(), len(f.catalog.filmographyCalls)
			var got queryResult
			decodeInto(t, f.do(http.MethodGet, route+"?Recursive=true&PersonIds="+person+"&"+extra, ""), &got)
			if len(got.Items) != 0 || got.TotalRecordCount != 0 {
				t.Errorf("%s %s: %d items for a selector the credits cannot apply", route, name, len(got.Items))
			}
			if f.backendCalls() != before || len(f.catalog.filmographyCalls) != calls {
				t.Errorf("%s %s: reached the backend", route, name)
			}
		}
	}

	supported := map[string]string{
		// Swiftfin's library view of a person (ItemLibrary.makeBaseItemParameters),
		// its filters left empty.
		"swiftfin": "UserId=" + userID("alice") + "&EnableUserData=true&Fields=PrimaryImageAspectRatio,Overview,Genres&IncludeItemTypes=Movie,Series" +
			"&Recursive=true&SortBy=SortName&SortOrder=Ascending&PersonIds=" + person + "&Limit=60&StartIndex=0" +
			"&AudioLanguages=&Filters=&Genres=&OfficialRatings=&SubtitleLanguages=&Tags=&Years=&SearchTerm=&NameStartsWith=",
		// Its random-item probe on a person's page.
		"swiftfin random probe": "IncludeItemTypes=Movie,Series&Recursive=true&Limit=1&SortBy=Random&UserId=" + userID("alice") + "&PersonIds=" + person,
		"shaping": "PersonIds=" + person + "&Fields=Overview&EnableImages=true&EnableImageTypes=Primary,Backdrop&ImageTypeLimit=1" +
			"&EnableTotalRecordCount=true&api_key=" + testToken + "&apikey=" + testToken,
		"harmless values":    "PersonIds=" + person + "&IsMissing=false&ExcludeLocationTypes=Virtual&CollapseBoxSetItems=false",
		"harmless, any case": "PersonIds=" + person + "&ismissing=FALSE&excludelocationtypes=virtual",
		"person id casing":   "PERSONIDS=" + person,
	}
	for name, query := range supported {
		for _, route := range itemsPaths {
			calls := len(f.catalog.filmographyCalls)
			var got queryResult
			decodeInto(t, f.do(http.MethodGet, route+"?"+query, ""), &got)
			if len(got.Items) == 0 || len(f.catalog.filmographyCalls) != calls+1 {
				t.Errorf("%s %s: %d items, %d filmography reads: a supported request was refused", route, name, len(got.Items), len(f.catalog.filmographyCalls)-calls)
			}
		}
	}

	// Requests without a person are not subject to the list.
	for _, route := range itemsPaths {
		rec := f.do(http.MethodGet, route+"?Recursive=true&IsMovie=true&IncludeItemTypes=Movie", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Name"`) {
			t.Errorf("%s: a listing without a person changed: %d %s", route, rec.Code, rec.Body.String())
		}
	}
}

// A genre list that cannot be read fails the filmography, on both routes, as
// a credits failure does: rows without their genre names are not the person's
// filmography. The list is asked for once per request, and catalog listings,
// which always answered without names, still do.
func TestFilmographyGenreFailure(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	rows := append(filmographyRows("movie", 2), filmographyRows("series", 2)...)
	for i := range rows {
		rows[i].GenreIDs = []int{35}
	}
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: rows}
	var genreReads int
	f.catalog.onGenres = func(context.Context) error {
		f.catalog.mu.Lock()
		genreReads++
		f.catalog.mu.Unlock()
		return errors.New("tmdb genre list: 500")
	}
	reads := func() int {
		f.catalog.mu.Lock()
		defer f.catalog.mu.Unlock()
		return genreReads
	}
	for _, route := range itemsPaths {
		before := reads()
		rec := f.do(http.MethodGet, route+"?Recursive=true&PersonIds="+personID(7), "")
		if rec.Code != http.StatusBadGateway {
			t.Errorf("%s: status %d, body %s: a failed genre list must not be a filmography", route, rec.Code, rec.Body.String())
		}
		if n := reads() - before; n != 1 {
			t.Errorf("%s: %d genre reads for one request, want 1 (the failure ends the rendering)", route, n)
		}
	}

	// The catalog's rows keep answering without names when the list fails.
	rec := f.do(http.MethodGet, "/jellyfin/Items?ParentId="+viewID("tmdb.trending.movie"), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Name"`) {
		t.Fatalf("catalog listing with a failed genre list: %d %s", rec.Code, rec.Body.String())
	}

	// No metadata for the stream is not a failure to read genres.
	f.catalog.onGenres = func(context.Context) error { return stremio.ErrMetadataDisabled }
	for _, route := range itemsPaths {
		var got queryResult
		decodeInto(t, f.do(http.MethodGet, route+"?Recursive=true&PersonIds="+personID(7), ""), &got)
		if len(got.Items) != 4 {
			t.Errorf("%s: %d items when the stream has no genre metadata", route, len(got.Items))
		}
	}
}

// A filmography's paging values must not depend on which of two spellings the
// parser happened to keep: occurrences that say the same number agree, in any
// casing and notation, blanks count for nothing, and two that differ fail the
// request closed, every time. Other listings are not subject to this.
func TestFilmographyPagingValuesAreDeterministic(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 6)}
	countCatalog(f)
	person := "PersonIds=" + personID(7)
	all := []string{"Title 1", "Title 2", "Title 3", "Title 4", "Title 5", "Title 6"}

	cases := []struct {
		name, query string
		want        []string
		start       int
		total       int
	}{
		{"start, two casings, different", "Limit=1&StartIndex=0&startindex=1", nil, 0, 0},
		{"start, two casings, different, other order", "startindex=1&Limit=1&StartIndex=0", nil, 0, 0},
		{"start twice, different", "StartIndex=1&StartIndex=2", nil, 0, 0},
		{"start, number against text", "StartIndex=1&startindex=abc", nil, 0, 0},
		{"start, text against other text", "StartIndex=a&startindex=b", nil, 0, 0},
		{"limit, two casings, different", "Limit=2&limit=3", nil, 0, 0},
		{"limit, number against text", "Limit=2&LIMIT=abc", nil, 0, 0},
		{"limit and start both fine, one conflicts", "Limit=2&StartIndex=1&startindex=2", nil, 0, 0},
		{"start, same number three ways", "StartIndex=1&startindex=01&STARTINDEX=%201", all[1:], 1, 6},
		{"limit, same number twice", "Limit=2&limit=2", all[:2], 0, 6},
		{"blank first start", "StartIndex=&startindex=2", all[2:], 2, 6},
		{"blank last start", "startindex=2&StartIndex=%20", all[2:], 2, 6},
		{"blank first limit", "Limit=&limit=2&Limit=2", all[:2], 0, 6},
		{"text twice is the default", "StartIndex=abc&startindex=abc", all, 0, 6},
		{"limit zero is the default", "Limit=0", all, 0, 6},
		{"limit negative is the default", "Limit=-1", all, 0, 6},
		{"limit past an int is the default", "Limit=99999999999999999999", all, 0, 6},
		{"start negative is the start", "StartIndex=-3", all, 0, 6},
		{"start past an int is the start", "StartIndex=99999999999999999999", all, 0, 6},
		{"start past the end", "StartIndex=6", nil, 6, 6},
		{"limit at the bound", "Limit=1&StartIndex=5", all[5:], 5, 6},
		{"no paging", "", all, 0, 6},
	}
	for _, c := range cases {
		for _, route := range itemsPaths {
			// Map order differs between runs of the same request; the answer must not.
			for run := 0; run < 20; run++ {
				var got queryResult
				before := len(f.catalog.filmographyCalls)
				decodeInto(t, f.do(http.MethodGet, route+"?Recursive=true&"+person+"&"+c.query, ""), &got)
				if names := itemNames(got); strings.Join(names, "|") != strings.Join(c.want, "|") || got.StartIndex != c.start || got.TotalRecordCount != c.total {
					t.Fatalf("%s %s (run %d): %v start %d total %d, want %v start %d total %d", route, c.name, run, names, got.StartIndex, got.TotalRecordCount, c.want, c.start, c.total)
				}
				// A request that fails closed asks the backend nothing.
				if reads := len(f.catalog.filmographyCalls) - before; c.total == 0 && reads != 0 {
					t.Fatalf("%s %s: %d filmography reads for a request that must fail closed", route, c.name, reads)
				}
			}
		}
	}

	// A listing that is not a filmography keeps its paging as it was.
	for _, route := range itemsPaths {
		var got queryResult
		decodeInto(t, f.do(http.MethodGet, route+"?ParentId="+viewID("tmdb.trending.movie")+"&Limit=1&StartIndex=0&startindex=0", ""), &got)
		if len(got.Items) == 0 {
			t.Errorf("%s: an ordinary listing with repeated paging answered nothing", route)
		}
	}
}

// A parameter name is read for a person or studio filter by one policy, in the
// dispatch to a listing and in the filmography's own parsing: ASCII names, in
// any casing and percent-encoding, are the filters; a name that is not ASCII
// but case-folds to one (the long s in PerſonIds, the dotted capital I in
// PersİonIds...) is never taken for the filter, and is never an ordinary
// listing either: it names a filter this server cannot honour, so the answer is
// empty and no catalog, metadata or play-state call is made, on both routes.
func TestFilmographyIdentityKeysHaveOnePolicy(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: filmographyRows("movie", 3)}
	countCatalog(f)
	person := personID(7)
	library := viewID("tmdb.trending.movie")
	ordinary := f.do(http.MethodGet, "/jellyfin/Items?Recursive=true&IncludeItemTypes=Movie", "")
	if !strings.Contains(ordinary.Body.String(), `"Name"`) {
		t.Fatalf("the ordinary listing is empty: %s", ordinary.Body.String())
	}

	// Spellings of the filter that are the filter: the filmography is answered.
	for _, c := range []struct{ name, raw string }{
		{"lower", "personids=" + person},
		{"upper", "PERSONIDS=" + person},
		{"mixed", "pErSoNiDs=" + person},
		{"percent-encoded ASCII", "%50ersonIds=" + person},
		{"percent-encoded, lower", "%70%65rsonids=" + person},
		{"padded", "%20PersonIds%20=" + person},
		{"blank first", "PersonIds=&PersonIds=" + person},
		{"duplicated, equal", "PersonIds=" + person + "&personids=" + person},
	} {
		for _, route := range itemsPaths {
			before := len(f.catalog.filmographyCalls)
			var got queryResult
			decodeInto(t, f.do(http.MethodGet, route+"?Recursive=true&IncludeItemTypes=Movie&"+c.raw, ""), &got)
			if len(got.Items) != 3 || len(f.catalog.filmographyCalls) != before+1 {
				t.Errorf("%s %s: %d items, %d filmography reads, want the 3-title filmography", route, c.name, len(got.Items), len(f.catalog.filmographyCalls)-before)
			}
		}
	}

	// Spellings that are not the filter in ASCII but that case-fold to a filter.
	long := "PerſonIds"        // long s
	dotted := "Person\u0130ds" // dotted capital I, which Unicode lower-cases to i
	dotless := "Personıds"
	kelvin := "Key"
	for _, c := range []struct{ name, raw string }{
		{"long s", url.QueryEscape(long) + "=" + person},
		{"long s, percent-encoded", "Per%C5%BFonIds=" + person},
		{"long s, lower", "per%C5%BFonids=" + person},
		{"long s with the ASCII filter too", "PersonIds=" + person + "&" + url.QueryEscape(long) + "=" + person},
		{"long s first", url.QueryEscape(long) + "=" + person + "&PersonIds=" + person},
		{"long s in Studios", "Studio%C5%BF=Pixar"},
		{"long s in StudioIds", "%C5%BFtudioIds=" + person},
		{"dotted capital I", url.QueryEscape(dotted) + "=" + person},
		{"dotless i", url.QueryEscape(dotless) + "=" + person},
		{"long s after a semicolon", "Recursive=true;Per%C5%BFonIds=" + person},
		{"long s, malformed escape beside it", "Per%C5%BFonIds=" + person + "&Fields=%zz"},
		{"long s, blank first", "Per%C5%BFonIds=&Per%C5%BFonIds=" + person},
	} {
		for _, route := range itemsPaths {
			before := f.backendCalls()
			rec := f.do(http.MethodGet, route+"?Recursive=true&IncludeItemTypes=Movie&ParentId="+library+"&"+c.raw, "")
			var got queryResult
			decodeInto(t, rec, &got)
			if rec.Code != http.StatusOK || len(got.Items) != 0 || got.TotalRecordCount != 0 || f.backendCalls() != before {
				t.Errorf("%s %s: status %d, %d items, backend calls changed: %v: an alias of a filter must not be an ordinary listing", route, c.name, rec.Code, len(got.Items), f.backendCalls() != before)
			}
		}
	}

	// A name with no filter in it, ASCII or not, is just a parameter: only the
	// ordinary listing changes nothing here.
	for _, raw := range []string{"Recursive=true&IncludeItemTypes=Movie&" + url.QueryEscape(kelvin) + "=x", "Recursive=true&IncludeItemTypes=Movie&Perso=" + person} {
		for _, route := range itemsPaths {
			rec := f.do(http.MethodGet, route+"?"+raw, "")
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Name"`) {
				t.Errorf("%s %q: an unrelated name changed the listing: %d %s", route, raw, rec.Code, rec.Body.String())
			}
		}
	}

	// The two readings agree name by name, which is what the paths above rely on.
	for _, c := range []struct {
		name string
		want identityKey
	}{
		{"PersonIds", personIDsKey}, {" personIDS ", personIDsKey}, {"Person", otherIdentityKey}, {"STUDIOS", otherIdentityKey}, {"StudioIds", otherIdentityKey},
		{long, aliasIdentityKey}, {dotless, aliasIdentityKey}, {"Studioſ", aliasIdentityKey}, {"Fields", notIdentity}, {"", notIdentity}, {kelvin, notIdentity}, {"Persons", notIdentity},
	} {
		if got := classifyIdentityKey(c.name); got != c.want {
			t.Errorf("classifyIdentityKey(%q) = %d, want %d", c.name, got, c.want)
		}
	}
	if !personFromHasNoAlias() {
		t.Error("the filmography's own parsing accepted an alias as PersonIds")
	}
}

// personFrom reads only the ASCII PersonIds: an alias value is never the person.
func personFromHasNoAlias() bool {
	_, ok := personFrom(url.Values{"PerſonIds": {personID(7)}}, decodeItemID)
	return !ok
}

// Two policies read the genre lists. A person's filmography names its rows
// with verified lists (VerifiedGenres), and a damaged one fails it; every other
// route reads them as it always did (Genres), whatever VerifiedGenres would say
// of them. Neither policy reaches the other's method.
func TestGenreListPoliciesAreSeparate(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	rows := filmographyRows("movie", 2)
	for i := range rows {
		rows[i].GenreIDs = []int{35}
	}
	f.catalog.filmographies = map[int][]stremio.MetaPreview{7: rows}
	f.catalog.onGenres = func(context.Context) error { return errors.New("the verified lists are damaged") }
	calls := func() (plain, verified int) {
		f.catalog.mu.Lock()
		defer f.catalog.mu.Unlock()
		return f.catalog.genresCalls, f.catalog.verifiedGenresCalls
	}

	for _, path := range []string{"/jellyfin/Genres", "/jellyfin/Items/Filters", "/jellyfin/Items/Filters2", "/jellyfin/Items?ParentId=" + viewID("tmdb.trending.movie")} {
		if rec := f.do(http.MethodGet, path, ""); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if plain, verified := calls(); plain == 0 || verified != 0 {
		t.Fatalf("ordinary routes read %d plain and %d verified lists", plain, verified)
	}

	plainBefore, _ := calls()
	if rec := f.do(http.MethodGet, "/jellyfin/Items?Recursive=true&PersonIds="+personID(7), ""); rec.Code != http.StatusBadGateway {
		t.Fatalf("filmography with damaged verified lists: %d %s", rec.Code, rec.Body.String())
	}
	if plain, verified := calls(); plain != plainBefore || verified != 1 {
		t.Fatalf("a filmography read %d plain (was %d) and %d verified lists", plain, plainBefore, verified)
	}
}
