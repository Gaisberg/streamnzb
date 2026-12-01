package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
)

func newStatsTestStateManager(t *testing.T) *persistence.StateManager {
	t.Helper()
	tempDir, err := os.MkdirTemp("", "api-stats-")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(tempDir)
	})
	mgr, err := persistence.GetManager(tempDir)
	if err != nil {
		t.Fatalf("GetManager: %v", err)
	}
	return mgr
}

func TestHandlePersistedStatsIncludesIndexerCounters(t *testing.T) {
	mgr := newStatsTestStateManager(t)
	err := mgr.RecordMetricsSnapshot(nil, []persistence.IndexerMetric{
		{
			CollectedAt:         time.Now(),
			IndexerName:         "IndexerA",
			APIHitsUsed:         10,
			SearchesCount:       8,
			UniqueHitsCount:     3,
			GrabSuccessCount:    5,
			GrabFailureCount:    2,
			UniqueSuccessCount:  4,
			AvgResponseMS:       120,
			AvgGrabMS:           450,
			AvailAvailableCount: 2,
			AvailDiscardedCount: 1,
		},
	})
	if err != nil {
		t.Fatalf("RecordMetricsSnapshot: %v", err)
	}

	srv := &Server{attemptLister: mgr}
	req := httptest.NewRequest(http.MethodGet, "/api/stats/persisted", nil)
	rr := httptest.NewRecorder()

	srv.handlePersistedStats(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	indexers, _ := payload["indexers"].([]any)
	if len(indexers) != 1 {
		t.Fatalf("indexers len = %d, want 1", len(indexers))
	}
	row, _ := indexers[0].(map[string]any)
	if got := row["unique_hits_count"]; got != float64(3) {
		t.Fatalf("unique_hits_count = %v, want 3", got)
	}
	for field, want := range map[string]float64{
		"grab_success_count":   5,
		"grab_failure_count":   2,
		"unique_success_count": 4,
		"avg_grab_ms":          450,
	} {
		if got := row[field]; got != want {
			t.Fatalf("%s = %v, want %v", field, got, want)
		}
	}
}

// An empty name matched every row of the type, so a malformed delete wiped
// all provider history and reported success.
func TestStatsHistoryDeleteRequiresAName(t *testing.T) {
	mgr := newStatsTestStateManager(t)
	t.Cleanup(func() { _ = mgr.Close() })
	srv := adminServer()
	srv.attemptLister = mgr
	rr := httptest.NewRecorder()
	srv.handleStatsHistory(rr, adminStreamRequest(http.MethodDelete, "/api/stats/history?type=provider", nil))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
}

// A since that did not parse was dropped, which silently widened "last 30
// days" to all history. It is refused now, on both history lists.
func TestHistoryListsRefuseUnparseablePaging(t *testing.T) {
	mgr := newStatsTestStateManager(t)
	t.Cleanup(func() { _ = mgr.Close() })
	srv := adminServer()
	srv.attemptLister = mgr
	for _, target := range []string{"/api/nzb-attempts?since=yesterday", "/api/search-diagnostics?offset=-1"} {
		rr := httptest.NewRecorder()
		if strings.HasPrefix(target, "/api/nzb-attempts") {
			srv.handleNZBAttempts(rr, adminStreamRequest(http.MethodGet, target, nil))
		} else {
			srv.handleSearchDiagnostics(rr, adminStreamRequest(http.MethodGet, target, nil))
		}
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", target, rr.Code)
		}
	}
}
