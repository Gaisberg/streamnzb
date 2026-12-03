package persistence

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A sweep selects its snapshot from database A, verifies with nothing held, then
// writes back. If the database was switched meanwhile, the same row id names an
// unrelated row in B, and with migration enabled even the same content and
// row_token: the generation alone must drop the verdict.
func TestLibrarySnapshotWritebackAfterDatabaseSwitchNeverTouchesDestination(t *testing.T) {
	cases := []struct {
		name          string
		migrate       bool
		deleteSource  bool // delete the source row before switching, so migration copies nothing over B's row
		wantDestNZB   string
		destCarriesTk bool // the destination row ends up with the snapshot's row_token
	}{
		{"migration disabled", false, false, "dest", false},
		{"migration enabled, source row deleted", true, true, "dest", false},
		{"migration enabled, source row copied over destination", true, false, "src", true},
	}
	for _, c := range cases {
		for _, verdict := range []string{"negative", "success"} {
			t.Run(verdict+"/"+c.name, func(t *testing.T) {
				a, b := suiteDB(t), suiteDB(t)

				// Database B holds an unrelated NZB under the same id.
				dest := b.open(t)
				storeSnap(t, dest.LibraryStore(), "dest", LibraryStatusGood)
				if err := dest.Close(); err != nil {
					t.Fatal(err)
				}

				mgr := a.open(t)
				t.Cleanup(func() { _ = mgr.Close() })
				ls := mgr.LibraryStore()
				snap := snapshotFixture(t, ls, "src")
				srcToken := rowToken(t, ls, snapID)

				// Verification is in flight: the database is switched under it.
				if c.deleteSource {
					if err := ls.DeleteItem(snapID); err != nil {
						t.Fatal(err)
					}
				}
				b.settings.MigrateData = c.migrate
				closeOld, err := mgr.Reopen(b.settings, b.dataDir)
				if err != nil {
					t.Fatalf("reopen: %v", err)
				}
				t.Cleanup(closeOld)

				before, _ := ls.GetItem(snapID)
				if before == nil || string(before.NZBData) != c.wantDestNZB {
					t.Fatalf("precondition: destination row = %+v", before)
				}
				if got := rowToken(t, ls, snapID) == srcToken; got != c.destCarriesTk {
					t.Fatalf("destination carries the snapshot's token = %v, want %v", got, c.destCarriesTk)
				}

				var ok bool
				if verdict == "negative" {
					ok, err = ls.MarkBadIfSnapshot(snap, "stale")
				} else {
					ok, err = ls.MarkVerifiedIfSnapshot(snap, time.Now())
				}
				if ok || err != nil {
					t.Fatalf("stale verdict from the old database: applied=%v err=%v", ok, err)
				}
				after, _ := ls.GetItem(snapID)
				if after == nil || string(after.NZBData) != c.wantDestNZB || after.Status != before.Status || after.StatusReason != before.StatusReason || !after.LastVerifiedAt.Equal(before.LastVerifiedAt) {
					t.Fatalf("destination row changed: %+v -> %+v", before, after)
				}
			})
		}
	}
}

// A snapshot taken and applied in the same database still works across an
// unrelated earlier switch.
func TestLibrarySnapshotWritebackAppliesInSwitchedDatabase(t *testing.T) {
	a, b := suiteDB(t), suiteDB(t)
	mgr := a.open(t)
	t.Cleanup(func() { _ = mgr.Close() })
	closeOld, err := mgr.Reopen(b.settings, b.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeOld)
	snap := snapshotFixture(t, mgr.LibraryStore(), "old")
	if ok, err := mgr.LibraryStore().MarkBadIfSnapshot(snap, "gone"); !ok || err != nil {
		t.Fatalf("same-database verdict: applied=%v err=%v", ok, err)
	}
}

// Only the id separates the selected row from another one: both are legacy rows
// (the same empty row_token), carry the same raw last_verified_at, are equally
// eligible, and differ in nothing but their id. The selected row is deleted, so
// no verdict may land on the other.
func TestLibrarySnapshotWritebackIDPredicateProtectsIdenticalLegacyRow(t *testing.T) {
	ls := newTestLibraryStore(t)
	storeSnap(t, ls, "old", LibraryStatusGood)
	if err := ls.StoreItem(&LibraryItem{ContentType: "movie", ContentID: "tt8", ReleaseTitle: "other", NZBData: []byte("other"), Status: LibraryStatusGood}); err != nil {
		t.Fatal(err)
	}
	otherID := buildLibraryItemID("movie", "tt8", 0, 0, "other")
	stamp := time.Now().Add(-48 * time.Hour).Unix()
	for _, id := range []string{snapID, otherID} {
		if _, err := ls.wdb.Exec(`UPDATE library_nzbs SET row_token = '' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		ageItem(t, ls, id, stamp)
	}

	var snap *LibraryItem
	items, err := ls.StaleItems(time.Now().Add(-time.Hour), 10)
	if err != nil || len(items) != 2 {
		t.Fatalf("snapshot: err=%v n=%d", err, len(items))
	}
	for _, it := range items {
		if it.snapshotToken != "" || it.snapshotVerified != stamp {
			t.Fatalf("precondition: %s token=%q stamp=%d, want '' and %d", it.ID, it.snapshotToken, it.snapshotVerified, stamp)
		}
		if it.ID == snapID {
			snap = it
		}
	}
	if err := ls.DeleteItem(snapID); err != nil {
		t.Fatal(err)
	}

	before, _ := ls.GetItem(otherID)
	for name, apply := range laterVerdicts(ls, snap) {
		if ok, err := apply(); ok || err != nil {
			t.Fatalf("%s for the deleted row: applied=%v err=%v", name, ok, err)
		}
	}
	after, _ := ls.GetItem(otherID)
	if after == nil || after.Status != before.Status || after.StatusReason != before.StatusReason || rawVerified(t, ls, otherID) != stamp || rowToken(t, ls, otherID) != "" {
		t.Fatalf("unrelated row changed: %+v -> %+v", before, after)
	}
}

// Whatever last_verified_at holds (last_verified_at maps every value <= 0 to the
// zero time) and whatever NZB payload the sweep meets, including the empty ones
// that take its freshness-bump branch, an unchanged snapshot is written back.
func TestLibrarySnapshotWritebackAppliesForEveryStampAndPayload(t *testing.T) {
	stamps := map[string]int64{"negative": -1, "legacy zero": 0, "positive": time.Now().Add(-48 * time.Hour).Unix()}
	blobs := map[string][]byte{"normal": nil, "empty blob": {}, "invalid gzip": []byte("not gzip")}
	for sn, stamp := range stamps {
		for bn, blob := range blobs {
			for _, verdict := range []string{"success", "negative"} {
				t.Run(sn+"/"+bn+"/"+verdict, func(t *testing.T) {
					ls := newTestLibraryStore(t)
					storeSnap(t, ls, "old", LibraryStatusGood)
					if blob != nil {
						if _, err := ls.wdb.Exec(`UPDATE library_nzbs SET nzb_data = ? WHERE id = ?`, blob, snapID); err != nil {
							t.Fatal(err)
						}
					}
					snap := staleSnapshot(t, ls, stamp)
					if bn != "normal" && len(snap.NZBData) != 0 {
						t.Fatalf("want an empty-NZB snapshot, got %d bytes", len(snap.NZBData))
					}
					var ok bool
					var err error
					if verdict == "success" {
						ok, err = ls.MarkVerifiedIfSnapshot(snap, time.Now())
					} else {
						ok, err = ls.MarkBadIfSnapshot(snap, "gone")
					}
					if !ok || err != nil {
						t.Fatalf("unchanged snapshot (stored %d): applied=%v err=%v", stamp, ok, err)
					}
					got, _ := ls.GetItem(snapID)
					if verdict == "success" && time.Since(got.LastVerifiedAt) > time.Minute || verdict == "negative" && got.Status != LibraryStatusBad {
						t.Fatalf("verdict not applied: %+v", got)
					}
				})
			}
		}
	}
}

// Migration carries the token with the row, so the destination row keeps the
// identity of the content it was given.
func TestMigrationCarriesRowToken(t *testing.T) {
	a, b := suiteDB(t), suiteDB(t)
	mgr := a.open(t)
	t.Cleanup(func() { _ = mgr.Close() })
	storeSnap(t, mgr.LibraryStore(), "old", LibraryStatusGood)
	want := rowToken(t, mgr.LibraryStore(), snapID)

	b.settings.MigrateData = true
	closeOld, err := mgr.Reopen(b.settings, b.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeOld)
	if got := rowToken(t, mgr.LibraryStore(), snapID); got != want || got == "" {
		t.Fatalf("migrated token = %q, want %q", got, want)
	}
}

// SQLite -> Postgres -> SQLite with migration, from a database that predates
// row_token: the token and the raw freshness stamp travel with each row, the
// legacy row stays legacy, and a snapshot taken on Postgres is still dropped
// when the library comes back to SQLite, where the row has the very same id,
// token and stamp, because the generation differs. Needs a real server, so it
// skips unless STREAMNZB_TEST_POSTGRES_DSN is set (as TestReopenFromSQLiteToPostgresCarriesData).
func TestRowIdentitySurvivesSQLitePostgresSQLiteRoundTrip(t *testing.T) {
	base := strings.TrimSpace(os.Getenv(testPostgresDSNEnv))
	if base == "" {
		t.Skipf("%s not set", testPostgresDSNEnv)
	}
	dataDir := t.TempDir()

	// A SQLite file as an older release left it: the original table, one row.
	d, _ := dialectFor(BackendSQLite)
	old, err := sql.Open("sqlite", sqliteDSN(filepath.Join(dataDir, dbFilename)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(d.ExpandDDL(libraryNZBsSchema)); err != nil {
		t.Fatal(err)
	}
	const legacyID = "movie:tt9:legacy"
	if _, err := old.Exec(`INSERT INTO library_nzbs (id, content_type, content_id, release_title, details_url, indexer_name, nzb_data, created_at, last_accessed_at)
		VALUES (?, 'movie', 'tt9', 'legacy', '', '', x'', 1, 1)`, legacyID); err != nil {
		t.Fatal(err)
	}
	old.Close()

	mgr, err := newManager(Settings{Backend: BackendSQLite}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	ls := mgr.LibraryStore()
	storeSnap(t, ls, "old", LibraryStatusGood)
	ageItem(t, ls, snapID, time.Now().Add(-48*time.Hour).Unix())
	ageItem(t, ls, legacyID, -1)

	type identity struct {
		token string
		stamp int64
	}
	want := map[string]identity{
		snapID:   {rowToken(t, ls, snapID), rawVerified(t, ls, snapID)},
		legacyID: {"", -1},
	}
	if want[snapID].token == "" || rowToken(t, ls, legacyID) != "" {
		t.Fatalf("precondition: tokens %+v, legacy %q", want, rowToken(t, ls, legacyID))
	}
	check := func(where string) {
		t.Helper()
		for id, w := range want {
			if got := (identity{rowToken(t, ls, id), rawVerified(t, ls, id)}); got != w {
				t.Fatalf("%s: %s = %+v, want %+v", where, id, got, w)
			}
		}
	}

	closeSQLite, err := mgr.Reopen(Settings{Backend: BackendPostgres, DSN: newPostgresSchema(t, base), MigrateData: true}, dataDir)
	if err != nil {
		t.Fatalf("switch to postgres: %v", err)
	}
	t.Cleanup(closeSQLite)
	check("on postgres")

	var snap *LibraryItem
	items, err := ls.StaleItems(time.Now().Add(-time.Hour), 10)
	if err != nil || len(items) != 2 {
		t.Fatalf("snapshot on postgres: err=%v n=%d", err, len(items))
	}
	for _, it := range items {
		if it.ID == snapID {
			snap = it
		}
	}
	if ok, err := ls.MarkBadIfSnapshot(snap, "same database"); ok != true || err != nil {
		// The snapshot is applied in its own database (then restored below), proving it was valid.
		t.Fatalf("snapshot not valid on postgres: applied=%v err=%v", ok, err)
	}
	if _, err := ls.wdb.Exec(`UPDATE library_nzbs SET status = ?, status_reason = '' WHERE id = ?`, LibraryStatusGood, snapID); err != nil {
		t.Fatal(err)
	}

	closePG, err := mgr.Reopen(Settings{Backend: BackendSQLite, MigrateData: true}, dataDir)
	if err != nil {
		t.Fatalf("switch back to sqlite: %v", err)
	}
	t.Cleanup(closePG)
	check("back on sqlite")

	before, _ := ls.GetItem(snapID)
	for name, apply := range laterVerdicts(ls, snap) {
		if ok, err := apply(); ok || err != nil {
			t.Fatalf("%s from the postgres snapshot: applied=%v err=%v, want it dropped", name, ok, err)
		}
	}
	after, _ := ls.GetItem(snapID)
	if after.Status != before.Status || after.StatusReason != before.StatusReason || rawVerified(t, ls, snapID) != want[snapID].stamp {
		t.Fatalf("row changed by a verdict from the other database: %+v -> %+v", before, after)
	}
}
