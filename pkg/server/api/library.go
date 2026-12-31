package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
)

type LibraryItemDTO struct {
	ID             string `json:"id"`
	ContentType    string `json:"content_type"`
	ContentID      string `json:"content_id"`
	Season         int    `json:"season"`
	Episode        int    `json:"episode"`
	ReleaseTitle   string `json:"release_title"`
	DetailsURL     string `json:"details_url"`
	IndexerName    string `json:"indexer_name"`
	SizeBytes      int64  `json:"size_bytes"`
	MediaFileName  string `json:"media_file_name,omitempty"`
	MediaFileSize  int64  `json:"media_file_size,omitempty"`
	VideoCodec     string `json:"video_codec,omitempty"`
	Height         int    `json:"height,omitempty"`
	BitDepth       int    `json:"bit_depth,omitempty"`
	HDR            string `json:"hdr,omitempty"`
	DolbyVision    bool   `json:"dolby_vision,omitempty"`
	AudioCodec     string `json:"audio_codec,omitempty"`
	HasBlueprint   bool   `json:"has_blueprint"`
	HasNZB         bool   `json:"has_nzb"`
	CreatedAt      string `json:"created_at"`
	LastAccessedAt string `json:"last_accessed_at"`
	Pinned         bool   `json:"pinned"`
	Exported       bool   `json:"exported"`
	Status         string `json:"status"`
	StatusReason   string `json:"status_reason,omitempty"`
}

type LibraryListResponse struct {
	Items  []LibraryItemDTO `json:"items"`
	Total  int              `json:"total"`
	Offset int              `json:"offset"`
	Limit  int              `json:"limit"`
}

func (s *Server) handleGetLibrary(w http.ResponseWriter, r *http.Request) {
	// The library is one shared store, not a per-stream view, so everything
	// under /api/library is admin-only: reads expose what every device played,
	// and writes reach every device's cache.
	if !s.requireAdmin(w, r, "Only admin can read the library", http.MethodGet) {
		return
	}

	if s.attemptLister == nil || s.attemptLister.LibraryStore() == nil {
		writeJSON(w, http.StatusOK, LibraryListResponse{Items: []LibraryItemDTO{}, Total: 0})
		return
	}

	query := r.URL.Query()
	q := query.Get("q")
	contentType := query.Get("type")
	pinnedOnly := queryFlag(r, "pinned")
	statusFilter := query.Get("status") // "", "all", "good", "pending", "bad"

	offset, _ := strconv.Atoi(query.Get("offset"))
	limit, _ := strconv.Atoi(query.Get("limit"))
	// Clamped here as the store clamps it, so the response echoes the page
	// that was actually served.
	offset, limit = persistence.ClampLibraryPage(offset, limit)

	items, total, err := s.attemptLister.LibraryStore().GetFilteredItems(q, contentType, pinnedOnly, statusFilter, offset, limit)
	if err != nil {
		logger.Error("Failed to fetch library items", "err", err)
		http.Error(w, "Failed to fetch library items", http.StatusInternalServerError)
		return
	}

	dtos := make([]LibraryItemDTO, 0, len(items))
	for _, item := range items {
		dtos = append(dtos, LibraryItemDTO{
			ID:             item.ID,
			ContentType:    item.ContentType,
			ContentID:      item.ContentID,
			Season:         item.Season,
			Episode:        item.Episode,
			ReleaseTitle:   item.ReleaseTitle,
			DetailsURL:     item.DetailsURL,
			IndexerName:    item.IndexerName,
			SizeBytes:      item.SizeBytes,
			MediaFileName:  item.MediaFileName,
			MediaFileSize:  item.MediaFileSize,
			VideoCodec:     item.VideoCodec,
			Height:         item.Height,
			BitDepth:       item.BitDepth,
			HDR:            item.HDR,
			DolbyVision:    item.DolbyVision,
			AudioCodec:     item.AudioCodec,
			HasBlueprint:   item.BlueprintJSON != "",
			HasNZB:         len(item.NZBData) > 0 || item.NZBSizeBytes > 0,
			CreatedAt:      item.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			LastAccessedAt: item.LastAccessedAt.Format("2006-01-02T15:04:05Z07:00"),
			Pinned:         item.Pinned,
			Exported:       item.Exported,
			Status:         item.Status,
			StatusReason:   item.StatusReason,
		})
	}

	writeJSON(w, http.StatusOK, LibraryListResponse{
		Items:  dtos,
		Total:  total,
		Offset: offset,
		Limit:  limit,
	})
}

func (s *Server) handlePinLibrary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can pin library items", http.MethodPost) {
		return
	}

	if s.attemptLister == nil || s.attemptLister.LibraryStore() == nil {
		http.Error(w, "Library store unavailable", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		http.Error(w, "Invalid payload", http.StatusBadRequest)
		return
	}

	if err := s.attemptLister.LibraryStore().SetPinned(req.ID, req.Pinned); err != nil {
		logger.Error("Failed to set pinned state", "id", req.ID, "err", err)
		http.Error(w, "Failed to update pinned state", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": req.ID, "pinned": req.Pinned})
}

// queryFlag reads a boolean query parameter ("true" or "1").
func queryFlag(r *http.Request, name string) bool {
	v := r.URL.Query().Get(name)
	return v == "true" || v == "1"
}

// handleDeleteLibrary deletes one library row. A row a file on the NFS export
// aliases is refused with 409 unless the request carries force=true (query or
// JSON body): the *arr imported that file and would lose it.
func (s *Server) handleDeleteLibrary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can delete library items", http.MethodDelete, http.MethodPost) {
		return
	}

	if s.attemptLister == nil || s.attemptLister.LibraryStore() == nil {
		http.Error(w, "Library store unavailable", http.StatusServiceUnavailable)
		return
	}

	id := r.URL.Query().Get("id")
	force := queryFlag(r, "force")
	if id == "" && r.Method == http.MethodPost {
		var req struct {
			ID    string `json:"id"`
			Force bool   `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			id = req.ID
			force = force || req.Force
		}
	}
	id = strings.TrimSpace(id)
	if id == "" {
		http.Error(w, "Missing library item id", http.StatusBadRequest)
		return
	}

	if err := s.attemptLister.LibraryStore().DeleteItemChecked(id, force); err != nil {
		if errors.Is(err, persistence.ErrLibraryItemExported) {
			writeJSONError(w, http.StatusConflict, "This release is exported over NFS: a Radarr or Sonarr library imported it and would lose the file. Delete it with force=true to remove it anyway.")
			return
		}
		logger.Error("Failed to delete library item", "id", id, "err", err)
		http.Error(w, "Failed to delete library item", http.StatusInternalServerError)
		return
	}

	s.clearLibraryDerivedCaches()
	logger.Info("Library item deleted and playback/search caches cleared", "id", id, "forced", force)

	writeJSON(w, http.StatusOK, map[string]any{"success": true, "id": id})
}

// handleClearLibrary empties the library, pinned rows included. mode=unexported
// keeps every row a file on the NFS export aliases; mode=all (the default)
// removes those too and is refused with 409 unless confirm=true, so a request
// that did not ask for it cannot wipe an *arr's imports.
func (s *Server) handleClearLibrary(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can clear the library", http.MethodDelete, http.MethodPost) {
		return
	}

	if s.attemptLister == nil || s.attemptLister.LibraryStore() == nil {
		http.Error(w, "Library store unavailable", http.StatusServiceUnavailable)
		return
	}

	store := s.attemptLister.LibraryStore()
	var includeExported bool
	switch mode := r.URL.Query().Get("mode"); mode {
	case "unexported":
	case "", "all":
		if !queryFlag(r, "confirm") {
			writeJSONError(w, http.StatusConflict, "Clearing everything also removes releases exported over NFS, which a Radarr or Sonarr library would lose. Clear with mode=unexported to keep them, or add confirm=true to remove them too.")
			return
		}
		includeExported = true
	default:
		http.Error(w, "Unknown clear mode: use all or unexported", http.StatusBadRequest)
		return
	}

	deleted, err := store.DeleteAll(includeExported)
	if err != nil {
		logger.Error("Failed to clear library", "err", err)
		http.Error(w, "Failed to clear library", http.StatusInternalServerError)
		return
	}

	s.clearLibraryDerivedCaches()
	logger.Info("Library cleared and playback/search caches cleared", "deleted", deleted, "include_exported", includeExported)

	writeJSON(w, http.StatusOK, map[string]any{"success": true, "deleted": deleted})
}

// clearLibraryDerivedCaches drops the in-memory state derived from library rows
// so a deletion cannot be served back from a cached search result or blueprint.
func (s *Server) clearLibraryDerivedCaches() {
	if s.strmServer != nil {
		s.strmServer.ClearSearchCaches()
	}
	if s.sessionMgr != nil {
		s.sessionMgr.ClearBlueprintCache()
	}
}

func (s *Server) handleLibraryStats(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Only admin can read library stats", http.MethodGet) {
		return
	}

	if s.attemptLister == nil || s.attemptLister.LibraryStore() == nil {
		writeJSON(w, http.StatusOK, map[string]any{"total_items": 0, "max_items": 5000})
		return
	}

	stats, err := s.attemptLister.LibraryStore().GetStats()
	if err != nil {
		logger.Error("Failed to get library stats", "err", err)
		http.Error(w, "Failed to get library stats", http.StatusInternalServerError)
		return
	}

	maxItems := 5000
	maxSizeMB := 250
	if cfg := s.Config(); cfg != nil {
		maxItems = cfg.EffectiveLibraryMaxItems()
		maxSizeMB = cfg.EffectiveLibraryMaxSizeMB()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total_items":       stats.TotalItems,
		"total_nzb_bytes":   stats.TotalNZBBytes,
		"total_media_bytes": stats.TotalMediaBytes,
		"total_size_bytes":  stats.TotalSizeBytes,
		"pinned_items":      stats.PinnedItems,
		"good_items":        stats.GoodItems,
		"pending_items":     stats.PendingItems,
		"bad_items":         stats.BadItems,
		"missing_releases":  stats.MissingReleases,
		"releases":          stats.Releases,
		"removal_held":      stats.RemovalHeld(),
		"exported_items":    stats.ExportedItems,
		"quota_items":       stats.QuotaItems,
		"quota_nzb_bytes":   stats.QuotaNZBBytes,
		"max_items":         maxItems,
		"max_size_mb":       maxSizeMB,
	})
}
