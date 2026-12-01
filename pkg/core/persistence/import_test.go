package persistence

import (
	"path/filepath"
	"testing"
	"time"
)

// seedSQLiteSource builds a populated streamnzb.db and returns the directory
// holding it, standing in for an existing installation about to move backends.
func seedSQLiteSource(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src, err := newManager(Settings{Backend: BackendSQLite}, dir)
	if err != nil {
		t.Fatalf("open source manager: %v", err)
	}

	if err := src.Set("provider_usage", map[string]int{"example": 7}); err != nil {
		t.Fatalf("seed kv: %v", err)
	}
	if err := src.LibraryStore().StoreItem(&LibraryItem{
		ContentType: "movie", ContentID: "tt0111161", ReleaseTitle: "Imported.Release",
		DetailsURL: "https://x/nzb/import", IndexerName: "example", SizeBytes: 4096,
		NZBData: []byte("<nzb>payload</nzb>"), Status: LibraryStatusGood,
		VideoCodec: "hevc", Height: 2160, MediaFileName: "movie.mkv", BlueprintJSON: `{"files":1}`,
	}); err != nil {
		t.Fatalf("seed library: %v", err)
	}
	src.BadReleaseStore().MarkBad("https://x/nzb/bad", "Bad.Release", "article hole", time.Hour)
	src.RecordAttempt(RecordAttemptParams{
		ContentType: "movie", ContentID: "tt0111161", ReleaseTitle: "Imported.Release",
		ServedFile: "movie.mkv", Success: true, TTFFMS: 1234,
	})
	if err := src.RecordMetricsSnapshot(
		[]ProviderMetric{{CollectedAt: time.Now(), ProviderName: "provider-a", DownloadedMB: 12.5}},
		[]IndexerMetric{{CollectedAt: time.Now(), IndexerName: "indexer-a", SearchesCount: 3}},
	); err != nil {
		t.Fatalf("seed metrics: %v", err)
	}
	src.RecordSearchDiagnostic(SearchDiagnostic{
		StreamName: "default", ContentType: "movie", ContentID: "tt0111161",
		ContentTitle: "Imported Movie", Payload: `{"total_ms":1500}`,
	})
	if err := src.JellyfinPlaystateStore().SetFavorite("default", "fav-item", "movie", "tt0111161", true); err != nil {
		t.Fatalf("seed favourite: %v", err)
	}
	if err := setUserConfig(src.JellyfinPlaystateStore(), "default", JellyfinUserConfig{
		AudioLanguagePreference: "jpn", SubtitleLanguagePreference: "eng", SubtitleMode: "Always",
	}); err != nil {
		t.Fatalf("seed user config: %v", err)
	}
	if err := src.Close(); err != nil {
		t.Fatalf("close source: %v", err)
	}
	return dir
}

func TestMigrateDataCarriesEveryTable(t *testing.T) {
	sourceDir := seedSQLiteSource(t)
	target := openTestManager(t)

	if err := importFromSQLite(target.wdb, sourceDir); err != nil {
		t.Fatalf("import: %v", err)
	}

	var usage map[string]int
	found, err := target.Get("provider_usage", &usage)
	if err != nil || !found {
		t.Fatalf("kv not imported: found=%v err=%v", found, err)
	}
	if usage["example"] != 7 {
		t.Fatalf("kv value = %#v", usage)
	}

	items, err := target.LibraryStore().GetCandidates("movie", "tt0111161", 0, 0, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("library not imported: n=%d err=%v", len(items), err)
	}
	if got := items[0]; got.ReleaseTitle != "Imported.Release" || got.Status != LibraryStatusGood {
		t.Fatalf("library row not faithful: %+v", got)
	}
	// The blob and its blueprint must survive the round trip, not just the row.
	if string(items[0].NZBData) != "<nzb>payload</nzb>" {
		t.Fatalf("nzb payload = %q", items[0].NZBData)
	}
	if items[0].VideoCodec != "hevc" || items[0].Height != 2160 {
		t.Fatalf("blueprint columns not imported: %+v", items[0])
	}

	if bad := target.BadReleaseStore().BadSet([]string{"https://x/nzb/bad"}); len(bad) != 1 {
		t.Fatalf("bad release not imported: %#v", bad)
	}

	attempts, err := target.ListAttempts(ListAttemptsOptions{Limit: 10})
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts not imported: n=%d err=%v", len(attempts), err)
	}
	if attempts[0].TTFFMS != 1234 || !attempts[0].Success {
		t.Fatalf("attempt row not faithful: %+v", attempts[0])
	}

	providers, err := target.GetProviderMetricsSummary(nil, nil)
	if err != nil || len(providers) != 1 {
		t.Fatalf("provider metrics not imported: n=%d err=%v", len(providers), err)
	}
	indexers, err := target.GetIndexerMetricsSummary(nil, nil)
	if err != nil || len(indexers) != 1 {
		t.Fatalf("indexer metrics not imported: n=%d err=%v", len(indexers), err)
	}

	diags, err := target.ListSearchDiagnostics(ListSearchDiagnosticsOptions{ContentID: "tt0111161"})
	if err != nil || len(diags) != 1 {
		t.Fatalf("search diagnostics not imported: n=%d err=%v", len(diags), err)
	}
	if diags[0].Payload != `{"total_ms":1500}` || diags[0].ContentTitle != "Imported Movie" {
		t.Fatalf("diagnostics row not faithful: %+v", diags[0])
	}

	// The favourite is a column, not a table, so TestImportTablesCoverSchema
	// would not notice it going missing from the import list.
	if fav, ok := target.JellyfinPlaystateStore().Get("default", "fav-item"); !ok || !fav.IsFavorite {
		t.Fatalf("favourite not imported: %+v (ok=%v)", fav, ok)
	}

	// Every field, the false default-track flag included, must survive.
	want := JellyfinUserConfig{AudioLanguagePreference: "jpn", SubtitleLanguagePreference: "eng", SubtitleMode: "Always"}
	if cfg, err := target.JellyfinPlaystateStore().GetUserConfig("default"); err != nil || cfg != want {
		t.Fatalf("user config not imported: %+v (err=%v)", cfg, err)
	}
}

// seedLegacyPlaystateFile writes a streamnzb.db into dir from before
// favourites existed: its jellyfin_playstate has no is_favorite column, and
// one half-watched row, ('tv', 'a').
func seedLegacyPlaystateFile(t *testing.T, dir string) {
	t.Helper()
	src, closeSrc, err := openSQLiteFile(filepath.Join(dir, dbFilename))
	if err != nil {
		t.Fatalf("open legacy file: %v", err)
	}
	for _, stmt := range []string{
		`CREATE TABLE jellyfin_playstate (
			stream_name TEXT NOT NULL, item_id TEXT NOT NULL,
			content_type TEXT NOT NULL, content_id TEXT NOT NULL,
			position_ticks INTEGER NOT NULL DEFAULT 0, runtime_ticks INTEGER NOT NULL DEFAULT 0,
			played INTEGER NOT NULL DEFAULT 0, play_count INTEGER NOT NULL DEFAULT 0,
			last_played_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (stream_name, item_id))`,
		`INSERT INTO jellyfin_playstate VALUES ('tv', 'a', 'movie', 'tta', 50, 100, 0, 1, 1700000000000)`,
	} {
		if _, err := src.Exec(stmt); err != nil {
			t.Fatalf("seed legacy file: %v", err)
		}
	}
	closeSrc()
}

// TestImportFromLegacyPlaystateWithoutFavorites covers a file written before
// favourites existed: its play-state rows import with their progress, as not
// favourites, rather than failing the table over the missing column.
func TestImportFromLegacyPlaystateWithoutFavorites(t *testing.T) {
	dir := t.TempDir()
	seedLegacyPlaystateFile(t, dir)

	target := openTestManager(t)
	if err := importFromSQLite(target.wdb, dir); err != nil {
		t.Fatalf("import: %v", err)
	}
	got, ok := target.JellyfinPlaystateStore().Get("tv", "a")
	if !ok || got.PositionTicks != 50 || got.PlayCount != 1 || got.IsFavorite {
		t.Fatalf("legacy row: %+v (ok=%v)", got, ok)
	}
}

// TestImportFromLegacyPlaystateKeepsExistingFavorites covers a legacy file
// meeting a row the database in use already holds, favourited. The file's 0
// for the column it lacks is a fallback, not a value: the first-boot import
// leaves existing rows alone, so neither the favourite nor the progress
// recorded since is overwritten. The source-wins copy (a backend switch)
// never reads a legacy file — its source is the live database, which carries
// every column.
func TestImportFromLegacyPlaystateKeepsExistingFavorites(t *testing.T) {
	dir := t.TempDir()
	seedLegacyPlaystateFile(t, dir)

	target := openTestManager(t)
	store := target.JellyfinPlaystateStore()
	if err := store.Upsert(JellyfinPlaystate{StreamName: "tv", ItemID: "a", ContentType: "movie", ContentID: "tta", PositionTicks: 80, RuntimeTicks: 100, PlayCount: 2}); err != nil {
		t.Fatalf("seed destination: %v", err)
	}
	if err := store.SetFavorite("tv", "a", "movie", "tta", true); err != nil {
		t.Fatalf("seed destination favourite: %v", err)
	}
	if err := importFromSQLite(target.wdb, dir); err != nil {
		t.Fatalf("import: %v", err)
	}
	got, ok := store.Get("tv", "a")
	if !ok || !got.IsFavorite || got.PositionTicks != 80 || got.PlayCount != 2 {
		t.Fatalf("destination row after a legacy import: %+v (ok=%v)", got, ok)
	}
}

// TestImportTablesCoverSchema pins the migration list to the schema: a table
// created by initSchema must either be in importTables or be deliberately
// listed as not-migrated here. Without this, adding a table silently strands
// its data on the old backend the next time someone switches databases.
func TestImportTablesCoverSchema(t *testing.T) {
	mgr := openTestManager(t)

	// Rebuilt from remote sources on demand; carrying it across backends would
	// only migrate a cache.
	notMigrated := map[string]bool{
		"anime_mappings": true,
		"metadata_cache": true,
	}

	imported := map[string]bool{}
	for _, tbl := range importTables {
		imported[tbl.name] = true
	}

	var query string
	if mgr.db.dialect().Name() == BackendPostgres {
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`
	} else {
		query = `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`
	}
	rows, err := mgr.db.Query(query)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		if !imported[name] && !notMigrated[name] {
			t.Errorf("table %s is in the schema but neither in importTables nor the not-migrated list — its rows would be stranded on a backend switch", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}
}

// TestMigrateDataIsIdempotent guards the property that makes the import
// safe to leave enabled: a second run must not duplicate history.
func TestMigrateDataIsIdempotent(t *testing.T) {
	sourceDir := seedSQLiteSource(t)
	target := openTestManager(t)

	if err := importFromSQLite(target.wdb, sourceDir); err != nil {
		t.Fatalf("first import: %v", err)
	}
	// Clearing the completion marker forces the second run to actually walk the
	// tables, so this exercises the per-row conflict handling and the
	// non-empty-table guard rather than the cheap short-circuit.
	if err := deleteKV(target.wdb, importCompletedKey); err != nil {
		t.Fatalf("clear import marker: %v", err)
	}
	if err := importFromSQLite(target.wdb, sourceDir); err != nil {
		t.Fatalf("second import: %v", err)
	}

	attempts, err := target.ListAttempts(ListAttemptsOptions{Limit: 100})
	if err != nil {
		t.Fatalf("ListAttempts: %v", err)
	}
	if len(attempts) != 1 {
		t.Fatalf("expected 1 attempt after two imports, got %d", len(attempts))
	}
	items, err := target.LibraryStore().GetCandidates("movie", "tt0111161", 0, 0, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("expected 1 library item after two imports, got %d (err=%v)", len(items), err)
	}
	providers, err := target.GetProviderMetricsSummary(nil, nil)
	if err != nil || len(providers) != 1 {
		t.Fatalf("expected 1 provider series after two imports, got %d (err=%v)", len(providers), err)
	}
}

// TestMigrateDataWithoutSourceIsNoOp covers a fresh install pointed
// straight at Postgres: there is no streamnzb.db to carry across.
func TestMigrateDataWithoutSourceIsNoOp(t *testing.T) {
	target := openTestManager(t)
	if err := importFromSQLite(target.wdb, t.TempDir()); err != nil {
		t.Fatalf("import with no source: %v", err)
	}
	attempts, err := target.ListAttempts(ListAttemptsOptions{Limit: 10})
	if err != nil {
		t.Fatalf("ListAttempts: %v", err)
	}
	if len(attempts) != 0 {
		t.Fatalf("expected an empty database, got %d attempts", len(attempts))
	}
}
