package stremio

import (
	"reflect"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
)

func TestBuiltInCatalogNameOverride(t *testing.T) {
	registry := CatalogRegistry()
	const id = "tmdb.family.movie" // carries a rating ceiling
	def, ok := catalogDefByID(id)
	if !ok {
		t.Fatal("missing registry row")
	}
	external := config.ExternalCatalogConfig{ID: "external.x", Name: "Imported", ManifestURL: "https://example.com/manifest.json", RemoteType: "movie", RemoteID: "x"}
	profile := func(name string) *config.MetadataProfileConfig {
		return &config.MetadataProfileConfig{
			Catalogs: []config.CatalogToggle{
				{ID: id, Enabled: true, Name: name},
				{ID: "tmdb.trending.movie", Enabled: true, Name: name}, // duplicate names are allowed
				{ID: external.ID, Enabled: true, Name: "Ignored"},
			},
			ExternalCatalogs: []config.ExternalCatalogConfig{external},
		}
	}

	for raw, want := range map[string]string{"": def.Name, "  \t ": def.Name, "  Børnefilm 映画  ": "Børnefilm 映画"} {
		defs := enabledCatalogDefs(profile(raw))
		if len(defs) != 3 || defs[0].Name != want || defs[2].Name != "Imported" {
			t.Fatalf("name %q: defs = %+v", raw, defs)
		}
		// Only the name may differ from the registry definition.
		unnamed := defs[0]
		unnamed.Name = def.Name
		if !reflect.DeepEqual(unnamed, def) {
			t.Fatalf("definition changed beyond the name: %+v", unnamed)
		}
		if got := enabledCatalogs(profile(raw), nil)[0]; got.Name != want || got.ID != id || got.Type != def.Type {
			t.Fatalf("manifest catalog = %+v", got)
		}
		resolved, ok := resolveCatalogDef(profile(raw), catalogRequest{ID: id, Type: def.Type})
		if !ok || resolved.Name != want || resolved.CertCeiling != def.CertCeiling {
			t.Fatalf("resolve by original id = %+v, %v", resolved, ok)
		}
	}
	if !reflect.DeepEqual(CatalogRegistry(), registry) {
		t.Fatal("registry mutated")
	}

	srv := &Server{config: &config.Config{MetadataProfiles: []config.MetadataProfileConfig{
		{Name: "Kids", Catalogs: []config.CatalogToggle{{ID: id, Enabled: true, Name: "Ours"}}},
		{Name: "Default", Catalogs: []config.CatalogToggle{{ID: id, Enabled: true}}},
	}}}
	for profileName, want := range map[string]string{"Kids": "Ours", "Default": def.Name} {
		defs, err := srv.EnabledCatalogs(&auth.Stream{MetadataProfileName: profileName})
		if err != nil || len(defs) != 1 || defs[0].Name != want {
			t.Fatalf("%s: %+v, %v", profileName, defs, err)
		}
	}
}
