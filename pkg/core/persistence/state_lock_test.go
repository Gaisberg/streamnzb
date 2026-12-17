package persistence

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// tokenKey is the row the TVDB client keeps its token in.
const tokenKey = "tvdb_token"

// waitAnswer is what a read run under a watchdog answered, or that it did not
// answer within the watchdog's time (the lock it waits for is then released
// by the caller, so the read finishes and nothing is left running).
func waitAnswer(t *testing.T, read func() error) (err error, answered bool) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case err := <-done:
		return err, true
	case <-time.After(5 * time.Second):
		t.Cleanup(func() { <-done })
		return nil, false
	}
}

// A request waiting for the manager's lock behind a writer leaves when its
// context ends, with nothing held: the token read and the token write give up,
// and the lock still serves everyone after.
func TestStateLockAdmissionEndsWithTheContext(t *testing.T) {
	m := openTestManager(t)
	if err := m.Set(tokenKey, "kept"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock() // a writer that does not let go
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var got string
	err, answered := waitAnswer(t, func() error {
		_, err := m.GetContext(ctx, tokenKey, &got)
		return err
	})
	if !answered {
		m.mu.Unlock()
		t.Fatal("the token read waited for the writer, past its context")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("token read behind a writer: %v", err)
	}
	if err, answered := waitAnswer(t, func() error { return m.SetContext(ctx, tokenKey, "replaced") }); !answered || !errors.Is(err, context.DeadlineExceeded) {
		m.mu.Unlock()
		t.Fatalf("token write behind a writer: answered=%v %v", answered, err)
	}
	m.mu.Unlock()
	if found, err := m.Get(tokenKey, &got); !found || err != nil || got != "kept" {
		t.Fatalf("after the writer: %v %v %q", found, err, got)
	}
	if err := m.SetContext(context.Background(), tokenKey, "next"); err != nil {
		t.Fatalf("the lock was left held: %v", err)
	}
}

// The case behind it, on PostgreSQL: another connection holds the token row,
// a write of the token is stuck on that row while holding the manager's lock,
// and a token read whose context ends returns while the row is still held.
func TestStateTokenReadReturnsDuringPostgresRowLock(t *testing.T) {
	db := suiteDB(t)
	if db.settings.Backend != BackendPostgres {
		t.Skip("needs " + testPostgresDSNEnv)
	}
	m := db.open(t)
	t.Cleanup(func() { _ = m.Close() })
	if err := m.Set(tokenKey, "old"); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("pgx", db.settings.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = tx.Rollback()
		}
	}
	t.Cleanup(release)
	if _, err := tx.Exec(`UPDATE kv SET value = value WHERE key = $1`, tokenKey); err != nil {
		t.Fatal(err)
	}

	var writerErr error
	writerDone := make(chan struct{})
	go func() { writerErr = m.Set(tokenKey, "new"); close(writerDone) }()
	t.Cleanup(func() { release(); <-writerDone })
	// The writer holds the manager's lock once its statement waits on the row.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := other.QueryRow(`SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid WHERE NOT l.granted AND a.query LIKE '%INSERT INTO kv%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the token write never waited on the row lock")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var got string
	err, answered := waitAnswer(t, func() error {
		_, err := m.GetContext(ctx, tokenKey, &got)
		return err
	})
	if !answered {
		release()
		t.Fatal("the token read waited for the database row lock to be released")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("token read during the row lock: %v", err)
	}
	select {
	case <-writerDone:
		t.Fatalf("the row lock was released before the read returned (writer: %v)", writerErr)
	default:
	}

	release()
	<-writerDone
	if writerErr != nil {
		t.Fatalf("writer after the row lock: %v", writerErr)
	}
	if found, err := m.Get(tokenKey, &got); !found || err != nil || got != "new" {
		t.Fatalf("after the row lock: %v %v %q", found, err, got)
	}
}
