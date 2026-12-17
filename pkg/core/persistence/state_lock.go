package persistence

import (
	"context"
	"sync"

	"golang.org/x/sync/semaphore"
)

// stateLockReaders is the weight of the write side: more readers than can
// ever hold the lock at once.
const stateLockReaders = 1 << 30

// stateLock is the manager's read/write lock, with admission that can give
// up: a caller waiting behind a writer stuck on the database (a row another
// connection has locked) leaves when its context ends, instead of waiting for
// the database to let the writer go. Waiting and giving up happen in the
// caller's own goroutine; nothing is left behind holding or waiting for the
// lock. The plain methods are the same lock for callers with no context. The
// zero value is ready to use.
type stateLock struct {
	once sync.Once
	sem  *semaphore.Weighted
}

func (l *stateLock) weighted() *semaphore.Weighted {
	l.once.Do(func() { l.sem = semaphore.NewWeighted(stateLockReaders) })
	return l.sem
}

// RLockContext takes the read side, or returns ctx's error, holding nothing,
// once ctx has ended (already ended included).
func (l *stateLock) RLockContext(ctx context.Context) error {
	return l.weighted().Acquire(ctx, 1)
}

// LockContext takes the write side, or returns ctx's error, holding nothing.
func (l *stateLock) LockContext(ctx context.Context) error {
	return l.weighted().Acquire(ctx, stateLockReaders)
}

func (l *stateLock) RLock()   { _ = l.RLockContext(context.Background()) }
func (l *stateLock) RUnlock() { l.weighted().Release(1) }
func (l *stateLock) Lock()    { _ = l.LockContext(context.Background()) }
func (l *stateLock) Unlock()  { l.weighted().Release(stateLockReaders) }
