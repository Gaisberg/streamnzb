package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"streamnzb/pkg/core/persistence"
)

// newLibraryTestServer stores three rows and aliases "movie:tt0:x" from a
// download-client folder on the NFS export, the way an *arr import leaves it.
func newLibraryTestServer(t *testing.T) (*Server, *persistence.LibraryStore) {
	t.Helper()
	mgr := newStatsTestStateManager(t)
	t.Cleanup(func() { _ = mgr.Close() })
	ls, es := mgr.LibraryStore(), mgr.ExportStore()
	for i := 0; i < 3; i++ {
		item := &persistence.LibraryItem{ID: fmt.Sprintf("movie:tt%d:x", i), ContentType: "movie", ContentID: fmt.Sprintf("tt%d", i), ReleaseTitle: fmt.Sprintf("Movie.%d-GRP", i), NZBData: []byte("<nzb/>"), Status: persistence.LibraryStatusGood}
		if err := ls.StoreItem(item); err != nil {
			t.Fatal(err)
		}
	}
	ls.MarkStatus("movie:tt2:x", persistence.LibraryStatusBad, "gone")
	if err := es.EnsureRoots(); err != nil {
		t.Fatal(err)
	}
	downloads, _, err := es.Child(0, persistence.ExportRootDownloads)
	if err != nil {
		t.Fatal(err)
	}
	job, err := es.Mkdir(downloads.ID, "Movie.0-GRP")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddFile(job.ID, "movie.mkv", "movie:tt0:x"); err != nil {
		t.Fatal(err)
	}
	srv := adminServer()
	srv.attemptLister = mgr
	return srv, ls
}

func TestLibraryDeleteRefusesExportedItemWithoutForce(t *testing.T) {
	srv, ls := newLibraryTestServer(t)

	rr := httptest.NewRecorder()
	srv.handleDeleteLibrary(rr, adminStreamRequest(http.MethodDelete, "/api/library/delete?id=movie:tt0:x", nil))
	if rr.Code != http.StatusConflict {
		t.Fatalf("unforced delete of an exported item: status = %d, want 409 (%s)", rr.Code, rr.Body.String())
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item == nil {
		t.Fatal("refused delete removed the row")
	}

	rr = httptest.NewRecorder()
	srv.handleDeleteLibrary(rr, adminStreamRequest(http.MethodDelete, "/api/library/delete?id=movie:tt0:x&force=true", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("forced delete: status = %d (%s)", rr.Code, rr.Body.String())
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item != nil {
		t.Fatal("forced delete left the row")
	}

	// An unexported item needs no force, and POST carries force in the body.
	rr = httptest.NewRecorder()
	srv.handleDeleteLibrary(rr, adminStreamRequest(http.MethodPost, "/api/library/delete", []byte(`{"id":"movie:tt1:x"}`)))
	if rr.Code != http.StatusOK {
		t.Fatalf("delete of an unexported item: status = %d (%s)", rr.Code, rr.Body.String())
	}
}

func TestLibraryClearModes(t *testing.T) {
	srv, ls := newLibraryTestServer(t)

	for _, target := range []string{"/api/library/clear", "/api/library/clear?mode=all"} {
		rr := httptest.NewRecorder()
		srv.handleClearLibrary(rr, adminStreamRequest(http.MethodDelete, target, nil))
		if rr.Code != http.StatusConflict {
			t.Fatalf("%s without confirm: status = %d, want 409", target, rr.Code)
		}
	}
	rr := httptest.NewRecorder()
	srv.handleClearLibrary(rr, adminStreamRequest(http.MethodDelete, "/api/library/clear?mode=bogus", nil))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown mode: status = %d, want 400", rr.Code)
	}

	rr = httptest.NewRecorder()
	srv.handleClearLibrary(rr, adminStreamRequest(http.MethodDelete, "/api/library/clear?mode=unexported", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("clear non-exported: status = %d (%s)", rr.Code, rr.Body.String())
	}
	var resp struct {
		Deleted int `json:"deleted"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Deleted != 2 {
		t.Fatalf("clear non-exported deleted %d, want 2", resp.Deleted)
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item == nil {
		t.Fatal("clear non-exported removed the exported row")
	}

	rr = httptest.NewRecorder()
	srv.handleClearLibrary(rr, adminStreamRequest(http.MethodDelete, "/api/library/clear?mode=all&confirm=true", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("confirmed clear: status = %d (%s)", rr.Code, rr.Body.String())
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item != nil {
		t.Fatal("confirmed clear left the exported row")
	}
}

func TestLibraryStatsReportStatusAndExportCounts(t *testing.T) {
	srv, _ := newLibraryTestServer(t)

	rr := httptest.NewRecorder()
	srv.handleLibraryStats(rr, adminStreamRequest(http.MethodGet, "/api/library/stats", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rr.Code, rr.Body.String())
	}
	var stats map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]float64{"total_items": 3, "good_items": 2, "pending_items": 0, "bad_items": 1, "exported_items": 1} {
		if got, ok := stats[key].(float64); !ok || got != want {
			t.Errorf("%s = %v, want %v", key, stats[key], want)
		}
	}
}

func TestLibraryListEchoesClampedPageAndExportFlag(t *testing.T) {
	srv, _ := newLibraryTestServer(t)

	rr := httptest.NewRecorder()
	srv.handleGetLibrary(rr, adminStreamRequest(http.MethodGet, "/api/library?offset=-4&limit=999", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rr.Code, rr.Body.String())
	}
	var resp LibraryListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Offset != 0 || resp.Limit != persistence.LibraryPageMax {
		t.Fatalf("page = offset %d limit %d, want 0 and %d", resp.Offset, resp.Limit, persistence.LibraryPageMax)
	}
	if len(resp.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(resp.Items))
	}
	for _, item := range resp.Items {
		if want := item.ID == "movie:tt0:x"; item.Exported != want {
			t.Errorf("%s exported = %v, want %v", item.ID, item.Exported, want)
		}
	}
}
