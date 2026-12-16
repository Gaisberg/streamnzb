package loader

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/usenet/pool"
)

// gatedMissingFetcher answers one index with the pool's attested "missing
// everywhere", holding the first fetch of it until the test lets it go.
type gatedMissingFetcher struct {
	index   int
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func newGatedMissingFetcher(index int) *gatedMissingFetcher {
	return &gatedMissingFetcher{index: index, entered: make(chan struct{}), gate: make(chan struct{})}
}

func (g *gatedMissingFetcher) FetchSegment(ctx context.Context, seg *nzb.Segment, _ []string) (pool.SegmentData, error) {
	idx := seg.Number - 1
	if idx != g.index {
		return pool.SegmentData{Body: segmentPayload(idx, 1024)}, nil
	}
	first := false
	g.once.Do(func() { first = true })
	if first {
		close(g.entered)
		<-g.gate
	}
	return pool.SegmentData{}, definitiveMissing("<gated>")
}

// waitInflight blocks until cond holds for the in-flight request of index. The
// state it watches changes only through File methods that take downloadMu, so
// this polls that lock rather than sleeping a fixed time.
func waitInflight(t *testing.T, f *File, index int, what string, cond func(*inflightSegmentDownload) bool) {
	t.Helper()
	deadline := time.Now().Add(gateBound)
	for {
		f.downloadMu.Lock()
		req := f.inflightDownloads[index]
		ok := req != nil && cond(req)
		f.downloadMu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

func inflightGone(t *testing.T, f *File, index int) {
	t.Helper()
	deadline := time.Now().Add(gateBound)
	for {
		f.downloadMu.Lock()
		_, there := f.inflightDownloads[index]
		f.downloadMu.Unlock()
		if !there {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the fetch to finish")
		}
		runtime.Gosched()
	}
}

// A counted waiter that has cancelled and left takes its counted interest with
// it: a fetch only speculative demand remains for must not publish a permanent
// hole, however the provider answers afterwards.
func TestDepartedCountedWaiterAdmitsNoHole(t *testing.T) {
	const idx = 3
	fetcher := newGatedMissingFetcher(idx)
	f := newGatingFile(8, 1024, fetcher)

	// A speculative waiter starts the fetch and holds it open.
	specDone := make(chan error, 1)
	var specData []byte
	go func() {
		var err error
		specData, err = f.doDownloadSegment(context.Background(), idx, false)
		specDone <- err
	}()
	awaitSignal(t, fetcher.entered, "the speculative fetch to reach the provider")

	// A counted waiter joins, then cancels and leaves completely.
	ctx, cancel := context.WithCancel(playbackCtx())
	countedDone := make(chan error, 1)
	go func() {
		_, err := f.doDownloadSegment(ctx, idx, true)
		countedDone <- err
	}()
	waitInflight(t, f, idx, "the counted waiter to join", func(r *inflightSegmentDownload) bool { return r.counted == 1 })
	cancel()
	if err := awaitSignal(t, countedDone, "the counted waiter to leave"); err == nil {
		t.Fatal("the cancelled counted waiter returned no error")
	}
	waitInflight(t, f, idx, "the counted interest to be released", func(r *inflightSegmentDownload) bool { return r.counted == 0 })

	close(fetcher.gate)
	err := awaitSignal(t, specDone, "the speculative waiter's result")
	if err == nil || specData != nil || !strings.Contains(err.Error(), "not counted") {
		t.Fatalf("speculative waiter: want the not-counted failure and no bytes, got %d bytes, %v", len(specData), err)
	}
	if f.isZeroFilled(idx) || len(f.ZeroFilledRanges()) != 0 {
		t.Fatal("a speculative-only fetch recorded a permanent hole")
	}

	// A fresh counted read is live demand and may legitimately admit the hole.
	data, err := f.DownloadSegment(playbackCtx(), idx)
	if err != nil || len(data) == 0 {
		t.Fatalf("live counted read: want the admitted hole, got %d bytes, %v", len(data), err)
	}
	if !f.isZeroFilled(idx) {
		t.Fatal("the live counted read did not record the hole")
	}
}

// With two counted waiters, one leaving keeps the fetch counted: the other is
// still a live reader and the hole is admitted for it.
func TestRemainingCountedWaiterStillAdmitsHole(t *testing.T) {
	const idx = 3
	fetcher := newGatedMissingFetcher(idx)
	f := newGatingFile(8, 1024, fetcher)

	stayDone := make(chan struct{})
	var stayData []byte
	var stayErr error
	go func() {
		stayData, stayErr = f.DownloadSegment(playbackCtx(), idx)
		close(stayDone)
	}()
	awaitSignal(t, fetcher.entered, "the fetch to reach the provider")

	ctx, cancel := context.WithCancel(playbackCtx())
	leaveDone := make(chan error, 1)
	go func() {
		_, err := f.doDownloadSegment(ctx, idx, true)
		leaveDone <- err
	}()
	waitInflight(t, f, idx, "both counted waiters", func(r *inflightSegmentDownload) bool { return r.counted == 2 })
	cancel()
	awaitSignal(t, leaveDone, "the leaving waiter")
	waitInflight(t, f, idx, "one counted waiter left", func(r *inflightSegmentDownload) bool { return r.counted == 1 })

	close(fetcher.gate)
	awaitSignal(t, stayDone, "the remaining waiter")
	if stayErr != nil || len(stayData) == 0 || !f.isZeroFilled(idx) {
		t.Fatalf("remaining counted waiter: want the admitted hole, got %d bytes, err %v, hole %v", len(stayData), stayErr, f.isZeroFilled(idx))
	}
}

// Cancellation racing completion: whichever wins, the fetch stays coherent. A
// recorded hole means counted demand was live at completion, and the shared
// result every remaining waiter sees matches what was recorded.
func TestCountedWaiterCancelRacingCompletion(t *testing.T) {
	const idx = 3
	for i := 0; i < 50; i++ {
		fetcher := newGatedMissingFetcher(idx)
		f := newGatingFile(8, 1024, fetcher)

		specDone := make(chan error, 1)
		var specData []byte
		go func() {
			var err error
			specData, err = f.doDownloadSegment(context.Background(), idx, false)
			specDone <- err
		}()
		awaitSignal(t, fetcher.entered, "the fetch to start")

		ctx, cancel := context.WithCancel(playbackCtx())
		countedDone := make(chan struct{})
		go func() {
			_, _ = f.doDownloadSegment(ctx, idx, true)
			close(countedDone)
		}()
		waitInflight(t, f, idx, "the counted waiter to join", func(r *inflightSegmentDownload) bool { return r.counted == 1 })

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cancel() }()
		go func() { defer wg.Done(); close(fetcher.gate) }()
		wg.Wait()
		awaitSignal(t, countedDone, "the counted waiter")
		err := awaitSignal(t, specDone, "the shared result")
		inflightGone(t, f, idx)

		hole := f.isZeroFilled(idx)
		if hole && (err != nil || len(specData) == 0) {
			t.Fatalf("run %d: hole recorded but the shared result was %d bytes, %v", i, len(specData), err)
		}
		if !hole && (err == nil || specData != nil) {
			t.Fatalf("run %d: no hole recorded but the shared result was %d bytes, %v", i, len(specData), err)
		}
	}
}

// A provider failure that is itself a context error does not hide the fetch
// context's different cause, and the reverse.
func TestContextCausesStayDistinct(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()

	got := withContextCause(canceled, "segment fetch cancelled", context.DeadlineExceeded)
	if !errors.Is(got, context.DeadlineExceeded) || !errors.Is(got, context.Canceled) {
		t.Fatalf("provider deadline plus fetch cancellation: want both on the chain, got %v", got)
	}
	got = withContextCause(expired, "segment fetch cancelled", context.Canceled)
	if !errors.Is(got, context.Canceled) || !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("provider cancellation plus fetch deadline: want both on the chain, got %v", got)
	}
	// Same cause on both sides is not doubled.
	if got := withContextCause(canceled, "x", context.Canceled); strings.Count(got.Error(), "canceled") != 1 {
		t.Fatalf("a cause both sides share was repeated: %v", got)
	}
}

// The window the withdrawal-based tests cannot reach: a counted waiter's context
// has ended but it has not yet withdrawn (its select has not run) when the
// provider's definitive answer is published. Driven at the publication point
// itself, with no scheduling involved. The cancelled waiter is not demand.
func TestCancelledCountedWaiterPendingWithdrawalCannotAuthorizeAHole(t *testing.T) {
	const idx = 3
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}
	setup := func() (*File, *inflightSegmentDownload, context.CancelFunc) {
		f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
		req, leader := f.startInflightDownload(idx, false) // the speculative fetch
		if !leader {
			t.Fatal("expected to lead the fetch")
		}
		ctx, cancel := context.WithCancel(playbackCtx())
		if _, lead := f.startInflightDownloadCtx(ctx, idx, true); lead { // a counted waiter joins
			t.Fatal("the counted waiter should have joined, not led")
		}
		return f, req, cancel
	}

	f, req, cancel := setup()
	cancel() // cancelled, registration not yet withdrawn
	f.completeInflightDownload(idx, req, nil, missing)
	if f.isZeroFilled(idx) || req.data != nil || req.err == nil {
		t.Fatalf("a cancelled waiter authorized a hole: hole=%v data=%d err=%v", f.isZeroFilled(idx), len(req.data), req.err)
	}
	if !strings.Contains(req.err.Error(), "not counted") {
		t.Fatalf("want the non-padding result for the remaining waiters, got %v", req.err)
	}

	// Control: the same fetch with the waiter still alive admits the hole.
	f, req, cancel = setup()
	defer cancel()
	f.completeInflightDownload(idx, req, nil, missing)
	if !f.isZeroFilled(idx) || req.err != nil || len(req.data) == 0 {
		t.Fatalf("a live counted waiter must be able to admit a proven hole: hole=%v err=%v", f.isZeroFilled(idx), req.err)
	}

	// One of two counted waiters cancelled and unwithdrawn: the other is enough.
	f, req, cancel = setup()
	second, stop := context.WithCancel(playbackCtx())
	defer stop()
	f.startInflightDownloadCtx(second, idx, true)
	cancel()
	f.completeInflightDownload(idx, req, nil, missing)
	if !f.isZeroFilled(idx) {
		t.Fatal("a remaining live counted waiter must still authorize the hole")
	}
}

// holeFetch completes a fetch of idx that the pool attested missing, with one
// counted waiter whose context is ctx, and returns the published result.
func holeFetch(t *testing.T, f *File, idx int, ctx context.Context) *inflightSegmentDownload {
	t.Helper()
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}
	req, leader := f.startInflightDownloadCtx(ctx, idx, true)
	if !leader {
		t.Fatalf("segment %d: expected to lead the fetch", idx)
	}
	f.completeInflightDownload(idx, req, nil, missing)
	return req
}

// The publication boundary itself. The only counted waiter cancels after the
// provider's verdict is in and completion has reached the admission step, but
// before the budget lock is granted. Nothing decided earlier may admit the hole:
// liveness is read when the hole is admitted, under that lock.
func TestSoleCountedWaiterCancelledAtTheAdmissionPointPublishesNoHole(t *testing.T) {
	const idx = 3
	f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}

	spec, leader := f.startInflightDownload(idx, false) // the speculative fetch
	if !leader {
		t.Fatal("expected to lead the fetch")
	}
	ctx, cancel := context.WithCancel(playbackCtx())
	if _, lead := f.startInflightDownloadCtx(ctx, idx, true); lead { // a counted waiter joins
		t.Fatal("the counted waiter should have joined")
	}

	atAdmission := make(chan struct{})
	var once sync.Once
	f.admissionHook = func() { once.Do(func() { close(atAdmission) }) }

	// The test holds the budget lock; the barrier is released on every path, so a
	// failed assertion cannot leave completion blocked.
	var release sync.Once
	f.zeroFillMu.Lock()
	unlock := func() { release.Do(f.zeroFillMu.Unlock) }
	t.Cleanup(func() { unlock(); cancel() })

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.completeInflightDownload(idx, spec, nil, missing)
	}()
	awaitSignal(t, atAdmission, "completion to reach the admission step")
	cancel() // the sole counted waiter leaves while the budget lock is held elsewhere
	unlock()
	awaitSignal(t, done, "completion to publish")

	if f.isZeroFilled(idx) || len(f.ZeroFilledRanges()) != 0 {
		t.Fatal("a hole was recorded for a fetch whose only counted waiter had cancelled")
	}
	if spec.data != nil || spec.err == nil || !strings.Contains(spec.err.Error(), "not counted") {
		t.Fatalf("the published result must be the non-padding failure, got %d bytes, %v", len(spec.data), spec.err)
	}
}

// With one counted waiter cancelled at the same point and another live, the live
// one authorizes the hole; and a fresh counted request afterwards admits it too.
func TestAnotherLiveCountedWaiterStillAuthorizesAtTheAdmissionPoint(t *testing.T) {
	const idx = 3
	f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}
	req, _ := f.startInflightDownload(idx, false)
	gone, cancel := context.WithCancel(playbackCtx())
	f.startInflightDownloadCtx(gone, idx, true)
	live, stop := context.WithCancel(playbackCtx())
	defer stop()
	f.startInflightDownloadCtx(live, idx, true)

	f.admissionHook = func() { cancel() } // one of the two leaves at the admission point
	f.completeInflightDownload(idx, req, nil, missing)
	if !f.isZeroFilled(idx) || req.err != nil || len(req.data) == 0 {
		t.Fatalf("a live counted waiter must authorize the hole: hole=%v err=%v", f.isZeroFilled(idx), req.err)
	}

	// A speculative-only fetch of another segment records nothing, and a fresh
	// counted request for it can then admit it.
	const other = 5
	f.admissionHook = nil
	spec, _ := f.startInflightDownload(other, false)
	f.completeInflightDownload(other, spec, nil, missing)
	if f.isZeroFilled(other) {
		t.Fatal("a speculative-only fetch recorded a hole")
	}
	holeFetch(t, f, other, live)
	if !f.isZeroFilled(other) {
		t.Fatal("a fresh counted request must be able to admit the proven hole")
	}
}

// The budgets still bind at the admission point: the fifth consecutive hole and
// the eleventh distinct hole are refused, and refused holes are never recorded.
func TestBudgetsStillRefuseAtTheAdmissionPoint(t *testing.T) {
	live, stop := context.WithCancel(playbackCtx())
	defer stop()

	t.Run("fifth consecutive", func(t *testing.T) {
		f := newGatingFile(24, 1024, newIndexErrFetcher(1024, nil))
		for i := 1; i <= MaxZeroFillRun; i++ {
			if req := holeFetch(t, f, i, live); req.err != nil {
				t.Fatalf("hole %d of the run was refused: %v", i, req.err)
			}
		}
		req := holeFetch(t, f, MaxZeroFillRun+1, live)
		if !errors.Is(req.err, ErrTooManyZeroFills) || f.isZeroFilled(MaxZeroFillRun+1) {
			t.Fatalf("the fifth consecutive hole must be refused and unrecorded: err=%v", req.err)
		}
	})
	t.Run("eleventh distinct", func(t *testing.T) {
		f := newGatingFile(40, 1024, newIndexErrFetcher(1024, nil))
		for i := 0; i < MaxZeroFills; i++ {
			if req := holeFetch(t, f, 1+2*i, live); req.err != nil {
				t.Fatalf("distinct hole %d was refused: %v", i+1, req.err)
			}
		}
		next := 1 + 2*MaxZeroFills
		req := holeFetch(t, f, next, live)
		if !errors.Is(req.err, ErrTooManyZeroFills) || f.isZeroFilled(next) {
			t.Fatalf("the eleventh distinct hole must be refused and unrecorded: err=%v", req.err)
		}
	})
}

// Cancellation racing completion, with the real fetch path, under -race: the
// shared result and the recorded state always agree.
func TestCountedCancellationRacingCompletionStaysCoherent(t *testing.T) {
	const idx = 3
	for i := 0; i < 100; i++ {
		f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
		missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}
		req, _ := f.startInflightDownload(idx, false)
		ctx, cancel := context.WithCancel(playbackCtx())
		f.startInflightDownloadCtx(ctx, idx, true)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cancel() }()
		go func() { defer wg.Done(); f.completeInflightDownload(idx, req, nil, missing) }()
		wg.Wait()

		hole := f.isZeroFilled(idx)
		if hole != (req.err == nil && len(req.data) > 0) {
			t.Fatalf("run %d: recorded hole=%v but the result was %d bytes, %v", i, hole, len(req.data), req.err)
		}
	}
}

// nonComparableCtx is a perfectly valid context.Context whose dynamic value
// cannot be compared: comparing two of them through the interface panics. Code
// that matches a waiter by comparing its context would crash on this.
type nonComparableCtx struct {
	context.Context
	tags []string
}

func newNonComparable(parent context.Context) nonComparableCtx {
	return nonComparableCtx{Context: parent, tags: []string{"request", "player"}}
}

func countedRegistrations(f *File, idx int) (n int, tokens []uint64) {
	f.downloadMu.Lock()
	defer f.downloadMu.Unlock()
	req := f.inflightDownloads[idx]
	if req == nil {
		return 0, nil
	}
	for _, w := range req.waitersCounted {
		tokens = append(tokens, w.token)
	}
	return req.counted, tokens
}

// A counted waiter whose context cannot be compared leaves a shared fetch without
// a panic, through the public read path, and its registration is withdrawn.
func TestNonComparableContextWaiterWithdrawsWithoutPanic(t *testing.T) {
	const idx = 3
	fetcher := newGatedMissingFetcher(idx)
	f := newGatingFile(8, 1024, fetcher)
	t.Cleanup(func() {
		select {
		case <-fetcher.gate:
		default:
			close(fetcher.gate)
		}
	})

	specDone := make(chan error, 1)
	go func() { _, err := f.doDownloadSegment(context.Background(), idx, false); specDone <- err }()
	awaitSignal(t, fetcher.entered, "the shared fetch to start")

	base, cancel := context.WithCancel(playbackCtx())
	t.Cleanup(cancel)
	ctx := newNonComparable(base)
	left := make(chan error, 1)
	go func() { _, err := f.DownloadSegment(ctx, idx); left <- err }()
	waitInflight(t, f, idx, "the counted waiter to register", func(r *inflightSegmentDownload) bool { return len(r.waitersCounted) == 1 })

	cancel()
	if err := awaitSignal(t, left, "the cancelled waiter to leave"); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled caller got %v", err)
	}
	if n, tokens := countedRegistrations(f, idx); n != 0 || len(tokens) != 0 {
		t.Fatalf("withdrawal left %d counted waiters, tokens %v", n, tokens)
	}

	close(fetcher.gate)
	awaitSignal(t, specDone, "the speculative waiter")
	if f.isZeroFilled(idx) {
		t.Fatal("a hole was admitted with no live counted waiter")
	}
	inflightGone(t, f, idx)
	f.downloadMu.Lock()
	leaked := len(f.inflightDownloads)
	f.downloadMu.Unlock()
	if leaked != 0 {
		t.Fatalf("%d fetches (and the contexts registered on them) outlived the operation", leaked)
	}
}

// Two registrations may share one context value; one withdrawal removes exactly
// one registration, never its twin, and the twin still authorizes the hole.
func TestRegistrationsSharingAContextAreDistinct(t *testing.T) {
	const idx = 3
	f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}
	spec, _ := f.startInflightDownload(idx, false)

	live, stop := context.WithCancel(playbackCtx())
	defer stop()
	shared := newNonComparable(live)
	_, _, first := f.startInflightDownloadTok(shared, idx, true)
	_, _, second := f.startInflightDownloadTok(shared, idx, true)
	if first == 0 || second == 0 || first == second {
		t.Fatalf("registrations must have distinct tokens, got %d and %d", first, second)
	}

	f.releaseInflightDownloadWaiterTok(idx, spec, first, true)
	n, tokens := countedRegistrations(f, idx)
	if n != 1 || len(tokens) != 1 || tokens[0] != second {
		t.Fatalf("withdrawing one registration removed the wrong one: counted=%d tokens=%v (kept want %d)", n, tokens, second)
	}
	f.completeInflightDownload(idx, spec, nil, missing)
	if !f.isZeroFilled(idx) {
		t.Fatal("the remaining registration must still authorize the hole")
	}
}

// One cancelled and one live waiter, cancelled before it withdraws, at the
// admission boundary: the live one decides, with contexts that cannot be compared.
func TestNonComparableContextsAtTheAdmissionBoundary(t *testing.T) {
	const idx = 3
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}

	f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
	spec, _ := f.startInflightDownload(idx, false)
	goneBase, gone := context.WithCancel(playbackCtx())
	f.startInflightDownloadTok(newNonComparable(goneBase), idx, true)
	f.admissionHook = func() { gone() } // cancelled, still registered, when admission is decided
	f.completeInflightDownload(idx, spec, nil, missing)
	if f.isZeroFilled(idx) || spec.data != nil {
		t.Fatal("a cancelled, unwithdrawn waiter authorized a hole")
	}

	f = newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
	spec, _ = f.startInflightDownload(idx, false)
	goneBase, gone = context.WithCancel(playbackCtx())
	liveBase, stop := context.WithCancel(playbackCtx())
	defer stop()
	f.startInflightDownloadTok(newNonComparable(goneBase), idx, true)
	f.startInflightDownloadTok(newNonComparable(liveBase), idx, true)
	f.admissionHook = func() { gone() }
	f.completeInflightDownload(idx, spec, nil, missing)
	if !f.isZeroFilled(idx) {
		t.Fatal("the live counted waiter must authorize the hole")
	}
}

// Completion racing withdrawal, under -race, with contexts that cannot be compared.
func TestCompletionRacingWithdrawalOfNonComparableWaiters(t *testing.T) {
	const idx = 3
	missing := &zeroFillEligibleError{cause: withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))}
	for i := 0; i < 100; i++ {
		f := newGatingFile(8, 1024, newIndexErrFetcher(1024, nil))
		spec, _ := f.startInflightDownload(idx, false)
		base, cancel := context.WithCancel(playbackCtx())
		_, _, tok := f.startInflightDownloadTok(newNonComparable(base), idx, true)

		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); cancel() }()
		go func() { defer wg.Done(); f.releaseInflightDownloadWaiterTok(idx, spec, tok, true) }()
		go func() { defer wg.Done(); f.completeInflightDownload(idx, spec, nil, missing) }()
		wg.Wait()
		if hole := f.isZeroFilled(idx); hole != (spec.err == nil && len(spec.data) > 0) {
			t.Fatalf("run %d: hole=%v but result %d bytes, %v", i, hole, len(spec.data), spec.err)
		}
		cancel()
	}
}

// ---- the per-caller result boundary --------------------------------------------------

// A cancelled caller does not walk away with a shared verdict. At the boundary
// itself, with the result already published and the context already cancelled:
// the verdict stays on the shared result for those still waiting, and the caller
// gets typed cancellation with the verdict only as text.
func TestCancelledCallerTakesCancellationNotTheSharedVerdict(t *testing.T) {
	verdict := withVerdict(ErrSegmentMissing, errors.New("segment unavailable: 430"))
	req := &inflightSegmentDownload{err: verdict}

	live, stop := context.WithCancel(context.Background())
	defer stop()
	if _, err := callerOutcome(live, req); !errors.Is(err, ErrSegmentMissing) {
		t.Fatalf("a live caller keeps the shared outcome, got %v", err)
	}

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	data, err := callerOutcome(gone, req)
	if data != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled caller must get typed cancellation, got %d bytes, %v", len(data), err)
	}
	if errors.Is(err, ErrSegmentMissing) {
		t.Fatalf("a cancelled caller was handed a conclusive verdict: %v", err)
	}
	if !errors.Is(req.err, ErrSegmentMissing) {
		t.Fatal("the shared result was altered for the readers still waiting")
	}
	// A successful shared result is not turned into a failure by a late cancel.
	ok := &inflightSegmentDownload{data: []byte("x")}
	if data, err := callerOutcome(gone, ok); err != nil || string(data) != "x" {
		t.Fatalf("a successful result was discarded: %q, %v", data, err)
	}
}

// Through the public read path with real barriers: two counted readers share a
// fetch of the first segment, which the pool attests missing. One reader is
// cancelled before the verdict arrives. It returns cancellation; the other keeps
// the verdict; nothing is padded either way.
func TestCancelledReaderBesideALiveReaderOfAMissingFirstSegment(t *testing.T) {
	fetcher := newGatedMissingFetcher(0)
	f := newGatingFile(8, 1024, fetcher)
	t.Cleanup(func() {
		select {
		case <-fetcher.gate:
		default:
			close(fetcher.gate)
		}
	})

	liveCtx, stopLive := context.WithCancel(playbackCtx())
	defer stopLive()
	goneCtx, cancelGone := context.WithCancel(playbackCtx())
	defer cancelGone()

	type outcome struct {
		data []byte
		err  error
	}
	liveDone, goneDone := make(chan outcome, 1), make(chan outcome, 1)
	go func() { d, e := f.DownloadSegment(liveCtx, 0); liveDone <- outcome{d, e} }()
	awaitSignal(t, fetcher.entered, "the shared fetch to start")
	go func() { d, e := f.DownloadSegment(goneCtx, 0); goneDone <- outcome{d, e} }()
	waitInflight(t, f, 0, "both readers to register", func(r *inflightSegmentDownload) bool { return r.counted == 2 })

	cancelGone()
	gone := awaitSignal(t, goneDone, "the cancelled reader")
	close(fetcher.gate) // the verdict arrives afterwards
	live := awaitSignal(t, liveDone, "the live reader")

	if gone.data != nil || !errors.Is(gone.err, context.Canceled) || errors.Is(gone.err, ErrSegmentMissing) {
		t.Fatalf("the cancelled reader must get cancellation only, got %d bytes, %v", len(gone.data), gone.err)
	}
	if live.data != nil || !errors.Is(live.err, ErrSegmentMissing) {
		t.Fatalf("the live reader keeps the verdict, got %d bytes, %v", len(live.data), live.err)
	}
	if f.isZeroFilled(0) {
		t.Fatal("the first segment was padded")
	}
}

// A hole admitted for one live counted reader stands, and a cancelled reader
// beside it neither undoes it nor receives the synthetic bytes as its own
// verdict-bearing result.
func TestAdmittedHoleSurvivesACancelledSiblingReader(t *testing.T) {
	const idx = 3
	fetcher := newGatedMissingFetcher(idx)
	f := newGatingFile(8, 1024, fetcher)
	t.Cleanup(func() {
		select {
		case <-fetcher.gate:
		default:
			close(fetcher.gate)
		}
	})

	liveCtx, stopLive := context.WithCancel(playbackCtx())
	defer stopLive()
	goneCtx, cancelGone := context.WithCancel(playbackCtx())
	defer cancelGone()
	liveDone, goneDone := make(chan error, 1), make(chan error, 1)
	var liveData []byte
	go func() { d, e := f.DownloadSegment(liveCtx, idx); liveData = d; liveDone <- e }()
	awaitSignal(t, fetcher.entered, "the shared fetch to start")
	go func() { _, e := f.DownloadSegment(goneCtx, idx); goneDone <- e }()
	waitInflight(t, f, idx, "both readers to register", func(r *inflightSegmentDownload) bool { return r.counted == 2 })
	cancelGone()
	awaitSignal(t, goneDone, "the cancelled reader")
	close(fetcher.gate)
	if err := awaitSignal(t, liveDone, "the live reader"); err != nil || len(liveData) == 0 {
		t.Fatalf("the live reader must receive the admitted hole: %d bytes, %v", len(liveData), err)
	}
	if !f.isZeroFilled(idx) {
		t.Fatal("the hole admitted for the live reader was undone")
	}
}
