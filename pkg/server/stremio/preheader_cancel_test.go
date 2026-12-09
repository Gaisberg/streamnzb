package stremio

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/release"
	"streamnzb/pkg/search/triage"
	"streamnzb/pkg/session"
)

// Every answer written before the headers is written after something that can
// block: a stream close, a fallback lookup, a rebuilt slot. A client that leaves
// during that is written nothing, whichever answer was about to go out.

func cancelledRequest(path string) (*http.Request, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	return httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx), cancel
}

func requireUnwritten(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Location") != "" {
		t.Fatalf("a response was written to a client that had gone: status %d, Location %q, body %q",
			rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
}

// The third past-end strike of a live request fails the slot; the client leaving
// while the stream closes changes only what is written afterwards, whether
// failover walks on or is off.
func TestThirdPastEOFStrikeCancelledDuringCloseWritesNothing(t *testing.T) {
	off := false
	for name, cfg := range map[string]*auth.Stream{"failover on": nil, "failover off": {EnableFailover: &off}} {
		t.Run(name, func(t *testing.T) {
			server, resolved := newPastEOFTestServer(t)
			resolved.size = 4096
			const past = "bytes=5000-"
			for i := 1; i < maxPastEOFRangesBeforeFailover; i++ {
				w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/play/"+resolved.sessionID, nil)
				server.failSlotOnRepeatedPastEOFRanges(w, r, cfg, resolved, past, servedFor(past, resolved.size), func(string) {})
			}
			r, cancel := cancelledRequest("/play/" + resolved.sessionID)
			defer cancel()
			rec := httptest.NewRecorder()
			// The request is live when the strike is counted and gone when the stream closes.
			answered := server.failSlotOnRepeatedPastEOFRanges(rec, r, cfg, resolved, past, servedFor(past, resolved.size), func(string) { cancel() })
			if !answered || !server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
				t.Fatalf("the live third strike must stand: answered=%v", answered)
			}
			requireUnwritten(t, rec)
		})
	}
}

// A copy that opened for a fallback slot is redirected to once the client's own
// stream is closed; the client leaving during that close is not redirected.
func TestRedirectToResolvedSlotCancelledDuringCloseWritesNothing(t *testing.T) {
	server, _ := newPastEOFTestServer(t)
	r, cancel := cancelledRequest("/play/slot:1:6:0")
	defer cancel()
	stream := &closeCancelStream{sniffStream: newSniffStream(nil), cancel: cancel}
	resolved := &resolvedPlayback{sessionID: "slot:1:6:1", stream: stream, cancel: func() {}}
	rec := httptest.NewRecorder()
	server.redirectToResolvedSlot(rec, r, &auth.Stream{}, resolved, "slot:1:6:0")
	requireUnwritten(t, rec)

	// Control: a client still connected is redirected as before.
	live := httptest.NewRequest(http.MethodGet, "/play/slot:1:6:0", nil)
	rec = httptest.NewRecorder()
	server.redirectToResolvedSlot(rec, live, &auth.Stream{}, &resolvedPlayback{sessionID: "slot:1:6:1", cancel: func() {}}, "slot:1:6:0")
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") == "" {
		t.Fatalf("a connected client must still be redirected: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

// The terminal answers (the error video, a status) and the walk-on redirect are
// reached after fallback lookups that block; a request gone by then gets neither.
func TestTerminalAnswersWriteNothingOnceTheClientHasLeft(t *testing.T) {
	server := &Server{sessionManager: session.NewManager(nil, time.Minute)}
	t.Cleanup(server.sessionManager.Shutdown)

	t.Run("error video", func(t *testing.T) {
		r, cancel := cancelledRequest("/play/slot:1:6:0")
		cancel()
		rec := httptest.NewRecorder()
		failPlayback(rec, r, &session.Session{ID: "slot:1:6:0"}, "http://x", false, nil)
		requireUnwritten(t, rec)
	})
	t.Run("error status", func(t *testing.T) {
		r, cancel := cancelledRequest("/play/slot:1:6:0")
		cancel()
		rec := httptest.NewRecorder()
		failPlayback(rec, r, &session.Session{ID: "d", ContentType: "direct"}, "http://x", false, nil)
		requireUnwritten(t, rec)
	})
	t.Run("next slot lookup", func(t *testing.T) {
		r, cancel := cancelledRequest("/play/slot:1:6:0")
		cancel()
		rec := httptest.NewRecorder()
		server.redirectToNextSlotOrFail(rec, r, "slot:1:6:0", nil, "test")
		requireUnwritten(t, rec)
	})
	t.Run("slot not found after recovery", func(t *testing.T) {
		r, cancel := cancelledRequest("/play/slot:1:6:0")
		cancel()
		rec := httptest.NewRecorder()
		if _, _, ok := server.openPlaySession(rec, r, nil, "slot:1:6:0"); ok {
			t.Fatal("nothing to open")
		}
		requireUnwritten(t, rec)
	})
	t.Run("control: a connected client is answered", func(t *testing.T) {
		rec := httptest.NewRecorder()
		failPlayback(rec, httptest.NewRequest(http.MethodGet, "/play/x", nil), &session.Session{ID: "x"}, "http://x", false, nil)
		if rec.Code != http.StatusTemporaryRedirect {
			t.Fatalf("status = %d, want the error-video redirect", rec.Code)
		}
	})
}

// A HEAD carries no body to promise, but a client that has left is still written
// nothing: the prepared stream reaches the serve after the request was cancelled.
// Controls: a live HEAD still answers with the media headers, and the cancelled GET
// writes nothing as before.
func TestCancelledHEADWritesNothing(t *testing.T) {
	serve := func(t *testing.T, method string, cancelFirst bool) (*writeRecorder, *httptest.ResponseRecorder) {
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
		if cancelFirst {
			cancelReq()
		}
		req := httptest.NewRequest(method, "/play/"+f.slot, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		var pctx context.Context
		var cancel context.CancelFunc
		// Started under the test label so the watcher it spawns is joined before the test ends.
		labeled(t, func() { pctx, cancel = f.server.playbackContext(req, sess) })
		defer drainLabeled(t)
		defer cancel()
		wr := &writeRecorder{ResponseWriter: deadlineRecorder{rec}}
		f.server.servePlaybackStream(wr, req, f.stream, &resolvedPlayback{
			session: sess, sessionID: sess.ID, stream: newSniffStream(data),
			name: "movie.mp4", size: int64(len(data)), ctx: pctx, cancel: cancel, startup: startup,
		}, time.Now())
		return wr, rec
	}
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		t.Run("cancelled "+method, func(t *testing.T) {
			wr, rec := serve(t, method, true)
			if wr.wrote.Load() || rec.Header().Get("Content-Type") != "" || rec.Header().Get("Accept-Ranges") != "" {
				t.Fatalf("headers were written to a client that had gone: status %d, %v", rec.Code, rec.Header())
			}
		})
	}
	t.Run("control: a live HEAD is answered", func(t *testing.T) {
		_, rec := serve(t, http.MethodHead, false)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") == "" {
			t.Fatalf("a connected client's HEAD must still be answered: %d %v", rec.Code, rec.Header())
		}
	})
}

// gatedIndexer answers its usage query only once released: the playlist lookup that
// finds the next slot blocks on it, and then yields a valid fallback.
type gatedIndexer struct {
	indexer.Indexer
	entered, release chan struct{}
	once             sync.Once
}

func (g *gatedIndexer) GetUsage() indexer.Usage {
	g.once.Do(func() { close(g.entered) })
	<-g.release
	return indexer.Usage{}
}

// The client leaves while the walk-on lookup is blocked, and the lookup then
// returns a perfectly good next slot. Nothing is written: the request is checked
// once the lookup is back, not before it. The control, the same lookup with the
// client still there, redirects.
func TestWalkOnRedirectCancelledDuringTheBlockedLookupWritesNothing(t *testing.T) {
	key := StreamSlotKey{StreamID: "stream_test", ContentType: "movie", ID: "tt123"}
	run := func(t *testing.T, leave bool) *httptest.ResponseRecorder {
		manager := session.NewManager(nil, time.Minute)
		t.Cleanup(manager.Shutdown)
		server := &Server{config: &config.Config{}, sessionManager: manager}
		gate := &gatedIndexer{entered: make(chan struct{}), release: make(chan struct{})}
		cand := func(link string) triage.Candidate {
			return triage.Candidate{Release: &release.Release{Link: link, SourceIndexer: gate}}
		}
		server.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{
			result: &playlistResult{Candidates: []triage.Candidate{cand("https://example.invalid/0"), cand("https://example.invalid/1")}},
			until:  time.Now().Add(time.Minute),
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := httptest.NewRequest(http.MethodGet, "/play/"+key.SlotPath(0), nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			server.redirectToNextSlotOrFail(rec, r, key.SlotPath(0), &auth.Stream{}, "test")
		}()
		select {
		case <-gate.entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the lookup never started")
		}
		if leave {
			cancel()
		}
		close(gate.release)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the redirect never returned")
		}
		return rec
	}

	t.Run("control: a connected client is redirected", func(t *testing.T) {
		rec := run(t, false)
		if rec.Code != http.StatusFound || !strings.HasSuffix(rec.Header().Get("Location"), key.SlotPath(1)) {
			t.Fatalf("got %d %q, want a redirect to %s", rec.Code, rec.Header().Get("Location"), key.SlotPath(1))
		}
	})
	t.Run("the client leaves during the lookup", func(t *testing.T) {
		requireUnwritten(t, run(t, true))
	})
}
