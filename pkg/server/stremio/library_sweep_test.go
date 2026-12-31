package stremio

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/release"
	"streamnzb/pkg/session"
)

const sweepTestTitle = "Sweep.Test.2020.1080p.WEB-DL-GRP"

// sharedDBUnrestored is set when a fixture could not point the process-wide
// manager back at the shared test database; every later fixture then fails
// instead of silently running against a database that is gone.
var sharedDBUnrestored string

// fakeVerifier is the libraryVerifier the sweep tests substitute for the
// playback service.
type fakeVerifier func(nzb []byte) (bool, error)

func (f fakeVerifier) VerifyLibraryNZB(_ context.Context, nzb []byte, _ *session.AvailReportMeta, _ bool) (bool, error) {
	return f(nzb)
}

// sqliteExec runs one statement against the SQLite file in dir over its own
// connection: the way these tests age a row or break the schema without a
// production writer for either.
func sqliteExec(t *testing.T, dir, stmt string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "streamnzb.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	defer db.Close()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

type sweepFixture struct {
	srv    *Server
	mgr    *persistence.StateManager
	dir    string
	ls     *persistence.LibraryStore
	id     string
	verify fakeVerifier
}

// newSweepFixture stores an eligible "old" NZB that was found missing long
// enough ago for the real sweep to select it and act on its verdict.
func newSweepFixture(t *testing.T, verify func(nzb []byte) (bool, error)) *sweepFixture {
	t.Helper()
	logger.Init("ERROR")
	if sharedDBUnrestored != "" {
		t.Fatalf("an earlier test left the shared database unrestored: %s", sharedDBUnrestored)
	}
	// Registered first, so it is removed last: after the pools on it are closed.
	dir := t.TempDir()
	// The process-wide manager (TestMain) is pointed at a private database for
	// this test and restored afterwards, so no test depends on what ran before.
	mgr, err := persistence.GetManager(testDataDir)
	if err != nil {
		t.Fatalf("get manager: %v", err)
	}
	lite := persistence.Settings{Backend: persistence.BackendSQLite}
	closeShared, err := mgr.Reopen(lite, dir)
	if err != nil {
		t.Fatalf("isolate database: %v", err)
	}
	t.Cleanup(func() {
		closeLive, err := mgr.Reopen(lite, testDataDir)
		if err != nil {
			sharedDBUnrestored = err.Error()
			t.Errorf("restore the shared database: %v", err)
		} else {
			closeLive() // the private database's pools
		}
		closeShared() // the superseded shared pools
	})

	f := &sweepFixture{mgr: mgr, dir: dir, ls: mgr.LibraryStore(), verify: verify}
	f.srv = &Server{attemptRecorder: mgr, stopCh: make(chan struct{})}
	f.id = f.save(t, sweepTestTitle, "old", persistence.LibraryStatusGood)
	sqliteExec(t, dir, `UPDATE library_nzbs SET last_verified_at = ? WHERE id = ?`, time.Now().Add(-48*time.Hour).Unix(), f.id)
	f.suspect(t, f.id)
	return f
}

// save stores a row under title and returns its id.
func (f *sweepFixture) save(t *testing.T, title, nzb, status string) string {
	t.Helper()
	item := &persistence.LibraryItem{
		ContentType: "movie", ContentID: "tt0000001", ReleaseTitle: title,
		NZBData: []byte(nzb), Status: status,
	}
	if err := f.ls.StoreItem(item); err != nil {
		t.Fatalf("store %s: %v", nzb, err)
	}
	return item.ID
}

// suspect marks a row missing since long enough ago that its confirming check
// is due.
func (f *sweepFixture) suspect(t *testing.T, id string) {
	t.Helper()
	since := time.Now().Add(-persistence.MissingConfirmDelay - time.Hour).Unix()
	sqliteExec(t, f.dir, `UPDATE library_nzbs SET missing_since = ? WHERE id = ?`, since, id)
}

// export puts a file on the NFS export that points at a row.
func (f *sweepFixture) export(t *testing.T, id string) {
	t.Helper()
	sqliteExec(t, f.dir, `INSERT INTO export_nodes (id, parent_id, name, kind, item_id, created_at, modified_at) VALUES (900001, 0, 'alias.mkv', 'file', ?, 1, 1)`, id)
}

// saveSibling stores another file of the fixture's release, checked too
// recently for the 1h TTL to select it.
func (f *sweepFixture) saveSibling(t *testing.T) {
	t.Helper()
	f.age(t, f.save(t, "Same.Pack.Other.File", "old", persistence.LibraryStatusGood), time.Now().Add(-30*time.Minute).Unix())
}

// age makes a row stale for the real 1h TTL.
func (f *sweepFixture) age(t *testing.T, id string, unix int64) {
	t.Helper()
	sqliteExec(t, f.dir, `UPDATE library_nzbs SET last_verified_at = ? WHERE id = ?`, unix, id)
}

func (f *sweepFixture) item(t *testing.T, id string) *persistence.LibraryItem {
	t.Helper()
	got, err := f.ls.GetItem(id)
	if err != nil || got == nil {
		t.Fatalf("get %s: item=%v err=%v", id, got, err)
	}
	return got
}

func (f *sweepFixture) get(t *testing.T) *persistence.LibraryItem { return f.item(t, f.id) }

func (f *sweepFixture) sweep() { f.srv.sweepStaleLibraryItems(time.Hour, f.verify) }

// parkedSweep is a sweep running in the background whose verification parks
// until released. Whoever starts one must call stop on every exit path,
// including a fatal assertion (which unwinds the test goroutine through its
// deferred calls and cleanups): otherwise the parked verifier outlives the test
// and can touch the shared database after the fixture has restored it.
type parkedSweep struct {
	selected     chan struct{} // closed when verification first parks
	gate         chan struct{} // closed by release
	done         chan struct{} // closed when the sweep has returned
	selectedOnce sync.Once
	release      func() // unparks the verifier; safe to call any number of times
}

func newParkedSweep() *parkedSweep {
	p := &parkedSweep{selected: make(chan struct{}), gate: make(chan struct{}), done: make(chan struct{})}
	p.release = sync.OnceFunc(func() { close(p.gate) })
	return p
}

// park is what the verifier calls: report that the snapshot was selected, then
// wait to be released. Only the first call announces; later ones just wait.
func (p *parkedSweep) park() {
	p.selectedOnce.Do(func() { close(p.selected) })
	<-p.gate
}

// start runs sweep in the background.
func (p *parkedSweep) start(sweep func()) {
	go func() { defer close(p.done); sweep() }()
}

// stop releases the verifier and waits until the sweep has returned. It has no
// timeout of its own: giving up would let cleanup restore the database, or retire
// pools, under a worker that is still running. A sweep that never returns is
// bounded by the test process's -timeout instead.
func (p *parkedSweep) stop() {
	p.release()
	<-p.done
}

// startParkedSweep starts f's sweep in the background and registers its stop as
// a cleanup. Cleanups run last-in-first-out, so it runs before the fixture's own
// (database restoration and directory removal), which were registered earlier:
// the sweep is finished before the database under it is switched back or removed.
func startParkedSweep(t *testing.T, f *sweepFixture, p *parkedSweep) {
	t.Helper()
	p.start(f.sweep)
	t.Cleanup(p.stop)
}

// waitParked fails the test if the sweep never reaches verification.
func (p *parkedSweep) waitParked(t *testing.T) {
	t.Helper()
	select {
	case <-p.selected:
	case <-time.After(10 * time.Second):
		t.Fatal("sweep never reached verification")
	}
}

// waitDone fails the test if the sweep does not return.
func (p *parkedSweep) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("sweep did not finish")
	}
}

// sweepWithChange runs a real sweep, parks it inside verification once the
// snapshot is selected, runs change, then lets verification return result. setup
// (optional) runs on the fixture before the sweep starts.
func sweepWithChange(t *testing.T, change func(f *sweepFixture), result func(nzb []byte) (bool, error), setup ...func(f *sweepFixture)) *sweepFixture {
	t.Helper()
	p := newParkedSweep()
	f := newSweepFixture(t, func(nzb []byte) (bool, error) {
		p.park()
		return result(nzb)
	})
	for _, fn := range setup {
		fn(f)
	}
	startParkedSweep(t, f, p)
	p.waitParked(t)
	change(f)
	p.release()
	p.waitDone(t)
	return f
}

func TestSweepStaleNegativeVerdictDoesNotMarkReplacementBad(t *testing.T) {
	var replacement *persistence.LibraryItem
	f := sweepWithChange(t, func(f *sweepFixture) {
		f.save(t, sweepTestTitle, "new", persistence.LibraryStatusGood)
		replacement = f.get(t)
	}, func(nzb []byte) (bool, error) {
		if string(nzb) != "old" {
			t.Errorf("verified %q, want the old snapshot", nzb)
		}
		return false, nil
	})

	got := f.get(t)
	if got.Status != persistence.LibraryStatusGood || got.StatusReason != replacement.StatusReason {
		t.Fatalf("replacement status = %q (%q), want it untouched by the stale verdict", got.Status, got.StatusReason)
	}
	if string(got.NZBData) != "new" || !got.LastVerifiedAt.Equal(replacement.LastVerifiedAt) {
		t.Fatalf("replacement modified: nzb=%q verified=%v want new/%v", got.NZBData, got.LastVerifiedAt, replacement.LastVerifiedAt)
	}
	cands, err := f.ls.GetCandidates("movie", "tt0000001", 0, 0, "")
	if err != nil || len(cands) != 1 {
		t.Fatalf("replacement must stay a playback candidate: err=%v n=%d", err, len(cands))
	}
}

func TestSweepStaleSuccessDoesNotCertifyReplacement(t *testing.T) {
	// Give the replacement a stamp that is neither the old snapshot's nor "now",
	// so a stale refresh (which writes now) cannot hide behind the save time.
	replacementStamp := time.Now().Add(-30 * time.Hour).Truncate(time.Second)
	f := sweepWithChange(t, func(f *sweepFixture) {
		f.save(t, sweepTestTitle, "new", persistence.LibraryStatusPending)
		f.age(t, f.id, replacementStamp.Unix())
	}, func([]byte) (bool, error) { return true, nil })

	got := f.get(t)
	if string(got.NZBData) != "new" || !got.LastVerifiedAt.Equal(replacementStamp) {
		t.Fatalf("stale success certified the replacement: nzb=%q verified=%v want new/%v", got.NZBData, got.LastVerifiedAt, replacementStamp)
	}
}

// A replacement that ends up with exactly the snapshot's stamp, or an earlier
// one (clock stepped back), is still a different row: identity is the token.
func TestSweepReplacementWithCollidingStampIsNotTouched(t *testing.T) {
	for name, offset := range map[string]int64{"same stamp": 0, "clock stepped back": -7200} {
		for _, exists := range []bool{true, false} {
			t.Run(name+"/"+map[bool]string{true: "success", false: "negative"}[exists], func(t *testing.T) {
				var want int64
				f := sweepWithChange(t, func(f *sweepFixture) {
					want = f.get(t).LastVerifiedAt.Unix() + offset
					f.save(t, sweepTestTitle, "new", persistence.LibraryStatusGood)
					f.age(t, f.id, want)
				}, func([]byte) (bool, error) { return exists, nil })
				got := f.get(t)
				if string(got.NZBData) != "new" || got.Status != persistence.LibraryStatusGood || got.LastVerifiedAt.Unix() != want {
					t.Fatalf("replacement modified: nzb=%q status=%q verified=%d want %d", got.NZBData, got.Status, got.LastVerifiedAt.Unix(), want)
				}
			})
		}
	}
}

func TestSweepDeletedAndRecreatedRowIsNotTouched(t *testing.T) {
	f := sweepWithChange(t, func(f *sweepFixture) {
		if err := f.ls.DeleteItem(f.id); err != nil {
			t.Fatal(err)
		}
		f.save(t, sweepTestTitle, "old", persistence.LibraryStatusGood) // even identical content
		f.age(t, f.id, time.Now().Add(-48*time.Hour).Unix())
	}, func([]byte) (bool, error) { return false, nil })
	if got := f.get(t); got.Status != persistence.LibraryStatusGood {
		t.Fatalf("recreated row marked %q by the old row's verdict", got.Status)
	}
}

func TestSweepUnchangedSnapshotIsApplied(t *testing.T) {
	t.Run("unavailable marks bad with the sweep reason", func(t *testing.T) {
		f := newSweepFixture(t, func([]byte) (bool, error) { return false, nil })
		f.sweep()
		got := f.get(t)
		if got.Status != persistence.LibraryStatusBad || got.StatusReason != "articles no longer available (freshness sweep)" {
			t.Fatalf("status = %q (%q), want bad with the sweep reason", got.Status, got.StatusReason)
		}
	})
	t.Run("available refreshes the stamp", func(t *testing.T) {
		f := newSweepFixture(t, func([]byte) (bool, error) { return true, nil })
		f.sweep()
		got := f.get(t)
		if got.Status != persistence.LibraryStatusGood || time.Since(got.LastVerifiedAt) > time.Minute {
			t.Fatalf("status = %q verified=%v, want good and freshly verified", got.Status, got.LastVerifiedAt)
		}
	})
	t.Run("inconclusive check leaves the row for the next sweep", func(t *testing.T) {
		f := newSweepFixture(t, func([]byte) (bool, error) { return false, errors.New("timeout") })
		before := f.get(t)
		f.sweep()
		got := f.get(t)
		if got.Status != before.Status || !got.LastVerifiedAt.Equal(before.LastVerifiedAt) {
			t.Fatalf("transient error changed the row: %q %v", got.Status, got.LastVerifiedAt)
		}
	})
}

// Rows the sweep cannot STAT (no payload, or one that does not decompress) are
// stamped fresh without a provider call, so they are not selected every sweep.
func TestSweepEmptyAndInvalidNZBTakeTheFreshnessBump(t *testing.T) {
	for name, blob := range map[string][]byte{"empty": {}, "invalid gzip": []byte("not gzip")} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			f := newSweepFixture(t, func([]byte) (bool, error) { calls.Add(1); return false, nil })
			sqliteExec(t, f.dir, `UPDATE library_nzbs SET nzb_data = ? WHERE id = ?`, blob, f.id)
			f.sweep()
			got := f.get(t)
			if calls.Load() != 0 || got.Status != persistence.LibraryStatusGood || time.Since(got.LastVerifiedAt) > time.Minute {
				t.Fatalf("calls=%d status=%q verified=%v, want no verification and a fresh stamp", calls.Load(), got.Status, got.LastVerifiedAt)
			}
		})
	}
}

func TestSweepDoesNotTouchRowsThatLeaveEligibilityDuringVerification(t *testing.T) {
	cases := map[string]func(f *sweepFixture){
		"deleted": func(f *sweepFixture) {
			if err := f.ls.DeleteItem(f.id); err != nil {
				t.Fatal(err)
			}
		},
		"marked bad by playback": func(f *sweepFixture) {
			f.ls.MarkStatus(f.id, persistence.LibraryStatusBad, "playback failed")
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := sweepWithChange(t, change, func([]byte) (bool, error) { return false, nil })
			items, _, err := f.ls.GetFilteredItems("", "all", false, "all", 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "deleted":
				if len(items) != 0 {
					t.Fatalf("deleted row came back: %d", len(items))
				}
			default:
				if len(items) != 1 || items[0].StatusReason != "playback failed" {
					t.Fatalf("bad reason overwritten: %+v", items)
				}
			}
		})
	}
}

// The sweep selects its batch from database A and parks in verification of the
// first item; the library is then switched to database B, which holds an
// unrelated NZB under the second item's row id. With migration enabled and the
// source row kept, B's row is even overwritten with the snapshot's content and
// row_token. No verdict for the second item may touch B's row.
func TestSweepVerdictAfterDatabaseSwitchNeverTouchesDestinationRow(t *testing.T) {
	const tgtTitle = "Switch.Target.2021.1080p-GRP"
	for _, c := range []struct {
		name         string
		verdict      bool
		migrate      bool
		deleteSource bool
		wantNZB      string
	}{
		{"negative, migration disabled", false, false, false, "dest"},
		{"success, migration disabled", true, false, false, "dest"},
		{"negative, migration enabled, source deleted", false, true, true, "dest"},
		{"success, migration enabled, source deleted", true, true, true, "dest"},
		{"negative, migration enabled, source copied over destination", false, true, false, "src"},
		{"success, migration enabled, source copied over destination", true, true, false, "src"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Registered before the fixture, so it is removed after the fixture has
			// restored the shared manager and closed the destination database.
			dirB := t.TempDir()
			p := newParkedSweep()
			f := newSweepFixture(t, func(nzb []byte) (bool, error) {
				if string(nzb) == "old" { // the first item parks the sweep
					p.park()
					return true, nil
				}
				return c.verdict, nil
			})
			lite := persistence.Settings{Backend: persistence.BackendSQLite}

			// Prepare B: switch there, store the unrelated row, switch back.
			closeB, err := f.mgr.Reopen(lite, dirB)
			if err != nil {
				t.Fatal(err)
			}
			closeB()
			tgtID := f.save(t, tgtTitle, "dest", persistence.LibraryStatusGood)
			closeA, err := f.mgr.Reopen(lite, f.dir)
			if err != nil {
				t.Fatal(err)
			}
			closeA()
			f.save(t, tgtTitle, "src", persistence.LibraryStatusGood)
			f.age(t, tgtID, time.Now().Add(-30*time.Hour).Unix())
			f.suspect(t, tgtID)

			startParkedSweep(t, f, p)
			p.waitParked(t)
			if c.deleteSource {
				if err := f.ls.DeleteItem(tgtID); err != nil {
					t.Fatal(err)
				}
			}
			dbB := lite
			dbB.MigrateData = c.migrate
			closeOld, err := f.mgr.Reopen(dbB, dirB)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			// The superseded pools are retired only after the sweep has returned.
			t.Cleanup(func() {
				p.stop()
				closeOld()
			})
			before := f.item(t, tgtID)
			if string(before.NZBData) != c.wantNZB {
				t.Fatalf("precondition: destination row nzb = %q, want %q", before.NZBData, c.wantNZB)
			}
			p.release()
			p.waitDone(t)

			after := f.item(t, tgtID)
			if string(after.NZBData) != c.wantNZB || after.Status != before.Status || after.StatusReason != before.StatusReason || !after.LastVerifiedAt.Equal(before.LastVerifiedAt) {
				t.Fatalf("destination row changed by the stale verdict: %+v -> %+v", before, after)
			}
		})
	}
}

// A row stored with a negative stamp is selected like any stale row and must be
// refreshed or expired by its verdict, not selected again every sweep.
func TestSweepNegativeStoredStampIsWrittenBack(t *testing.T) {
	for _, exists := range []bool{true, false} {
		f := newSweepFixture(t, func([]byte) (bool, error) { return exists, nil })
		f.age(t, f.id, -1)
		f.sweep()
		got := f.get(t)
		if exists && time.Since(got.LastVerifiedAt) > time.Minute || !exists && got.Status != persistence.LibraryStatusBad {
			t.Fatalf("exists=%v: negative-stamp row not written back: %q %v", exists, got.Status, got.LastVerifiedAt)
		}
	}
}

// Shutdown begun mid-batch: the item being verified finishes, the rest of the
// batch is left for the next start rather than verified against a database
// that is about to close.
func TestSweepStopsBetweenItems(t *testing.T) {
	var calls atomic.Int32
	var f *sweepFixture
	f = newSweepFixture(t, func([]byte) (bool, error) {
		if calls.Add(1) == 1 {
			close(f.srv.stopCh)
		}
		return false, nil
	})
	secondID := f.save(t, sweepTestTitle+".Second", "second", persistence.LibraryStatusGood)
	f.age(t, secondID, time.Now().Add(-30*time.Hour).Unix())
	// A file on the NFS export aliases the first item; once it goes bad, the
	// sweep must still drop that alias even though it stopped right after.
	sqliteExec(t, f.dir, `INSERT INTO export_nodes (id, parent_id, name, kind, item_id, created_at, modified_at) VALUES (900001, 0, 'alias.mkv', 'file', ?, 1, 1)`, f.id)

	f.sweep()

	if calls.Load() != 1 {
		t.Fatalf("verified %d items after stop, want exactly the one in flight", calls.Load())
	}
	if got := f.item(t, secondID); got.Status != persistence.LibraryStatusGood {
		t.Fatalf("an item after the stop was marked %q", got.Status)
	}
	if got := f.get(t); got.Status != persistence.LibraryStatusBad {
		t.Fatalf("the in-flight item was marked %q, want its verdict applied", got.Status)
	}
	nodes, err := f.mgr.ExportStore().Nodes()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ItemID == f.id {
			t.Fatalf("alias of the bad item survived the stop: %+v", n)
		}
	}
}

// historyLevelCount counts log lines holding msg at the given level.
func historyLevelCount(level, msg string) int {
	n := 0
	for _, line := range logger.GetHistory() {
		if strings.Contains(line, "level="+level+" ") && strings.Contains(line, msg) {
			n++
		}
	}
	return n
}

// breakLibrarySchema makes the next library write fail like a failing live
// database would, after the snapshot was already selected.
func breakLibrarySchema(t *testing.T, f *sweepFixture) {
	t.Helper()
	sqliteExec(t, f.dir, `ALTER TABLE library_nzbs RENAME TO library_nzbs_broken`)
}

func TestSweepWritebackErrorLogLevel(t *testing.T) {
	const msg = "Library freshness sweep writeback failed"
	t.Run("a live database error is a warning", func(t *testing.T) {
		var f *sweepFixture
		f = newSweepFixture(t, func([]byte) (bool, error) { breakLibrarySchema(t, f); return true, nil })
		logger.Init("DEBUG")
		t.Cleanup(func() { logger.Init("ERROR") })
		warns, debugs := historyLevelCount("WARN", msg), historyLevelCount("DEBUG", msg)
		f.sweep()
		if got := historyLevelCount("WARN", msg) - warns; got != 1 {
			t.Fatalf("warnings for a live database error = %d, want 1", got)
		}
		if got := historyLevelCount("DEBUG", msg) - debugs; got != 0 {
			t.Fatalf("debug lines for a live database error = %d, want 0", got)
		}
	})
	t.Run("the same error after shutdown began is debug only", func(t *testing.T) {
		var f *sweepFixture
		f = newSweepFixture(t, func([]byte) (bool, error) {
			close(f.srv.stopCh)
			breakLibrarySchema(t, f)
			return true, nil
		})
		logger.Init("DEBUG")
		t.Cleanup(func() { logger.Init("ERROR") })
		warns, debugs := historyLevelCount("WARN", msg), historyLevelCount("DEBUG", msg)
		f.sweep()
		if got := historyLevelCount("WARN", msg) - warns; got != 0 {
			t.Fatalf("warnings after shutdown began = %d, want 0", got)
		}
		if got := historyLevelCount("DEBUG", msg) - debugs; got != 1 {
			t.Fatalf("debug lines after shutdown began = %d, want 1", got)
		}
	})
}

// sqliteInt reads one integer from the fixture's SQLite file.
func sqliteInt(t *testing.T, dir, query string, args ...any) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "streamnzb.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int64
	if err := db.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func (f *sweepFixture) token(t *testing.T, id string) string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.dir, "streamnzb.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var tok string
	if err := db.QueryRow(`SELECT row_token FROM library_nzbs WHERE id = ?`, id).Scan(&tok); err != nil {
		t.Fatalf("row_token %s: %v", id, err)
	}
	return tok
}

func (f *sweepFixture) stamp(t *testing.T, id string) int64 {
	t.Helper()
	return sqliteInt(t, f.dir, `SELECT last_verified_at FROM library_nzbs WHERE id = ?`, id)
}

func (f *sweepFixture) aliasOf(t *testing.T, id string) bool {
	t.Helper()
	nodes, err := f.mgr.ExportStore().Nodes()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.ItemID == id {
			return true
		}
	}
	return false
}

// playbackVerifies runs playback's real commit path: a direct-play session (no
// Release, the title only in ContentTitle) that has read past the good
// thresholds. commitGoodAttemptIfQualified records the attempt and flips the
// stored rows for the title to good via LibraryStore.MarkStatusByTitle, which
// stamps last_verified_at without touching the row's row_token. The
// details-URL variant of that good-mark (a session carrying a Release) is
// covered at the persistence layer; it is the same markStatusWhere writer.
func (f *sweepFixture) playbackVerifies(t *testing.T, title string) {
	t.Helper()
	sess := &session.Session{ID: "direct-sweep-regression", ContentTitle: title}
	sess.AddBytesRead(65 << 20)
	if !f.srv.commitGoodAttemptIfQualified(nil, sess, sess.ID, time.Now().Add(-21*time.Second), nil) {
		t.Fatal("playback did not commit the good verdict")
	}
}

// The sweep selects a stale row and parks in verification. Meanwhile playback
// verifies the same row. The sweep's older verdict must then be rejected, and
// leave the newer status, freshness and NFS alias alone. Without a playback
// in between the same verdict is applied (the controls).
func TestSweepVerdictOlderThanPlaybackVerificationIsRejected(t *testing.T) {
	const (
		markedBad = "Library freshness sweep marked release bad"
		completed = "Library freshness sweep completed"
		playback  = "sustained playback reached good threshold"
	)
	for _, start := range []string{persistence.LibraryStatusGood, persistence.LibraryStatusPending} {
		for _, exists := range []bool{false, true} {
			for _, playbackRuns := range []bool{true, false} {
				name := start + "/" + map[bool]string{false: "negative", true: "success"}[exists] + "/" + map[bool]string{true: "playback verified first", false: "control: nothing in between"}[playbackRuns]
				t.Run(name, func(t *testing.T) {
					var snapStamp, playbackStamp int64
					var token, aliasID string
					var markedBefore, completedBefore int
					f := sweepWithChange(t, func(f *sweepFixture) {
						logger.Init("DEBUG")
						t.Cleanup(func() { logger.Init("ERROR") })
						markedBefore, completedBefore = historyLevelCount("INFO", markedBad), historyLevelCount("INFO", completed)
						aliasID = f.id
						sqliteExec(t, f.dir, `INSERT INTO export_nodes (id, parent_id, name, kind, item_id, created_at, modified_at) VALUES (900001, 0, 'alias.mkv', 'file', ?, 1, 1)`, f.id)
						snapStamp, token = f.stamp(t, f.id), f.token(t, f.id)
						if !playbackRuns {
							return
						}
						f.playbackVerifies(t, sweepTestTitle)
						playbackStamp = f.stamp(t, f.id)
						if f.token(t, f.id) != token {
							t.Errorf("playback changed row_token")
						}
						if got := f.get(t); got.Status != persistence.LibraryStatusGood || playbackStamp <= snapStamp {
							t.Errorf("precondition: playback must leave a good row with a newer stamp: %q %d > %d", got.Status, playbackStamp, snapStamp)
						}
					}, func([]byte) (bool, error) { return exists, nil }, func(f *sweepFixture) {
						sqliteExec(t, f.dir, `UPDATE library_nzbs SET status = ? WHERE id = ?`, start, f.id)
					})

					got := f.get(t)
					marked := historyLevelCount("INFO", markedBad) - markedBefore
					done := historyLevelCount("INFO", completed) - completedBefore
					switch {
					case playbackRuns:
						if got.Status != persistence.LibraryStatusGood || got.StatusReason != playback || f.stamp(t, f.id) != playbackStamp || f.token(t, f.id) != token {
							t.Fatalf("rejected verdict changed the row: status=%q reason=%q stamp=%d (want %d)", got.Status, got.StatusReason, f.stamp(t, f.id), playbackStamp)
						}
						if marked != 0 || done != 0 || !f.aliasOf(t, aliasID) {
							t.Fatalf("a rejected verdict was acted on: marked-bad logs=%d completed logs=%d alias kept=%v", marked, done, f.aliasOf(t, aliasID))
						}
					case !exists:
						if got.Status != persistence.LibraryStatusBad || marked != 1 || f.aliasOf(t, aliasID) {
							t.Fatalf("control: unchanged snapshot's bad verdict: status=%q marked-bad logs=%d alias kept=%v", got.Status, marked, f.aliasOf(t, aliasID))
						}
					default:
						if f.stamp(t, f.id) <= snapStamp || done != 1 {
							t.Fatalf("control: unchanged snapshot's success verdict: stamp=%d (was %d) completed logs=%d", f.stamp(t, f.id), snapStamp, done)
						}
					}
				})
			}
		}
	}
}

// The empty / undecodable NZB branch makes no provider call, so the second item
// of a batch is used to park the sweep: while the first is in verification,
// another operation refreshes the second. The raw UPDATE stands in for that
// refresh (a distinct stamp, which a same-second playback commit cannot give);
// the persistence suite covers the production good-mark for this branch.
func TestSweepEmptyPayloadBumpDoesNotOverwriteIntermediateRefresh(t *testing.T) {
	for name, blob := range map[string][]byte{"empty": {}, "invalid gzip": []byte("not gzip")} {
		t.Run(name, func(t *testing.T) {
			var emptyID string
			refreshed := time.Now().Add(-30 * time.Minute).Unix()
			f := sweepWithChange(t, func(f *sweepFixture) {
				f.age(t, emptyID, refreshed)
			}, func([]byte) (bool, error) { return true, nil }, func(f *sweepFixture) {
				emptyID = f.save(t, sweepTestTitle+".Empty", "x", persistence.LibraryStatusGood)
				sqliteExec(t, f.dir, `UPDATE library_nzbs SET nzb_data = ? WHERE id = ?`, blob, emptyID)
				f.age(t, emptyID, time.Now().Add(-30*time.Hour).Unix()) // after f.id (-48h): selected second
			})
			if got := f.stamp(t, emptyID); got != refreshed {
				t.Fatalf("the sweep's freshness bump overwrote the newer refresh: %d, want %d", got, refreshed)
			}
		})
	}
}

// A fatal assertion (t.Fatal) ends the test goroutine with runtime.Goexit, which
// still runs deferred calls and cleanups. stop must release and join the parked
// sweep whichever way the test goroutine leaves, and must not return while the
// worker is still running: cleanup that goes on to restore the database or retire
// pools after stop returns would otherwise do so under a live worker.
func TestParkedSweepIsReleasedAndJoinedOnEveryExitPath(t *testing.T) {
	exits := map[string]func(){
		"normal return":            func() {},
		"fatal assertion (Goexit)": runtime.Goexit,
		"panic":                    func() { panic("assertion blew up") },
	}
	for name, exit := range exits {
		t.Run(name, func(t *testing.T) {
			p := newParkedSweep()
			var finished atomic.Bool
			p.start(func() { p.park(); finished.Store(true) })

			exited := make(chan struct{})
			go func() { // stands in for the test goroutine
				defer close(exited)
				defer func() { _ = recover() }()
				defer p.stop() // what startParkedSweep registers with t.Cleanup
				<-p.selected   // parked inside verification
				exit()
			}()
			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				t.Fatal("the test goroutine never unwound")
			}
			if !finished.Load() {
				t.Fatal("the sweep was left parked")
			}
			p.stop() // stopping again is harmless
			p.park() // a later verification neither blocks nor double-closes
		})
	}
}

// stop returns only once the worker has exited, however long the worker keeps
// running after it is released. The worker is held after the release by a gate
// the test controls, so "stop is still waiting" is observed, not timed.
func TestParkedSweepStopWaitsForALiveWorker(t *testing.T) {
	p := newParkedSweep()
	afterRelease := make(chan struct{}) // closed by the worker once it is past the gate
	hold := make(chan struct{})         // keeps the worker running after release
	p.start(func() { p.park(); close(afterRelease); <-hold })

	<-p.selected
	stopped := make(chan struct{})
	go func() { p.stop(); close(stopped) }()

	<-afterRelease // released, and still running: it cannot have exited
	select {
	case <-stopped:
		t.Fatal("stop returned while the worker was still running")
	default:
	}
	close(hold)
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop did not return after the worker exited")
	}
}

// recordingVerifier answers every check with exists and notes what was asked.
type recordingVerifier struct {
	exists bool
	nzbs   []string
	every  []bool
}

func (v *recordingVerifier) VerifyLibraryNZB(_ context.Context, nzb []byte, _ *session.AvailReportMeta, everyArticle bool) (bool, error) {
	v.nzbs, v.every = append(v.nzbs, string(nzb)), append(v.every, everyArticle)
	return v.exists, nil
}

func TestSweepRemovesOnlyAfterASecondFullCheck(t *testing.T) {
	f := newSweepFixture(t, nil)
	f.export(t, f.id)
	sqliteExec(t, f.dir, `UPDATE library_nzbs SET missing_since = 0, pinned = 1`)
	v := &recordingVerifier{}

	f.srv.sweepStaleLibraryItems(time.Hour, v)
	if got := f.get(t); got.Status != persistence.LibraryStatusGood || got.MissingSince.IsZero() || !f.aliasOf(t, f.id) {
		t.Fatalf("first miss: status=%q missing=%v exported=%v, want only a mark", got.Status, got.MissingSince, f.aliasOf(t, f.id))
	}
	f.srv.sweepStaleLibraryItems(time.Hour, v)
	if len(v.every) != 1 || v.every[0] {
		t.Fatalf("checks = %v, want one sampled check and none before the wait is over", v.every)
	}

	f.suspect(t, f.id)
	f.srv.sweepStaleLibraryItems(time.Hour, v)
	if len(v.every) != 2 || !v.every[1] {
		t.Fatalf("checks = %v, want the second to cover every article", v.every)
	}
	if got := f.get(t); got.Status != persistence.LibraryStatusBad || f.aliasOf(t, f.id) {
		t.Fatalf("confirmed miss: status=%q exported=%v, want bad and gone", got.Status, f.aliasOf(t, f.id))
	}
}

func TestSweepClearsTheMarkWhenArticlesAreBack(t *testing.T) {
	f := newSweepFixture(t, func([]byte) (bool, error) { return true, nil })
	f.sweep()
	if got := f.get(t); got.Status != persistence.LibraryStatusGood || !got.MissingSince.IsZero() {
		t.Fatalf("status=%q missing=%v, want good and unmarked", got.Status, got.MissingSince)
	}
}

func TestSweepRemovesNothingWhenMuchOfTheLibraryIsMissing(t *testing.T) {
	f := newSweepFixture(t, func([]byte) (bool, error) { return false, nil })
	ids, nzb := []string{f.id}, ""
	for i := range 4 {
		title := fmt.Sprintf("Other.%d.2020.1080p-GRP", i)
		// Releases are told apart by their compressed size, so the content must
		// not compress away.
		for j := range 2 {
			nzb += fmt.Sprintf("%x", sha256.Sum256([]byte{byte(i), byte(j)}))
		}
		id := f.save(t, title, nzb, persistence.LibraryStatusGood)
		f.suspect(t, id)
		ids = append(ids, id)
	}
	f.sweep()
	for _, id := range ids {
		if got := f.item(t, id); got.Status != persistence.LibraryStatusGood || time.Since(got.MissingSince) > time.Minute {
			t.Fatalf("%s: status=%q missing=%v, want kept and waiting again", id, got.Status, got.MissingSince)
		}
	}
}

func TestSweepChecksTheRestOfAPackNext(t *testing.T) {
	f := newSweepFixture(t, nil)
	sqliteExec(t, f.dir, `UPDATE library_nzbs SET missing_since = 0`)
	f.saveSibling(t)
	v := &recordingVerifier{}
	if !f.srv.sweepStaleLibraryItems(time.Hour, v) {
		t.Fatal("the pack's other file was not made due")
	}
	if f.srv.sweepStaleLibraryItems(time.Hour, v) {
		t.Fatal("still more to do after both files were found missing")
	}
	if len(v.nzbs) != 2 {
		t.Fatalf("checked %d files, want both", len(v.nzbs))
	}
}

type failingStream struct{ err error }

func (s failingStream) Read([]byte) (int, error)       { return 0, s.err }
func (s failingStream) Seek(int64, int) (int64, error) { return 0, nil }
func (s failingStream) Close() error                   { return nil }

func TestLibraryReadFailureMarksOnlyMissingArticles(t *testing.T) {
	gone := fmt.Errorf("read: %w", playback.ErrFirstSegmentUnavailable)
	for _, c := range []struct {
		name  string
		err   error
		sweep bool
		want  bool
	}{
		{"articles gone", gone, true, true},
		{"sweep disabled", gone, false, false},
		{"end of file", io.EOF, true, false},
		{"cancelled", context.Canceled, true, false},
		{"timeout", context.DeadlineExceeded, true, false},
		{"other error", errors.New("connection reset"), true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSweepFixture(t, nil)
			sqliteExec(t, f.dir, `UPDATE library_nzbs SET missing_since = 0`)
			f.saveSibling(t)
			if c.sweep {
				f.srv.libraryRecheck = make(chan struct{}, 1)
			}
			file := &LibraryFile{ReadSeekCloser: failingStream{c.err}, readFailed: func(err error) {
				f.srv.noteLibraryReadFailure(f.id, sweepTestTitle, err)
			}}
			for range 2 {
				if _, err := file.Read(make([]byte, 1)); !errors.Is(err, c.err) {
					t.Fatalf("read error = %v", err)
				}
			}
			got := f.get(t)
			if got.Status != persistence.LibraryStatusGood || got.MissingSince.IsZero() == c.want {
				t.Fatalf("status=%q missing=%v, want marked=%v", got.Status, got.MissingSince, c.want)
			}
			if woken := len(f.srv.libraryRecheck) == 1; woken != c.want {
				t.Fatalf("sweep woken = %v, want %v", woken, c.want)
			}
		})
	}
}

// One failed play takes an ordinary row out at once, but not a file another
// application imported.
func TestFailedPlayDoesNotRemoveAnExportedRow(t *testing.T) {
	gone := fmt.Errorf("probe: %w", playback.ErrFirstSegmentUnavailable)
	for _, c := range []struct {
		name            string
		err             error
		exported, sweep bool
		wantStatus      string
	}{
		{"exported", gone, true, true, persistence.LibraryStatusGood},
		{"not exported", gone, false, true, persistence.LibraryStatusBad},
		{"exported, sweep disabled", gone, true, false, persistence.LibraryStatusBad},
		{"exported, other failure", errors.New("no playable media"), true, true, persistence.LibraryStatusBad},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSweepFixture(t, nil)
			sqliteExec(t, f.dir, `UPDATE library_nzbs SET missing_since = 0, details_url = 'https://indexer.example/1'`)
			if c.exported {
				f.export(t, f.id)
			}
			if c.sweep {
				f.srv.libraryRecheck = make(chan struct{}, 1)
			}
			sess := &session.Session{ID: "failed-play"}
			sess.SetRelease(&release.Release{Title: sweepTestTitle, DetailsURL: "https://indexer.example/1"})
			f.srv.sessionManager = session.NewManager(nil, time.Minute)
			t.Cleanup(f.srv.sessionManager.Shutdown)
			f.srv.reportBadReleaseOutcome(sess, c.err, true, false)
			got := f.get(t)
			if got.Status != c.wantStatus || got.MissingSince.IsZero() == (c.wantStatus == persistence.LibraryStatusGood) {
				t.Fatalf("status=%q missing=%v, want %q", got.Status, got.MissingSince, c.wantStatus)
			}
			if kept := f.aliasOf(t, f.id); kept != (c.wantStatus == persistence.LibraryStatusGood) {
				t.Fatalf("still exported = %v", kept)
			}
		})
	}
}
