package loader

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"runtime"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/usenet/nntp"
	"streamnzb/pkg/usenet/pool"
)

// indexErrFetcher serves every article except the indices in errs, which fail
// with exactly the error given, so a test decides what the pool "said".
type indexErrFetcher struct {
	size int
	errs map[int]error

	mu    sync.Mutex
	calls map[int]int
}

func newIndexErrFetcher(size int, errs map[int]error) *indexErrFetcher {
	return &indexErrFetcher{size: size, errs: errs, calls: make(map[int]int)}
}

func (f *indexErrFetcher) FetchSegment(_ context.Context, seg *nzb.Segment, _ []string) (pool.SegmentData, error) {
	idx := seg.Number - 1
	f.mu.Lock()
	f.calls[idx]++
	f.mu.Unlock()
	if err, ok := f.errs[idx]; ok {
		return pool.SegmentData{}, err
	}
	return pool.SegmentData{Body: segmentPayload(idx, f.size)}, nil
}

func (f *indexErrFetcher) callCount(idx int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[idx]
}

func holesAt(n int, indices ...int) map[int]error {
	errs := make(map[int]error, len(indices))
	for _, i := range indices {
		errs[i] = definitiveMissing(fmt.Sprintf("<seg-%d>", i))
	}
	_ = n
	return errs
}

func newGatingFile(segments, size int, fetcher SegmentFetcher) *File {
	return NewFile(context.Background(), damagedNZBFile(segments, size), nil, fetcher)
}

// A 430 the pool could not vouch for never authorizes a hole. It reads back as
// an inconclusive failure that keeps its 430 cause, nothing is recorded, and
// the next read asks the providers again instead of replaying a verdict.
func TestUnverifiedMissingArticleIsNotAHole(t *testing.T) {
	const size = 1024
	fetcher := newIndexErrFetcher(size, map[int]error{3: bare430("<seg-3>")})
	f := newGatingFile(8, size, fetcher)

	for pass := 0; pass < 2; pass++ {
		data, err := f.DownloadSegment(playbackCtx(), 3)
		if err == nil || data != nil {
			t.Fatalf("pass %d: an unverified 430 must fail the read, got %d bytes, err %v", pass, len(data), err)
		}
		if !errors.Is(err, ErrSegmentInconclusive) {
			t.Fatalf("pass %d: want ErrSegmentInconclusive, got %v", pass, err)
		}
		if errors.Is(err, ErrSegmentMissing) || errors.Is(err, pool.ErrArticleMissingEverywhere) {
			t.Fatalf("pass %d: an unverified 430 was classified as definitive: %v", pass, err)
		}
		if !nntp.IsArticleNotFound(err) {
			t.Fatalf("pass %d: the original 430 cause was lost: %v", pass, err)
		}
	}
	if holes := f.ZeroFilledSegments(); holes != 0 || f.IsFailed() {
		t.Fatalf("an unverified 430 left %d holes (failed=%v)", holes, f.IsFailed())
	}
	if got := fetcher.callCount(3); got != 2 {
		t.Fatalf("the segment was fetched %d times, want 2: nothing may be cached as a verdict", got)
	}
	if got := f.ZeroFilledRanges(); len(got) != 0 {
		t.Fatalf("ZeroFilledRanges = %v, want none", got)
	}
}

// The same article, once the pool attests it, is a hole: admitted once, counted
// once and served as zeros of the mapped length.
func TestDefinitiveMissingArticleIsAdmittedOnce(t *testing.T) {
	const size = 1024
	f := newGatingFile(8, size, newIndexErrFetcher(size, holesAt(8, 3)))

	for pass := 0; pass < 3; pass++ {
		data, err := f.DownloadSegment(playbackCtx(), 3)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if len(data) != size || !allZero(data) {
			t.Fatalf("pass %d: want %d zero bytes, got %d", pass, size, len(data))
		}
	}
	if holes := f.ZeroFilledSegments(); holes != 1 {
		t.Fatalf("holes = %d, want 1", holes)
	}
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// A cancellation is the caller's, not the article's: no hole, no verdict, and
// the context error stays recognizable.
func TestCancelledFetchIsNotAHoleOrInconclusive(t *testing.T) {
	const size = 1024
	fileCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // a failed assertion must not leave the parked fetch behind
	started := make(chan struct{}, 1)
	gate := &gatedErrFetcher{started: started}
	f := NewFile(fileCtx, damagedNZBFile(6, size), nil, gate)

	done := make(chan error, 1)
	go func() {
		_, err := f.DownloadSegment(playbackCtx(), 3)
		done <- err
	}()
	awaitSignal(t, started, "the fetch to start")
	cancel()
	err := awaitSignal(t, done, "the cancelled read to return")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if errors.Is(err, ErrSegmentInconclusive) || errors.Is(err, ErrSegmentMissing) {
		t.Fatalf("a cancellation was given a retrieval verdict: %v", err)
	}
	if holes := f.ZeroFilledSegments(); holes != 0 {
		t.Fatalf("cancellation recorded %d holes", holes)
	}
}

// gatedErrFetcher blocks until its context ends, then fails the way a cancelled
// provider fetch does.
type gatedErrFetcher struct{ started chan struct{} }

func (g *gatedErrFetcher) FetchSegment(ctx context.Context, _ *nzb.Segment, _ []string) (pool.SegmentData, error) {
	select {
	case g.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return pool.SegmentData{}, fmt.Errorf("fetch segment: %w", ctx.Err())
}

// The first segment is never zero-filled, whatever the evidence: the read fails.
// Only the pool's attestation makes that failure a verdict about the release
// (ErrSegmentMissing). A bare typed 430, which FetchSegmentFirst returns without
// ever attesting (another provider may be benched and never asked), is an
// inconclusive failure with its 430 still on the chain, like text that only
// looks like a 430.
func TestFirstSegmentFailureStaysFatal(t *testing.T) {
	const size = 1024
	cases := []struct {
		name        string
		err         error
		wantMissing bool
	}{
		{"attested missing", definitiveMissing("<seg-0>"), true},
		{"typed 430 without attestation (FetchSegmentFirst)", bare430("<seg-0>"), false},
		{"text-only 430", errors.New("fetch segment <seg-0>: 430 No Such Article"), false},
		{"size mismatch mentioning 430", errors.New("yenc: expected size 430 but got 431"), false},
		{"timeout", errors.New("read tcp: i/o timeout"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newGatingFile(6, size, newIndexErrFetcher(size, map[int]error{0: tc.err}))
			data, err := f.DownloadSegment(playbackCtx(), 0)
			if err == nil || data != nil {
				t.Fatalf("the first segment must fail the read, got %d bytes, err %v", len(data), err)
			}
			if got := errors.Is(err, ErrSegmentMissing); got != tc.wantMissing {
				t.Fatalf("ErrSegmentMissing = %v, want %v: %v", got, tc.wantMissing, err)
			}
			if !tc.wantMissing && !errors.Is(err, ErrSegmentInconclusive) {
				t.Fatalf("an unsettled first-segment failure must be inconclusive: %v", err)
			}
			if f.ZeroFilledSegments() != 0 {
				t.Fatal("the first segment was zero-filled")
			}
		})
	}
}

// An article the NZB never carried has nothing to retrieve: it is its own
// condition, zero-filled by the same policy, and fatal at the first segment.
func TestStructuralNZBGapIsItsOwnCondition(t *testing.T) {
	const size = 1024
	build := func(blank int) (*File, *indexErrFetcher) {
		file := damagedNZBFile(6, size)
		file.Segments[blank].ID = ""
		fetcher := newIndexErrFetcher(size, nil)
		return NewFile(context.Background(), file, nil, fetcher), fetcher
	}

	f, fetcher := build(2)
	data, err := f.DownloadSegment(playbackCtx(), 2)
	if err != nil || len(data) != size || !allZero(data) {
		t.Fatalf("a structural gap past the header pads: %d bytes, err %v", len(data), err)
	}
	if fetcher.callCount(2) != 0 {
		t.Fatal("a segment with no article id was requested from the pool")
	}

	f, _ = build(0)
	_, err = f.DownloadSegment(playbackCtx(), 0)
	if !errors.Is(err, ErrSegmentNotInNZB) || errors.Is(err, ErrSegmentInconclusive) || errors.Is(err, ErrSegmentMissing) {
		t.Fatalf("the first segment's structural gap must be ErrSegmentNotInNZB alone, got %v", err)
	}
}

// Four consecutive holes are admitted; the fifth is refused and is never
// recorded, so reading it again fails again instead of returning zeros.
func TestRejectedFifthConsecutiveHoleIsNeverRecorded(t *testing.T) {
	const size = 1024
	f := newGatingFile(12, size, newIndexErrFetcher(size, holesAt(12, 2, 3, 4, 5, 6)))
	detectMap(t, f)
	ctx := playbackCtx()

	for _, idx := range []int{2, 3, 4, 5} {
		if data, err := f.DownloadSegment(ctx, idx); err != nil || len(data) != size {
			t.Fatalf("hole %d must be admitted: %d bytes, err %v", idx, len(data), err)
		}
	}
	admitted := f.ZeroFilledRanges()
	for pass := 0; pass < 3; pass++ {
		data, err := f.DownloadSegment(ctx, 6)
		if !errors.Is(err, ErrTooManyZeroFills) || data != nil {
			t.Fatalf("pass %d: the fifth hole must fail with ErrTooManyZeroFills, got %d bytes, err %v", pass, len(data), err)
		}
		if !errors.Is(err, ErrSegmentMissing) {
			t.Fatalf("pass %d: the definitive cause must stay on the chain: %v", pass, err)
		}
	}
	if holes := f.ZeroFilledSegments(); holes != 4 {
		t.Fatalf("holes = %d, want the 4 admitted", holes)
	}
	if !f.IsFailed() {
		t.Fatal("a refused run must fail the file")
	}
	got := f.ZeroFilledRanges()
	if len(got) != len(admitted) || got[0] != admitted[0] || got[0].Len() != 4*size {
		t.Fatalf("ZeroFilledRanges = %v, want only the admitted run of %d bytes (was %v)", got, 4*size, admitted)
	}
	// Admitted holes keep answering from the record.
	if data, err := f.DownloadSegment(ctx, 4); err != nil || len(data) != size {
		t.Fatalf("an admitted hole stopped answering: %d bytes, err %v", len(data), err)
	}
}

// Ten distinct holes are admitted; the eleventh is refused, unrecorded, and
// keeps failing, while the ten admitted ones still read as zeros.
func TestRejectedEleventhDistinctHoleIsNeverRecorded(t *testing.T) {
	const size = 1024
	var odd []int
	for i := 1; i <= 21; i += 2 {
		odd = append(odd, i)
	}
	f := newGatingFile(24, size, newIndexErrFetcher(size, holesAt(24, odd...)))
	detectMap(t, f)
	ctx := playbackCtx()

	for _, idx := range odd[:MaxZeroFills] {
		if data, err := f.DownloadSegment(ctx, idx); err != nil || len(data) != size {
			t.Fatalf("hole %d must be admitted: %d bytes, err %v", idx, len(data), err)
		}
	}
	rejected := odd[MaxZeroFills]
	for pass := 0; pass < 3; pass++ {
		data, err := f.DownloadSegment(ctx, rejected)
		if !errors.Is(err, ErrTooManyZeroFills) || data != nil {
			t.Fatalf("pass %d: hole %d must fail with ErrTooManyZeroFills, got %d bytes, err %v", pass, rejected, len(data), err)
		}
	}
	if holes := f.ZeroFilledSegments(); holes != MaxZeroFills {
		t.Fatalf("holes = %d, want %d", holes, MaxZeroFills)
	}
	ranges := f.ZeroFilledRanges()
	if len(ranges) != MaxZeroFills {
		t.Fatalf("ZeroFilledRanges has %d ranges, want %d separate holes", len(ranges), MaxZeroFills)
	}
	for _, r := range ranges {
		if r.Len() != size {
			t.Fatalf("range %v is not one segment of %d bytes", r, size)
		}
		if r.Start == int64(rejected)*size {
			t.Fatalf("the refused segment %d appears as a served hole: %v", rejected, ranges)
		}
	}
	if data, err := f.DownloadSegment(ctx, odd[0]); err != nil || len(data) != size {
		t.Fatalf("an admitted hole stopped answering: %d bytes, err %v", len(data), err)
	}
}

// A speculative read of a segment the pool has not vouched for fails without
// recording or spending anything, and a counted read afterwards fetches for
// itself: nothing synthetic is carried over from the speculative one.
func TestSpeculativeReadsLeaveNoPaddingBehind(t *testing.T) {
	const size = 1024
	for name, miss := range map[string]error{
		"unverified 430": bare430("<seg-3>"),
		"definitive":     definitiveMissing("<seg-3>"),
	} {
		t.Run(name, func(t *testing.T) {
			fetcher := newIndexErrFetcher(size, map[int]error{3: miss})
			f := newGatingFile(8, size, fetcher)
			buf := make([]byte, size)
			spec := WithSpeculativeRead(playbackCtx(), true)

			if n, err := f.ReadAtCtx(spec, buf, 3*size); err == nil {
				t.Fatalf("a speculative read of a missing article returned %d bytes instead of failing", n)
			}
			if holes := f.ZeroFilledSegments(); holes != 0 || f.IsFailed() {
				t.Fatalf("speculative miss left %d holes (failed=%v)", holes, f.IsFailed())
			}
			if got := f.ZeroFilledRanges(); len(got) != 0 {
				t.Fatalf("speculative miss reported ranges %v", got)
			}

			n, err := f.ReadAtCtx(playbackCtx(), buf, 3*size)
			if name == "definitive" {
				if err != nil || n != size || !allZero(buf) {
					t.Fatalf("the counted read must admit the definitive hole itself: %d bytes, err %v", n, err)
				}
				if fetcher.callCount(3) != 2 {
					t.Fatalf("the counted read reused the speculative result: %d fetches", fetcher.callCount(3))
				}
				if holes := f.ZeroFilledSegments(); holes != 1 {
					t.Fatalf("holes = %d, want 1", holes)
				}
			} else if err == nil || f.ZeroFilledSegments() != 0 {
				t.Fatalf("an unverified 430 must still fail a counted read: %d bytes, err %v", n, err)
			}
		})
	}
}

// waitForInflightWaiters blocks until n readers share the fetch for index. It
// polls the file's own bookkeeping with Gosched rather than sleeping, so the
// test acts only once the join it is about has happened.
func waitForInflightWaiters(t *testing.T, f *File, index, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		f.downloadMu.Lock()
		req, ok := f.inflightDownloads[index]
		got := 0
		if ok {
			got = req.waiters
		}
		f.downloadMu.Unlock()
		if got >= n {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("fewer than %d readers joined the fetch for segment %d", n, index)
}

// A counted reader that joins a fetch a speculative reader started makes it a
// counted fetch: the hole is admitted once, for the reader that asked for it.
func TestCountedReaderJoiningSpeculativeFetchAdmitsTheHoleOnce(t *testing.T) {
	const size = 1024
	fetcher := newGatedIndexFetcher(size, 3, definitiveMissing("<seg-3>"))
	t.Cleanup(fetcher.Release) // a failed assertion must not leave the fetch parked
	f := newGatingFile(8, size, fetcher)
	detectMap(t, f)

	specErr := make(chan error, 1)
	go func() {
		buf := make([]byte, size)
		_, err := f.ReadAtCtx(WithSpeculativeRead(playbackCtx(), true), buf, 3*size)
		specErr <- err
	}()
	awaitSignal(t, fetcher.observed, "the speculative fetch to reach the provider")

	counted := make(chan []byte, 1)
	countedErr := make(chan error, 1)
	go func() {
		data, err := f.DownloadSegment(playbackCtx(), 3)
		counted <- data
		countedErr <- err
	}()
	waitForInflightWaiters(t, f, 3, 2)
	fetcher.Release()

	if err := awaitSignal(t, countedErr, "the counted read to return"); err != nil {
		t.Fatalf("counted reader: %v", err)
	}
	if data := awaitSignal(t, counted, "the counted read data"); len(data) != size || !allZero(data) {
		t.Fatalf("counted reader got %d bytes, want %d zeros", len(data), size)
	}
	if err := awaitSignal(t, specErr, "the speculative read to return"); err != nil {
		t.Fatalf("the speculative waiter shares the counted outcome: %v", err)
	}
	if holes := f.ZeroFilledSegments(); holes != 1 {
		t.Fatalf("holes = %d, want exactly 1", holes)
	}
	if fetcher.callCount() != 1 {
		t.Fatalf("shared fetch ran %d times, want 1", fetcher.callCount())
	}
}

// Building the segment map reads articles to measure them. With no cache to hide
// behind, an unverified 430 there fails the build and records nothing.
func TestColdMapProbeOfUnverifiedMissingArticleRecordsNoHole(t *testing.T) {
	const size = 1024
	errs := map[int]error{}
	for i := 1; i < 12; i++ {
		errs[i] = bare430(fmt.Sprintf("<seg-%d>", i))
	}
	f := newGatingFile(12, size, newIndexErrFetcher(size, errs))

	// No skip-gap flag: the probing path a cold archive read takes.
	if err := f.EnsureSegmentMapCtx(context.Background()); err == nil {
		t.Fatal("a map built from unverified misses must not claim success")
	}
	if holes := f.ZeroFilledSegments(); holes != 0 {
		t.Fatalf("cold-map probing recorded %d holes from unverified 430s", holes)
	}
}

// detectMap builds the segment map the way a play request does, so offsets are
// decoded offsets and ZeroFilledRanges has something truthful to report.
func detectMap(t *testing.T, f *File) {
	t.Helper()
	if err := f.EnsureSegmentMapCtx(playbackCtx()); err != nil {
		t.Fatalf("EnsureSegmentMapCtx: %v", err)
	}
}

// gatedIndexFetcher answers every article at once except index, whose fetch
// waits for Release and then fails with err. observed carries each call for
// that index, so a test knows the fetch is parked.
type gatedIndexFetcher struct {
	size     int
	index    int
	err      error
	observed chan struct{}
	release  chan struct{}
	once     sync.Once

	mu    sync.Mutex
	calls int
}

func newGatedIndexFetcher(size, index int, err error) *gatedIndexFetcher {
	return &gatedIndexFetcher{size: size, index: index, err: err, observed: make(chan struct{}, 8), release: make(chan struct{})}
}

func (g *gatedIndexFetcher) Release() { g.once.Do(func() { close(g.release) }) }

func (g *gatedIndexFetcher) FetchSegment(ctx context.Context, seg *nzb.Segment, _ []string) (pool.SegmentData, error) {
	idx := seg.Number - 1
	if idx != g.index {
		return pool.SegmentData{Body: segmentPayload(idx, g.size)}, nil
	}
	g.mu.Lock()
	g.calls++
	g.mu.Unlock()
	g.observed <- struct{}{}
	select {
	case <-ctx.Done():
		return pool.SegmentData{}, ctx.Err()
	case <-g.release:
	}
	return pool.SegmentData{}, g.err
}

func (g *gatedIndexFetcher) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

// ---- cancellation keeps its cause -------------------------------------------

// endsContextThen returns err once ctx has ended: the shape of a fetch that
// finishes after the request was cancelled or ran out of time.
type endsContextThen struct {
	cancel context.CancelFunc
	err    error
}

func (e *endsContextThen) FetchSegment(ctx context.Context, _ *nzb.Segment, _ []string) (pool.SegmentData, error) {
	if e.cancel != nil {
		e.cancel()
	}
	<-ctx.Done()
	return pool.SegmentData{}, e.err
}

func typed430Of(err error) bool {
	var tp *textproto.Error
	return errors.As(err, &tp) && tp.Code == 430
}

// A read that ends in a cancelled or expired context keeps both what the
// provider said and why the attempt ended, as typed wraps. It is a cancellation
// first: no verdict, no hole, nothing for a layer above to mistake for evidence,
// whether the provider's last word was a bare 430 or even an attested miss.
func TestCancelledReadKeepsTheProviderCauseAndTheContextCause(t *testing.T) {
	const size = 1024
	for _, index := range []int{0, 3} {
		for name, provider := range map[string]error{
			"bare typed 430":           bare430("<seg-x>"),
			"attested miss after done": definitiveMissing("<seg-x>"),
		} {
			t.Run(fmt.Sprintf("%s at %d", name, index), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f := NewFile(ctx, damagedNZBFile(8, size), nil, &endsContextThen{cancel: cancel, err: provider})

				data, err := f.DownloadSegment(playbackCtx(), index)
				if data != nil || err == nil {
					t.Fatalf("want a failing read, got %d bytes, err %v", len(data), err)
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("the cancellation was lost: %v", err)
				}
				if !typed430Of(err) {
					t.Fatalf("the provider's own 430 was lost: %v", err)
				}
				if errors.Is(err, ErrSegmentMissing) || errors.Is(err, ErrSegmentInconclusive) {
					t.Fatalf("a cancelled attempt was given a retrieval verdict: %v", err)
				}
				if holes := f.ZeroFilledSegments(); holes != 0 || f.IsFailed() {
					t.Fatalf("a cancelled read left %d holes (failed=%v)", holes, f.IsFailed())
				}
			})
		}
	}

	// Control: an expired deadline is the same, with its own type.
	t.Run("deadline exceeded", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		f := NewFile(ctx, damagedNZBFile(8, size), nil, &endsContextThen{err: bare430("<seg-x>")})
		_, err := f.DownloadSegment(playbackCtx(), 0)
		if !errors.Is(err, context.DeadlineExceeded) || !typed430Of(err) || errors.Is(err, ErrSegmentMissing) {
			t.Fatalf("want the deadline and the 430 kept and no verdict: %v", err)
		}
	})
}
