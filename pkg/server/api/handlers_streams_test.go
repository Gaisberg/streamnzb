package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/persistence"
)

func newStreamsTestServer(t *testing.T) *Server {
	t.Helper()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	cfg := &config.Config{
		AdminUsername: "admin",
		AdminToken:    "admin-token",
		Streams: map[string]*config.StreamEntry{
			"stream1": {
				Username:            "stream1",
				Token:               "token-1",
				IndexerMode:         "combine",
				UseAvailNZB:         boolPtr(true),
				EnableFailover:      boolPtr(true),
				AutoAddProviders:    boolPtr(false),
				AutoAddIndexers:     boolPtr(false),
				ProviderSelections:  []string{"ProviderA"},
				IndexerSelections:   []string{"IndexerA"},
				IndexerOverrides:    map[string]config.IndexerSearchConfig{},
				MovieSearchQueries:  []string{"MovieQueryA"},
				SeriesSearchQueries: []string{"SeriesQueryA"},
			},
		},
		LoadedPath: cfgPath,
		// Streams may only bind plans and profiles that exist; these are the
		// names the tests below bind.
		MovieSearchQueries:  []config.SearchQueryConfig{{Name: "MovieQueryA"}},
		SeriesSearchQueries: []config.SearchQueryConfig{{Name: "SeriesQueryA"}},
		FilterProfiles:      []config.FilterProfileConfig{{Name: "4K HDR Profile"}, {Name: "Movies Only"}},
		MetadataProfiles:    []config.MetadataProfileConfig{{Name: "Kids"}},
	}

	streamManager, err := auth.NewStreamManagerFromConfig(cfg, func() error { return nil })
	if err != nil {
		t.Fatalf("NewStreamManagerFromConfig failed: %v", err)
	}
	// The stream manager is a process-wide singleton: a second test would get
	// the first test's instance still bound to a torn-down temp config. Rebind
	// it to this test's config explicitly.
	streamManager.SetConfig(cfg, func() error { return nil })

	return &Server{
		config:        cfg,
		streamManager: streamManager,
	}
}

func adminStreamRequest(method, target string, body []byte) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	ctx := auth.ContextWithStream(req.Context(), &auth.Stream{Username: "admin", Token: "admin-token"})
	return req.WithContext(ctx)
}

// TestHandleStreamConfigsMetadataProfileNameRoundTrip verifies the
// metadata-profile binding persists through PUT /api/streams/configs into the
// stream manager, the config's stream entries (what the Metadata page's
// "In use" hints read), and the GET responses.
func TestHandleStreamConfigsMetadataProfileNameRoundTrip(t *testing.T) {
	srv := newStreamsTestServer(t)

	payload := map[string]map[string]interface{}{
		"stream1": {
			"filter_sorting_mode":   "none",
			"indexer_mode":          "combine",
			"provider_selections":   []string{"ProviderA"},
			"indexer_selections":    []string{"IndexerA"},
			"movie_search_queries":  []string{"MovieQueryA"},
			"series_search_queries": []string{"SeriesQueryA"},
			"metadata_profile_name": "Kids",
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	req := adminStreamRequest(http.MethodPut, "/api/streams/configs", body)
	rr := httptest.NewRecorder()
	srv.handlePutStreamConfigs(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body: %s", rr.Code, rr.Body.String())
	}

	stream, err := srv.streamManager.GetStream("stream1", "admin")
	if err != nil {
		t.Fatalf("GetStream failed: %v", err)
	}
	if stream.MetadataProfileName != "Kids" {
		t.Fatalf("stream manager binding = %q, want Kids", stream.MetadataProfileName)
	}
	// The binding must land in the config's stream entries too — the frontend
	// usage hints and the stremio resolver both read from the config.
	if got := srv.config.Streams["stream1"].MetadataProfileName; got != "Kids" {
		t.Fatalf("config entry binding = %q, want Kids", got)
	}

	listReq := adminStreamRequest(http.MethodGet, "/api/streams", nil)
	listRR := httptest.NewRecorder()
	srv.handleStreamsList(listRR, listReq)
	var list []map[string]interface{}
	if err := json.Unmarshal(listRR.Body.Bytes(), &list); err != nil {
		t.Fatalf("list json.Unmarshal failed: %v", err)
	}
	if got := list[0]["metadata_profile_name"]; got != "Kids" {
		t.Fatalf("list response binding = %v, want Kids", got)
	}
}

// TestHandleStreamConfigsFilterProfileNameRoundTrip verifies that filter_profile_name
// sent in a PUT /api/streams/configs payload is persisted and then surfaced in both
// the stream list (GET /api/streams) and single-stream (GET /api/streams/{username})
// responses so the frontend can restore the selected profile on reload.
func TestHandleStreamConfigsFilterProfileNameRoundTrip(t *testing.T) {
	srv := newStreamsTestServer(t)

	// 1. PUT a stream config that includes filter_profile_name.
	payload := map[string]map[string]interface{}{
		"stream1": {
			"filter_sorting_mode":    "none",
			"indexer_mode":           "combine",
			"use_availnzb":           true,
			"enable_failover":        true,
			"results_mode":           "combined_stream",
			"auto_add_providers":     false,
			"auto_add_indexers":      false,
			"provider_selections":    []string{"ProviderA"},
			"indexer_selections":     []string{"IndexerA"},
			"indexer_overrides":      map[string]config.IndexerSearchConfig{},
			"movie_search_queries":   []string{"MovieQueryA"},
			"series_search_queries":  []string{"SeriesQueryA"},
			"filter_profile_name":    "4K HDR Profile",
			"filter_profile_by_type": map[string]string{"movie": "Movies Only"},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	req := adminStreamRequest(http.MethodPut, "/api/streams/configs", body)
	rr := httptest.NewRecorder()
	srv.handlePutStreamConfigs(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want %d, body: %s", rr.Code, http.StatusOK, rr.Body.String())
	}

	// Verify the value reached the in-memory stream manager.
	stream, err := srv.streamManager.GetStream("stream1", "admin")
	if err != nil {
		t.Fatalf("GetStream failed: %v", err)
	}
	if stream.FilterProfileByType["movie"] != "Movies Only" {
		t.Fatalf("expected persisted movie binding, got %v", stream.FilterProfileByType)
	}
	if stream.FilterProfileName != "4K HDR Profile" {
		t.Fatalf("expected persisted FilterProfileName %q, got %q", "4K HDR Profile", stream.FilterProfileName)
	}

	// 2. GET /api/streams should include filter_profile_name so the frontend can reload it.
	listReq := adminStreamRequest(http.MethodGet, "/api/streams", nil)
	listRR := httptest.NewRecorder()
	srv.handleStreamsList(listRR, listReq)

	if listRR.Code != http.StatusOK {
		t.Fatalf("list status = %d, want %d", listRR.Code, http.StatusOK)
	}
	var list []map[string]interface{}
	if err := json.Unmarshal(listRR.Body.Bytes(), &list); err != nil {
		t.Fatalf("list json.Unmarshal failed: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 stream in list, got %d", len(list))
	}
	if got := list[0]["filter_profile_name"]; got != "4K HDR Profile" {
		t.Fatalf("expected filter_profile_name in list response, got %v", got)
	}
	if got := list[0]["filter_profile_by_type"]; got == nil {
		t.Fatalf("expected filter_profile_by_type in list response, got %v", got)
	}

	// 3. GET /api/streams/{username} should also include filter_profile_name.
	singleReq := adminStreamRequest(http.MethodGet, "/api/streams/stream1", nil)
	singleRR := httptest.NewRecorder()
	srv.handleStreamByUsername(singleRR, singleReq)

	if singleRR.Code != http.StatusOK {
		t.Fatalf("single status = %d, want %d", singleRR.Code, http.StatusOK)
	}
	var single map[string]interface{}
	if err := json.Unmarshal(singleRR.Body.Bytes(), &single); err != nil {
		t.Fatalf("single json.Unmarshal failed: %v", err)
	}
	if got := single["filter_profile_name"]; got != "4K HDR Profile" {
		t.Fatalf("expected filter_profile_name in single stream response, got %v", got)
	}
	byType, _ := single["filter_profile_by_type"].(map[string]interface{})
	if byType["movie"] != "Movies Only" {
		t.Fatalf("expected the movie binding in single stream response, got %v", single["filter_profile_by_type"])
	}
}

// TestHandleStreamConfigsUnairedSearchGateRoundTrip covers the whole path the
// stream editor's "Skip unaired episodes" switch takes: the PUT decode struct,
// the config entry the addon reads, and the list response the editor restores
// from. Each of those names its fields explicitly, so a new one that reaches
// only some of them is dropped in silence rather than failing.
func TestHandleStreamConfigsUnairedSearchGateRoundTrip(t *testing.T) {
	srv := newStreamsTestServer(t)

	payload := map[string]map[string]interface{}{
		"stream1": {
			"filter_sorting_mode": "none",
			"indexer_mode":        "combine",
			"provider_selections": []string{"ProviderA"},
			"indexer_selections":  []string{"IndexerA"},
			"unaired_search_gate": false,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	req := adminStreamRequest(http.MethodPut, "/api/streams/configs", body)
	rr := httptest.NewRecorder()
	srv.handlePutStreamConfigs(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body: %s", rr.Code, rr.Body.String())
	}

	stream, err := srv.streamManager.GetStream("stream1", "admin")
	if err != nil {
		t.Fatalf("GetStream failed: %v", err)
	}
	if stream.EffectiveUnairedSearchGate() {
		t.Fatal("stream manager kept the gate on after opting out")
	}
	if entry := srv.config.Streams["stream1"]; entry.UnairedSearchGate == nil || *entry.UnairedSearchGate {
		t.Fatalf("config entry gate = %v, want an explicit false", entry.UnairedSearchGate)
	}

	listReq := adminStreamRequest(http.MethodGet, "/api/streams", nil)
	listRR := httptest.NewRecorder()
	srv.handleStreamsList(listRR, listReq)
	var list []map[string]interface{}
	if err := json.Unmarshal(listRR.Body.Bytes(), &list); err != nil {
		t.Fatalf("list json.Unmarshal failed: %v", err)
	}
	if got := list[0]["unaired_search_gate"]; got != false {
		t.Fatalf("list response gate = %v, want false", got)
	}
}

// The scrobble switches are per stream, so they have to survive the same round
// trip as the profile bindings: into the stream manager, into the config entry
// the stremio server reads when deciding whether to report a play, and back out
// through GET so the editor does not reseed them away.
func TestHandleStreamConfigsScrobbleRoundTrip(t *testing.T) {
	srv := newStreamsTestServer(t)

	payload := map[string]map[string]interface{}{
		"stream1": {
			"filter_sorting_mode":   "none",
			"indexer_mode":          "combine",
			"provider_selections":   []string{"ProviderA"},
			"indexer_selections":    []string{"IndexerA"},
			"movie_search_queries":  []string{"MovieQueryA"},
			"series_search_queries": []string{"SeriesQueryA"},
			"simkl_scrobble":        true,
			"mdblist_scrobble":      true,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	req := adminStreamRequest(http.MethodPut, "/api/streams/configs", body)
	rr := httptest.NewRecorder()
	srv.handlePutStreamConfigs(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body: %s", rr.Code, rr.Body.String())
	}

	stream, err := srv.streamManager.GetStream("stream1", "admin")
	if err != nil {
		t.Fatalf("GetStream failed: %v", err)
	}
	if !stream.SimklScrobble || !stream.MDBListScrobble {
		t.Fatalf("stream manager = simkl:%v mdblist:%v, want both on", stream.SimklScrobble, stream.MDBListScrobble)
	}
	entry := srv.config.Streams["stream1"]
	if !entry.SimklScrobble || !entry.MDBListScrobble {
		t.Fatalf("config entry = simkl:%v mdblist:%v, want both on", entry.SimklScrobble, entry.MDBListScrobble)
	}

	listReq := adminStreamRequest(http.MethodGet, "/api/streams", nil)
	listRR := httptest.NewRecorder()
	srv.handleStreamsList(listRR, listReq)
	var list []map[string]interface{}
	if err := json.Unmarshal(listRR.Body.Bytes(), &list); err != nil {
		t.Fatalf("list json.Unmarshal failed: %v", err)
	}
	if list[0]["simkl_scrobble"] != true || list[0]["mdblist_scrobble"] != true {
		t.Fatalf("list response = %v, want both on", list[0])
	}

	// Turning one off has to land too: an omitted false would leave the switch
	// stuck on for good.
	payload["stream1"]["simkl_scrobble"] = false
	body, _ = json.Marshal(payload)
	rr = httptest.NewRecorder()
	srv.handlePutStreamConfigs(rr, adminStreamRequest(http.MethodPut, "/api/streams/configs", body))
	if rr.Code != http.StatusOK {
		t.Fatalf("second PUT status = %d, body: %s", rr.Code, rr.Body.String())
	}
	if srv.config.Streams["stream1"].SimklScrobble {
		t.Fatal("turning Simkl scrobbling off did not persist")
	}
	if !srv.config.Streams["stream1"].MDBListScrobble {
		t.Fatal("turning Simkl off also turned MDBList off")
	}
}

// newStreamsTestServerWithPlaystate adds a database to the streams server, so
// deleting a stream has Jellyfin play state to purge.
func newStreamsTestServerWithPlaystate(t *testing.T) (*Server, *persistence.JellyfinPlaystateStore) {
	t.Helper()
	srv := newStreamsTestServer(t)
	mgr := newStatsTestStateManager(t)
	// The manager is a process-wide singleton; closing it lets the next test
	// open its own instead of inheriting these rows.
	t.Cleanup(func() { _ = mgr.Close() })
	srv.attemptLister = mgr
	return srv, mgr.JellyfinPlaystateStore()
}

// seedLegacyStream adds a stream straight to the config, the way an older
// release could have stored it: the API now refuses a name that is a padded
// or case-only twin of an existing one, but a config written before that
// still loads, and deleting from it must stay safe.
func seedLegacyStream(srv *Server, name string) {
	srv.config.Streams[name] = &config.StreamEntry{Username: name, Token: "token-legacy"}
	srv.streamManager.SetConfig(srv.config, func() error { return nil })
}

func deleteStream(srv *Server, username string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	srv.handleStreamByUsername(rr, adminStreamRequest(http.MethodDelete, "/api/streams/"+username, nil))
	return rr
}

// TestDeleteStreamPurgesJellyfinPlaystate covers the stream's progress going
// with it, so a stream later created under the same name starts clean, while
// no other name's rows are touched by a delete that succeeds or one that fails.
func TestDeleteStreamPurgesJellyfinPlaystate(t *testing.T) {
	srv, store := newStreamsTestServerWithPlaystate(t)
	for _, row := range []persistence.JellyfinPlaystate{
		{StreamName: "stream1", ItemID: "a", ContentType: "movie", ContentID: "tta", PositionTicks: 5},
		{StreamName: "stream1", ItemID: "b", ContentType: "movie", ContentID: "ttb", Played: true},
		{StreamName: "other", ItemID: "a", ContentType: "movie", ContentID: "tta", PositionTicks: 9},
		{StreamName: "ghost", ItemID: "a", ContentType: "movie", ContentID: "tta", PositionTicks: 3},
	} {
		if err := store.Upsert(row); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}

	// A stream that does not exist fails to delete and purges nothing.
	if rr := deleteStream(srv, "ghost"); rr.Code != http.StatusBadRequest {
		t.Fatalf("delete missing stream: status %d, want 400", rr.Code)
	}
	if _, ok := store.Get("ghost", "a"); !ok {
		t.Fatal("failed delete purged the name's play state")
	}

	if rr := deleteStream(srv, "stream1"); rr.Code != http.StatusOK {
		t.Fatalf("delete: status %d, body: %s", rr.Code, rr.Body.String())
	}
	if rows := store.ListForStream("stream1"); len(rows) != 0 {
		t.Fatalf("deleted stream kept play state: %+v", rows)
	}
	if st, ok := store.Get("other", "a"); !ok || st.PositionTicks != 9 {
		t.Fatalf("another stream's play state changed: %+v (ok=%v)", st, ok)
	}

	// Deleting it again fails the same way as any missing stream.
	if rr := deleteStream(srv, "stream1"); rr.Code != http.StatusBadRequest {
		t.Fatalf("repeat delete: status %d, want 400", rr.Code)
	}
	if _, ok := store.Get("other", "a"); !ok {
		t.Fatal("repeat delete touched another stream's play state")
	}

	body, _ := json.Marshal(map[string]string{"username": "stream1"})
	rr := httptest.NewRecorder()
	srv.handleStreamsCreate(rr, adminStreamRequest(http.MethodPost, "/api/streams", body))
	if rr.Code != http.StatusOK {
		t.Fatalf("recreate: status %d, body: %s", rr.Code, rr.Body.String())
	}
	if rows := store.ListForStream("stream1"); len(rows) != 0 {
		t.Fatalf("recreated stream inherited play state: %+v", rows)
	}
}

// TestDeleteStreamKeepsPlaystateSharedByTrimmedName covers two streams whose
// names differ only by surrounding space — the API no longer creates such a
// pair, but an older config can hold one — and play state
// is stored under the trimmed name, so the rows are theirs jointly. Deleting
// one must not wipe the other's progress; deleting the last of them purges.
func TestDeleteStreamKeepsPlaystateSharedByTrimmedName(t *testing.T) {
	srv, store := newStreamsTestServerWithPlaystate(t)
	seedLegacyStream(srv, "stream1 ")
	if err := store.Upsert(persistence.JellyfinPlaystate{StreamName: "stream1", ItemID: "a", ContentType: "movie", ContentID: "tta", PositionTicks: 5}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	if rr := deleteStream(srv, "stream1%20"); rr.Code != http.StatusOK {
		t.Fatalf("delete padded name: status %d, body: %s", rr.Code, rr.Body.String())
	}
	if _, err := srv.streamManager.GetStream("stream1 ", "admin"); err == nil {
		t.Fatal("padded stream survived the delete")
	}
	if _, ok := store.Get("stream1", "a"); !ok {
		t.Fatal("deleting the padded name wiped the remaining stream's play state")
	}

	if rr := deleteStream(srv, "stream1"); rr.Code != http.StatusOK {
		t.Fatalf("delete: status %d, body: %s", rr.Code, rr.Body.String())
	}
	if rows := store.ListForStream("stream1"); len(rows) != 0 {
		t.Fatalf("last stream of the name kept play state: %+v", rows)
	}
}

// TestDeleteStreamSurvivesPlaystatePurgeFailure covers the purge failing after
// the stream is gone: the delete still reports success, as rename does, since
// the stream cannot be deleted a second time to retry.
func TestDeleteStreamSurvivesPlaystatePurgeFailure(t *testing.T) {
	srv, _ := newStreamsTestServerWithPlaystate(t)
	if err := srv.attemptLister.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := srv.attemptLister.JellyfinPlaystateStore().DeleteForStream("stream1"); err == nil {
		t.Fatal("purge on a closed database succeeded; the failure path is not exercised")
	}

	if rr := deleteStream(srv, "stream1"); rr.Code != http.StatusOK {
		t.Fatalf("delete: status %d, body: %s", rr.Code, rr.Body.String())
	}
	if _, err := srv.streamManager.GetStream("stream1", "admin"); err == nil {
		t.Fatal("stream survived the delete")
	}
}

// TestDeleteStreamPurgesFavorites covers favourite-only play-state rows —
// never played, so written by SetFavorite alone — going with the stream, so
// a stream recreated under the name starts without them; another stream's
// favourites, including one sharing the trimmed name, stay put.
func TestDeleteStreamPurgesFavorites(t *testing.T) {
	srv, store := newStreamsTestServerWithPlaystate(t)
	for _, name := range []string{"stream1", "other"} {
		if err := store.SetFavorite(name, "fav", "movie", "ttfav", true); err != nil {
			t.Fatalf("favourite %s: %v", name, err)
		}
	}
	seedLegacyStream(srv, "stream1 ")

	// The padded stream shares stream1's rows; deleting it keeps them.
	if rr := deleteStream(srv, "stream1%20"); rr.Code != http.StatusOK {
		t.Fatalf("delete padded name: status %d", rr.Code)
	}
	if favs := store.ListFavorites("stream1"); len(favs) != 1 {
		t.Fatalf("deleting the padded name took stream1's favourites: %+v", favs)
	}

	if rr := deleteStream(srv, "stream1"); rr.Code != http.StatusOK {
		t.Fatalf("delete: status %d", rr.Code)
	}
	if rows := store.ListForStream("stream1"); len(rows) != 0 {
		t.Fatalf("deleted stream kept favourite-only rows: %+v", rows)
	}
	if favs := store.ListFavorites("other"); len(favs) != 1 {
		t.Fatalf("another stream's favourites changed: %+v", favs)
	}

	body, _ := json.Marshal(map[string]string{"username": "stream1"})
	rr := httptest.NewRecorder()
	srv.handleStreamsCreate(rr, adminStreamRequest(http.MethodPost, "/api/streams", body))
	if rr.Code != http.StatusOK {
		t.Fatalf("recreate: status %d, body: %s", rr.Code, rr.Body.String())
	}
	if favs := store.ListFavorites("stream1"); len(favs) != 0 {
		t.Fatalf("recreated stream inherited favourites: %+v", favs)
	}
}

// A stream may only bind plans and profiles that exist. Storing a missing name
// used to succeed and then refuse every later profile save; it is refused here,
// keyed by stream and field so the editor can mark the tab, with the reason as
// the message rather than "some stream configs failed".
func TestHandleStreamConfigsRefusesMissingReferences(t *testing.T) {
	srv := newStreamsTestServer(t)
	body, _ := json.Marshal(map[string]map[string]interface{}{
		"stream1": {"movie_search_queries": []string{"Gone"}, "format_profile_name": "Nope"},
	})
	rr := httptest.NewRecorder()
	srv.handlePutStreamConfigs(rr, adminStreamRequest(http.MethodPut, "/api/streams/configs", body))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("content type %q, want JSON", ct)
	}
	var resp struct {
		Message string            `json:"message"`
		Errors  map[string]string `json:"errors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Errors["streams.stream1.movie_search_queries"] == "" || resp.Errors["streams.stream1.format_profile_name"] == "" {
		t.Fatalf("errors not keyed by stream and field: %v", resp.Errors)
	}
	if !strings.Contains(resp.Message, "does not exist") {
		t.Fatalf("message should be a reason, got %q", resp.Message)
	}
}
