package stremio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
)

func collectionProfile(collections ...config.CatalogCollection) *config.MetadataProfileConfig {
	return &config.MetadataProfileConfig{
		Name: "Default",
		Catalogs: []config.CatalogToggle{
			{ID: "tmdb.popular.movie", Enabled: true},
			{ID: "tmdb.now_playing.movie", Enabled: true},
			{ID: "tmdb.trending.movie", Enabled: true},
			{ID: "tmdb.trending.series", Enabled: true},
			{ID: "tmdb.upcoming.movie", Enabled: false},
		},
		Collections: collections,
	}
}

func groupedIDs(profile *config.MetadataProfileConfig) []string {
	var ids []string
	for _, def := range enabledCatalogDefs(profile) {
		if def.Grouped {
			ids = append(ids, def.ID)
		}
	}
	return ids
}

func TestProfileCollectionsResolveEnabledCatalogs(t *testing.T) {
	got := profileCollections(collectionProfile(
		config.CatalogCollection{ID: "a", Name: " Films ", Catalogs: []string{"tmdb.trending.movie", "gone", "tmdb.upcoming.movie", "tmdb.popular.movie", "tmdb.trending.movie"}},
		config.CatalogCollection{ID: "b", Name: "Nothing enabled", Catalogs: []string{"tmdb.upcoming.movie"}},
		config.CatalogCollection{ID: "a", Name: "Duplicate id", Catalogs: []string{"tmdb.popular.movie"}},
		config.CatalogCollection{ID: "c", Catalogs: []string{"tmdb.popular.movie"}},
	))
	if len(got) != 1 || got[0].Name != "Films" {
		t.Fatalf("collections = %+v, want only Films", got)
	}
	var ids []string
	for _, def := range got[0].Defs {
		ids = append(ids, def.ID)
	}
	if want := []string{"tmdb.trending.movie", "tmdb.popular.movie"}; !slices.Equal(ids, want) {
		t.Fatalf("catalogs = %v, want %v in the collection's own order", ids, want)
	}
}

func TestGroupedCatalogs(t *testing.T) {
	member := []string{"tmdb.popular.movie"}
	for name, tc := range map[string]struct {
		collections []config.CatalogCollection
		want        []string
	}{
		"none":            {nil, nil},
		"grouped":         {[]config.CatalogCollection{{ID: "a", Name: "A", Catalogs: member}}, member},
		"kept":            {[]config.CatalogCollection{{ID: "a", Name: "A", Catalogs: member, KeepRows: true}}, nil},
		"one of two kept": {[]config.CatalogCollection{{ID: "a", Name: "A", Catalogs: member}, {ID: "b", Name: "B", Catalogs: member, KeepRows: true}}, nil},
		// Nobody can open it, so its rows must not disappear behind it.
		"unusable": {[]config.CatalogCollection{{ID: "a", Catalogs: member}}, nil},
	} {
		if got := groupedIDs(collectionProfile(tc.collections...)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: grouped = %v, want %v", name, got, tc.want)
		}
	}
	// A never-configured catalog list groups its defaults too.
	defaults := &config.MetadataProfileConfig{Collections: []config.CatalogCollection{{ID: "a", Name: "A", Catalogs: []string{"tmdb.trending.movie"}}}}
	if got := groupedIDs(defaults); !slices.Equal(got, []string{"tmdb.trending.movie"}) {
		t.Errorf("default list: grouped = %v", got)
	}
	if def, _ := catalogDefByID("tmdb.trending.movie"); def.Grouped {
		t.Error("grouping one profile's catalog wrote to the shared registry")
	}
}

func TestManifestHidesGroupedCatalogsFromHome(t *testing.T) {
	logger.Init("ERROR")
	tmdbClient, _ := genreStubTMDB(t)
	srv := &Server{tmdbClient: tmdbClient}
	profile := collectionProfile(config.CatalogCollection{ID: "a", Name: "A", Catalogs: []string{"tmdb.popular.movie", "tmdb.now_playing.movie"}})
	manifest := NewManifest("1.0.0").ForProfile(profile, srv.catalogGenreOptions(profile))
	byID := map[string]Catalog{}
	for _, cat := range manifest.Catalogs {
		byID[cat.ID] = cat
	}
	for id, want := range map[string][]string{
		"tmdb.popular.movie":     {"None", "Action", "Comedy"},
		"tmdb.now_playing.movie": {"None"},
	} {
		cat := byID[id]
		genre, _ := catalogExtra(cat, "genre")
		if cat.ShowInHome == nil || *cat.ShowInHome || !genre.IsRequired || !slices.Equal(genre.Options, want) {
			t.Errorf("%s = %+v, want it off the home screen with genres %v", id, cat, want)
		}
		if _, ok := catalogExtra(cat, "skip"); !ok {
			t.Errorf("%s lost its paging", id)
		}
	}
	home, err := json.Marshal(byID["tmdb.trending.movie"])
	if err != nil || strings.Contains(string(home), "showInHome") || strings.Contains(string(home), "isRequired") {
		t.Errorf("ungrouped catalog = %s (err %v), want it unchanged", home, err)
	}
}

func TestParseCatalogPathReadsNoGenre(t *testing.T) {
	req, ok := parseCatalogPath("/catalog/movie/tmdb.now_playing.movie/genre=None&skip=20.json")
	if !ok || req.Genre != "" || req.Skip != 20 {
		t.Fatalf("request = %+v, ok = %v; want the unfiltered second page", req, ok)
	}
}

// The stub answers every listing with the same row, so whichever catalog
// ranks lower loses it.
func TestGroupedCatalogsStayOutOfCrossDedup(t *testing.T) {
	logger.Init("ERROR")
	serve := func(profile *config.MetadataProfileConfig, id string) int {
		t.Helper()
		tmdbClient, _ := genreStubTMDB(t)
		srv := &Server{tmdbClient: tmdbClient}
		req := catalogRequest{Type: "movie", ID: id, Profile: profile}
		def, ok := resolveCatalogDef(profile, req)
		if !ok {
			t.Fatalf("%s is not served", id)
		}
		return len(srv.serveCatalog(context.Background(), def, req))
	}
	if n := serve(collectionProfile(), "tmdb.now_playing.movie"); n != 0 {
		t.Fatalf("ungrouped: lower row kept %d duplicates, want 0", n)
	}
	higher := collectionProfile(config.CatalogCollection{ID: "a", Name: "A", Catalogs: []string{"tmdb.popular.movie"}})
	if n := serve(higher, "tmdb.now_playing.movie"); n != 1 {
		t.Errorf("home row lost a title to a grouped catalog: %d rows, want 1", n)
	}
	lower := collectionProfile(config.CatalogCollection{ID: "a", Name: "A", Catalogs: []string{"tmdb.now_playing.movie"}})
	if n := serve(lower, "tmdb.now_playing.movie"); n != 1 {
		t.Errorf("grouped catalog lost a title to a home row: %d rows, want 1", n)
	}
	// Kept on the home screen, its list still opens inside the collection.
	kept := collectionProfile(config.CatalogCollection{ID: "a", Name: "A", Catalogs: []string{"tmdb.now_playing.movie"}, KeepRows: true})
	if n := serve(kept, "tmdb.now_playing.movie"); n != 1 {
		t.Errorf("kept catalog lost a title to a home row: %d rows, want 1", n)
	}
	// It is a home row all the same, so the rows under it do not repeat it.
	keptAbove := collectionProfile(config.CatalogCollection{ID: "a", Name: "A", Catalogs: []string{"tmdb.popular.movie"}, KeepRows: true})
	if n := serve(keptAbove, "tmdb.now_playing.movie"); n != 0 {
		t.Errorf("home row repeats a kept catalog above it: %d rows, want 0", n)
	}
}

func TestNuvioCollections(t *testing.T) {
	profile := collectionProfile(
		config.CatalogCollection{ID: "a", Name: "Films", Catalogs: []string{"tmdb.popular.movie", "simkl.watching.series"}, Poster: "https://img.test/p.png", Background: "https://img.test/b.jpg", Logo: "https://img.test/l.png", Shape: "landscape"},
		config.CatalogCollection{ID: "b", Name: "Shows", Catalogs: []string{"tmdb.trending.series"}},
	)
	profile.Catalogs = append(profile.Catalogs, config.CatalogToggle{ID: "simkl.watching.series", Enabled: true})
	srv := &Server{config: &config.Config{MetadataProfiles: []config.MetadataProfileConfig{*profile, {Name: "Plain"}}}, manifest: NewManifest("1.0.0")}
	get := func(profileName string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, NuvioCollectionsPath, nil)
		req = req.WithContext(auth.ContextWithStream(req.Context(), &auth.Stream{Username: "tv", MetadataProfileName: profileName}))
		rec := httptest.NewRecorder()
		srv.handleNuvioCollections(rec, req)
		return rec
	}

	rec := get("Default")
	// The unlinked Simkl catalog is not in the manifest either, so Nuvio could
	// not resolve it.
	want := `[{"id":"streamnzb-collections","title":"Collections","viewMode":"TABBED_GRID","showAllTab":true,"folders":[` +
		`{"id":"a","title":"Films","coverImageUrl":"https://img.test/p.png","heroBackdropUrl":"https://img.test/b.jpg","titleLogoUrl":"https://img.test/l.png","tileShape":"LANDSCAPE",` +
		`"sources":[{"provider":"addon","addonId":"community.streamnzb","type":"movie","catalogId":"tmdb.popular.movie"}],` +
		`"catalogSources":[{"addonId":"community.streamnzb","type":"movie","catalogId":"tmdb.popular.movie"}]},` +
		`{"id":"b","title":"Shows","tileShape":"POSTER",` +
		`"sources":[{"provider":"addon","addonId":"community.streamnzb","type":"series","catalogId":"tmdb.trending.series"}],` +
		`"catalogSources":[{"addonId":"community.streamnzb","type":"series","catalogId":"tmdb.trending.series"}]}]}]`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Errorf("status %d, body\n%s\nwant\n%s", rec.Code, got, want)
	}
	for _, name := range []string{"Plain", ""} {
		if rec := get(name); rec.Code != http.StatusNotFound {
			t.Errorf("profile %q without collections: status %d, want 404", name, rec.Code)
		}
	}
}
