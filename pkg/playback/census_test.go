package playback

import (
	"context"
	"errors"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/unpack"
)

// censusVol implements unpack.UnpackableFile (so it fits a blueprint part),
// statCapableFile (so the census can STAT it) and statWidthHinter.
type censusVol struct {
	name     string
	segments int
	missing  map[int]bool  // segment index -> definitively missing
	statErr  error         // transient error returned for every STAT when set
	delay    time.Duration // per-STAT latency
	width    int           // what the fetcher allows; 0 = no hint
	idless   map[int]bool  // NZB-declared holes: no message id to STAT
	flaky    map[int]int   // segment index -> transient errors still to return
	fetchW   int           // fetch budget the fetcher reports; 0 = none

	mu       sync.Mutex
	stats    []int
	inflight atomic.Int32
	peak     atomic.Int32
}

func (v *censusVol) statCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.stats)
}

func (v *censusVol) Name() string                                               { return v.name }
func (v *censusVol) Size() int64                                                { return int64(v.segments) * 750000 }
func (v *censusVol) EnsureSegmentMap() error                                    { return nil }
func (v *censusVol) OpenStream() (io.ReadSeekCloser, error)                     { return nil, nil }
func (v *censusVol) OpenStreamCtx(context.Context) (io.ReadSeekCloser, error)   { return nil, nil }
func (v *censusVol) OpenReaderAt(context.Context, int64) (io.ReadCloser, error) { return nil, nil }
func (v *censusVol) ReadAt([]byte, int64) (int, error)                          { return 0, nil }
func (v *censusVol) SegmentCount() int                                          { return v.segments }
func (v *censusVol) StatConcurrency() int                                       { return v.width }
func (v *censusVol) FetchConcurrency() int                                      { return v.fetchW }
func (v *censusVol) SegmentHasMessageID(index int) bool                         { return !v.idless[index] }
func (v *censusVol) StatSegmentAt(ctx context.Context, index int) (bool, error) {
	n := v.inflight.Add(1)
	for {
		p := v.peak.Load()
		if n <= p || v.peak.CompareAndSwap(p, n) {
			break
		}
	}
	defer v.inflight.Add(-1)
	if v.delay > 0 {
		select {
		case <-time.After(v.delay):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	v.mu.Lock()
	v.stats = append(v.stats, index)
	flaky := v.flaky != nil && v.flaky[index] > 0
	if flaky {
		v.flaky[index]--
	}
	v.mu.Unlock()
	if v.statErr != nil {
		return false, v.statErr
	}
	if flaky {
		return false, errors.New("transient")
	}
	// The real loader answers (false, nil) for an id-less segment — the same
	// shape as a unanimous 430 — which is exactly why the census must not ask.
	return !v.missing[index] && !v.idless[index], nil
}

func censusBP(vols ...*censusVol) *unpack.ArchiveBlueprint {
	bp := &unpack.ArchiveBlueprint{MainFileName: "movie.mkv"}
	for _, v := range vols {
		bp.Parts = append(bp.Parts, unpack.VirtualPartDef{VolFile: v})
	}
	return bp
}

func TestCensusDetectsHoleAnywhereInTheBody(t *testing.T) {
	// The reported failure: a clean head, a hole deep in the body that the
	// sampled sweep (2 full volumes + 6 points per later volume) had a ~5%
	// chance of seeing. The census looks at every article.
	vols := make([]*censusVol, 96)
	for i := range vols {
		vols[i] = &censusVol{name: "part" + string(rune('a'+i%26)) + string(rune('0'+i/26)), segments: 129, width: 8}
	}
	vols[40].missing = map[int]bool{77: true}

	err := VerifySelectedFileArticles(context.Background(), censusBP(vols...))
	if err == nil {
		t.Fatal("expected the census to reject the release")
	}
	if !errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("expected ErrFirstSegmentUnavailable wrap for bad-release classification, got %v", err)
	}
}

func TestCensusPassesCleanReleaseAndCoversEverything(t *testing.T) {
	vols := []*censusVol{
		{name: "p1", segments: 129, width: 8},
		{name: "p2", segments: 129},
		{name: "p3", segments: 129},
	}
	if err := VerifySelectedFileArticles(context.Background(), censusBP(vols...)); err != nil {
		t.Fatalf("clean release must pass, got %v", err)
	}
	for _, v := range vols {
		if v.statCount() != 129 {
			t.Fatalf("%s: STATed %d of 129 articles", v.name, v.statCount())
		}
	}
}

func TestCensusFailsOpen(t *testing.T) {
	// Transient STAT errors must never reject a release.
	flaky := []*censusVol{{name: "p1", segments: 50, statErr: errors.New("timeout")}}
	if err := VerifySelectedFileArticles(context.Background(), censusBP(flaky...)); err != nil {
		t.Fatalf("transient errors must fail open, got %v", err)
	}
	// Non-archive blueprints are out of scope and must pass.
	if err := VerifySelectedFileArticles(context.Background(), &unpack.DirectBlueprint{}); err != nil {
		t.Fatalf("non-archive blueprint must pass, got %v", err)
	}
	if err := VerifySelectedFileArticles(context.Background(), nil); err != nil {
		t.Fatalf("nil blueprint must pass, got %v", err)
	}
}

func TestCensusBudgetPassesWhatItDidNotReach(t *testing.T) {
	// A large set under a short budget: the census stops in time and passes
	// (no verdict was reached), having asked about a spread of the file.
	vols := make([]*censusVol, 200)
	for i := range vols {
		vols[i] = &censusVol{name: "v" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('0'+i/676)), segments: 129, delay: 200 * time.Microsecond, width: 8}
	}
	// 8 wide at 200 µs a STAT is ~40 STATs/ms: 150 ms reaches a few
	// thousand of the 25,800 articles, well past the 205 anchors even when
	// the race detector slows everything down, and well short of the end.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := VerifySelectedFileArticles(ctx, censusBP(vols...)); err != nil {
		t.Fatalf("an exhausted budget must pass, got %v", err)
	}
	total, touched := 0, 0
	for _, v := range vols {
		if n := v.statCount(); n > 0 {
			touched++
			total += n
		}
	}
	if total == 0 || total >= 200*129 {
		t.Fatalf("expected a partial census, got %d of %d", total, 200*129)
	}
	// Anchors alone touch every volume; the budget must not have starved them.
	if touched < 200 {
		t.Fatalf("anchors must reach every volume, touched %d of 200", touched)
	}
}

func TestCensusWidthComesFromTheFetcher(t *testing.T) {
	vol := &censusVol{name: "p1", segments: 600, delay: 100 * time.Microsecond, width: 3}
	if err := VerifySelectedFileArticles(context.Background(), censusBP(vol)); err != nil {
		t.Fatalf("clean release must pass, got %v", err)
	}
	if peak := vol.peak.Load(); peak > 3 {
		t.Fatalf("census ran %d wide, fetcher allows 3", peak)
	}
	if peak := vol.peak.Load(); peak < 2 {
		t.Fatalf("census ran %d wide, expected to use the allowance", peak)
	}
	// No hint: the default width, not one.
	plain := &censusVol{name: "p2", segments: 600, delay: 100 * time.Microsecond}
	if err := VerifySelectedFileArticles(context.Background(), censusBP(plain)); err != nil {
		t.Fatalf("clean release must pass, got %v", err)
	}
	if peak := plain.peak.Load(); peak > censusDefaultWidth {
		t.Fatalf("unhinted census ran %d wide, default is %d", peak, censusDefaultWidth)
	}
}

// A hole the NZB itself declares is not a provider miss: the census skips it
// (the pre-flight owns it) and passes a release whose only holes are gaps in
// the numbering — except segment 0, which stays fatal as it always was.
func TestCensusSkipsNZBDeclaredHoles(t *testing.T) {
	vols := []*censusVol{
		{name: "p1", segments: 129, width: 8},
		{name: "p2", segments: 129, idless: map[int]bool{40: true, 41: true}},
		{name: "p3", segments: 129},
	}
	if err := VerifySelectedFileArticles(context.Background(), censusBP(vols...)); err != nil {
		t.Fatalf("NZB-declared holes must not be reported as missing on providers, got %v", err)
	}
	if n := vols[1].statCount(); n != 127 {
		t.Fatalf("id-less segments were STATed: %d of 129 asked, want 127", n)
	}
	headless := []*censusVol{{name: "p1", segments: 129, width: 8, idless: map[int]bool{0: true}}}
	if err := VerifySelectedFileArticles(context.Background(), censusBP(headless...)); !errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("a missing first segment stays fatal, got %v", err)
	}
}

func TestCensusOrderIsSpread(t *testing.T) {
	// Any prefix of the order is a uniform sample of the file: after the
	// anchors, the first 64 points of a 4096-article file are spaced no
	// worse than about twice the ideal 64-article stride.
	vol := &censusVol{name: "p1", segments: 4096}
	order := censusOrder([]statCapableFile{vol})
	if len(order) != 4096 {
		t.Fatalf("planned %d, want 4096", len(order))
	}
	prefix := make([]int, 0, 64)
	for _, p := range order[:64] {
		prefix = append(prefix, p.seg)
	}
	sort.Ints(prefix)
	maxGap := prefix[0]
	for i := 1; i < len(prefix); i++ {
		if gap := prefix[i] - prefix[i-1]; gap > maxGap {
			maxGap = gap
		}
	}
	if maxGap > 2*4096/64+8 {
		t.Fatalf("prefix is not spread: max gap %d", maxGap)
	}
	seen := make(map[int]bool, 4096)
	for _, p := range order {
		if seen[p.seg] {
			t.Fatalf("segment %d emitted twice", p.seg)
		}
		seen[p.seg] = true
	}
}

func TestCensusPreloadCtxStaysInsideTheWindow(t *testing.T) {
	// A caller with 12 s left gets 4 s, not the 10 s budget; one with no
	// deadline gets the budget.
	parent, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	ctx, cancel2 := censusPreloadCtx(parent)
	defer cancel2()
	d, ok := ctx.Deadline()
	if !ok || time.Until(d) > 4*time.Second+100*time.Millisecond {
		t.Fatalf("budget = %v, want about a third of 12 s", time.Until(d))
	}
	ctx2, cancel3 := censusPreloadCtx(context.Background())
	defer cancel3()
	d2, _ := ctx2.Deadline()
	if left := time.Until(d2); left > censusPreloadBudget || left < censusPreloadBudget-100*time.Millisecond {
		t.Fatalf("budget = %v, want %v", left, censusPreloadBudget)
	}
}

func TestVerifyAllArticlesCensusesABareFile(t *testing.T) {
	v := &censusVol{name: "movie.mkv", segments: 1200, missing: map[int]bool{777: true}, width: 8}
	files := []unpack.UnpackableFile{&censusVol{name: "other.nfo", segments: 2}, v}
	bp := &unpack.DirectBlueprint{FileName: "movie.mkv", FileIndex: 1}
	err := VerifyAllArticles(context.Background(), bp, files)
	if !errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("a hole in a bare file must reject as a bad release, got %v", err)
	}
	clean := &censusVol{name: "movie.mkv", segments: 1200, width: 8}
	if err := VerifyAllArticles(context.Background(), &unpack.DirectBlueprint{FileIndex: 0}, []unpack.UnpackableFile{clean}); err != nil {
		t.Fatalf("clean bare file: %v", err)
	}
	if clean.statCount() != 1200 {
		t.Fatalf("every article must be asked, got %d of 1200", clean.statCount())
	}
}

func TestVerifyAllArticlesFailsClosed(t *testing.T) {
	// Nothing to census: a blueprint type the census cannot read.
	if err := VerifyAllArticles(context.Background(), &unpack.FailedBlueprint{}, nil); !errors.Is(err, ErrArticlesUnverified) {
		t.Fatalf("unreadable blueprint must be unverified, got %v", err)
	}
	// Budget runs out before the census finishes.
	slow := &censusVol{name: "v1.rar", segments: 400, delay: 20 * time.Millisecond, width: 2}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	// The ingest leaves a 30 s margin before the job deadline; a deadline
	// this close means no budget at all, which is also unverified.
	if err := VerifyAllArticles(ctx, censusBP(slow), nil); !errors.Is(err, ErrArticlesUnverified) {
		t.Fatalf("exhausted budget must be unverified, got %v", err)
	}
}

// instantCensusBackoff makes the retry passes' pauses instant and records
// them.
func instantCensusBackoff(t *testing.T) *[]time.Duration {
	t.Helper()
	var waited []time.Duration
	old := censusSleep
	censusSleep = func(d time.Duration) <-chan time.Time {
		waited = append(waited, d)
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	t.Cleanup(func() { censusSleep = old })
	return &waited
}

func TestVerifyAllArticlesRetriesTransientsWithBackoff(t *testing.T) {
	waited := instantCensusBackoff(t)
	v := &censusVol{name: "v1.rar", segments: 300, width: 4, flaky: map[int]int{10: 1, 20: 1, 30: 1}}
	if err := VerifyAllArticles(context.Background(), censusBP(v), nil); err != nil {
		t.Fatalf("a transient answered on the second ask must pass: %v", err)
	}
	if v.statCount() != 303 {
		t.Fatalf("expected 300 asks plus 3 retries, got %d", v.statCount())
	}
	if len(*waited) != 1 || (*waited)[0] != censusRetryBackoff[0] {
		t.Fatalf("one retry pass should pause %v first, paused %v", censusRetryBackoff[0], *waited)
	}

	// An article that errors on the first ask and every retry but the last
	// still passes: each pass waits longer than the one before.
	*waited = nil
	slow := &censusVol{name: "v1.rar", segments: 300, width: 4, flaky: map[int]int{10: len(censusRetryBackoff)}}
	if err := VerifyAllArticles(context.Background(), censusBP(slow), nil); err != nil {
		t.Fatalf("a transient answered on the last retry must pass: %v", err)
	}
	if len(*waited) != len(censusRetryBackoff) {
		t.Fatalf("expected %d retry passes, got pauses %v", len(censusRetryBackoff), *waited)
	}

	stubborn := &censusVol{name: "v1.rar", segments: 300, width: 4, flaky: map[int]int{10: len(censusRetryBackoff) + 5}}
	if err := VerifyAllArticles(context.Background(), censusBP(stubborn), nil); !errors.Is(err, ErrArticlesUnverified) {
		t.Fatalf("an article that errors on every attempt must leave the file unverified, got %v", err)
	}
	if stubborn.statCount() != 300+len(censusRetryBackoff) {
		t.Fatalf("expected 300 asks plus one per retry pass, got %d", stubborn.statCount())
	}
}

// A job deadline that arrives during a pause ends the census as unverified
// rather than sleeping past it.
func TestVerifyAllArticlesRetryPauseHonoursTheBudget(t *testing.T) {
	old := censusSleep
	censusSleep = func(time.Duration) <-chan time.Time { return nil } // never fires
	defer func() { censusSleep = old }()
	v := &censusVol{name: "v1.rar", segments: 50, width: 4, flaky: map[int]int{10: 1}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second+300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := VerifyAllArticles(ctx, censusBP(v), nil); !errors.Is(err, ErrArticlesUnverified) {
		t.Fatalf("a budget that ends in a pause must be unverified, got %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the census slept %v past its budget", took)
	}
}

func TestIngestCensusWidthComesFromTheFetchBudget(t *testing.T) {
	cases := []struct{ fetch, stat, want int }{
		{200, 6, 32}, // a share of 200 connections, capped
		{96, 6, 16},  // 96 / 6 sharers
		{0, 6, 8},    // no fetch hint: the STAT hint, raised to the floor
		{0, 0, 8},    // no hints at all
		{30, 2, 8},   // a small pool still gets the floor
	}
	for _, c := range cases {
		v := &censusVol{name: "v", segments: 10, width: c.stat, fetchW: c.fetch}
		if got := ingestCensusWidth([]statCapableFile{v}); got != c.want {
			t.Errorf("fetch=%d stat=%d: width %d, want %d", c.fetch, c.stat, got, c.want)
		}
	}
	v := &censusVol{name: "v", segments: 600, fetchW: 192, delay: 5 * time.Millisecond}
	if err := VerifyAllArticles(context.Background(), censusBP(v), nil); err != nil {
		t.Fatal(err)
	}
	if v.peak.Load() < 16 {
		t.Fatalf("ingest census should run wide, peak in-flight %d", v.peak.Load())
	}
}

func TestVerifyAllArticlesReportsProgress(t *testing.T) {
	v := &censusVol{name: "movie.mkv", segments: 1000, fetchW: 48}
	var reports []int
	progress := func(checked, planned int) {
		if planned != 1000 {
			t.Fatalf("planned %d", planned)
		}
		reports = append(reports, checked)
	}
	if err := VerifyAllArticlesWithProgress(context.Background(), &unpack.DirectBlueprint{FileIndex: 0}, []unpack.UnpackableFile{v}, progress); err != nil {
		t.Fatal(err)
	}
	if len(reports) < 10 {
		t.Fatalf("a thousand-article census should report along the way, got %d reports", len(reports))
	}
	for i := 1; i < len(reports); i++ {
		if reports[i] < reports[i-1] {
			t.Fatalf("progress went backwards: %v", reports)
		}
	}
	if reports[len(reports)-1] != 1000 {
		t.Fatalf("final report must say every article was asked: %v", reports[len(reports)-1])
	}
}

type rebuiltVol struct{ censusVol }

func (r *rebuiltVol) Reconstructed() bool { return true }

func TestVerifyAllArticlesCensusesSplitSevenZip(t *testing.T) {
	v1 := &censusVol{name: "a.7z.001", segments: 500, fetchW: 48}
	v2 := &censusVol{name: "a.7z.002", segments: 500, fetchW: 48, missing: map[int]bool{250: true}}
	bp := &unpack.SevenZipBlueprint{MainFileName: "movie.mkv", Files: []unpack.UnpackableFile{v1, v2}}
	if err := VerifyAllArticles(context.Background(), bp, nil); !errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("a hole in a 7z volume must reject as a bad release, got %v", err)
	}
	clean := &unpack.SevenZipBlueprint{MainFileName: "movie.mkv", Files: []unpack.UnpackableFile{
		&censusVol{name: "b.7z.001", segments: 300, fetchW: 48}, &censusVol{name: "b.7z.002", segments: 300, fetchW: 48}}}
	if err := VerifyAllArticles(context.Background(), clean, nil); err != nil {
		t.Fatalf("clean 7z: %v", err)
	}
}

func TestVerifyAllArticlesSkipsReconstructedVolumes(t *testing.T) {
	rebuilt := &rebuiltVol{censusVol{name: "v.part01.rar", segments: 100, missing: map[int]bool{0: true, 1: true}}}
	rest := &censusVol{name: "v.part02.rar", segments: 100, fetchW: 48}
	bp := &unpack.ArchiveBlueprint{MainFileName: "movie.mkv", Parts: []unpack.VirtualPartDef{{VolFile: rebuilt}, {VolFile: rest}}}
	if err := VerifyAllArticles(context.Background(), bp, nil); err != nil {
		t.Fatalf("a PAR2-rebuilt first volume must not fail the census: %v", err)
	}
	if rebuilt.statCount() != 0 || rest.statCount() != 100 {
		t.Fatalf("rebuilt volume asked %d times, rest %d", rebuilt.statCount(), rest.statCount())
	}
}
