package jellyfin

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"streamnzb/pkg/server/stremio"
)

const filmographyPerson = 500

// filmographyFixture is a server whose person 500 is credited on a movie, a
// series and an anime the fixture's catalogs also serve, under the ids those
// catalogs serve them with.
func filmographyFixture() *fixture {
	f := newFixture()
	f.catalog.people = map[int]*stremio.PersonDetails{filmographyPerson: {Name: "Ada Actor"}}
	f.catalog.filmographies = map[int][]stremio.MetaPreview{filmographyPerson: {
		{ID: "tt0111161", Type: "movie", Name: "The Shawshank Redemption"},
		{ID: "kitsu:9", Type: "anime", Name: "Your Name."},
		{ID: "tt0903747", Type: "series", Name: "Breaking Bad"},
	}}
	return f
}

func filmographyQuery(pairs ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		q.Add(pairs[i], pairs[i+1])
	}
	return "/jellyfin/Users/u/Items?" + q.Encode()
}

func listing(t *testing.T, f *fixture, path string) queryResult {
	t.Helper()
	var result queryResult
	decodeInto(t, f.do(http.MethodGet, path, ""), &result)
	return result
}

func listedIDs(result queryResult) []string {
	var ids []string
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

// jellyfin-web's person page: one request per section, with the blank
// parameters and paging it always sends.
func webSection(itemType string) string {
	return filmographyQuery("PersonIds", personID(filmographyPerson), "MediaTypes", "", "IncludeItemTypes", itemType,
		"PersonTypes", "", "ArtistIds", "", "AlbumArtistIds", "", "Limit", "10",
		"SortOrder", "Descending,Descending,Ascending", "SortBy", "PremiereDate,ProductionYear,SortName",
		"Recursive", "true", "Fields", "ParentId,PrimaryImageAspectRatio", "StartIndex", "0", "CollapseBoxSetItems", "false")
}

// A title opened from the filmography is the item a catalog serves: the same
// GUID, so the same watched state, favourite and resume position.
func TestFilmographySharesCatalogIdentityAndPlaystate(t *testing.T) {
	f := filmographyFixture()
	movies := listing(t, f, webSection("Movie"))
	series := listing(t, f, webSection("Series"))
	if len(movies.Items) != 1 || len(series.Items) != 2 {
		t.Fatalf("movies %v series %v", listedIDs(movies), listedIDs(series))
	}

	fromSearch := listing(t, f, filmographyQuery("searchTerm", "Shawshank", "IncludeItemTypes", "Movie", "Recursive", "true"))
	fromAnime := listing(t, f, filmographyQuery("ParentId", viewID("kitsu.trending.anime")))
	if len(fromSearch.Items) != 1 || fromSearch.Items[0].ID != movies.Items[0].ID {
		t.Fatalf("movie: filmography %s, catalog %v", movies.Items[0].ID, listedIDs(fromSearch))
	}
	if len(fromAnime.Items) != 1 || fromAnime.Items[0].ID != series.Items[0].ID {
		t.Fatalf("anime: filmography %s, catalog %v", series.Items[0].ID, listedIDs(fromAnime))
	}

	movie := movies.Items[0].ID
	if rec := f.do(http.MethodPost, "/jellyfin/UserItems/"+movie+"/UserData", `{"IsFavorite":true,"PlaybackPositionTicks":90000000}`); rec.Code != http.StatusOK {
		t.Fatalf("user data: %d %s", rec.Code, rec.Body.String())
	}
	var opened baseItem
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items/"+fromSearch.Items[0].ID, ""), &opened)
	if opened.UserData == nil || !opened.UserData.IsFavorite || opened.UserData.PlaybackPositionTicks != 90000000 {
		t.Fatalf("catalog item user data %+v", opened.UserData)
	}
	anime := series.Items[0].ID
	if rec := f.do(http.MethodPost, "/jellyfin/Users/u/PlayedItems/"+anime, ""); rec.Code != http.StatusOK {
		t.Fatalf("played: %d %s", rec.Code, rec.Body.String())
	}
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items/"+fromAnime.Items[0].ID, ""), &opened)
	if opened.UserData == nil || !opened.UserData.Played {
		t.Fatalf("anime catalog item user data %+v", opened.UserData)
	}
}

// jellyfin-web asks for a section only when the person reports titles of
// its type.
func TestPersonReportsFilmographyCounts(t *testing.T) {
	f := filmographyFixture()
	var item baseItem
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items/"+personID(filmographyPerson), ""), &item)
	if item.MovieCount == nil || *item.MovieCount != 1 || item.SeriesCount == nil || *item.SeriesCount != 2 {
		t.Fatalf("counts movie %v series %v", item.MovieCount, item.SeriesCount)
	}

	// Each count is what its section's request lists: bounded per type, a
	// person with more movies than the bound still reports their series.
	f.catalog.filmographyLimit = 1
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items/"+personID(filmographyPerson), ""), &item)
	if *item.MovieCount != 1 || *item.SeriesCount != 1 {
		t.Fatalf("bounded counts movie %d series %d", *item.MovieCount, *item.SeriesCount)
	}
	if got := listing(t, f, webSection("Series")); got.TotalRecordCount != *item.SeriesCount {
		t.Fatalf("series section lists %d, person reports %d", got.TotalRecordCount, *item.SeriesCount)
	}
	f.catalog.filmographyLimit = 0

	f.catalog.filmographyErr = errors.New("TMDB down")
	f.catalog.filmographyCalls = 0
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items/"+personID(filmographyPerson), ""), &item)
	if item.Name != "Ada Actor" || *item.MovieCount != 0 || *item.SeriesCount != 0 {
		t.Fatalf("a failed filmography must still open the person, with nothing to list: %+v", item)
	}
	if f.catalog.filmographyCalls != 1 {
		t.Fatalf("a failed first count must not be read again: %d calls", f.catalog.filmographyCalls)
	}
}

func TestFilmographyItemTypes(t *testing.T) {
	f := filmographyFixture()
	cases := map[string]int{"Movie": 1, "Series": 2, "Movie,Series": 3, "": 3, "Episode": 0, "Audiobook": 0, "Book": 0}
	for include, want := range cases {
		f.catalog.filmographyCalls = 0
		got := listing(t, f, filmographyQuery("PersonIds", personID(filmographyPerson), "IncludeItemTypes", include, "Recursive", "true"))
		if len(got.Items) != want || got.TotalRecordCount != want {
			t.Errorf("%q: %d items (total %d), want %d", include, len(got.Items), got.TotalRecordCount, want)
		}
		if want == 0 && f.catalog.filmographyCalls != 0 {
			t.Errorf("%q: a type the filmography has none of must cost no lookup", include)
		}
	}
	for _, item := range listing(t, f, webSection("Series")).Items {
		if item.Type != "Series" {
			t.Fatalf("series section holds a %s", item.Type)
		}
	}
}

func TestFilmographyPagination(t *testing.T) {
	f := filmographyFixture()
	f.catalog.filmographies[filmographyPerson] = previews("movie", "tt", 25)
	all := listing(t, f, filmographyQuery("PersonIds", personID(filmographyPerson), "IncludeItemTypes", "Movie"))
	got := listing(t, f, filmographyQuery("PersonIds", personID(filmographyPerson), "IncludeItemTypes", "Movie", "StartIndex", "10", "Limit", "10"))
	if got.TotalRecordCount != 25 || got.StartIndex != 10 || len(got.Items) != 10 || got.Items[0].ID != all.Items[10].ID {
		t.Fatalf("page: total %d start %d items %d", got.TotalRecordCount, got.StartIndex, len(got.Items))
	}
	last := listing(t, f, filmographyQuery("PersonIds", personID(filmographyPerson), "StartIndex", "20", "Limit", "10"))
	if last.TotalRecordCount != 25 || len(last.Items) != 5 {
		t.Fatalf("last page: total %d items %d", last.TotalRecordCount, len(last.Items))
	}
}

// A page reaching the end of the candidates reports what it served, as a
// catalog's last page does, so a client loading up to the total stops.
// Earlier pages keep the candidate count.
func TestFilmographyFinalPageTotal(t *testing.T) {
	f := filmographyFixture()
	// The sixth candidate is a row no item id represents: it never renders.
	dropped := stremio.MetaPreview{ID: "unrenderable", Type: "movie", Name: "Dropped"}
	f.catalog.filmographies[filmographyPerson] = append(previews("movie", "tt", 5), dropped)
	person := personID(filmographyPerson)
	cases := []struct {
		name         string
		start, limit string
		items, total int
	}{
		{"whole list", "", "", 5, 5},
		{"final page", "5", "10", 0, 5},
		{"window ending at the end", "3", "3", 2, 5},
		{"earlier page", "0", "3", 3, 6},
		{"past the end", "50", "10", 0, 50},
		{"huge start", "9223372036854775807", "10", 0, 9223372036854775807},
	}
	for _, c := range cases {
		got := listing(t, f, filmographyQuery("PersonIds", person, "IncludeItemTypes", "Movie", "StartIndex", c.start, "Limit", c.limit))
		if len(got.Items) != c.items || got.TotalRecordCount != c.total {
			t.Errorf("%s: %d items, total %d; want %d, %d", c.name, len(got.Items), got.TotalRecordCount, c.items, c.total)
		}
	}

	// Once the row renders again, the same final page reports it.
	f.catalog.filmographies[filmographyPerson] = previews("movie", "tt", 6)
	if got := listing(t, f, filmographyQuery("PersonIds", person, "IncludeItemTypes", "Movie")); len(got.Items) != 6 || got.TotalRecordCount != 6 {
		t.Fatalf("after recovery: %d items, total %d", len(got.Items), got.TotalRecordCount)
	}
}

// A filter the filmography cannot honour keeps the old answer: nothing, at no
// catalog, metadata or play-state cost.
func TestFilmographyUnsupportedFiltersAnswerEmpty(t *testing.T) {
	f, _, _, _, _ := selectorFixture(t)
	countCatalog(f)
	f.catalog.filmographies = map[int][]stremio.MetaPreview{filmographyPerson: {{ID: "tt0111161", Type: "movie", Name: "The Shawshank Redemption"}}}
	person := personID(filmographyPerson)
	variants := map[string]string{
		"favourites":      filmographyQuery("PersonIds", person, "IsFavorite", "true"),
		"filters":         filmographyQuery("PersonIds", person, "Filters", "IsPlayed"),
		"genre":           filmographyQuery("PersonIds", person, "Genres", "Drama"),
		"search":          filmographyQuery("PersonIds", person, "searchTerm", "Shaw"),
		"role":            filmographyQuery("PersonIds", person, "PersonTypes", "Director"),
		"studio":          filmographyQuery("PersonIds", person, "Studios", "A24"),
		"person name":     filmographyQuery("PersonIds", person, "Person", "Ada"),
		"parent":          filmographyQuery("PersonIds", person, "ParentId", viewID("tmdb.trending.movie")),
		"ids":             filmographyQuery("PersonIds", person, "Ids", mustMovie().encode()),
		"two people":      filmographyQuery("PersonIds", person+","+personID(evansA)),
		"two occurrences": filmographyQuery("PersonIds", person, "personIds", personID(evansA)),
		"name-hashed id":  filmographyQuery("PersonIds", "0123456789abcdef0123456789abcdef"),
		"title id":        filmographyQuery("PersonIds", mustMovie().encode()),
		"malformed query": "/jellyfin/Users/u/Items?PersonIds=" + person + "&Genres=%zz",
		// Only one IncludeItemTypes is kept, so a repeated one could widen
		// the listing; across spellings, which one is kept varies by run.
		"repeated types":   filmographyQuery("PersonIds", person, "IncludeItemTypes", "Movie", "IncludeItemTypes", "Series"),
		"blank then type":  filmographyQuery("PersonIds", person, "IncludeItemTypes", "", "IncludeItemTypes", "Episode"),
		"two blank types":  filmographyQuery("PersonIds", person, "IncludeItemTypes", "", "IncludeItemTypes", ""),
		"spellings":        "/jellyfin/Users/u/Items?PersonIds=" + person + "&IncludeItemTypes=&includeItemTypes=Episode",
		"spellings, typed": "/jellyfin/Users/u/Items?PersonIds=" + person + "&includeitemtypes=Episode&IncludeItemTypes=Movie",
	}
	for name, path := range variants {
		t.Run(name, func(t *testing.T) {
			for range 20 {
				before := f.backendCalls()
				got := listing(t, f, path)
				if len(got.Items) != 0 || got.TotalRecordCount != 0 {
					t.Fatalf("%d items", len(got.Items))
				}
				if after := f.backendCalls(); after != before {
					t.Fatalf("backend calls changed: %+v -> %+v", before, after)
				}
			}
		})
	}
	// The parser drops a pair holding a semicolon whole, person and all, so
	// this is not a person filter at all (as before), and never a filmography.
	f.catalog.filmographyCalls = 0
	listing(t, f, "/jellyfin/Users/u/Items?PersonIds="+person+";Genres=Drama")
	if f.catalog.filmographyCalls != 0 {
		t.Fatal("a person id the parser dropped was looked up")
	}
	if got := listing(t, f, filmographyQuery("PersonIds", person, "IncludeItemTypes", "Movie")); len(got.Items) != 1 {
		t.Fatalf("the same fixture's plain filmography lists %d", len(got.Items))
	}
}

func TestFilmographyFailureAnswersEmpty(t *testing.T) {
	for name, err := range map[string]error{"failed": errors.New("TMDB down"), "unknown person": stremio.ErrPersonNotFound, "metadata off": stremio.ErrMetadataDisabled} {
		f := filmographyFixture()
		f.catalog.filmographyErr = err
		got := listing(t, f, webSection("Movie"))
		if len(got.Items) != 0 || got.TotalRecordCount != 0 {
			t.Fatalf("%s: %s", name, fmt.Sprint(listedIDs(got)))
		}
	}
}
