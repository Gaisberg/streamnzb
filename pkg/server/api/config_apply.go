package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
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

// subtitleProvidersAmbiguous reports a patch whose top level could decode the
// subtitle provider list more than once or under another spelling. The decoder
// matches member names without regard to case (Unicode folding and escapes
// included) and merges repeated members into the same slice, so a later row
// naming no URL would inherit an earlier one, a credential. Exactly one member
// spelled "subtitle_providers" may carry the list. The raw members are read one
// by one: a map keeps only the last of a repeated key. A malformed body is left
// for the patch decoder to refuse. The message never carries a URL.
func subtitleProvidersAmbiguous(patch []byte) string {
	dec := json.NewDecoder(bytes.NewReader(patch))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	seen := 0
	for dec.More() {
		t, err := dec.Token()
		key, _ := t.(string)
		var skipped json.RawMessage
		if err != nil || dec.Decode(&skipped) != nil {
			return ""
		}
		if !strings.EqualFold(key, "subtitle_providers") {
			continue
		}
		if seen++; key != "subtitle_providers" || seen > 1 {
			return "Send the subtitle providers once, as subtitle_providers."
		}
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

	if msg := subtitleProvidersAmbiguous(patch); msg != "" {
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
