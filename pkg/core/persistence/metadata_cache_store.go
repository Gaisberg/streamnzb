package persistence

import (
	"context"
	"strings"
	"sync/atomic"
	"time"
)

// MetadataCacheStore persists metadata API responses (TMDB, Kitsu, TVMaze, ...)
// keyed by (source, request path). The in-memory client caches are rebuilt on
// every config reload and lost on restart, so without this every reload re-burns
// provider quota for content that was already resolved. Rows carry a TTL; the
// table is a rebuildable cache, deliberately excluded from backend-switch
// imports like anime_mappings.
//
// Only successful (HTTP 200) bodies are stored, mirroring the in-memory client
// caches. Bodies are gzipped: metadata JSON compresses well and the table is
// written on every upstream fetch.
//
// Every operation has a Context form that a request can abandon: a read, a
// write or a sweep waiting on a database lock returns when its context ends,
// and what it was doing is not half-applied (one statement, atomic in the
// database). The plain forms run with a background context. There is no
// in-process lock in front of the database: SQLite writers already queue on
// the single-connection write handle, readers use the WAL, and neither wait
// can be abandoned from behind a sync.Mutex.
type MetadataCacheStore struct {
	db  *connRef // shared read handle
	wdb *connRef // write handle
	// lastSweepMs gates the opportunistic expiry sweep so a burst of writes
	// does not re-scan the table on every Put.
	lastSweepMs atomic.Int64
}

const (
	// metadataCacheRowCap bounds the table. SQLite never returns free pages to
	// the OS (no VACUUM anywhere in this codebase), so an unbounded cache would
	// grow the database file forever.
	metadataCacheRowCap = 20000
	// metadataCacheSweepInterval is the minimum spacing between opportunistic
	// sweeps triggered by Put.
	metadataCacheSweepInterval = 15 * time.Minute
)

func NewMetadataCacheStore(db, wdb *connRef) *MetadataCacheStore {
	return &MetadataCacheStore{db: db, wdb: wdb}
}

// Get returns the cached body for (source, key) if present and unexpired.
func (ms *MetadataCacheStore) Get(source, key string) ([]byte, bool) {
	body, ok, _ := ms.GetContext(context.Background(), source, key)
	return body, ok
}

// GetContext is Get that gives up when ctx ends: err is then ctx's error and
// the row, even one that was read, is not returned. A miss and a database
// error are both (nil, false, nil), as in Get.
func (ms *MetadataCacheStore) GetContext(ctx context.Context, source, key string) ([]byte, bool, error) {
	source, key = strings.TrimSpace(source), strings.TrimSpace(key)
	if ms == nil || ms.db == nil || source == "" || key == "" {
		return nil, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	var compressed []byte
	row := ms.db.QueryRowContext(ctx,
		`SELECT body FROM metadata_cache WHERE source = ? AND cache_key = ? AND expires_at > ?`,
		source, key, time.Now().UnixMilli(),
	)
	if err := row.Scan(&compressed); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, ctxErr
		}
		return nil, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	body, err := DecompressNZB(compressed)
	if err != nil || len(body) == 0 {
		return nil, false, nil
	}
	return body, true, nil
}

// Put stores (or refreshes) the body for (source, key) with the given TTL.
func (ms *MetadataCacheStore) Put(source, key string, body []byte, ttl time.Duration) {
	_ = ms.PutContext(context.Background(), source, key, body, ttl)
}

// PutContext is Put that gives up when ctx ends, returning ctx's error. A
// write the database refuses is dropped, as in Put: the cache is rebuildable.
// The latest write to a key stands.
func (ms *MetadataCacheStore) PutContext(ctx context.Context, source, key string, body []byte, ttl time.Duration) error {
	source, key = strings.TrimSpace(source), strings.TrimSpace(key)
	if ms == nil || ms.db == nil || source == "" || key == "" || len(body) == 0 || ttl <= 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	compressed, err := compressNZB(body)
	if err != nil {
		return nil
	}
	now := time.Now()
	_, err = ms.wdb.ExecContext(ctx, `
		INSERT INTO metadata_cache (source, cache_key, body, fetched_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(source, cache_key) DO UPDATE SET
			body = excluded.body,
			fetched_at = excluded.fetched_at,
			expires_at = excluded.expires_at
	`, source, key, compressed, now.UnixMilli(), now.Add(ttl).UnixMilli())
	if ctxErr := ctx.Err(); ctxErr != nil && err != nil {
		return ctxErr
	}
	return ms.maybeSweep(ctx, now)
}

// maybeSweep runs the expiry/row-cap sweep at most once per sweep interval. A
// sweep that ctx ended does not count as run: the interval gate is put back,
// so the next write after it tries again.
func (ms *MetadataCacheStore) maybeSweep(ctx context.Context, now time.Time) error {
	last := ms.lastSweepMs.Load()
	if now.UnixMilli()-last < metadataCacheSweepInterval.Milliseconds() {
		return nil
	}
	if !ms.lastSweepMs.CompareAndSwap(last, now.UnixMilli()) {
		return nil
	}
	err := ms.PurgeExpiredContext(ctx)
	if err == nil {
		err = ms.EnforceRowCapContext(ctx, metadataCacheRowCap)
	}
	if err != nil {
		ms.lastSweepMs.CompareAndSwap(now.UnixMilli(), last)
	}
	return err
}

// PurgeExpired drops entries past their TTL; safe to call opportunistically.
func (ms *MetadataCacheStore) PurgeExpired() {
	_ = ms.PurgeExpiredContext(context.Background())
}

// PurgeExpiredContext is PurgeExpired that gives up when ctx ends, returning
// ctx's error.
func (ms *MetadataCacheStore) PurgeExpiredContext(ctx context.Context) error {
	if ms == nil || ms.db == nil {
		return nil
	}
	_, err := ms.wdb.ExecContext(ctx, `DELETE FROM metadata_cache WHERE expires_at <= ?`, time.Now().UnixMilli())
	return ctxError(ctx, err)
}

// EnforceRowCap deletes the oldest-fetched rows beyond max. When the table is
// under the cap the cutoff subquery yields no row and nothing is deleted.
func (ms *MetadataCacheStore) EnforceRowCap(max int) {
	_ = ms.EnforceRowCapContext(context.Background(), max)
}

// EnforceRowCapContext is EnforceRowCap that gives up when ctx ends, returning
// ctx's error.
func (ms *MetadataCacheStore) EnforceRowCapContext(ctx context.Context, max int) error {
	if ms == nil || ms.db == nil || max <= 0 {
		return nil
	}
	_, err := ms.wdb.ExecContext(ctx, `DELETE FROM metadata_cache WHERE fetched_at < (
		SELECT fetched_at FROM metadata_cache ORDER BY fetched_at DESC LIMIT 1 OFFSET ?)`,
		max-1,
	)
	return ctxError(ctx, err)
}

// ctxError is ctx's error when a failed statement was ended by it, and nil for
// any other outcome: the cache is rebuildable, so a database that refuses a
// write is not a failure of the caller.
func ctxError(ctx context.Context, err error) error {
	if err != nil {
		return ctx.Err()
	}
	return nil
}

// Count returns the number of rows, expired or not. Test/diagnostic helper.
func (ms *MetadataCacheStore) Count() int {
	if ms == nil || ms.db == nil {
		return 0
	}
	var n int
	if err := ms.db.QueryRow(`SELECT COUNT(*) FROM metadata_cache`).Scan(&n); err != nil {
		return 0
	}
	return n
}
