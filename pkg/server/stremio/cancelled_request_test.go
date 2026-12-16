package stremio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/ebml"
	"streamnzb/pkg/media/loader"
)

// A request that has been cancelled initiates nothing: when the provider's answer
// arrives after the client has gone, even a conclusive one, no copy is retired, no
// History row, verdict or debit is written, nothing is reported, and nothing is
// written to the connection. A request that is still connected keeps every
// conclusion it has always drawn.

// requireNoNegativeSettlement is requireNothingSettledHTTP for a request that may
// already have streamed: a good play can legitimately have been reported, but
// nothing negative may have been settled.
func requireNoNegativeSettlement(t *testing.T, f copyRetireFixture, mgr *persistence.StateManager, urls []string, counts *availCounts) {
	t.Helper()
	sess := f.manager.PeekSession(f.slot)
	if sess == nil || isClosedSession(sess) || sess.CopyRetired() || f.manager.SlotCopyIndex(f.slot) != 0 {
		t.Fatal("the slot's copy was retired or its session dropped")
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
	if _, bad := counts.get(); bad != 0 {
		t.Fatalf("%d bad reports reached AvailNZB", bad)
	}
}

// A read that fails after the client has gone: settled by nobody. At the point
// where a serve settles a read error, a cancelled request does nothing and a live
// one does what it always did.
func TestLateReadErrorIsNotSettledForACancelledRequest(t *testing.T) {
	f, mgr, urls := slotFixture(t, 1)
	counts := withAvailNZB(t, f)
	sess := reportable(f.resolve(t, "NZBGeek"))
	corrupt := fmt.Errorf("read: %w", decode.ErrCorrupt)

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodGet, "/play/slot", nil).WithContext(gone)
	if f.server.failServedCopyForRequest(r, f.stream, sess, corrupt) {
		t.Fatal("a cancelled request settled a read error")
	}
	requireNoNegativeSettlement(t, f, mgr, urls, counts)

	// Control: the same error on a live request is the conclusion it always was.
	live := httptest.NewRequest(http.MethodGet, "/play/slot", nil)
	if !f.server.failServedCopyForRequest(live, f.stream, sess, corrupt) {
		t.Fatal("a live request must settle corruption")
	}
	if !badReleaseRecorded(t, mgr, urls[0]) {
		t.Fatal("a live request must record its verdict")
	}
}

// writeRecorder passes a response through and remembers whether anything was
// written to it.
type writeRecorder struct {
	http.ResponseWriter
	wrote atomic.Bool
}

func (w *writeRecorder) WriteHeader(code int) {
	w.wrote.Store(true)
	w.ResponseWriter.WriteHeader(code)
}
func (w *writeRecorder) Write(b []byte) (int, error) {
	w.wrote.Store(true)
	return w.ResponseWriter.Write(b)
}
func (w *writeRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Before the first byte, over a real connection: the client leaves while the
// range's first article is outstanding, and the provider then answers with typed
// corruption, a conclusion a live request would act on at once. Nothing is
// settled and nothing is written. The same answer to a live request is the
// control: it retires the copy and records its verdict.
func TestCancelledBeforeFirstByteIssuesNoVerdictAndWritesNothing(t *testing.T) {
	f, mgr, urls := slotFixture(t, 2)
	counts := withAvailNZB(t, f)
	f.server.playback = nil
	held := reportable(f.resolve(t, "NZBGeek"))

	corrupt := fmt.Errorf("fetch segment <seg-3>: %w", decode.ErrCorrupt)
	entered, release := make(chan struct{}), make(chan struct{})
	var enterOnce, freeOnce sync.Once
	free := func() { freeOnce.Do(func() { close(release) }) }
	t.Cleanup(free)
	articles := &scriptedArticles{hook: func(idx int) error {
		if idx != 3 {
			return nil
		}
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return corrupt
		case <-time.After(gateBound):
			return errors.New("test barrier was never released")
		}
	}}
	file := newServedCopy(t, f, held, articles).file

	var wrote *writeRecorder
	serverCtx := make(chan context.Context, 1)
	handled := make(chan struct{})
	serveCancellable := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		serverCtx <- r.Context()
		stream, err := file.OpenPlaybackStreamCtx(loader.WithSkipGapProbing(ctx, true))
		if err != nil {
			t.Errorf("open: %v", err)
			return
		}
		wrote = &writeRecorder{ResponseWriter: w}
		f.server.servePlaybackStream(wrote, r, f.stream, &resolvedPlayback{
			session: held, sessionID: held.ID, stream: stream,
			name: "video.mkv", size: int64(loaderSegCount * loaderSegSize), ctx: ctx, cancel: cancel,
		}, time.Now())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handled)
		labeled(t, func() { serveCancellable(w, r) })
	}))
	t.Cleanup(srv.Close)

	clientCtx, cancelClient := context.WithCancel(context.Background())
	t.Cleanup(cancelClient)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		req, _ := http.NewRequestWithContext(clientCtx, http.MethodGet, srv.URL, nil)
		req.Header.Set("Range", articleRange(3))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	awaitSignal(t, entered, "the first article of the range to be requested")
	cancelClient()
	awaitSignal(t, gone, "the client to be gone")
	select {
	case <-awaitSignal(t, serverCtx, "the handler to start").Done():
	case <-time.After(gateBound):
		t.Fatal("the server never noticed the client had gone")
	}
	free()
	awaitSignal(t, handled, "the handler to finish")

	requireNoNegativeSettlement(t, f, mgr, urls, counts)
	if wrote.wrote.Load() {
		t.Fatal("a response was written to a client that had gone")
	}
	if articles.calls[3] == 0 {
		t.Fatal("the held article was never fetched: the scenario did not run")
	}

	// Control: a connected request meeting the same answer retires the copy.
	articles.hook = nil
	articles.set(3, corrupt)
	c := newServedCopy(t, f, held, articles)
	if rec := c.get(t, articleRange(3)); rec.Code == http.StatusPartialContent || rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("a connected request was answered %d for corruption", rec.Code)
	}
	if f.manager.PeekSession(f.slot) == held {
		t.Fatal("control: a connected request must retire the corrupt copy")
	}
}

// The client leaves while the serve is reading the head of an extensionless
// stream to type it, and the read fails retryably as the connection drops. The
// serve must write nothing, not even the retry answer.
func TestCancelledDuringContentTypeReadWritesNothing(t *testing.T) {
	f, _ := newHistoryFixture(t, 1)
	autoSave := false
	f.server.config.LibraryAutoSave = &autoSave
	sess := f.resolve(t, "NZBGeek")
	sess.Once(onceFallbackPrefetched)
	startup := f.manager.BeginSessionStartup(sess)
	if startup == nil {
		t.Fatal("startup should register")
	}
	defer startup.Release()
	defer sess.CancelDeferred()

	data := mp4Bytes(8192)
	ctx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	st := &cancellingStream{sniffStream: newSniffStream(data), cancel: cancelReq}
	st.failBelow, st.failErr = 1024, fmt.Errorf("fetch: %w", loader.ErrSegmentInconclusive)

	req := httptest.NewRequest(http.MethodGet, "/play/"+f.slot, nil).WithContext(ctx)
	req.Header.Set("Range", "bytes=4096-")
	rec := httptest.NewRecorder()
	var pctx context.Context
	var cancel context.CancelFunc
	// Started under the test label so the watcher it spawns is joined before the test ends.
	labeled(t, func() { pctx, cancel = f.server.playbackContext(req, sess) })
	defer drainLabeled(t)
	defer cancel()
	wr := &writeRecorder{ResponseWriter: deadlineRecorder{rec}}
	f.server.servePlaybackStream(wr, req, f.stream, &resolvedPlayback{
		session: sess, sessionID: sess.ID, stream: st,
		name: "movie", size: int64(len(data)), ctx: pctx, cancel: cancel, startup: startup,
	}, time.Now())

	if !st.fired.Load() {
		t.Fatal("the content-type read never ran: the scenario did not run")
	}
	if wr.wrote.Load() || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("a response was written to a client that had gone: wrote=%v status=%d body=%d", wr.wrote.Load(), rec.Code, rec.Body.Len())
	}
}

// cancellingStream ends the request on the first read that fails.
type cancellingStream struct {
	*sniffStream
	cancel context.CancelFunc
	fired  atomic.Bool
}

func (s *cancellingStream) Read(p []byte) (int, error) {
	n, err := s.sniffStream.Read(p)
	if err != nil && s.fired.CompareAndSwap(false, true) {
		s.cancel()
	}
	return n, err
}

func (s *cancellingStream) ZeroFilledRanges() []ebml.Range { return nil }

// closeCancelStream fails every read as scripted and ends the request when it is
// closed, which is how a client leaving while the serve settles a failed read looks:
// the request was live when the failure was acted on and is gone by the time the
// serve would write its answer.
type closeCancelStream struct {
	*sniffStream
	cancel context.CancelFunc
}

func (s *closeCancelStream) Close() error { s.cancel(); return nil }

// The client leaves during the fatal-read callback or the stream close: the
// existing guards (before the read's conclusion is acted on) were already past. Nothing
// is written for it, whichever answer the failure called for. The failure itself stands.
func TestCancelDuringSettlementAndCloseWritesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		err         error
		name        string
		failBelow   int64
		wantRetired bool // the failure is one the live request settled
	}{
		"fatal read, single copy":     {fmt.Errorf("read: %w", decode.ErrCorrupt), "movie.mp4", 1 << 20, true},
		"retryable read":              {fmt.Errorf("fetch: %w", loader.ErrSegmentInconclusive), "movie.mp4", 1 << 20, false},
		"retryable content type read": {fmt.Errorf("fetch: %w", loader.ErrSegmentInconclusive), "movie", 1024, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newHistoryFixture(t, 1)
			autoSave := false
			f.server.config.LibraryAutoSave = &autoSave
			sess := f.resolve(t, "NZBGeek")
			sess.Once(onceFallbackPrefetched)
			startup := f.manager.BeginSessionStartup(sess)
			if startup == nil {
				t.Fatal("startup should register")
			}
			defer startup.Release()
			defer sess.CancelDeferred()

			data := mp4Bytes(8192)
			ctx, cancelReq := context.WithCancel(context.Background())
			defer cancelReq()
			st := &closeCancelStream{sniffStream: newSniffStream(data), cancel: cancelReq}
			st.failBelow, st.failErr = tc.failBelow, tc.err

			req := httptest.NewRequest(http.MethodGet, "/play/"+f.slot, nil).WithContext(ctx)
			req.Header.Set("Range", "bytes=4096-")
			rec := httptest.NewRecorder()
			var pctx context.Context
			var cancel context.CancelFunc
			// Started under the test label so the watcher it spawns is joined before the test ends.
			labeled(t, func() { pctx, cancel = f.server.playbackContext(req, sess) })
			defer drainLabeled(t)
			defer cancel()
			wr := &writeRecorder{ResponseWriter: deadlineRecorder{rec}}
			f.server.servePlaybackStream(wr, req, f.stream, &resolvedPlayback{
				session: sess, sessionID: sess.ID, stream: st,
				name: tc.name, size: int64(len(data)), ctx: pctx, cancel: cancel, startup: startup,
			}, time.Now())

			if st.reads.Load() == 0 {
				t.Fatal("the range was never read: the scenario did not run")
			}
			if wr.wrote.Load() || rec.Body.Len() != 0 || rec.Header().Get("Location") != "" {
				t.Fatalf("a response was written to a client that had gone: status %d location %q", rec.Code, rec.Header().Get("Location"))
			}
			if tc.wantRetired != f.manager.GetSlotFailedDuringPlayback(f.slot) {
				t.Fatalf("slot failed = %v, want %v", f.manager.GetSlotFailedDuringPlayback(f.slot), tc.wantRetired)
			}
		})
	}
}
