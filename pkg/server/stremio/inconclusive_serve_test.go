package stremio

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// These tests serve one release copy from a real loader file through the real
// serve path. The copy's articles answer as the provider layer would, so what
// the handler does with a read failure is decided by the loader's own evidence
// classification, not by an error the test injects past it.

// scriptedArticles serves the loaderSegCount articles of one copy; the ones in
// failAt answer with the given error until the test restores them.
type scriptedArticles struct {
	// hook, when set, runs first for every article; a non-nil result is its answer.
	hook func(idx int) error

	mu     sync.Mutex
	failAt map[int]error
	calls  map[int]int
}

func (a *scriptedArticles) FetchSegment(_ context.Context, seg *nzb.Segment, _ []string) (pool.SegmentData, error) {
	idx := seg.Number - 1
	a.mu.Lock()
	err := a.failAt[idx]
	if a.calls == nil {
		a.calls = map[int]int{}
	}
	a.calls[idx]++
	a.mu.Unlock()
	if a.hook != nil {
		if err := a.hook(idx); err != nil {
			return pool.SegmentData{}, err
		}
	}
	if err != nil {
		return pool.SegmentData{}, err
	}
	body := make([]byte, loaderSegSize)
	for i := range body {
		body[i] = byte(seg.Number)
	}
	return pool.SegmentData{Body: body, ProviderHost: "news.example"}, nil
}

func (a *scriptedArticles) set(idx int, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failAt == nil {
		a.failAt = map[int]error{}
	}
	if err == nil {
		delete(a.failAt, idx)
		return
	}
	a.failAt[idx] = err
}

// servedCopy is one session's file, kept across requests the way a session keeps
// its loader state, with a fresh stream opened for each request.
type servedCopy struct {
	f    copyRetireFixture
	sess *session.Session
	file *loader.File
}

func newServedCopy(t *testing.T, f copyRetireFixture, sess *session.Session, fetcher loader.SegmentFetcher) *servedCopy {
	t.Helper()
	segs := make([]nzb.Segment, loaderSegCount)
	for i := range segs {
		segs[i] = nzb.Segment{Number: i + 1, ID: fmt.Sprintf("<seg-%d>", i), Bytes: loaderSegSize}
	}
	ctx, cancel := context.WithCancel(sess.Context())
	// Registered first, so it runs after the file is cancelled and its readers wind down.
	t.Cleanup(func() { drainLabeled(t) })
	t.Cleanup(cancel)
	var file *loader.File
	labeled(t, func() {
		file = loader.NewFile(ctx, &nzb.File{Subject: "video.mkv", Groups: []string{"alt.test"}, Segments: segs}, nil, fetcher)
	})
	sess.Once(onceFallbackPrefetched)
	return &servedCopy{f: f, sess: sess, file: file}
}

func (c *servedCopy) get(t *testing.T, rng string) *httpResult {
	t.Helper()
	var stream io.ReadSeekCloser
	var err error
	labeled(t, func() {
		stream, err = c.file.OpenPlaybackStreamCtx(loader.WithSkipGapProbing(context.Background(), true))
	})
	if err != nil {
		t.Fatalf("OpenPlaybackStreamCtx: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		labeled(t, func() {
			c.f.server.servePlaybackStream(w, r, c.f.stream, &resolvedPlayback{
				session: c.sess, sessionID: c.sess.ID, stream: stream,
				name: "video.mkv", size: int64(loaderSegCount * loaderSegSize), ctx: ctx, cancel: cancel,
			}, time.Now())
		})
	}))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Range", rng)
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rng, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return &httpResult{Code: resp.StatusCode, Header: resp.Header, Body: body}
}

// httpResult is the part of a response these tests look at.
type httpResult struct {
	Code   int
	Header http.Header
	Body   []byte
}

func requireCopyUntouched(t *testing.T, f copyRetireFixture, held *session.Session, counts *availCounts) {
	t.Helper()
	if f.manager.PeekSession(f.slot) != held || isClosedSession(held) || held.CopyRetired() {
		t.Fatal("the slot's session was replaced, retired or closed")
	}
	if f.manager.SlotCopyIndex(f.slot) != 0 || f.manager.GetSlotFailedDuringPlayback(f.slot) {
		t.Fatalf("the slot moved or failed (copy %d)", f.manager.SlotCopyIndex(f.slot))
	}
	if bp := held.Blueprint(); bp != nil && bp.Kind() == "failed" {
		t.Fatal("a failed blueprint was cached on the session")
	}
	if good, bad := counts.get(); bad != 0 || good != 0 {
		t.Fatalf("AvailNZB received good=%d bad=%d", good, bad)
	}
}

// A bare 430 (a provider that could not vouch for the article) before the first
// byte is a failure to look: the client is told to retry, nothing about the copy
// is settled, and once the article is readable the same copy, same session and
// same loader file answer with exactly its bytes.
func TestBare430AtRangeStartIsRetryableAndTheSameCopyRecovers(t *testing.T) {
	f, mgr, urls := slotFixture(t, 2)
	counts := withAvailNZB(t, f)
	f.server.playback = nil
	held := f.resolve(t, "NZBGeek")
	articles := &scriptedArticles{}
	articles.set(3, partial430(3))
	c := newServedCopy(t, f, held, articles)
	const from = 3 * loaderSegSize
	rng := fmt.Sprintf("bytes=%d-%d", from, from+1023)

	rec := c.get(t, rng)
	if rec.Code != http.StatusServiceUnavailable || rec.Header.Get("Retry-After") != "1" {
		t.Fatalf("status %d Retry-After %q, want a retryable 503", rec.Code, rec.Header.Get("Retry-After"))
	}
	requireCopyUntouched(t, f, held, counts)
	requireNoDurableVerdict(t, mgr, urls)
	for _, row := range historyRows(t, mgr, f.slot) {
		if rowState(row) == "failed" {
			t.Fatalf("a failed History row was written: %s", describeRows(historyRows(t, mgr, f.slot)))
		}
	}

	articles.set(3, nil)
	rec = c.get(t, rng)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("after the article came back: status %d", rec.Code)
	}
	body := rec.Body
	if len(body) != 1024 {
		t.Fatalf("%d bytes, want 1024", len(body))
	}
	for i, b := range body {
		if b != 4 { // article 3 (zero-based) carries byte 4
			t.Fatalf("byte %d is %d, want the copy's own data (4)", from+i, b)
		}
	}
	requireCopyUntouched(t, f, held, counts)
}

// Genuine corruption is a finding about the copy: the same route retires it. The
// control for the test above, so its "nothing settled" means something.
func TestCorruptArticleAtRangeStartStillRetiresTheCopy(t *testing.T) {
	f, _, _ := slotFixture(t, 2)
	f.server.playback = nil
	held := f.resolve(t, "NZBGeek")
	articles := &scriptedArticles{}
	articles.set(3, fmt.Errorf("fetch segment <seg-3>: %w", decode.ErrCorrupt))
	c := newServedCopy(t, f, held, articles)
	const from = 3 * loaderSegSize

	if rec := c.get(t, fmt.Sprintf("bytes=%d-%d", from, from+1023)); rec.Code == http.StatusPartialContent {
		t.Fatal("a corrupt article was served as media")
	}
	if f.manager.PeekSession(f.slot) == held {
		t.Fatal("genuine corruption did not retire the served copy")
	}
}

// A range the server cannot satisfy is answered 416 without reading: the article
// it names is unreadable here, and any read for it would have become a 503.
func TestUnsatisfiableRangeIsAnswered416WithoutReading(t *testing.T) {
	f, _, _ := slotFixture(t, 1)
	counts := withAvailNZB(t, f)
	f.server.playback = nil
	held := f.resolve(t, "NZBGeek")
	articles := &scriptedArticles{}
	for i := 3; i < 9; i++ {
		articles.set(i, partial430(i))
	}
	c := newServedCopy(t, f, held, articles)

	for _, rng := range []string{"bytes=5-1", fmt.Sprintf("bytes=%d-", loaderSegCount*loaderSegSize+10)} {
		if rec := c.get(t, rng); rec.Code != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("%s: status %d, want 416", rng, rec.Code)
		}
		for i := 3; i < 9; i++ {
			if articles.calls[i] != 0 {
				t.Fatalf("%s: the answer read article %d", rng, i)
			}
		}
	}
	requireCopyUntouched(t, f, held, counts)
}

// articleRange is 1 KiB from the start of article idx.
func articleRange(idx int) string {
	from := idx * loaderSegSize
	return fmt.Sprintf("bytes=%d-%d", from, from+1023)
}

// historyCopy is a History-backed one-copy slot served from scripted articles.
func historyCopy(t *testing.T, failAt map[int]error) (*servedCopy, *scriptedArticles, copyRetireFixture, *persistence.StateManager, []string, *availCounts) {
	t.Helper()
	f, mgr, urls := slotFixture(t, 1)
	counts := withAvailNZB(t, f)
	f.server.playback = nil
	articles := &scriptedArticles{}
	for idx, err := range failAt {
		articles.set(idx, err)
	}
	held := reportable(f.resolve(t, "NZBGeek"))
	return newServedCopy(t, f, held, articles), articles, f, mgr, urls, counts
}
