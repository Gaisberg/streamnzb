package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"streamnzb/pkg/core/app"
	"streamnzb/pkg/core/config"
)

// A reload installs the config it was built for. When a save lands while the
// reload runs, the server already holds the newer config; installing the
// older one again undid that save until the next one (and a save in that
// window then built on the older config and lost it for good).
func TestReloadDoesNotInstallAConfigANewerSaveReplaced(t *testing.T) {
	older := &config.Config{AddonBaseURL: "http://older"}
	newer := &config.Config{AddonBaseURL: "http://newer"}
	s := &Server{config: newer, reloadingFor: older}
	s.ReloadFromComponents(&app.Components{Config: older}, app.ReloadScope{})
	if s.config != newer {
		t.Fatalf("reload replaced the newer saved config with %q", s.config.AddonBaseURL)
	}

	// With no newer save, the reload's config is installed as before.
	s = &Server{config: older, reloadingFor: older}
	reloaded := &config.Config{AddonBaseURL: "http://reloaded"}
	s.ReloadFromComponents(&app.Components{Config: reloaded}, app.ReloadScope{})
	if s.config != reloaded {
		t.Fatalf("reload did not install its config, have %q", s.config.AddonBaseURL)
	}
}

// A write that fails must leave the live config untouched and answer with the
// generic message, not the file path.
func TestApplyConfigPatchKeepsLiveConfigWhenTheWriteFails(t *testing.T) {
	dir := t.TempDir()
	// A directory where the file should be makes the write fail.
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.Mkdir(cfgPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	live := &config.Config{AddonBaseURL: "http://before", LoadedPath: cfgPath}
	s := &Server{config: live}
	patch, _ := json.Marshal(map[string]string{"addon_base_url": "http://after"})
	_, fieldErrors, errMessage := s.applyConfigPatch(patch)
	if len(fieldErrors) != 0 || errMessage != errConfigWriteFailed {
		t.Fatalf("want the write-failed message, got fieldErrors=%v errMessage=%q", fieldErrors, errMessage)
	}
	if s.config != live || s.config.AddonBaseURL != "http://before" {
		t.Fatalf("a failed write changed the live config to %q", s.config.AddonBaseURL)
	}
}

// The save works on a copy of the streams; the rename and drop passes write
// into their maps. A shared map let a save that was then refused still remove
// a live stream's per-type filter binding.
func TestCloneStreamEntriesSharesNoMaps(t *testing.T) {
	live := map[string]*config.StreamEntry{"tv": {
		FilterProfileByType:      map[string]string{"anime_show": "Anime"},
		ProviderConnectionLimits: map[string]int{"Eweka": 10},
		DisabledProviders:        []string{"Backup"},
	}}
	copied := cloneStreamEntries(live)
	delete(copied["tv"].FilterProfileByType, "anime_show")
	delete(copied["tv"].ProviderConnectionLimits, "Eweka")
	copied["tv"].DisabledProviders[0] = "changed"
	if live["tv"].FilterProfileByType["anime_show"] != "Anime" || live["tv"].ProviderConnectionLimits["Eweka"] != 10 || live["tv"].DisabledProviders[0] != "Backup" {
		t.Fatalf("editing the copy changed the live entry: %+v", live["tv"])
	}
}
