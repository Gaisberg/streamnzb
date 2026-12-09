package loader

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/usenet/pool"
)

// statScript is a fetcher whose STATs answer as the test says and are counted.
type statScript struct {
	answer func(ctx context.Context) (bool, error)
	calls  atomic.Int64
}

func (s *statScript) FetchSegment(context.Context, *nzb.Segment, []string) (pool.SegmentData, error) {
	return pool.SegmentData{}, errors.New("not used")
}

func (s *statScript) StatSegment(ctx context.Context, _ string, _ []string) (bool, error) {
	s.calls.Add(1)
	return s.answer(ctx)
}

func statFile(fetcher SegmentFetcher) *File {
	return NewFile(context.Background(), damagedNZBFile(3, 1024), nil, fetcher)
}

// A startup article check that could not finish says nothing about the articles,
// so it is not remembered: the next check on the same file asks the provider again.
func TestTemporaryStatFailureIsNotCached(t *testing.T) {
	for name, cause := range map[string]error{
		"connection reset": errors.New("read tcp: connection reset by peer"),
		"timeout":          context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			var down atomic.Bool
			down.Store(true)
			s := &statScript{answer: func(context.Context) (bool, error) {
				if down.Load() {
					return false, cause
				}
				return true, nil
			}}
			f := statFile(s)
			if ok, err := f.CheckFirstSegmentExists(context.Background()); ok || !errors.Is(err, cause) && err == nil {
				t.Fatalf("first check = %v, %v; want the failure", ok, err)
			}
			before := s.calls.Load()
			down.Store(false)
			ok, err := f.CheckFirstSegmentExists(context.Background())
			if err != nil || !ok {
				t.Fatalf("after recovery: %v, %v; the cached failure suppressed fresh provider I/O", ok, err)
			}
			if s.calls.Load() <= before {
				t.Fatal("no new STAT was issued after the failure")
			}
		})
	}
}

func TestTemporaryStatFailureThenConfirmedUnavailable(t *testing.T) {
	var phase atomic.Int32
	s := &statScript{answer: func(context.Context) (bool, error) {
		if phase.Load() == 0 {
			return false, errors.New("connection reset")
		}
		return false, nil // every provider: no such article
	}}
	f := statFile(s)
	if _, err := f.CheckFirstSegmentExists(context.Background()); err == nil {
		t.Fatal("want the temporary failure")
	}
	phase.Store(1)
	ok, err := f.CheckFirstSegmentExists(context.Background())
	if ok || err != nil {
		t.Fatalf("want the confirmed unavailable verdict, got %v, %v", ok, err)
	}
}

func TestCancelledCallerDoesNotPoisonTheNextLiveCaller(t *testing.T) {
	s := &statScript{answer: func(ctx context.Context) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return true, nil
	}}
	f := statFile(s)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.CheckFirstSegmentExists(ctx); err == nil {
		t.Fatal("a cancelled caller must see its cancellation")
	}
	if ok, err := f.CheckFirstSegmentExists(context.Background()); err != nil || !ok {
		t.Fatalf("an independent live caller got %v, %v", ok, err)
	}
}

// Controls: completed results (found, or confirmed missing) stay cached.
func TestCompletedStatResultsStayCached(t *testing.T) {
	for name, exists := range map[string]bool{"present": true, "missing": false} {
		t.Run(name, func(t *testing.T) {
			s := &statScript{answer: func(context.Context) (bool, error) { return exists, nil }}
			f := statFile(s)
			ok, err := f.CheckFirstSegmentExists(context.Background())
			if err != nil || ok != exists {
				t.Fatalf("first: %v, %v", ok, err)
			}
			calls := s.calls.Load()
			for i := 0; i < 5; i++ {
				if ok, err := f.CheckFirstSegmentExists(context.Background()); err != nil || ok != exists {
					t.Fatalf("repeat: %v, %v", ok, err)
				}
			}
			if s.calls.Load() != calls {
				t.Fatalf("a completed check was repeated: %d -> %d STATs", calls, s.calls.Load())
			}
		})
	}
}

// Concurrent callers on a healthy file all get the answer; once it is recorded no
// further STATs are issued (callers that raced the first one may each have asked).
func TestConcurrentStatCallersSettleOnOneCachedAnswer(t *testing.T) {
	s := &statScript{answer: func(context.Context) (bool, error) { return true, nil }}
	f := statFile(s)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := f.CheckFirstSegmentExists(context.Background()); err != nil || !ok {
				t.Errorf("%v, %v", ok, err)
			}
		}()
	}
	wg.Wait()
	calls := s.calls.Load()
	f.CheckFirstSegmentExists(context.Background())
	if s.calls.Load() != calls {
		t.Fatal("a recorded answer was not reused")
	}
}
