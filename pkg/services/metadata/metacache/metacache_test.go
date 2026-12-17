package metacache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
)

// TestCacheSurvivesInstanceRebuild is the reload scenario: metadata clients are
// rebuilt on config reload, so a fresh Cache over the same persistent store
// must still hit entries the previous instance wrote.
func TestCacheSurvivesInstanceRebuild(t *testing.T) {
	sm, err := persistence.GetManager(t.TempDir())
	if err != nil {
		t.Fatalf("open persistence manager: %v", err)
	}
	// Close before TempDir cleanup: Windows cannot delete an open SQLite file.
	t.Cleanup(func() { _ = sm.Close() })

	first := New(sm.MetadataCacheStore(), "tmdb")
	first.Put("/movie/603?", []byte(`body`), time.Hour)

	rebuilt := New(sm.MetadataCacheStore(), "tmdb")
	got, ok := rebuilt.Get("/movie/603?")
	if !ok || string(got) != "body" {
		t.Fatalf("expected L2 hit after instance rebuild, got %q ok=%v", got, ok)
	}
}

func TestCacheNilStoreIsInMemoryOnly(t *testing.T) {
	c := New(nil, "tmdb")
	c.Put("/k?", []byte(`v`), time.Hour)
	if got, ok := c.Get("/k?"); !ok || string(got) != "v" {
		t.Fatalf("expected in-memory hit, got %q ok=%v", got, ok)
	}

	// A second instance shares nothing without a store.
	if _, ok := New(nil, "tmdb").Get("/k?"); ok {
		t.Fatal("nil-store caches must not share entries")
	}
}

func TestCacheExpiry(t *testing.T) {
	c := New(nil, "tmdb")
	c.Put("/k?", []byte(`v`), time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	if _, ok := c.Get("/k?"); ok {
		t.Fatal("expired L1 entry must miss")
	}
}

func TestCacheNilReceiver(t *testing.T) {
	var c *Cache
	c.Put("/k?", []byte(`v`), time.Hour)
	if _, ok := c.Get("/k?"); ok {
		t.Fatal("nil cache must miss")
	}
}

// backend is the persistent layer on the database this run targets: a
// throwaway schema on the server STREAMNZB_TEST_POSTGRES_DSN names, or SQLite.
// lockWrites makes every write to the table wait until the returned release is
// called, while reads go on, on either database.
type backend struct {
	store      *persistence.MetadataCacheStore
	lockWrites func(t *testing.T) (release func())
}

func openBackend(t *testing.T) backend {
	t.Helper()
	dir := t.TempDir()
	dsn := ""
	if base := strings.TrimSpace(os.Getenv("STREAMNZB_TEST_POSTGRES_DSN")); base != "" {
		admin, err := sql.Open("pgx", base)
		if err != nil {
			t.Fatal(err)
		}
		schema := fmt.Sprintf("snzb_mc_%d_%d", time.Now().UnixNano(), os.Getpid())
		if _, err := admin.Exec(`CREATE SCHEMA "` + schema + `"`); err != nil {
			admin.Close()
			t.Fatalf("create schema on STREAMNZB_TEST_POSTGRES_DSN: %v", err)
		}
		t.Cleanup(func() {
			_, _ = admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
			admin.Close()
		})
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		dsn = base + sep + "search_path=" + schema
		persistence.Configure(persistence.Settings{Backend: persistence.BackendPostgres, DSN: dsn})
	}
	sm, err := persistence.GetManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Close before TempDir cleanup: Windows cannot delete an open SQLite file.
	t.Cleanup(func() { _ = sm.Close() })
	return backend{store: sm.MetadataCacheStore(), lockWrites: func(t *testing.T) func() {
		t.Helper()
		var holder *sql.DB
		var err error
		stmt := "BEGIN IMMEDIATE"
		if dsn != "" {
			holder, err = sql.Open("pgx", dsn)
			stmt = "BEGIN"
		} else {
			holder, err = sql.Open("sqlite", filepath.Join(dir, "streamnzb.db")+"?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)")
		}
		if err != nil {
			t.Fatal(err)
		}
		lock, err := holder.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lock.ExecContext(context.Background(), stmt); err != nil {
			t.Fatalf("hold the writer lock: %v", err)
		}
		if dsn != "" {
			if _, err := lock.ExecContext(context.Background(), `LOCK TABLE metadata_cache IN EXCLUSIVE MODE`); err != nil {
				t.Fatalf("lock the table: %v", err)
			}
		}
		var once sync.Once
		release := func() {
			once.Do(func() {
				_, _ = lock.ExecContext(context.Background(), "ROLLBACK")
				lock.Close()
				holder.Close()
			})
		}
		t.Cleanup(release)
		return release
	}}
}

func openStore(t *testing.T) *persistence.MetadataCacheStore { return openBackend(t).store }

// The latest write to a key stands, in both layers, and a cold memory layer
// reads what the database holds.
func TestLatestWriteStands(t *testing.T) {
	store := openStore(t)
	c := New(store, "tmdb")
	c.Put("/k?", []byte("first"), time.Hour)
	c.Put("/k?", []byte("second"), time.Hour)
	if got, _ := c.Get("/k?"); string(got) != "second" {
		t.Fatalf("memory holds %q", got)
	}
	if got, _ := New(store, "tmdb").Get("/k?"); string(got) != "second" {
		t.Fatalf("a cold cache reads %q from the database", got)
	}
}

// eventually waits, without a fixed delay, for cond to hold: it yields and
// looks again until a generous bound that only a failing test reaches.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
		runtime.Gosched()
	}
}

// Memory is published before the database, as the cache always did, so a write
// that is slow in the database cannot, when it finishes, put an older body over
// a newer one other writers stored meanwhile. The database is held, so every
// write waits in it: the older body (unrated) is in memory first, the newer
// (restrictive) replaces it, and what the database does afterwards, in
// whichever order its writes are let through, does not touch memory. It uses
// only Put and Get, which the cache had before, so it runs against the base.
func TestSlowDatabaseWriteCannotPutAnOlderBodyOverANewerOne(t *testing.T) {
	be := openBackend(t)
	c := New(be.store, "tmdb")
	release := be.lockWrites(t)

	stale, restrictive := []byte(`{"results":[]}`), []byte(`{"results":[{"rating":"R"}]}`)
	written := make(chan struct{}, 2)
	put := func(body []byte) {
		go func() { c.Put("/movie/1/release_dates?", body, time.Hour); written <- struct{}{} }()
	}
	holds := func(want []byte) func() bool {
		return func() bool { got, ok := c.Get("/movie/1/release_dates?"); return ok && string(got) == string(want) }
	}
	put(stale)
	eventually(t, "the older body reaching memory while the database is held", holds(stale))
	put(restrictive)
	eventually(t, "the newer body reaching memory while the database is held", holds(restrictive))
	release()
	<-written
	<-written
	if got, _ := c.Get("/movie/1/release_dates?"); string(got) != string(restrictive) {
		t.Fatalf("memory holds %q after the database writes finished", got)
	}
}

// A request whose context has ended reads nothing and writes nothing, in
// either layer, and is told so; the entry another request wrote is untouched.
func TestEndedContextReadsAndWritesNothing(t *testing.T) {
	for name, store := range map[string]*persistence.MetadataCacheStore{"memory only": nil, "persistent": openStore(t)} {
		t.Run(name, func(t *testing.T) {
			c := New(store, "tmdb")
			c.Put("/kept?", []byte("kept"), time.Hour)
			done, cancel := context.WithCancel(context.Background())
			cancel()
			if err := c.PutContext(done, "/ended?", []byte("late"), time.Hour); !errors.Is(err, context.Canceled) {
				t.Fatalf("write: %v", err)
			}
			if _, ok := c.Get("/ended?"); ok {
				t.Fatal("an ended request wrote to memory")
			}
			if store != nil {
				if got, _ := store.Get("tmdb", "/ended?"); got != nil {
					t.Fatalf("an ended request wrote %q to the database", got)
				}
			}
			if body, ok, err := c.GetContext(done, "/kept?"); !errors.Is(err, context.Canceled) || ok || body != nil {
				t.Fatalf("read: %q %v %v", body, ok, err)
			}
			if got, _ := c.Get("/kept?"); string(got) != "kept" {
				t.Fatalf("another request's entry was disturbed: %q", got)
			}
		})
	}
}

// A write whose request ends while the database holds it up returns promptly
// with the request's error, on either database, and does not go on waiting for
// the lock; memory has the body, as Put has always left it, and the database
// does not.
func TestWriteAbandonedInTheDatabaseReturnsTheContextError(t *testing.T) {
	be := openBackend(t)
	c := New(be.store, "tmdb")
	c.Put("/k?", []byte("first"), time.Hour)
	be.lockWrites(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	began := time.Now()
	if err := c.PutContext(ctx, "/k?", []byte("second"), time.Hour); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the abandoned write reported %v", err)
	}
	if waited := time.Since(began); waited > 3*time.Second {
		t.Fatalf("the write went on waiting for the database for %v after its context ended", waited)
	}
	if got, _ := be.store.Get("tmdb", "/k?"); string(got) != "first" {
		t.Fatalf("the database holds %q", got)
	}
}

// Exclusive never runs fn for a caller whose context has already ended, and
// leaves the key free for the next caller.
func TestExclusiveSkipsEndedCallers(t *testing.T) {
	c := New(nil, "test")
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	if err := c.Exclusive(ended, "k", func() error { ran = true; return nil }); !errors.Is(err, context.Canceled) || ran {
		t.Fatalf("err %v, ran %v", err, ran)
	}
	if err := c.Exclusive(context.Background(), "k", func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("next caller: err %v, ran %v", err, ran)
	}
}
