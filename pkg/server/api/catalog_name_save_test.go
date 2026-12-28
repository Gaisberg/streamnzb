package api

import (
	"path/filepath"
	"testing"

	"streamnzb/pkg/core/config"
)

// A catalog name has to survive the real save and reload, and a later save
// without it has to restore the default rather than merge the old one back.
func TestCatalogNameSaveReloadAndReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	// reloadActive parks the post-save reload, which a bare Server cannot run.
	s := &Server{config: &config.Config{LoadedPath: path}, reloadActive: true}
	save := func(catalog string) string {
		t.Helper()
		patch := `{"metadata_profiles":[{"name":"Default","catalogs":[` + catalog + `]}]}`
		if _, fieldErrors, errMessage := s.applyConfigPatch([]byte(patch)); len(fieldErrors) != 0 || errMessage != "" {
			t.Fatalf("save refused: %v %q", fieldErrors, errMessage)
		}
		loaded, err := config.LoadWithPath(path)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		return loaded.MetadataProfiles[0].Catalogs[0].Name
	}
	if got := save(`{"id":"tmdb.trending.movie","enabled":true,"name":"Movie Night"}`); got != "Movie Night" {
		t.Fatalf("reloaded name = %q", got)
	}
	if got := save(`{"id":"tmdb.trending.movie","enabled":true}`); got != "" {
		t.Fatalf("name after reset = %q", got)
	}
}
