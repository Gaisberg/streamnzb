package persistence

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func newTestLibraryStore(t *testing.T) *LibraryStore {
	t.Helper()
	ls := openTestManager(t).LibraryStore()
	if ls == nil {
		t.Fatal("nil library store")
	}
	return ls
}

func TestLibraryMultiIDLookupAndCapColumns(t *testing.T) {
	ls := newTestLibraryStore(t)

	// Stored with imdb as canonical content_id, but also carrying tmdb + tvdb,
	// plus indexed capability columns.
	item := &LibraryItem{
		ContentType:  "movie",
		ContentID:    "tt0111161", // canonical (imdb)
		ImdbID:       "tt0111161",
		TmdbID:       "278",
		TvdbID:       "111",
		ReleaseTitle: "The Movie 2160p HEVC DV",
		DetailsURL:   "https://x/nzb/1",
		NZBData:      []byte("<nzb/>"),
		VideoCodec:   "hevc",
		Height:       2160,
		BitDepth:     10,
		HDR:          "HDR10",
		DolbyVision:  true,
		AudioCodec:   "eac3",
	}
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("store: %v", err)
	}

	// Reachable by tmdb even though it was keyed by imdb.
	byTmdb, err := ls.GetCandidatesByIDs("movie", "", "278", "", "", 0, 0, "")
	if err != nil || len(byTmdb) != 1 {
		t.Fatalf("lookup by tmdb: err=%v n=%d", err, len(byTmdb))
	}
	got := byTmdb[0]
	if got.VideoCodec != "hevc" || got.Height != 2160 || got.BitDepth != 10 || got.HDR != "HDR10" || !got.DolbyVision || got.AudioCodec != "eac3" {
		t.Fatalf("capability columns not round-tripped: %+v", got)
	}
	if got.TmdbID != "278" || got.TvdbID != "111" || got.ImdbID != "tt0111161" {
		t.Fatalf("id columns not round-tripped: %+v", got)
	}

	// Reachable by imdb and by tvdb too; not by an unrelated id.
	if r, _ := ls.GetCandidatesByIDs("movie", "tt0111161", "", "", "", 0, 0, ""); len(r) != 1 {
		t.Fatalf("lookup by imdb should hit, got %d", len(r))
	}
	if r, _ := ls.GetCandidatesByIDs("movie", "", "", "111", "", 0, 0, ""); len(r) != 1 {
		t.Fatalf("lookup by tvdb should hit, got %d", len(r))
	}
	if r, _ := ls.GetCandidatesByIDs("movie", "tt9999999", "", "", "", 0, 0, ""); len(r) != 0 {
		t.Fatalf("unrelated id must not hit, got %d", len(r))
	}
	// Empty query (no ids) returns nothing rather than everything.
	if r, _ := ls.GetCandidatesByIDs("movie", "", "", "", "", 0, 0, ""); len(r) != 0 {
		t.Fatalf("empty id query must return nothing, got %d", len(r))
	}
}

func TestLibraryEnforceQuotaSizeEvictsOldestNonPinned(t *testing.T) {
	ls := newTestLibraryStore(t)

	mkItem := func(id string, nzb []byte, pinned bool) *LibraryItem {
		return &LibraryItem{
			ContentType: "movie", ContentID: id, ReleaseTitle: id,
			DetailsURL: "https://x/" + id, NZBData: nzb, Pinned: pinned,
		}
	}
	// ~2MB of high-entropy (incompressible) bytes so length(nzb_data) after gzip
	// stays large enough to exceed the size budget below.
	big := make([]byte, 2*1024*1024)
	seed := uint32(12345)
	for i := range big {
		seed = seed*1664525 + 1013904223
		big[i] = byte(seed >> 24)
	}
	// Store three heavy items + one pinned heavy item.
	for _, id := range []string{"a", "b", "c"} {
		if err := ls.StoreItem(mkItem(id, big, false)); err != nil {
			t.Fatalf("store %s: %v", id, err)
		}
		// Space out last_accessed so eviction order is deterministic (a oldest).
		ls.db.Exec(`UPDATE library_nzbs SET last_accessed_at = ? WHERE id = ?`, map[string]int64{"a": 100, "b": 200, "c": 300}[id], "movie:"+id+":"+id)
	}
	if err := ls.StoreItem(mkItem("pinned", big, true)); err != nil {
		t.Fatalf("store pinned: %v", err)
	}

	// Enforce a tiny size budget; only non-pinned items may be evicted, oldest first.
	if err := ls.EnforceQuota(0, 1); err != nil { // 1MB budget
		t.Fatalf("enforce quota: %v", err)
	}

	stats, _ := ls.GetStats()
	// Pinned item is never evicted, so total may still exceed the 1MB budget.
	if stats.PinnedItems != 1 {
		t.Fatalf("pinned item must survive, got pinned=%d", stats.PinnedItems)
	}
	// The oldest non-pinned ("a") must be gone; and no orphaned blueprint rows.
	if r, _ := ls.GetCandidatesByIDs("movie", "a", "", "", "", 0, 0, ""); len(r) != 0 {
		t.Errorf("oldest non-pinned item 'a' should have been evicted")
	}
	var orphans int
	ls.db.QueryRow(`SELECT COUNT(*) FROM library_blueprints b LEFT JOIN library_nzbs n ON b.nzb_id = n.id WHERE n.id IS NULL`).Scan(&orphans)
	if orphans != 0 {
		t.Errorf("expected no orphaned blueprint rows, got %d", orphans)
	}
}

func TestLibraryStaleItemsAndMarkVerified(t *testing.T) {
	ls := newTestLibraryStore(t)

	if err := ls.StoreItem(&LibraryItem{ContentType: "movie", ContentID: "tt1", ReleaseTitle: "one", NZBData: []byte("x")}); err != nil {
		t.Fatalf("store: %v", err)
	}
	// Freshly stored => last_verified_at = now, so it is NOT stale against an old cutoff.
	old := time.Unix(1000, 0)
	if items, _ := ls.StaleItems(old, 10); len(items) != 0 {
		t.Fatalf("freshly stored item must not be stale, got %d", len(items))
	}
	// Against a future cutoff it IS stale.
	future := time.Now().Add(1 * time.Hour)
	items, err := ls.StaleItems(future, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("expected 1 stale item, err=%v n=%d", err, len(items))
	}
	// MarkVerified with a future time removes it from a now-based stale query.
	ls.MarkVerified(items[0].ID, future)
	if again, _ := ls.StaleItems(time.Now(), 10); len(again) != 0 {
		t.Fatalf("verified item must not be stale, got %d", len(again))
	}
	// Pinned items are never returned as stale.
	if err := ls.StoreItem(&LibraryItem{ContentType: "movie", ContentID: "tt2", ReleaseTitle: "two", NZBData: []byte("y"), Pinned: true}); err != nil {
		t.Fatalf("store pinned: %v", err)
	}
	ls.db.Exec(`UPDATE library_nzbs SET last_verified_at = 0`) // force stale
	for _, it := range mustStale(t, ls, future) {
		if it.ReleaseTitle == "two" {
			t.Fatal("pinned item must never be swept as stale")
		}
	}
}

func mustStale(t *testing.T, ls *LibraryStore, before time.Time) []*LibraryItem {
	t.Helper()
	items, err := ls.StaleItems(before, 100)
	if err != nil {
		t.Fatalf("stale items: %v", err)
	}
	return items
}

// TestGetFilteredItemsReportsNZBSizeWithoutBlob guards the Library UI's Play
// button: listings intentionally skip loading nzb_data, so "has NZB" must come
// from length(nzb_data) — a regression here disables every Play button.
func TestGetFilteredItemsReportsNZBSizeWithoutBlob(t *testing.T) {
	ls := newTestLibraryStore(t)

	if err := ls.StoreItem(&LibraryItem{
		ContentType: "movie", ContentID: "tt7", ReleaseTitle: "listing-test",
		NZBData: []byte("<nzb>payload</nzb>"),
	}); err != nil {
		t.Fatalf("store: %v", err)
	}

	items, _, err := ls.GetFilteredItems("", "all", false, "all", 0, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("list: err=%v n=%d", err, len(items))
	}
	if len(items[0].NZBData) != 0 {
		t.Fatal("listing must not load the NZB blob")
	}
	if items[0].NZBSizeBytes <= 0 {
		t.Fatal("listing must report a positive NZBSizeBytes for items with a stored NZB")
	}
}

func TestLibraryStatusLifecycle(t *testing.T) {
	ls := newTestLibraryStore(t)

	item := &LibraryItem{
		ContentType: "movie", ContentID: "tt42", ReleaseTitle: "Movie.2024",
		DetailsURL: "https://x/nzb/status", NZBData: []byte("<nzb/>"),
	}
	// Early save defaults to pending.
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("store: %v", err)
	}
	got, _ := ls.GetCandidates("movie", "tt42", 0, 0, "")
	if len(got) != 1 || got[0].Status != LibraryStatusPending {
		t.Fatalf("expected pending candidate, got %+v", got)
	}

	// Promote to good via re-save; a later pending re-save must not downgrade.
	item.Status = LibraryStatusGood
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("re-store good: %v", err)
	}
	item.Status = "" // pending default
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("re-store pending: %v", err)
	}
	got, _ = ls.GetCandidates("movie", "tt42", 0, 0, "")
	if len(got) != 1 || got[0].Status != LibraryStatusGood {
		t.Fatalf("pending re-save must not downgrade good, got %+v", got[0].Status)
	}

	// Mark bad: excluded from candidates and from the freshness sweep, but still
	// visible via the filtered listing (Library UI).
	ls.MarkStatusByDetailsURL("https://x/nzb/status", LibraryStatusBad, "segment unavailable: 430")
	if got, _ := ls.GetCandidates("movie", "tt42", 0, 0, ""); len(got) != 0 {
		t.Fatal("bad release must not be offered as a playback candidate")
	}
	if stale, _ := ls.StaleItems(time.Now().Add(time.Hour), 10); len(stale) != 0 {
		t.Fatal("bad release must not be re-verified by the freshness sweep")
	}
	badItems, total, err := ls.GetFilteredItems("", "all", false, LibraryStatusBad, 0, 10)
	if err != nil || total != 1 || len(badItems) != 1 {
		t.Fatalf("bad filter should list the item: err=%v total=%d n=%d", err, total, len(badItems))
	}
	if badItems[0].StatusReason == "" {
		t.Fatal("expected status reason to be stored")
	}

	// Stats expose the per-status counts.
	stats, _ := ls.GetStats()
	if stats.BadItems != 1 {
		t.Fatalf("expected 1 bad item in stats, got %d", stats.BadItems)
	}

	// A later good verdict (sustained play) overrides bad.
	item.Status = LibraryStatusGood
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("re-store good after bad: %v", err)
	}
	if got, _ := ls.GetCandidates("movie", "tt42", 0, 0, ""); len(got) != 1 || got[0].Status != LibraryStatusGood {
		t.Fatal("good verdict must override bad and restore candidacy")
	}
}

func TestLibraryStoreRoundTripMediaCaps(t *testing.T) {
	ls := newTestLibraryStore(t)

	item := &LibraryItem{
		ContentType:   "series",
		ContentID:     "tt11198330",
		Season:        1,
		Episode:       3,
		ReleaseTitle:  "House of the Dragon S01E03 2160p",
		DetailsURL:    "https://indexer.example/nzb/abc",
		IndexerName:   "example",
		SizeBytes:     8_784_483_225,
		NZBData:       []byte("<nzb>payload</nzb>"),
		BlueprintJSON: `{"files":1}`,
		MediaFileName: "hotd.mkv",
		MediaFileSize: 8_700_000_000,
		MediaCapsJSON: `{"VideoCodec":"hevc","Profile":"Main 10","Height":2160,"BitDepth":10,"HDR":"HDR10"}`,
	}
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("store item: %v", err)
	}

	got, err := ls.GetCandidates("series", "tt11198330", 1, 3, "")
	if err != nil {
		t.Fatalf("get candidates: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(got))
	}
	if got[0].MediaCapsJSON != item.MediaCapsJSON {
		t.Fatalf("media caps not round-tripped:\n got %q\nwant %q", got[0].MediaCapsJSON, item.MediaCapsJSON)
	}
	if string(got[0].NZBData) != string(item.NZBData) {
		t.Fatalf("nzb data not round-tripped: got %q", string(got[0].NZBData))
	}

	// Upsert with empty caps must preserve the previously stored caps.
	item2 := *item
	item2.MediaCapsJSON = ""
	item2.MediaFileSize = 8_700_000_001
	if err := ls.StoreItem(&item2); err != nil {
		t.Fatalf("re-store item: %v", err)
	}
	got2, err := ls.GetCandidates("series", "tt11198330", 1, 3, "")
	if err != nil || len(got2) != 1 {
		t.Fatalf("get candidates after upsert: %v n=%d", err, len(got2))
	}
	if got2[0].MediaCapsJSON != item.MediaCapsJSON {
		t.Fatalf("empty-caps upsert clobbered stored caps: got %q", got2[0].MediaCapsJSON)
	}
}

func TestLibraryDeleteAllRemovesPinnedAndBlueprints(t *testing.T) {
	ls := newTestLibraryStore(t)

	items := []*LibraryItem{
		{ContentType: "movie", ContentID: "tt1", ReleaseTitle: "one", NZBData: []byte("<nzb/>"), MediaFileName: "one.mkv"},
		{ContentType: "movie", ContentID: "tt2", ReleaseTitle: "two", NZBData: []byte("<nzb/>"), Pinned: true, MediaFileName: "two.mkv"},
	}
	for _, item := range items {
		if err := ls.StoreItem(item); err != nil {
			t.Fatalf("store %s: %v", item.ContentID, err)
		}
	}

	deleted, err := ls.DeleteAll(true)
	if err != nil {
		t.Fatalf("delete all: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 rows deleted, got %d", deleted)
	}

	// Pinned rows go too, and their blueprints leave nothing behind.
	stats, _ := ls.GetStats()
	if stats.TotalItems != 0 || stats.PinnedItems != 0 {
		t.Fatalf("library not empty: %+v", stats)
	}
	var blueprints int
	ls.db.QueryRow(`SELECT COUNT(*) FROM library_blueprints`).Scan(&blueprints)
	if blueprints != 0 {
		t.Fatalf("expected no blueprint rows, got %d", blueprints)
	}

	// Clearing an already empty library is a no-op, not an error.
	if deleted, err := ls.DeleteAll(true); err != nil || deleted != 0 {
		t.Fatalf("second delete all: deleted=%d err=%v", deleted, err)
	}
}

// A library item usually wins the variant merge, so a replay reports from it.
// The poster and usenet date have to round-trip, and a later save from a
// source that reports neither must not erase a pair an earlier save captured.
func TestLibraryStorePosterAndUsenetDateRoundTrip(t *testing.T) {
	ls := newTestLibraryStore(t)

	const poster = "cKTDtXjrI0VL@m3ZiWGct.3lP"
	const usenetDate = "Fri, 04 Sep 2026 03:25:17 +0100"

	base := func() *LibraryItem {
		return &LibraryItem{
			ContentType:  "movie",
			ContentID:    "tt28014327",
			ImdbID:       "tt28014327",
			ReleaseTitle: "Mayday.2026.2160p.ATVP.WEB-DL-FLUX",
			DetailsURL:   "https://drunkenslug.com/details/a",
			NZBData:      []byte("<nzb/>"),
		}
	}

	item := base()
	item.Poster = poster
	item.UsenetDate = usenetDate
	if err := ls.StoreItem(item); err != nil {
		t.Fatalf("store: %v", err)
	}

	got, err := ls.GetCandidatesByIDs("movie", "tt28014327", "", "", "", 0, 0, "")
	if err != nil || len(got) != 1 {
		t.Fatalf("lookup: err=%v n=%d", err, len(got))
	}
	if got[0].Poster != poster || got[0].UsenetDate != usenetDate {
		t.Fatalf("pair not round-tripped: poster=%q usenet_date=%q", got[0].Poster, got[0].UsenetDate)
	}

	// A re-save from a source with neither (an NZBgeek copy, or any pre-
	// migration path) leaves the stored pair alone.
	if err := ls.StoreItem(base()); err != nil {
		t.Fatalf("re-store: %v", err)
	}
	got, err = ls.GetCandidatesByIDs("movie", "tt28014327", "", "", "", 0, 0, "")
	if err != nil || len(got) != 1 {
		t.Fatalf("lookup after re-store: err=%v n=%d", err, len(got))
	}
	if got[0].Poster != poster || got[0].UsenetDate != usenetDate {
		t.Fatalf("re-save erased the pair: poster=%q usenet_date=%q", got[0].Poster, got[0].UsenetDate)
	}

	// An item stored with neither reads back empty rather than failing, which
	// is every row written before this migration.
	bare := base()
	bare.ReleaseTitle = "Mayday.2026.1080p-OTHER"
	if err := ls.StoreItem(bare); err != nil {
		t.Fatalf("store bare: %v", err)
	}
	fetched, err := ls.GetItem(bare.ID)
	if err != nil || fetched == nil {
		t.Fatalf("get bare: err=%v item=%v", err, fetched)
	}
	if fetched.Poster != "" || fetched.UsenetDate != "" {
		t.Fatalf("bare item gained a pair: poster=%q usenet_date=%q", fetched.Poster, fetched.UsenetDate)
	}
}

func TestLibrarySetMediaFileFillsLegacyRow(t *testing.T) {
	ls := openTestManager(t).LibraryStore()
	item := &LibraryItem{ContentType: "movie", ContentID: "tt0371746", ImdbID: "tt0371746", ReleaseTitle: "Iron.Man.2008-GRP", SizeBytes: 59_721_547_771, NZBData: []byte("<nzb/>"), BlueprintJSON: `{"k":1}`, Status: LibraryStatusGood}
	if err := ls.StoreItem(item); err != nil {
		t.Fatal(err)
	}
	items, _ := ls.GetCandidates("movie", "tt0371746", 0, 0, "")
	if len(items) != 1 || items[0].MediaFileSize != 0 {
		t.Fatalf("precondition: %+v", items)
	}
	if err := ls.SetMediaFile(items[0].ID, "Iron.Man.2008-GRP.mkv", 56_958_243_521); err != nil {
		t.Fatal(err)
	}
	items, _ = ls.GetCandidates("movie", "tt0371746", 0, 0, "")
	if items[0].MediaFileSize != 56_958_243_521 || items[0].MediaFileName != "Iron.Man.2008-GRP.mkv" {
		t.Fatalf("after SetMediaFile: size=%d name=%q", items[0].MediaFileSize, items[0].MediaFileName)
	}
	if items[0].BlueprintJSON != `{"k":1}` {
		t.Fatal("blueprint must be untouched")
	}
	// A row with no blueprint row at all gets one carrying just the size.
	bare := &LibraryItem{ContentType: "movie", ContentID: "tt0000001", ImdbID: "tt0000001", ReleaseTitle: "Bare-GRP", SizeBytes: 10, NZBData: []byte("<nzb/>"), Status: LibraryStatusGood}
	if err := ls.StoreItem(bare); err != nil {
		t.Fatal(err)
	}
	items, _ = ls.GetCandidates("movie", "tt0000001", 0, 0, "")
	if err := ls.SetMediaFile(items[0].ID, "bare.mkv", 7); err != nil {
		t.Fatal(err)
	}
	items, _ = ls.GetCandidates("movie", "tt0000001", 0, 0, "")
	if items[0].MediaFileSize != 7 {
		t.Fatalf("bare row size = %d", items[0].MediaFileSize)
	}
}

func TestLibraryFilteredItemsCarryIDs(t *testing.T) {
	ls := openTestManager(t).LibraryStore()
	if err := ls.StoreItem(&LibraryItem{ContentType: "series", ContentID: "tt11198330", ImdbID: "tt11198330", TmdbID: "94997", TvdbID: "371572", Season: 1, Episode: 1, ReleaseTitle: "Show.S01E01-GRP", NZBData: []byte("<nzb/>"), Status: LibraryStatusGood}); err != nil {
		t.Fatal(err)
	}
	items, _, err := ls.GetFilteredItems("", "all", false, LibraryStatusGood, 0, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if items[0].ImdbID != "tt11198330" || items[0].TmdbID != "94997" || items[0].TvdbID != "371572" {
		t.Fatalf("listing must carry the ids: %+v", items[0])
	}
}

func TestLibraryListingIsCoveredBySQLiteIndex(t *testing.T) {
	m := openTestManager(t)
	if m.Backend() != BackendSQLite {
		t.Skip("SQLite-only index")
	}
	ls := m.LibraryStore()
	_ = ls.StoreItem(&LibraryItem{ID: "movie:tt1:x", ContentType: "movie", ContentID: "tt1", ReleaseTitle: "X.2020-GRP", NZBData: []byte("<nzb/>"), Status: LibraryStatusGood})
	rows, err := m.db.Query(`EXPLAIN QUERY PLAN SELECT n.id, n.created_at, n.status, COALESCE(length(n.nzb_data), 0) FROM library_nzbs n WHERE n.status = ? ORDER BY n.pinned DESC, n.last_accessed_at DESC LIMIT 200`, LibraryStatusGood)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if len(plan) == 0 || !strings.Contains(plan[0], "idx_library_nzbs_listing") {
		t.Fatalf("listing should be served by the covering index, plan: %v", plan)
	}
}

func TestEnforceQuotaSparesExportedRows(t *testing.T) {
	m := openTestManager(t)
	ls, es := m.LibraryStore(), m.ExportStore()
	_ = es.EnsureRoots()
	for i := 0; i < 4; i++ {
		item := &LibraryItem{ID: fmt.Sprintf("movie:tt%d:x", i), ContentType: "movie", ContentID: fmt.Sprintf("tt%d", i), ReleaseTitle: fmt.Sprintf("Movie.%d-GRP", i), NZBData: []byte("<nzb/>"), Status: LibraryStatusGood}
		if err := ls.StoreItem(item); err != nil {
			t.Fatal(err)
		}
		_, _ = ls.wdb.Exec(`UPDATE library_nzbs SET last_accessed_at = ? WHERE id = ?`, int64(1000+i), item.ID)
	}
	downloads, _, _ := es.Child(0, ExportRootDownloads)
	job, _ := es.Mkdir(downloads.ID, "Movie.0-GRP")
	if _, err := es.AddFile(job.ID, "movie.mkv", "movie:tt0:x"); err != nil {
		t.Fatal(err)
	}
	if err := ls.EnforceQuota(2, 0); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"movie:tt0:x": true, "movie:tt1:x": false, "movie:tt2:x": true, "movie:tt3:x": true} {
		item, _ := ls.GetItem(id)
		if (item != nil) != want {
			t.Errorf("%s present=%v, want %v", id, item != nil, want)
		}
	}
}

func TestAirDatedRowsMatchByDate(t *testing.T) {
	m := openTestManager(t)
	ls := m.LibraryStore()
	store := func(id string, season, episode int, airDate string) {
		if err := ls.StoreItem(&LibraryItem{ID: id, ContentType: "series", ContentID: "tt3444938", Season: season, Episode: episode, AirDate: airDate, ReleaseTitle: id, NZBData: []byte("<nzb/>"), Status: LibraryStatusGood}); err != nil {
			t.Fatal(err)
		}
	}
	store("dated-unresolved", 0, 0, "2026-11-26")
	store("dated-resolved", 14, 35, "2026-11-26")
	store("numbered", 14, 36, "")
	ids := func(items []*LibraryItem) map[string]bool {
		out := map[string]bool{}
		for _, it := range items {
			out[it.ID] = true
		}
		return out
	}
	got, _ := ls.GetCandidates("series", "tt3444938", 0, 0, "2026-11-26")
	if g := ids(got); !g["dated-unresolved"] || !g["dated-resolved"] || g["numbered"] {
		t.Fatalf("air-date request: %v", g)
	}
	got, _ = ls.GetCandidates("series", "tt3444938", 14, 36, "")
	if g := ids(got); !g["numbered"] || g["dated-unresolved"] {
		t.Fatalf("numbered request must not see a date-only row: %v", g)
	}
	got, _ = ls.GetCandidates("series", "tt3444938", 14, 35, "")
	if g := ids(got); !g["dated-resolved"] || g["dated-unresolved"] {
		t.Fatalf("resolved date row answers its episode: %v", g)
	}
	// A date nothing is filed under, and no episode number to fall back on:
	// nothing, not the show's numbered rows.
	got, _ = ls.GetCandidates("series", "tt3444938", 0, 0, "2026-11-27")
	if len(got) != 0 {
		t.Fatalf("another date: %v", ids(got))
	}
}

// storeExportedFixture stores three rows, pins one, and aliases "movie:tt0:x"
// from a download-client folder on the export, the way an *arr import leaves it.
func storeExportedFixture(t *testing.T) (*StateManager, *LibraryStore) {
	t.Helper()
	m := openTestManager(t)
	ls, es := m.LibraryStore(), m.ExportStore()
	if err := es.EnsureRoots(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		item := &LibraryItem{ID: fmt.Sprintf("movie:tt%d:x", i), ContentType: "movie", ContentID: fmt.Sprintf("tt%d", i), ReleaseTitle: fmt.Sprintf("Movie.%d-GRP", i), NZBData: []byte("<nzb/>"), MediaFileName: "m.mkv", Status: LibraryStatusGood, Pinned: i == 1}
		if err := ls.StoreItem(item); err != nil {
			t.Fatal(err)
		}
	}
	downloads, _, _ := es.Child(0, ExportRootDownloads)
	job, err := es.Mkdir(downloads.ID, "Movie.0-GRP")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddFile(job.ID, "movie.mkv", "movie:tt0:x"); err != nil {
		t.Fatal(err)
	}
	return m, ls
}

func TestLibraryDeleteItemCheckedRefusesExportedRow(t *testing.T) {
	_, ls := storeExportedFixture(t)

	if err := ls.DeleteItemChecked("movie:tt0:x", false); !errors.Is(err, ErrLibraryItemExported) {
		t.Fatalf("unforced delete of an exported row: err = %v, want ErrLibraryItemExported", err)
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item == nil {
		t.Fatal("refused delete removed the row")
	}
	var blueprints int
	ls.db.QueryRow(`SELECT COUNT(*) FROM library_blueprints WHERE nzb_id = ?`, "movie:tt0:x").Scan(&blueprints)
	if blueprints != 1 {
		t.Fatalf("refused delete touched the blueprint: %d rows", blueprints)
	}

	// A row nothing on the export aliases goes without force.
	if err := ls.DeleteItemChecked("movie:tt2:x", false); err != nil {
		t.Fatalf("unforced delete of an unexported row: %v", err)
	}
	if item, _ := ls.GetItem("movie:tt2:x"); item != nil {
		t.Fatal("unexported row survived its delete")
	}
}

func TestLibraryDeleteItemCheckedForcedRemovesExportedRow(t *testing.T) {
	_, ls := storeExportedFixture(t)

	if err := ls.DeleteItemChecked("movie:tt0:x", true); err != nil {
		t.Fatalf("forced delete: %v", err)
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item != nil {
		t.Fatal("forced delete left the row")
	}
	var blueprints int
	ls.db.QueryRow(`SELECT COUNT(*) FROM library_blueprints WHERE nzb_id = ?`, "movie:tt0:x").Scan(&blueprints)
	if blueprints != 0 {
		t.Fatalf("forced delete left %d blueprint rows", blueprints)
	}
}

func TestLibraryDeleteAllUnexportedKeepsExportedRows(t *testing.T) {
	_, ls := storeExportedFixture(t)

	deleted, err := ls.DeleteAll(false)
	if err != nil {
		t.Fatalf("clear non-exported: %v", err)
	}
	// Both unexported rows go, the pinned one included.
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item == nil {
		t.Fatal("clear non-exported removed the exported row")
	}
	for _, id := range []string{"movie:tt1:x", "movie:tt2:x"} {
		if item, _ := ls.GetItem(id); item != nil {
			t.Errorf("%s survived the clear", id)
		}
	}
	var blueprints int
	ls.db.QueryRow(`SELECT COUNT(*) FROM library_blueprints`).Scan(&blueprints)
	if blueprints != 1 {
		t.Fatalf("expected only the exported row's blueprint, got %d", blueprints)
	}

	if deleted, err := ls.DeleteAll(true); err != nil || deleted != 1 {
		t.Fatalf("clear everything: deleted=%d err=%v, want 1", deleted, err)
	}
}

func TestLibraryStatsAndListingReportExports(t *testing.T) {
	_, ls := storeExportedFixture(t)

	stats, err := ls.GetStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.TotalItems != 3 || stats.ExportedItems != 1 || stats.PinnedItems != 1 || stats.GoodItems != 3 {
		t.Fatalf("stats = %+v", stats)
	}

	items, _, err := ls.GetFilteredItems("", "all", false, "all", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if want := item.ID == "movie:tt0:x"; item.Exported != want {
			t.Errorf("%s exported=%v, want %v", item.ID, item.Exported, want)
		}
	}
}

// A failing count used to be dropped, so the stats came back zeroed with no
// error and the handler's 500 branch could never run.
func TestLibraryStatsReturnsQueryErrors(t *testing.T) {
	m, ls := storeExportedFixture(t)
	if _, err := m.db.Exec(`DROP TABLE library_blueprints`); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.GetStats(); err == nil {
		t.Fatal("GetStats over a missing table returned no error")
	}
}

func TestClampLibraryPage(t *testing.T) {
	for _, tc := range []struct{ offset, limit, wantOffset, wantLimit int }{
		{0, 0, 0, LibraryPageDefault},
		{-5, 25, 0, 25},
		{10, 1000, 10, LibraryPageMax},
	} {
		if o, l := ClampLibraryPage(tc.offset, tc.limit); o != tc.wantOffset || l != tc.wantLimit {
			t.Errorf("ClampLibraryPage(%d, %d) = %d, %d; want %d, %d", tc.offset, tc.limit, o, l, tc.wantOffset, tc.wantLimit)
		}
	}
}

// The blueprint delete and the row delete used to run as two statements: a
// failing second one left every blueprint gone and every row still there.
func TestLibraryDeleteAllRollsBackOnFailure(t *testing.T) {
	m, ls := storeExportedFixture(t)
	if _, err := m.db.Exec(`ALTER TABLE library_nzbs RENAME TO library_nzbs_gone`); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.DeleteAll(true); err == nil {
		t.Fatal("DeleteAll over a missing table returned no error")
	}
	var blueprints int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM library_blueprints`).Scan(&blueprints); err != nil {
		t.Fatal(err)
	}
	if blueprints != 3 {
		t.Fatalf("failed clear left %d blueprint rows, want all 3", blueprints)
	}
}

// Ingest re-stores a renumbered or renamed file under a new id. Deleting the
// old row alone left its NFS alias pointing at nothing, so a file the *arr had
// imported vanished; RekeyItem moves the alias to the new row first.
func TestLibraryRekeyItemMovesExportAliases(t *testing.T) {
	m, ls := storeExportedFixture(t)
	renamed := &LibraryItem{ID: "movie:tt0:y", ContentType: "movie", ContentID: "tt0", ReleaseTitle: "Movie.0-GRP", NZBData: []byte("<nzb/>"), MediaFileName: "real.mkv", Status: LibraryStatusGood}
	if err := ls.StoreItem(renamed); err != nil {
		t.Fatal(err)
	}
	if err := ls.RekeyItem("movie:tt0:x", "movie:tt0:y"); err != nil {
		t.Fatalf("rekey: %v", err)
	}
	if item, _ := ls.GetItem("movie:tt0:x"); item != nil {
		t.Fatal("the old row survived the rekey")
	}
	var aliases int
	m.db.QueryRow(`SELECT COUNT(*) FROM export_nodes WHERE item_id = ?`, "movie:tt0:y").Scan(&aliases)
	if aliases != 1 {
		t.Fatalf("the alias did not follow the row: %d aliases on the new id", aliases)
	}
}
