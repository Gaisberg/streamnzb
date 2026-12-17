// Package metacache layers an in-memory L1 over the persistent metadata_cache
// table (L2). Metadata clients are rebuilt on every config reload, which used
// to throw their in-memory caches away; with the L2 shared through the
// persistence singleton, a rebuild only costs the L1.
//
// Keys are request paths relative to a client's base URL (never absolute URLs)
// so test-stub base URLs cannot poison persisted entries, and auth — which
// lives in headers — never reaches the key. The exceptions are the checked
// answers a rating decision rests on: TMDB's start with a digest of the
// client's endpoint and token, so another source never reads them, and the
// Kitsu and TVDB ratings live under their own "rating/" keys, which the
// display reads of the same records never write. TMDB's and TVDB's also carry
// the scope of the request (WithScope), so a source that left and came back
// does not read what it answered before.
//
// The latest write to a key stands. A read that gates content therefore runs
// under Exclusive, so writes to its key never race; TMDB certifications go
// through the certification authority in the stremio package instead.
package metacache

import (
	"context"
	"sync"
	"time"

	"streamnzb/pkg/core/persistence"
)

type Cache struct {
	store  *persistence.MetadataCacheStore
	source string
	l1     sync.Map // key -> l1Entry
}

type l1Entry struct {
	body    []byte
	expires time.Time
}

// New builds a cache for one provider source ("tmdb", "kitsu", ...). A nil
// store is fine: the cache then works as a plain in-memory cache, which keeps
// constructors and tests that have no database working unchanged.
func New(store *persistence.MetadataCacheStore, source string) *Cache {
	return &Cache{store: store, source: source}
}

// Get returns the cached body for key, consulting L1 then the persistent L2.
// An L2 hit is promoted into L1 so repeat lookups skip the database.
func (c *Cache) Get(key string) ([]byte, bool) {
	body, ok, _ := c.GetContext(context.Background(), key)
	return body, ok
}

// GetContext is Get that gives up when ctx ends: err is then ctx's error, and
// no body is returned even if one was found. Nothing is removed from either
// layer by an abandoned read, so another request's lookup is unaffected.
func (c *Cache) GetContext(ctx context.Context, key string) ([]byte, bool, error) {
	if c == nil || key == "" {
		return nil, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if v, ok := c.l1.Load(key); ok {
		ent := v.(l1Entry)
		if time.Now().Before(ent.expires) {
			return ent.body, true, nil
		}
		c.l1.Delete(key)
	}
	body, ok, err := c.store.GetContext(ctx, c.source, key)
	if err != nil || !ok {
		return nil, false, err
	}
	// The row's exact remaining TTL is not read back; promote with a short L1
	// lease so the entry re-checks L2 (and its real expiry) periodically.
	c.l1.Store(key, l1Entry{body: body, expires: time.Now().Add(l1PromoteTTL)})
	return body, true, nil
}

// l1PromoteTTL bounds how long an L2 hit is served from memory without
// re-checking the persistent row's expiry.
const l1PromoteTTL = 15 * time.Minute

// Put stores the body in both layers with the given TTL.
func (c *Cache) Put(key string, body []byte, ttl time.Duration) {
	_ = c.PutContext(context.Background(), key, body, ttl)
}

// PutContext is Put that gives up when ctx ends, returning ctx's error. A
// request that has already ended stores nothing. Memory is published first and
// the database second, exactly as Put always has, so what a reader of memory
// sees is never older than what an earlier write left there: a write that is
// slow in the database cannot, on finishing, put an older body over a newer one
// that other writers have stored since. A request that ends while the database
// is being written leaves the memory layer as written and is told it ended.
//
// This keeps the cache's behavior, which is a response cache's: the two layers
// are written one after the other, so they are not one atomic value, and
// concurrent writers of one key can leave the database holding a different
// body from memory until the entry expires. No TMDB certification decision
// reads this cache. Kitsu and TVDB ratings are read through it under their
// own keys, one writer at a time (Exclusive, and the package doc); a rating
// decision checks every body it reads, cached or not, so an incomplete or
// damaged entry is a miss, never an answer.
func (c *Cache) PutContext(ctx context.Context, key string, body []byte, ttl time.Duration) error {
	if c == nil || key == "" || len(body) == 0 || ttl <= 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.l1.Store(key, l1Entry{body: body, expires: time.Now().Add(ttl)})
	return c.store.PutContext(ctx, c.source, key, body, ttl)
}

type scopeKey struct{}

// WithScope returns ctx carrying scope. The checked reads a decision rests on
// (TMDB's source-bound answers, TVDB's ratings) put the scope of the context
// they run under into their keys, so what was read under one scope is never
// read under another, a write that lands after its scope was given up
// included. The stremio server scopes them by certification epoch.
func WithScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// Scope is the scope ctx carries, "" for none.
func Scope(ctx context.Context) string {
	scope, _ := ctx.Value(scopeKey{}).(string)
	return scope
}

// exclusive holds, per source and key, a channel that closes when the holder
// of Exclusive for it returns. Process-wide, so clients rebuilt by a reload
// share it, as they share the L2.
var (
	exclusiveMu sync.Mutex
	exclusive   = map[string]chan struct{}{}
)

// Exclusive runs fn while no other Exclusive call for the same source and key
// runs in this process, waiting (until ctx ends) for one that does. A read
// that a decision rests on (a rating) wraps its cache read, fetch and store in
// it, so two reads of one key never overlap and a slow, older answer can never
// overwrite a newer one: the one that waited finds the other's answer cached.
// fn never runs for a caller whose ctx has already ended.
func (c *Cache) Exclusive(ctx context.Context, key string, fn func() error) error {
	k := c.source + "\x00" + key
	for {
		exclusiveMu.Lock()
		// Admission and the check that the caller still wants it are one step.
		if err := ctx.Err(); err != nil {
			exclusiveMu.Unlock()
			return err
		}
		held, busy := exclusive[k]
		if !busy {
			done := make(chan struct{})
			exclusive[k] = done
			exclusiveMu.Unlock()
			defer func() {
				exclusiveMu.Lock()
				delete(exclusive, k)
				exclusiveMu.Unlock()
				close(done)
			}()
			return fn()
		}
		exclusiveMu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
