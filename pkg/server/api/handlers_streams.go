package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/server/stremio"
)

const (
	apiDevicesPrefix = "/api/devices"
	apiStreamsPrefix = "/api/streams"
)

func trimStreamAPIPath(path string) string {
	path = strings.TrimPrefix(path, apiStreamsPrefix)
	path = strings.TrimPrefix(path, apiDevicesPrefix)
	return strings.Trim(path, "/")
}

// streamNameTaken reports whether a remaining stream shares name once trimmed.
// Play state is stored under the trimmed name, so "alice" and "alice " share
// rows, and purging for one would wipe the other's progress.
func streamNameTaken(streams []auth.Stream, name string) bool {
	name = strings.TrimSpace(name)
	for _, st := range streams {
		if strings.TrimSpace(st.Username) == name {
			return true
		}
	}
	return false
}

func (s *Server) handleManagedStreams(w http.ResponseWriter, r *http.Request) {
	path := trimStreamAPIPath(r.URL.Path)
	if path == "configs" {
		s.handlePutStreamConfigs(w, r)
		return
	}
	if path == "" {
		if r.Method == http.MethodGet {
			s.handleStreamsList(w, r)
			return
		}
		if r.Method == http.MethodPost {
			s.handleStreamsCreate(w, r)
			return
		}
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handleStreamByUsername(w, r)
}

// streamToMap projects a stream onto the JSON shape the admin UI expects.
func streamToMap(d *auth.Stream) map[string]interface{} {
	return map[string]interface{}{
		"username":                    d.Username,
		"token":                       d.Token,
		"has_password":                d.PasswordHash != "",
		"filter_sorting_mode":         d.FilterSortingMode,
		"indexer_mode":                d.IndexerMode,
		"use_availnzb":                d.UseAvailNZB,
		"filter_availnzb":             d.FilterAvailNZB,
		"enable_failover":             d.EnableFailover,
		"variant_attempts":            d.VariantAttempts,
		"results_mode":                d.ResultsMode,
		"auto_add_providers":          d.AutoAddProviders,
		"auto_add_indexers":           d.AutoAddIndexers,
		"unaired_search_gate":         d.UnairedSearchGate,
		"indexer_overrides":           d.IndexerOverrides,
		"provider_selections":         d.ProviderSelections,
		"provider_connection_limits":  d.ProviderConnectionLimits,
		"disabled_providers":          d.DisabledProviders,
		"indexer_selections":          d.IndexerSelections,
		"movie_search_queries":        d.MovieSearchQueries,
		"series_search_queries":       d.SeriesSearchQueries,
		"filter_profile_name":         d.FilterProfileName,
		"filter_profile_by_type":      d.FilterProfileByType,
		"metadata_profile_name":       d.MetadataProfileName,
		"format_profile_name":         d.FormatProfileName,
		"mute_error_video":            d.MuteErrorVideo,
		"result_name_template":        d.ResultNameTemplate,
		"result_description_template": d.ResultDescriptionTemplate,
		"addon_name":                  d.AddonName,
		"preload_attempts":            d.PreloadAttempts,
		"simkl_scrobble":              d.SimklScrobble,
		"mdblist_scrobble":            d.MDBListScrobble,
	}
}

func (s *Server) handleStreamsList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can access streams list", http.MethodGet) {
		return
	}
	streams := s.streamManager.GetAllStreams()
	list := make([]map[string]interface{}, 0, len(streams))
	for _, d := range streams {
		list = append(list, streamToMap(&d))
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleStreamsCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can create streams", http.MethodPost) {
		return
	}
	var req struct {
		Username string `json:"username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	d, err := s.streamManager.CreateStream(req.Username, "", s.adminUsername())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if s.strmServer != nil {
		s.strmServer.ClearSearchCaches()
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"user":    map[string]interface{}{"username": d.Username, "token": d.Token},
	})
}

func (s *Server) handleStreamByUsername(w http.ResponseWriter, r *http.Request) {
	path := trimStreamAPIPath(r.URL.Path)
	parts := strings.SplitN(path, "/", 2)
	username := parts[0]
	if username == "" {
		http.Error(w, "username required", http.StatusBadRequest)
		return
	}
	if !s.requireAdmin(w, r, "Forbidden") {
		return
	}
	suffix := ""
	if len(parts) > 1 {
		suffix = parts[1]
	}
	switch r.Method {
	case http.MethodGet:
		if suffix != "" {
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}
		d, err := s.streamManager.GetStream(username, s.adminUsername())
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, streamToMap(d))
	case http.MethodDelete:
		if suffix != "" {
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}
		if err := s.streamManager.DeleteStream(username); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// Purged only once the stream is gone: a stream that failed to delete
		// keeps its progress. Left behind, the rows would be inherited by the
		// next stream created under this name.
		s.mu.RLock()
		mgr := s.attemptLister
		s.mu.RUnlock()
		if mgr != nil && !streamNameTaken(s.streamManager.GetAllStreams(), username) {
			if err := mgr.JellyfinPlaystateStore().DeleteForStream(username); err != nil {
				// As with rename, the stream itself is deleted; a failed purge is
				// worth a log, not a failed request the admin cannot retry.
				logger.Error("Deleting stream Jellyfin play state failed", "stream", username, "err", err)
			}
		}
		if s.strmServer != nil {
			s.strmServer.ClearSearchCaches()
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"message": fmt.Sprintf("Stream %s deleted successfully", username),
		})
	case http.MethodPost:
		switch suffix {
		case "regenerate-token":
			token, err := s.streamManager.RegenerateToken(username)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "token": token})
		case "password":
			s.handleStreamPassword(w, r, username)
		case "rename":
			s.handleStreamRename(w, r, username)
		default:
			http.Error(w, "Not found", http.StatusNotFound)
		}
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleStreamPassword sets or clears a stream's password, the credential a
// media client asks for when it cannot sensibly be handed a token. The hash
// never leaves the server and the plaintext is never stored, so the only way
// back from a forgotten password is to set a new one.
func (s *Server) handleStreamPassword(w http.ResponseWriter, r *http.Request, username string) {
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if err := s.streamManager.SetStreamPassword(username, req.Password); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "has_password": strings.TrimSpace(req.Password) != ""})
}

// handleStreamRename renames a stream in place. The token is untouched, so an
// already-installed addon keeps working; what moves with the name is the
// stream's own history, which the history UI filters by name.
func (s *Server) handleStreamRename(w http.ResponseWriter, r *http.Request, username string) {
	var req struct {
		Username string `json:"username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	newName := strings.TrimSpace(req.Username)
	if err := s.streamManager.RenameStream(username, newName, s.adminUsername()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	s.mu.RLock()
	mgr := s.attemptLister
	s.mu.RUnlock()
	if mgr != nil {
		if updated, err := mgr.RenameStreamReferences(username, newName); err != nil {
			// The stream itself is renamed; stale history is worth a log, not a
			// failed request the admin cannot act on.
			logger.Error("Renaming stream history failed", "from", username, "to", newName, "err", err)
		} else if updated > 0 {
			logger.Info("Repointed stream history", "from", username, "to", newName, "rows", updated)
		}
	}

	if s.strmServer != nil {
		s.strmServer.ClearSearchCaches()
	}
	s.broadcastConfig()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success":  true,
		"username": newName,
		"message":  fmt.Sprintf("Stream renamed to %s", newName),
	})
}

func (s *Server) handlePutStreamConfigs(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can save stream configurations", http.MethodPut) {
		return
	}
	var streamConfigs map[string]struct {
		FilterSortingMode         string                                `json:"filter_sorting_mode"`
		IndexerMode               string                                `json:"indexer_mode"`
		UseAvailNZB               *bool                                 `json:"use_availnzb"`
		FilterAvailNZB            *bool                                 `json:"filter_availnzb"`
		EnableFailover            *bool                                 `json:"enable_failover"`
		VariantAttempts           int                                   `json:"variant_attempts"`
		ResultsMode               string                                `json:"results_mode"`
		AutoAddProviders          *bool                                 `json:"auto_add_providers"`
		AutoAddIndexers           *bool                                 `json:"auto_add_indexers"`
		UnairedSearchGate         *bool                                 `json:"unaired_search_gate"`
		IndexerOverrides          map[string]config.IndexerSearchConfig `json:"indexer_overrides"`
		ProviderSelections        []string                              `json:"provider_selections"`
		ProviderConnectionLimits  map[string]int                        `json:"provider_connection_limits"`
		DisabledProviders         []string                              `json:"disabled_providers"`
		IndexerSelections         []string                              `json:"indexer_selections"`
		MovieSearchQueries        []string                              `json:"movie_search_queries"`
		SeriesSearchQueries       []string                              `json:"series_search_queries"`
		FilterProfileName         string                                `json:"filter_profile_name"`
		FilterProfileByType       map[string]string                     `json:"filter_profile_by_type"`
		MetadataProfileName       string                                `json:"metadata_profile_name"`
		FormatProfileName         string                                `json:"format_profile_name"`
		MuteErrorVideo            *bool                                 `json:"mute_error_video"`
		ResultNameTemplate        string                                `json:"result_name_template"`
		ResultDescriptionTemplate string                                `json:"result_description_template"`
		AddonName                 string                                `json:"addon_name"`
		PreloadAttempts           *int                                  `json:"preload_attempts"`
		SimklScrobble             bool                                  `json:"simkl_scrobble"`
		MDBListScrobble           bool                                  `json:"mdblist_scrobble"`
	}
	if err := json.NewDecoder(r.Body).Decode(&streamConfigs); err != nil {
		s.writeSaveStatus(w, "error", "Invalid stream config data", nil)
		return
	}
	// One snapshot for the whole loop rather than a locked read per stream: a
	// reload landing mid-loop would otherwise sync half the streams against the
	// old provider list and half against the new one.
	live := s.Config()
	// Refusals are keyed streams.<name>.<field> so the editor can mark the
	// tab at fault; they used to be a list of sentences written after the
	// status line, which the browser then read as plain text.
	fieldErrors := map[string]string{}
	fail := func(username, field, message string) {
		fieldErrors["streams."+username+"."+field] = message
	}
	known := streamReferenceNames(live)
	updated := false
	for username, dc := range streamConfigs {
		if username == s.adminUsername() {
			continue
		}
		// References are checked here, where they are written: a stream bound
		// to a plan or profile that does not exist used to be stored, and then
		// refused every later Filters, Formatting, Metadata or Search plans
		// save with an error that named neither the stream nor the plan.
		if checkStreamReferences(known, dc.MovieSearchQueries, dc.SeriesSearchQueries, dc.FilterProfileName, dc.FilterProfileByType, dc.MetadataProfileName, dc.FormatProfileName, func(field, message string) {
			fail(username, field, message)
		}) {
			continue
		}
		providerSelections := append([]string(nil), dc.ProviderSelections...)
		indexerSelections := append([]string(nil), dc.IndexerSelections...)
		indexerOverrides := cloneIndexerOverrides(dc.IndexerOverrides)
		if dc.AutoAddProviders != nil && *dc.AutoAddProviders {
			providerSelections = syncOrderedSelections(providerSelections, enabledProviderNames(live.Providers))
		}
		if dc.AutoAddIndexers != nil && *dc.AutoAddIndexers {
			indexerSelections = syncOrderedSelections(indexerSelections, enabledIndexerNames(live.Indexers))
			indexerOverrides = filterIndexerOverrides(indexerOverrides, indexerSelections)
		}
		// Sanitized after the sync so per-provider settings survive a provider
		// that sync just added back to the list.
		connectionLimits := sanitizeConnectionLimits(dc.ProviderConnectionLimits, providerSelections, live.Providers)
		disabledProviders := sanitizeDisabledProviders(dc.DisabledProviders, providerSelections)
		// An empty provider list means "every provider" downstream, so disabling
		// all of them would silently do the opposite of what was asked.
		if len(providerSelections) > 0 && len(disabledProviders) == len(providerSelections) {
			fail(username, "providers", fmt.Sprintf("Stream %s must keep at least one provider enabled", username))
			continue
		}
		if err := stremio.ValidateResultTemplates(dc.ResultNameTemplate, dc.ResultDescriptionTemplate); err != nil {
			fail(username, "result_name_template", fmt.Sprintf("Invalid result format for %s: %v", username, err))
			continue
		}
		if err := s.streamManager.UpdateStreamConfig(username, &auth.Stream{
			FilterSortingMode:         dc.FilterSortingMode,
			IndexerMode:               dc.IndexerMode,
			UseAvailNZB:               dc.UseAvailNZB,
			FilterAvailNZB:            dc.FilterAvailNZB,
			EnableFailover:            dc.EnableFailover,
			VariantAttempts:           dc.VariantAttempts,
			ResultsMode:               dc.ResultsMode,
			AutoAddProviders:          dc.AutoAddProviders,
			AutoAddIndexers:           dc.AutoAddIndexers,
			UnairedSearchGate:         dc.UnairedSearchGate,
			IndexerOverrides:          indexerOverrides,
			ProviderSelections:        providerSelections,
			ProviderConnectionLimits:  connectionLimits,
			DisabledProviders:         disabledProviders,
			IndexerSelections:         indexerSelections,
			MovieSearchQueries:        dc.MovieSearchQueries,
			SeriesSearchQueries:       dc.SeriesSearchQueries,
			FilterProfileName:         dc.FilterProfileName,
			FilterProfileByType:       dc.FilterProfileByType,
			MetadataProfileName:       dc.MetadataProfileName,
			FormatProfileName:         dc.FormatProfileName,
			MuteErrorVideo:            dc.MuteErrorVideo,
			ResultNameTemplate:        dc.ResultNameTemplate,
			ResultDescriptionTemplate: dc.ResultDescriptionTemplate,
			AddonName:                 stremio.NormalizeAddonName(dc.AddonName),
			PreloadAttempts:           dc.PreloadAttempts,
			SimklScrobble:             dc.SimklScrobble,
			MDBListScrobble:           dc.MDBListScrobble,
		}); err != nil {
			fail(username, "stream", fmt.Sprintf("Failed to update stream config for %s: %v", username, err))
			continue
		}
		updated = true
	}
	if updated {
		if s.strmServer != nil {
			s.strmServer.ClearSearchCaches()
		}
		// Stream settings live in the config, so open pages need the new copy.
		s.broadcastConfig()
	}
	if len(fieldErrors) > 0 {
		// The message is a real reason (the first, in a stable order), so the
		// editor's banner says what to fix rather than that something failed.
		keys := make([]string, 0, len(fieldErrors))
		for key := range fieldErrors {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{
			"status":  "error",
			"message": fieldErrors[keys[0]],
			"errors":  fieldErrors,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"message": "Stream configurations saved successfully. Search cache cleared.",
	})
}

// streamReferenceSets are the names a stream may bind, lowercased.
type streamReferenceSets struct {
	movieQueries, seriesQueries, filters, metadata, formats map[string]bool
}

func streamReferenceNames(cfg *config.Config) streamReferenceSets {
	if cfg == nil {
		cfg = &config.Config{}
	}
	return streamReferenceSets{
		movieQueries:  lowerNameSet(cfg.MovieSearchQueries, func(x config.SearchQueryConfig) string { return x.Name }),
		seriesQueries: lowerNameSet(cfg.SeriesSearchQueries, func(x config.SearchQueryConfig) string { return x.Name }),
		filters:       lowerNameSet(cfg.FilterProfiles, func(x config.FilterProfileConfig) string { return x.Name }),
		metadata:      lowerNameSet(cfg.MetadataProfiles, func(x config.MetadataProfileConfig) string { return x.Name }),
		formats:       lowerNameSet(cfg.FormatProfiles, func(x config.FormatProfileConfig) string { return x.Name }),
	}
}

// checkStreamReferences reports, through fail, every plan or profile a stream
// binds that does not exist, and whether there was any. Empty names mean "none
// bound" and are fine.
func checkStreamReferences(known streamReferenceSets, movie, series []string, filter string, filterByType map[string]string, metadata, format string, fail func(field, message string)) bool {
	missing := false
	has := func(set map[string]bool, name string) bool {
		name = strings.ToLower(strings.TrimSpace(name))
		return name == "" || set[name]
	}
	for _, name := range movie {
		if !has(known.movieQueries, name) {
			fail("movie_search_queries", fmt.Sprintf("Movie search plan %q does not exist", name))
			missing = true
		}
	}
	for _, name := range series {
		if !has(known.seriesQueries, name) {
			fail("series_search_queries", fmt.Sprintf("TV search plan %q does not exist", name))
			missing = true
		}
	}
	if !has(known.filters, filter) {
		fail("filter_profile_name", fmt.Sprintf("Filter profile %q does not exist", filter))
		missing = true
	}
	for kind, name := range filterByType {
		if !has(known.filters, name) {
			fail("filter_profile_by_type", fmt.Sprintf("Filter profile %q (for %s) does not exist", name, kind))
			missing = true
		}
	}
	if !has(known.metadata, metadata) {
		fail("metadata_profile_name", fmt.Sprintf("Metadata profile %q does not exist", metadata))
		missing = true
	}
	if !has(known.formats, format) {
		fail("format_profile_name", fmt.Sprintf("Format profile %q does not exist", format))
		missing = true
	}
	return missing
}
