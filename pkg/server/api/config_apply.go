package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"streamnzb/pkg/core/logger"
	"strings"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/paths"
)

// applyConfigPatch runs the full config-save pipeline shared by the HTTP PUT
// and WebSocket transports: merge the JSON patch over the current config,
// carry over admin/env-managed fields, apply provider/indexer/filter-profile
// renames and drops, normalize, validate, persist, clear affected caches and
// schedule the async reload.
//
// On success it returns the user-facing cache-clear suffix. Validation
// problems come back in fieldErrors; any other failure returns errMessage, a
// user-safe message for the transport to render.
// errConfigWriteFailed is the save error for a disk write that failed: the
// server's fault, so the handler answers it with 500, not 400.
const errConfigWriteFailed = "The configuration could not be written to disk. Check the server log."

// subtitleProvidersConflict enforces the precondition every whole-list subtitle
// provider update carries: "subtitle_providers_expect" is the exact list the
// client last saw, and the update applies only if that is still the stored list.
// Without it, a page holding an old snapshot would write an old credential back
// over a newer one (or over another admin's edit). The expectation is mandatory
// (an explicit [] is the expectation for an empty list), is compared exactly,
// and is checked under saveMu against the config the update would replace.
// Messages never carry a provider URL. A patch that leaves the list alone is
// unaffected.
//
// The final decoder matches field names without regard to case, so another
// spelling of either key would reach it without being seen here, or by the
// validation plan, which read the exact key. Only the canonical spellings are
// accepted, once each, so every patch that touches the list is held to the above.
func subtitleProvidersConflict(patch []byte, current *config.Config) string {
	// Read the members one by one: decoding straight into a map keeps only the
	// last of a repeated key, which would hide a repeated canonical name.
	dec := json.NewDecoder(bytes.NewReader(patch))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	raw := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		key, _ := t.(string)
		var value json.RawMessage
		if err != nil || dec.Decode(&value) != nil {
			return "" // the patch decoder reports malformed JSON
		}
		if _, repeated := raw[key]; repeated && (key == "subtitle_providers" || key == "subtitle_providers_expect") {
			return "Each of subtitle_providers and subtitle_providers_expect may appear once."
		}
		raw[key] = value
	}
	for key := range raw {
		if key != "subtitle_providers" && key != "subtitle_providers_expect" &&
			(strings.EqualFold(key, "subtitle_providers") || strings.EqualFold(key, "subtitle_providers_expect")) {
			return "Use the exact setting names subtitle_providers and subtitle_providers_expect."
		}
	}
	if _, ok := raw["subtitle_providers"]; !ok {
		return ""
	}
	var expect []config.SubtitleProvider
	expectRaw := bytes.TrimSpace(raw["subtitle_providers_expect"])
	if len(expectRaw) == 0 || string(expectRaw) == "null" || json.Unmarshal(expectRaw, &expect) != nil {
		return "The provider list needs the list this page last loaded. Reload the page and try again."
	}
	if !slices.Equal(expect, current.SubtitleProviders) {
		return "The providers changed since this page loaded. Reload the page and try again."
	}
	return ""
}

func (s *Server) applyConfigPatch(patch []byte) (cacheSuffix string, fieldErrors map[string]string, errMessage string) {
	// One config write at a time, from snapshot to swap: see Server.saveMu.
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.RLock()
	currentCfg := s.config
	currentLoadedPath := s.config.LoadedPath
	s.mu.RUnlock()

	if msg := subtitleProvidersConflict(patch, currentCfg); msg != "" {
		return "", map[string]string{"subtitle_providers": msg}, ""
	}

	currentJSON, err := json.Marshal(currentCfg)
	if err != nil {
		return "", nil, "Failed to prepare config update"
	}

	var newCfg config.Config
	if err := json.Unmarshal(currentJSON, &newCfg); err != nil {
		return "", nil, "Failed to prepare config update"
	}
	clearPatchedFilterProfiles(patch, &newCfg)
	if err := json.Unmarshal(patch, &newCfg); err != nil {
		return "", nil, "Invalid config data"
	}
	newCfg.AvailNZBMode = config.NormalizeAvailNZBMode(newCfg.AvailNZBMode)
	for i := range newCfg.MetadataProfiles {
		newCfg.MetadataProfiles[i].NormalizeSources()
	}

	config.CopyEnvOverridesFrom(currentCfg, &newCfg)
	newCfg.AdminPasswordHash = currentCfg.AdminPasswordHash
	newCfg.AdminToken = currentCfg.AdminToken
	newCfg.AdminMustChangePassword = currentCfg.AdminMustChangePassword
	newCfg.Streams = cloneStreamEntries(currentCfg.Streams)
	providerRenames := renamedNamesByIndex(currentCfg.Providers, newCfg.Providers, func(provider config.Provider) string {
		return provider.Name
	})
	indexerRenames := renamedNamesByIndex(currentCfg.Indexers, newCfg.Indexers, func(indexer config.IndexerConfig) string {
		return indexer.Name
	})
	filterProfileRenames := renamedNamesByIndex(currentCfg.FilterProfiles, newCfg.FilterProfiles, func(fp config.FilterProfileConfig) string {
		return fp.Name
	})
	metadataProfileRenames := renamedNamesByIndex(currentCfg.MetadataProfiles, newCfg.MetadataProfiles, func(mp config.MetadataProfileConfig) string {
		return mp.Name
	})
	formatProfileRenames := renamedNamesByIndex(currentCfg.FormatProfiles, newCfg.FormatProfiles, func(fp config.FormatProfileConfig) string {
		return fp.Name
	})
	searchQueryName := func(q config.SearchQueryConfig) string { return q.Name }
	applySearchQueryRenames(newCfg.Streams,
		renamedNamesByIndex(currentCfg.MovieSearchQueries, newCfg.MovieSearchQueries, searchQueryName),
		renamedNamesByIndex(currentCfg.SeriesSearchQueries, newCfg.SeriesSearchQueries, searchQueryName))
	applyStreamNameRenames(newCfg.Streams, providerRenames, indexerRenames)
	applyFilterProfileRenames(newCfg.Streams, filterProfileRenames)
	applyMetadataProfileRenames(newCfg.Streams, metadataProfileRenames)
	applyFormatProfileRenames(newCfg.Streams, formatProfileRenames)
	dropDeletedProviders(newCfg.Streams, newCfg.Providers)
	dropDeletedIndexers(newCfg.Streams, newCfg.Indexers)
	dropDeletedFilterProfiles(newCfg.Streams, newCfg.FilterProfiles)
	dropDeletedMetadataProfiles(newCfg.Streams, newCfg.MetadataProfiles)
	dropDeletedFormatProfiles(newCfg.Streams, newCfg.FormatProfiles)
	newCfg.ApplyProviderDefaults()
	applyStreamAutoSelections(&newCfg)
	if newCfg.AdminUsername == "" {
		newCfg.AdminUsername = currentCfg.GetAdminUsername()
	}
	// A blank Newznab key locks the endpoint rather than opening it, so a save
	// that clears the field gets a fresh key instead of an unusable one.
	if newCfg.NewznabAPIKey == "" {
		if key, err := config.NewAPIKey(); err == nil {
			newCfg.NewznabAPIKey = key
		}
	}
	// The Jellyfin server id is never patched: Jellyfin clients key their saved
	// login by it, so it only gets minted when nothing was ever stored.
	newCfg.JellyfinServerID = currentCfg.JellyfinServerID
	if newCfg.JellyfinServerID == "" {
		if id, err := config.NewJellyfinServerID(); err == nil {
			newCfg.JellyfinServerID = id
		}
	}

	plan := validationPlanFromPatch(patch, currentCfg, &newCfg)
	if fieldErrors := s.validateConfigWithPlan(&newCfg, plan); len(fieldErrors) > 0 {
		return "", fieldErrors, ""
	}

	if currentLoadedPath == "" {
		currentLoadedPath = filepath.Join(paths.GetDataDir(), "config.json")
	}
	newCfg.LoadedPath = currentLoadedPath

	// Disk first, then the swap: a failed write must not leave a config live
	// that is neither on disk nor in the running services, for the next save
	// to persist. The error text (a file path) goes to the log, not the UI.
	if err := newCfg.Save(); err != nil {
		logger.Error("Failed to save config", "path", newCfg.LoadedPath, "err", err)
		return "", nil, errConfigWriteFailed
	}
	s.mu.Lock()
	s.config = &newCfg
	s.mu.Unlock()
	// Stream edits save through the stream manager's config; hand it this one
	// now rather than when the async reload finishes, or a stream edit in
	// between writes the previous settings back to disk.
	if s.streamManager != nil {
		s.streamManager.SetConfig(&newCfg, nil)
	}

	syncComponentHealth(currentCfg, &newCfg)
	cacheSuffix = s.clearCachesForScope(cacheClearScopeForPatch(patch))
	s.reloadConfigAsync(&newCfg)
	return cacheSuffix, nil, ""
}
