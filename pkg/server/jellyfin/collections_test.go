package jellyfin

import (
	"net/http"
	"strconv"
	"testing"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/server/stremio"
)

// collectionFixture groups the movie and series catalogs and leaves anime a
// library of its own.
func collectionFixture() (*fixture, string) {
	f := newFixture()
	f.catalog.catalogs[0].Grouped, f.catalog.catalogs[1].Grouped = true, true
	f.catalog.catalogs[0].Provider = "tmdb"
	cdn := testCDNServer().URL
	f.catalog.collections = []stremio.Collection{{
		CatalogCollection: config.CatalogCollection{ID: "mix", Name: "Trending", Poster: cdn + "/tile.png", Background: cdn + "/wide.png", Logo: cdn + "/logo.png", Shape: config.CollectionShapeLandscape},
		Defs:              f.catalog.catalogs[:2],
	}}
	return f, collectionID("mix")
}

func (f *fixture) list(t *testing.T, path string) queryResult {
	t.Helper()
	var result queryResult
	decodeInto(t, f.do(http.MethodGet, "/jellyfin"+path, ""), &result)
	return result
}

func names(result queryResult) []string {
	var out []string
	for _, item := range result.Items {
		out = append(out, item.Type+" "+item.Name)
	}
	return out
}

func TestCollectionsAreALibraryOfBoxSets(t *testing.T) {
	f, set := collectionFixture()
	views := f.list(t, "/UserViews")
	if len(views.Items) != 2 || views.Items[0].Name != "Collections" || views.Items[0].CollectionType != "boxsets" || views.Items[1].Name != "Trending Anime" {
		t.Fatalf("views = %v, want Collections and the ungrouped anime library", names(views))
	}
	var folders []virtualFolder
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Library/VirtualFolders", ""), &folders)
	if len(folders) != 2 || folders[0].CollectionType != "boxsets" {
		t.Fatalf("virtual folders = %+v", folders)
	}
	library := views.Items[0].ID
	for _, path := range []string{
		"/Items?ParentId=" + library,
		"/Items?ParentId=" + library + "&IncludeItemTypes=BoxSet&Recursive=true",
		"/Items?IncludeItemTypes=BoxSet&Recursive=true",
		"/Items?Ids=" + set,
	} {
		result := f.list(t, path)
		if len(result.Items) != 1 || result.TotalRecordCount != 1 {
			t.Fatalf("%s = %v (total %d), want the one box set", path, names(result), result.TotalRecordCount)
		}
		item := result.Items[0]
		if item.ID != set || item.Type != "BoxSet" || !item.IsFolder || item.ParentID != library || !isGUIDShaped(item.ID) {
			t.Fatalf("%s: box set = %+v", path, item)
		}
		if ratio := item.PrimaryImageAspectRatio; ratio == nil || *ratio < 1.7 || *ratio > 1.8 {
			t.Fatalf("%s: aspect ratio = %v, want 16:9", path, ratio)
		}
	}
	if result := f.list(t, "/Items?ParentId="+library+"&IncludeItemTypes=Movie&Recursive=true"); len(result.Items) != 0 {
		t.Fatalf("movies directly in the Collections library = %v", names(result))
	}
	for _, id := range []string{library, set} {
		var item baseItem
		decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items/"+id, ""), &item)
		if item.ID != id {
			t.Fatalf("item %s = %+v", id, item)
		}
	}
	// A client that kept a grouped catalog's library id can still open it.
	if result := f.list(t, "/Items?Limit=20&ParentId="+viewID("tmdb.trending.series")); len(result.Items) != 3 {
		t.Fatalf("grouped catalog by its own id = %v", names(result))
	}
}

func TestNoCollectionsLeavesLibrariesUnchanged(t *testing.T) {
	f := newFixture()
	if views := f.list(t, "/UserViews"); len(views.Items) != 3 {
		t.Fatalf("views = %v", names(views))
	}
	if rec := f.do(http.MethodGet, "/jellyfin/Items/"+viewID(collectionsCatalogID), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("empty Collections library: status %d, want 404", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/jellyfin/Items/"+collectionID("mix"), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown collection: status %d, want 404", rec.Code)
	}
	if result := f.list(t, "/Items?ParentId="+collectionID("mix")); len(result.Items) != 0 {
		t.Fatalf("unknown collection lists %v", names(result))
	}
}

func TestCollectionTitles(t *testing.T) {
	f, set := collectionFixture()
	base := "/Items?ParentId=" + set
	// 45 movies and 3 series, a page of each in turn.
	first := f.list(t, base+"&Limit=20")
	if len(first.Items) != 20 || first.TotalRecordCount <= 20 {
		t.Fatalf("first page: %d items, total %d; want a full page with more to come", len(first.Items), first.TotalRecordCount)
	}
	seen := map[string]bool{}
	for start := 0; ; {
		result := f.list(t, base+"&Limit=20&StartIndex="+strconv.Itoa(start))
		for _, item := range result.Items {
			if seen[item.ID] {
				t.Fatalf("%s listed twice", item.Name)
			}
			if item.ParentID != set {
				t.Fatalf("parent = %s, want the box set", item.ParentID)
			}
			seen[item.ID] = true
		}
		start += len(result.Items)
		if start >= result.TotalRecordCount || len(result.Items) == 0 {
			break
		}
	}
	if len(seen) != 48 {
		t.Fatalf("paged through %d titles, want 48", len(seen))
	}
	if result := f.list(t, base+"&Limit=25"); result.Items[19].Type != "Movie" || result.Items[20].Type != "Series" || result.Items[23].Type != "Movie" {
		t.Fatalf("order = %v, want a page of movies, the series, then movies again", names(result))
	}
	if result := f.list(t, base+"&IncludeItemTypes=Series&Recursive=true"); len(result.Items) != 3 || result.TotalRecordCount != 3 {
		t.Fatalf("series = %v (total %d)", names(result), result.TotalRecordCount)
	}
}

func TestCollectionListsASharedTitleOnce(t *testing.T) {
	f, set := collectionFixture()
	f.catalog.collections[0].Defs = []stremio.CatalogDef{
		{ID: "one", Type: "movie", SupportsSkip: true}, {ID: "two", Type: "movie", SupportsSkip: true},
	}
	f.catalog.rows["one"], f.catalog.rows["two"] = previews("movie", "tt", 5), previews("movie", "tt", 30)
	if result := f.list(t, "/Items?ParentId="+set); len(result.Items) != 30 || result.TotalRecordCount != 30 {
		t.Fatalf("%d items, total %d; want 30", len(result.Items), result.TotalRecordCount)
	}
}

// One endless catalog must neither hide the others nor grow the box set past
// where a library ends.
func TestCollectionEndsWhereALibraryDoes(t *testing.T) {
	f, set := collectionFixture()
	f.catalog.rows["tmdb.trending.movie"] = previews("movie", "tt", 2000)
	last := f.list(t, "/Items?ParentId="+set+"&Limit=100&StartIndex=400")
	if len(last.Items) != 100 || last.TotalRecordCount != maxLibraryRows {
		t.Fatalf("last page: %d items, total %d", len(last.Items), last.TotalRecordCount)
	}
	if past := f.list(t, "/Items?ParentId="+set+"&StartIndex=500"); len(past.Items) != 0 || past.TotalRecordCount != maxLibraryRows {
		t.Fatalf("past the end: %d items, total %d", len(past.Items), past.TotalRecordCount)
	}
}

func TestCollectionGenres(t *testing.T) {
	f, set := collectionFixture()
	f.catalog.rows["tmdb.trending.movie"][4].GenreIDs = []int{35}
	var genres queryResult
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Genres?ParentId="+set, ""), &genres)
	if len(genres.Items) != 3 {
		t.Fatalf("genres = %v, want the movie catalog's", names(genres))
	}
	if result := f.list(t, "/Items?Genres=Comedy&ParentId="+set); len(result.Items) != 1 || result.Items[0].Name != "Title 5" {
		t.Fatalf("comedies = %v", names(result))
	}
}

func TestCollectionImages(t *testing.T) {
	f, set := collectionFixture()
	want := map[string]string{"Primary": "/tile.png", "Backdrop": "/wide.png", "Thumb": "/wide.png", "Logo": "/logo.png"}
	fetch := func(kind string, headers ...string) (int, string) {
		rec := f.do(http.MethodGet, "/jellyfin/Items/"+set+"/Images/"+kind, "", headers...)
		return rec.Code, rec.Body.String()
	}
	// Nothing rendered yet, as after a restart: resolved from the config, which
	// takes a login.
	for kind, path := range want {
		if code, body := fetch(kind); code != http.StatusOK || body != path {
			t.Errorf("%s = %d %q, want %q", kind, code, body, path)
		}
	}
	if code, _ := fetch("Primary", "X-None", ""); code != http.StatusNotFound {
		t.Errorf("anonymous image before the box set was listed: %d, want 404", code)
	}
	f.list(t, "/Items?Ids="+set)
	for kind, path := range want {
		if code, body := fetch(kind, "X-None", ""); code != http.StatusOK || body != path {
			t.Errorf("anonymous %s = %d %q, want %q", kind, code, body, path)
		}
	}
}

func TestCollectionCannotBeMarked(t *testing.T) {
	f, set := collectionFixture()
	for _, path := range []string{"/UserFavoriteItems/", "/UserPlayedItems/"} {
		f.do(http.MethodPost, "/jellyfin"+path+set, "")
	}
	if len(f.play.rows) != 0 {
		t.Fatalf("a box set was stored in the play state: %+v", f.play.rows)
	}
}
