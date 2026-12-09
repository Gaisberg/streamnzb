package stremio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// A failed startup that proves nothing about the copy settles nothing: not the
// copy cursor, not the slot, not History, not an indexer's grab score, not the
// candidate list, not a cached failed blueprint, not AvailNZB. These tests run
// the real playback service (its NZB download and startup budget) behind the
// real play route; the one exception, named where it is used, injects the error
// a heuristic scan would return.

// scriptedNZBIndexer answers DownloadNZB per copy (told apart by the host of its
// URL) with whatever the test scripted, and counts the calls.
type scriptedNZBIndexer struct {
	mu    sync.Mutex
	calls map[string]int
	// answer decides one download. Nil means the download is gated until ctx ends.
	answer func(ctx context.Context, copyID string) ([]byte, error)
}

func (s *scriptedNZBIndexer) DownloadNZB(ctx context.Context, url string) ([]byte, error) {
	id := "0"
	if strings.HasPrefix(url, "https://1.invalid") {
		id = "1"
	}
	s.mu.Lock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[id]++
	answer := s.answer
	s.mu.Unlock()
	if answer == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return answer(ctx, id)
}

func (s *scriptedNZBIndexer) set(answer func(ctx context.Context, copyID string) ([]byte, error)) {
	s.mu.Lock()
	s.answer = answer
	s.mu.Unlock()
}

func (s *scriptedNZBIndexer) callsFor(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[id]
}

func (*scriptedNZBIndexer) Search(context.Context, indexer.SearchRequest) (*indexer.SearchResponse, error) {
	return &indexer.SearchResponse{}, nil
}
func (*scriptedNZBIndexer) Name() string               { return "Scripted" }
func (*scriptedNZBIndexer) GetUsage() indexer.Usage    { return indexer.Usage{} }
func (*scriptedNZBIndexer) Ping(context.Context) error { return nil }

func newStartupFixture(t *testing.T, startupTimeout time.Duration) (copyRetireFixture, *scriptedNZBIndexer, *persistence.StateManager, []string, *session.Session) {
	t.Helper()
	f, mgr, urls := slotFixture(t, 2)
	idx := &scriptedNZBIndexer{}
	f.server.indexer = idx
	f = f.withFailingPrepare(t)
	f.server.playback.StartupTimeout = func() time.Duration { return startupTimeout }
	slotSession := f.resolve(t, "NZBGeek")
	return f, idx, mgr, urls, slotSession
}

// requireNothingSettled is the contract for a failure that proves nothing.
func requireNothingSettled(t *testing.T, f copyRetireFixture, mgr *persistence.StateManager, urls []string, held *session.Session) {
	t.Helper()
	if f.manager.PeekSession(f.slot) != held || isClosedSession(held) {
		t.Fatal("the slot's session was replaced or closed")
	}
	if held.CopyRetired() || f.manager.SlotCopyIndex(f.slot) != 0 {
		t.Fatalf("the shared copy cursor moved to %d", f.manager.SlotCopyIndex(f.slot))
	}
	if f.manager.GetSlotFailedDuringPlayback(f.slot) {
		t.Fatal("the slot was marked failed")
	}
	requireNoDurableVerdict(t, mgr, urls)
	for _, row := range historyRows(t, mgr, f.slot) {
		if rowState(row) == "failed" {
			t.Fatalf("a failed History row was written: %s", describeRows(historyRows(t, mgr, f.slot)))
		}
	}
	for name, st := range f.server.GetGrabIndexerStats() {
		if st.Failed != 0 {
			t.Fatalf("indexer %s was debited %d failed grabs", name, st.Failed)
		}
	}
	if _, ok := f.server.playlistCache.Load(f.key.CacheKey()); !ok {
		t.Fatal("the candidate list was filtered")
	}
	if bp := held.Blueprint(); bp != nil && bp.Kind() == "failed" {
		t.Fatal("a failed blueprint was cached on the slot's session")
	}
}

func retryable(t *testing.T, rec interface {
	Result() *http.Response
}) {
	t.Helper()
	res := rec.Result()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("status %d Retry-After %q, want a retryable 503", res.StatusCode, res.Header.Get("Retry-After"))
	}
}

// A startup that exceeds its budget is not a verdict: nothing is settled and the
// copy opens again on the next request.
func TestStartupTimeoutSettlesNothingAndTheCopyRecovers(t *testing.T) {
	f, idx, mgr, urls, held := newStartupFixture(t, 100*time.Millisecond)
	// Every download waits at the gate, so each prepare ends by the startup budget.
	gate := make(chan struct{})
	idx.set(func(ctx context.Context, _ string) ([]byte, error) {
		select {
		case <-gate:
			return nil, errors.New("dial tcp: i/o timeout")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	retryable(t, f.requestSlot(t, f.slot))
	requireNothingSettled(t, f, mgr, urls, held)
	if idx.callsFor("0") != 1 {
		t.Fatalf("copy A was downloaded %d times", idx.callsFor("0"))
	}

	// The gate opens. The download the first request left running ends (joining it
	// returns once it has), and the next request starts a new one for the same copy.
	close(gate)
	if _, err := held.GetOrDownloadNZBWithContext(context.Background(), f.manager); err == nil {
		t.Fatal("the gated download was expected to end in its scripted failure")
	}
	idx.set(func(context.Context, string) ([]byte, error) { return nil, nil })
	before := idx.callsFor("0")
	f.requestSlot(t, f.slot)
	if idx.callsFor("0") <= before {
		t.Fatalf("copy A was downloaded %d times (was %d before the retry); it must be tried again once the gate opens", idx.callsFor("0"), before)
	}
}

// The classification itself: typed causes only.
func TestIsTemporaryStartupErr(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":                           {nil, false},
		"inconclusive retrieval":        {fmt.Errorf("x: %w", unpack.ErrSegmentInconclusive), true},
		"startup timeout":               {fmt.Errorf("%w during probe", ErrPlaybackStartupTimeout), true},
		"fast probe over missing":       {fmt.Errorf("%w: %w", unpack.ErrArchiveFastProbe, unpack.ErrSegmentMissing), true},
		"indexer limit":                 {fmt.Errorf("download limit reached: %w", indexer.ErrRateLimited), true},
		"limit words only":              {fmt.Errorf("download limit reached"), false},
		"missing everywhere, 429 words": {fmt.Errorf("article x returned status 429 on provider: %w", unpack.ErrSegmentMissing), false},
		"deadline":                      {context.DeadlineExceeded, true},
		"STAT verdict":                  {fmt.Errorf("x: %w", ErrFirstSegmentUnavailable), false},
		"missing article":               {fmt.Errorf("x: %w", unpack.ErrSegmentMissing), false},
		"not in nzb":                    {fmt.Errorf("x: %w", unpack.ErrSegmentNotInNZB), false},
		"only the words":                {errors.New("segment unavailable"), false},
		"words naming a timeout":        {errors.New("playback startup timeout"), false},
		"words naming unavailable":      {errors.New("segment unavailable: 430"), false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := isTemporaryStartupErr(tc.err); got != tc.want {
				t.Fatalf("isTemporaryStartupErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// ---- cancellation under a live request -------------------------------------------

// A cancellation in an error is not the client leaving. The NZB fetch returns
// context.Canceled (or a deadline) of its own while the client is connected and
// the session is open: that is a failure to look, so the client is told to retry
// (503, Retry-After: 1) instead of being left with an empty 200, and nothing is
// settled. The same source is then tried again.
func TestCancelledNZBFetchUnderALiveRequestIsRetryable(t *testing.T) {
	for name, cause := range map[string]error{
		"operation cancelled": context.Canceled,
		"operation deadline":  context.DeadlineExceeded,
		"wrapped cancelled":   fmt.Errorf("indexer request: %w", context.Canceled),
	} {
		t.Run(name, func(t *testing.T) {
			f, idx, mgr, urls, held := newStartupFixture(t, time.Minute)
			cause := cause
			idx.set(func(context.Context, string) ([]byte, error) { return nil, cause })

			rec := f.requestSlot(t, f.slot)
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
				t.Fatalf("status %d Retry-After %q body %q: a connected client must be told to retry, not left with an empty answer",
					rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
			}
			requireNothingSettled(t, f, mgr, urls, held)

			// The source recovers (its NZB is then empty, a finding about the copy,
			// not about the outage): the same copy is the one tried first again.
			idx.set(func(context.Context, string) ([]byte, error) { return nil, nil })
			before := idx.callsFor("0")
			f.requestSlot(t, f.slot)
			if idx.callsFor("0") <= before {
				t.Fatalf("copy A was downloaded %d times (was %d before the retry); the retry must start at the same copy", idx.callsFor("0"), before)
			}
		})
	}
}

// gatedDownload blocks the NZB fetch until release is closed, then returns err.
func gatedDownload(idx *scriptedNZBIndexer, err error) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	idx.set(func(context.Context, string) ([]byte, error) {
		once.Do(func() { close(entered) })
		<-release
		return nil, err
	})
	return entered, release
}

// The client really leaves while the fetch is in flight: nothing is written and
// nothing is settled on its account.
func TestClientLeavingDuringNZBFetchIssuesNoVerdict(t *testing.T) {
	f, idx, mgr, urls, held := newStartupFixture(t, time.Minute)
	entered, release := gatedDownload(idx, context.Canceled)
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec, done := f.play(ctx)
	waitFor(t, entered, done, "the NZB fetch to start")
	cancel()
	waitDone(t, done)
	free()

	if rec.Code == http.StatusServiceUnavailable || rec.Body.Len() != 0 {
		t.Fatalf("a departed client was answered (%d, %q)", rec.Code, rec.Body.String())
	}
	requireNothingSettled(t, f, mgr, urls, held)
}

// A session closed on purpose while the fetch is in flight ends the request as it
// always did: no answer, and no verdict from the cancellation it caused.
func TestSessionClosedOnPurposeDuringNZBFetchEndsTheRequestQuietly(t *testing.T) {
	f, idx, mgr, urls, held := newStartupFixture(t, time.Minute)
	// Closing the session resolves its History row from an asynchronous callback; the
	// server announces each such write, which is what the test waits for.
	recorded := make(chan struct{}, 16)
	f.server.onAttemptRecorded = func() {
		select {
		case recorded <- struct{}{}:
		default:
		}
	}
	counts := withAvailNZB(t, f)
	reportable(held)
	entered, release := gatedDownload(idx, context.Canceled)
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)

	rec, done := f.play(context.Background())
	waitFor(t, entered, done, "the NZB fetch to start")
	for len(recorded) > 0 { // what was written before the close is not what is waited for
		<-recorded
	}
	f.manager.DeleteSession(f.slot) // the dashboard closes it
	waitDone(t, done)
	free()
	awaitSignal(t, recorded, "the close callback to settle the History row")

	if rec.Code == http.StatusServiceUnavailable || rec.Body.Len() != 0 {
		t.Fatalf("a deliberately closed session was answered (%d, %q)", rec.Code, rec.Body.String())
	}
	// A deliberate close may leave one unclassified History attempt (a short play,
	// not a failure of the release); it may not leave a failed verdict, a debit, a
	// durable bad-release decision or a report.
	for _, row := range historyRows(t, mgr, f.slot) {
		if rowState(row) == "failed" && row.FailureReason != attemptEndedUnclassified {
			t.Fatalf("a failed History verdict was written: %s", describeRows(historyRows(t, mgr, f.slot)))
		}
	}
	for name, st := range f.server.GetGrabIndexerStats() {
		if st.Failed != 0 {
			t.Fatalf("indexer %s was debited %d failed grabs", name, st.Failed)
		}
	}
	requireNoDurableVerdict(t, mgr, urls)
	if _, bad := counts.get(); bad != 0 {
		t.Fatalf("%d bad reports reached AvailNZB", bad)
	}
	if held.CopyRetired() || f.manager.SlotCopyIndex(f.slot) != 0 {
		t.Fatal("the cancellation moved the copy cursor")
	}
}

// The same, over a real HTTP connection through the play route and the real
// playback service: the client's response is a 503 with Retry-After, not an
// empty 200.
func TestCancelledNZBFetchIsA503OverHTTP(t *testing.T) {
	f, idx, mgr, urls, held := newStartupFixture(t, time.Minute)
	idx.set(func(context.Context, string) ([]byte, error) { return nil, context.Canceled })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.server.servePlaySlot(w, r, f.stream, f.slot)
	}))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/play/slot")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("status %d Retry-After %q, want 503 with Retry-After: 1", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	requireNothingSettled(t, f, mgr, urls, held)
}
