package persistence

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

// A cancelled context reads and writes nothing, and a read that finds a row
// still hands nothing to a caller whose context has ended. Cancelling one
// request leaves the row for the next.
func TestMetadataCacheContextForms(t *testing.T) {
	store := openTestManager(t).MetadataCacheStore()
	if err := store.PutContext(context.Background(), "tmdb", "/a?", []byte(`{"v":1}`), time.Hour); err != nil {
		t.Fatal(err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()

	if body, ok, err := store.GetContext(done, "tmdb", "/a?"); ok || body != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("done context read: %q %v %v", body, ok, err)
	}
	if err := store.PutContext(done, "tmdb", "/b?", []byte(`{"v":2}`), time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("done context write: %v", err)
	}
	if err := store.PurgeExpiredContext(done); !errors.Is(err, context.Canceled) {
		t.Fatalf("done context purge: %v", err)
	}
	if err := store.EnforceRowCapContext(done, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("done context cap: %v", err)
	}
	if store.Count() != 1 {
		t.Fatalf("a done context changed the table: %d rows", store.Count())
	}
	if body, ok, err := store.GetContext(context.Background(), "tmdb", "/a?"); err != nil || !ok || string(body) != `{"v":1}` {
		t.Fatalf("the row did not survive an abandoned read: %q %v %v", body, ok, err)
	}
	// The plain forms are the same operations under a background context.
	store.Put("tmdb", "/c?", []byte(`c`), time.Hour)
	if body, ok := store.Get("tmdb", "/c?"); !ok || string(body) != "c" {
		t.Fatalf("plain read: %q %v", body, ok)
	}
}

// A sweep a context ended did not happen: the gate that spaces sweeps apart is
// put back, so the next write after it sweeps instead of waiting a quarter hour.
func TestMetadataCacheAbandonedSweepIsRetried(t *testing.T) {
	store := openTestManager(t).MetadataCacheStore()
	store.lastSweepMs.Store(0)
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.maybeSweep(done, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned sweep: %v", err)
	}
	if got := store.lastSweepMs.Load(); got != 0 {
		t.Fatalf("an abandoned sweep closed the gate: lastSweepMs=%d", got)
	}
	if err := store.maybeSweep(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if store.lastSweepMs.Load() == 0 {
		t.Fatal("a sweep that ran did not close the gate")
	}
}

// The store has no in-process lock of its own any more, so concurrent readers,
// writers and sweeps must still agree; run under -race.
func TestMetadataCacheConcurrentUse(t *testing.T) {
	store := openTestManager(t).MetadataCacheStore()
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				key := "/k" + string(rune('a'+i%7)) + "?"
				store.Put("tmdb", key, []byte(`{"w":1}`), time.Hour)
				if body, ok := store.Get("tmdb", key); ok && string(body) != `{"w":1}` {
					t.Errorf("read %q", body)
				}
				if i%10 == 0 {
					store.PurgeExpired()
					store.EnforceRowCap(5)
				}
			}
		}()
	}
	wg.Wait()
}

// Against a real SQLite writer lock — held by another handle for the whole
// test, with a busy timeout so long that only the context can end the wait — a
// write, a purge and a row-cap sweep all return when their context is
// cancelled, and none leaves a row behind.
func TestMetadataCacheWritesEndWithTheirContextOnARealLock(t *testing.T) {
	dir := t.TempDir()
	m, err := newManager(Settings{Backend: BackendSQLite}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if m.backend != BackendSQLite {
		t.Skip("the writer lock under test is SQLite's")
	}
	dsn := filepath.Join(dir, dbFilename) + "?_pragma=busy_timeout(600000)&_pragma=journal_mode(WAL)"
	open := func() *sql.DB {
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	db, wdb, holder := open(), open(), open()
	wdb.SetMaxOpenConns(1)
	store := NewMetadataCacheStore(newConnRef(db, sqliteDialect{}), newConnRef(wdb, sqliteDialect{}))

	// Another handle takes the database's write lock and keeps it.
	lock, err := holder.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = lock.ExecContext(context.Background(), "ROLLBACK")
		_ = lock.Close()
	})

	ops := map[string]func(context.Context) error{
		"put": func(ctx context.Context) error {
			return store.PutContext(ctx, "tmdb", "/blocked?", []byte(`b`), time.Hour)
		},
		"purge": store.PurgeExpiredContext,
		"cap":   func(ctx context.Context) error { return store.EnforceRowCapContext(ctx, 1) },
	}
	for name, op := range ops {
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() { result <- op(ctx) }()
		// Wait until the statement holds the write connection, that is, is in
		// the database waiting for the lock; this is a state, not a delay.
		guard := time.After(30 * time.Second)
		for wdb.Stats().InUse == 0 {
			select {
			case err := <-result:
				t.Fatalf("%s returned before it was cancelled, with the lock held: %v", name, err)
			case <-guard:
				t.Fatalf("%s never reached the database", name)
			default:
				runtime.Gosched()
			}
		}
		cancel()
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: err %v, want context.Canceled", name, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not return when its context was cancelled", name)
		}
	}

	// The lock is released: nothing the abandoned writes began was applied, and
	// the store is usable by the next request.
	if _, err := lock.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if n := store.Count(); n != 0 {
		t.Fatalf("an abandoned write left %d rows", n)
	}
	if err := store.PutContext(context.Background(), "tmdb", "/after?", []byte(`a`), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.GetContext(context.Background(), "tmdb", "/after?"); !ok {
		t.Fatal("the store did not recover after the lock was released")
	}
}

// State reads and writes under a cancelled context (a TVDB token read or
// invalidation for a request that has ended) touch nothing: the read finds
// nothing and the write leaves the stored value as it was.
func TestStateContextForms(t *testing.T) {
	m := openTestManager(t)
	if err := m.SetContext(context.Background(), "state-ctx", "kept"); err != nil {
		t.Fatal(err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	var got string
	if found, err := m.GetContext(done, "state-ctx", &got); found || !errors.Is(err, context.Canceled) {
		t.Fatalf("done context read: %v %v %q", found, err, got)
	}
	if err := m.SetContext(done, "state-ctx", "replaced"); !errors.Is(err, context.Canceled) {
		t.Fatalf("done context write: %v", err)
	}
	if found, err := m.Get("state-ctx", &got); !found || err != nil || got != "kept" {
		t.Fatalf("stored value after a done write: %v %v %q", found, err, got)
	}
}
