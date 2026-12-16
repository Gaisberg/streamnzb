package stremio

import (
	"bytes"
	"context"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/session"
)

func newPastEOFTestServer(t *testing.T) (*Server, *resolvedPlayback) {
	t.Helper()
	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	server := &Server{sessionManager: manager}
	// Not a slot path on purpose: the threshold request tries to derive the
	// next slot, and a bare test server has no playlist to answer from — an
	// unparsable id keeps that path on its no-next-slot branch.
	const sessionID = "test-slot:1:6:0"
	resolved := &resolvedPlayback{
		session:   &session.Session{ID: sessionID},
		sessionID: sessionID,
		size:      4_657_079_476,
	}
	return server, resolved
}

// The loop this exists for: a virtual file smaller than its container header
// declares sends the player to a tail offset past the served size, ServeContent
// answers 416 without reading a byte, and nothing ever marked the slot failed.
// Three strikes must fail the slot so the next reconnect lands on the next
// candidate.
func TestRepeatedPastEOFRangesFailTheSlotOver(t *testing.T) {
	server, resolved := newPastEOFTestServer(t)
	closes := 0
	closeStream := func(string) { closes++ }

	for i := 1; i <= maxPastEOFRangesBeforeFailover; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil)
		answered := server.failSlotOnRepeatedPastEOFRanges(w, r, nil, resolved, "bytes=4665631465-", servedFor("bytes=4665631465-", resolved.size), closeStream)

		if i < maxPastEOFRangesBeforeFailover {
			if answered {
				t.Fatalf("request %d answered early; the threshold is %d", i, maxPastEOFRangesBeforeFailover)
			}
			if server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
				t.Fatalf("slot marked failed after %d requests; the threshold is %d", i, maxPastEOFRangesBeforeFailover)
			}
			continue
		}
		if !answered {
			t.Fatal("the threshold request must be answered instead of serving another 416")
		}
	}
	if !server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
		t.Fatal("the slot must be marked failed so resolvePlaybackSlot steps over it")
	}
	if closes != 1 {
		t.Fatalf("closeStream called %d times, want once on the threshold request", closes)
	}
}

func TestPastEOFRangesNeverFailACommittedSlot(t *testing.T) {
	server, resolved := newPastEOFTestServer(t)
	if !resolved.session.Once(onceSuccessRecorded) {
		t.Fatal("failed to mark the session committed")
	}

	for i := 0; i < maxPastEOFRangesBeforeFailover*2; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil)
		if server.failSlotOnRepeatedPastEOFRanges(w, r, nil, resolved, "bytes=4665631465-", servedFor("bytes=4665631465-", resolved.size), func(string) {}) {
			t.Fatal("a committed slot must never be answered by the past-EOF backstop")
		}
	}
	if server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
		t.Fatal("a committed slot must never be marked failed by stale-metadata requests")
	}
}

func TestOnlyExplicitPastEOFStartsCount(t *testing.T) {
	server, resolved := newPastEOFTestServer(t)

	for name, rangeHeader := range map[string]string{
		"in range":    "bytes=1024-",
		"last byte":   "bytes=4657079475-",
		"no range":    "",
		"suffix":      "bytes=-500",
		"multi range": "bytes=0-99,200-299",
	} {
		for i := 0; i < maxPastEOFRangesBeforeFailover*2; i++ {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil)
			if server.failSlotOnRepeatedPastEOFRanges(w, r, nil, resolved, rangeHeader, servedFor(rangeHeader, resolved.size), func(string) {}) {
				t.Fatalf("%s: range %q was answered by the past-EOF backstop", name, rangeHeader)
			}
		}
	}
	if server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
		t.Fatal("servable ranges must not accumulate toward the past-EOF threshold")
	}
}

func TestSessionCountEventTalliesPerKey(t *testing.T) {
	sess := &session.Session{}
	for want := 1; want <= 3; want++ {
		if got := sess.CountEvent(countPastEOFRanges); got != want {
			t.Fatalf("CountEvent = %d, want %d", got, want)
		}
	}
	if got := sess.CountEvent(session.OnceKey("other")); got != 1 {
		t.Fatalf("a second key started at %d, want its own count of 1", got)
	}
	var nilSess *session.Session
	if got := nilSess.CountEvent(countPastEOFRanges); got != 0 {
		t.Fatalf("nil session CountEvent = %d, want 0", got)
	}
}

// servedFor is what http.ServeContent would do with rangeHeader over size bytes
// and a response with no validator: the effective answer the backstop is judged
// against.
func servedFor(rangeHeader string, size int64) servedRange {
	r := &http.Request{Method: http.MethodGet, Header: http.Header{}, URL: &url.URL{}}
	if rangeHeader != "" {
		r.Header.Set("Range", rangeHeader)
	}
	return probeServedRange(r, http.Header{}, size)
}

// countingContent is a 4096-byte file that records every read.
type countingContent struct {
	*bytes.Reader
	reads atomic.Int64
}

func (c *countingContent) Read(p []byte) (int, error) {
	c.reads.Add(1)
	return c.Reader.Read(p)
}

// An inverted range is malformed, not past the end: ServeContent answers a bare
// 416, no media is read, and however often a client sends it the healthy slot
// is never struck, while a valid range afterwards still serves.
func TestInvertedRangeIsNotAPastEOFStrike(t *testing.T) {
	for _, bad := range []string{"bytes=9000-10", "Bytes=9000-", "BYTES=9000-9999"} {
		t.Run(bad, func(t *testing.T) { malformedRangeIsNoStrike(t, bad) })
	}
}

func malformedRangeIsNoStrike(t *testing.T, hdr string) {
	t.Helper()
	server, resolved := newPastEOFTestServer(t)
	resolved.size = 4096
	media := &countingContent{Reader: bytes.NewReader(make([]byte, 4096))}

	for i := 0; i < maxPastEOFRangesBeforeFailover*2; i++ {
		req := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil)
		req.Header.Set("Range", hdr)
		w := httptest.NewRecorder()
		if server.failSlotOnRepeatedPastEOFRanges(w, req, nil, resolved, hdr, servedFor(hdr, resolved.size), func(string) {}) {
			t.Fatalf("request %d: an inverted range struck the slot", i+1)
		}
		w = httptest.NewRecorder()
		setMediaHeaders(w.Header(), "movie.mkv")
		http.ServeContent(w, req, "movie.mkv", time.Time{}, media)
		if w.Code != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("request %d: status %d, want 416", i+1, w.Code)
		}
	}
	if media.reads.Load() != 0 {
		t.Fatalf("media was read %d times for a malformed range", media.reads.Load())
	}
	if server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
		t.Fatal("a malformed range marked a healthy slot failed")
	}

	req := httptest.NewRequest("GET", "/play/x", nil)
	req.Header.Set("Range", "bytes=0-9")
	w := httptest.NewRecorder()
	setMediaHeaders(w.Header(), "movie.mkv")
	http.ServeContent(w, req, "movie.mkv", time.Time{}, media)
	if w.Code != http.StatusPartialContent || w.Body.Len() != 10 {
		t.Fatalf("valid range after malformed ones: status %d, %d bytes", w.Code, w.Body.Len())
	}
}

// Controls: what is a strike and what is not.
func TestPastEOFStrikeControls(t *testing.T) {
	const size = 4096
	cases := []struct {
		name, rng, ifRange string
		strike             bool
	}{
		{"valid past EOF", "bytes=9000-", "", true},
		{"valid bounded past EOF", "bytes=9000-9999", "", true},
		{"inverted", "bytes=9000-10", "", false},
		{"suffix", "bytes=-500", "", false},
		{"multipart in range", "bytes=0-9,20-29", "", false},
		{"wrong unit", "items=9000-", "", false},
		{"wrong-case unit", "Bytes=9000-", "", false},
		{"malformed number", "bytes=9000-x", "", false},
		{"malformed start", "bytes=x9000-", "", false},
		{"ignored If-Range", "bytes=9000-", `"stale"`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server, resolved := newPastEOFTestServer(t)
			resolved.size = size
			req := &http.Request{Method: http.MethodGet, Header: http.Header{}, URL: &url.URL{}}
			req.Header.Set("Range", c.rng)
			if c.ifRange != "" {
				req.Header.Set("If-Range", c.ifRange)
			}
			hdr := http.Header{}
			hdr.Set("ETag", `"current"`)
			served := probeServedRange(req, hdr, size)
			got := server.failSlotOnRepeatedPastEOFRanges(httptest.NewRecorder(), req, nil, resolved, c.rng, served, func(string) {})
			// The first strike never answers; what matters is whether it was counted.
			if got {
				t.Fatal("a single request must never answer")
			}
			counted := resolved.session.CountEvent(countPastEOFRanges) > 1
			if counted != c.strike {
				t.Fatalf("strike counted = %v, want %v", counted, c.strike)
			}
		})
	}
}

// A name the platform recognises keeps its own content type; only an unplaceable
// one falls back to application/octet-stream (never a sniff of the stream).
func TestMediaHeadersKeepTheTypeOfRecognisedExtensions(t *testing.T) {
	for name, want := range map[string]string{
		"clip.mkv":     "video/x-matroska",
		"clip.unknown": "application/octet-stream",
		"noextension":  "application/octet-stream",
	} {
		h := http.Header{}
		setMediaHeaders(h, name)
		if got := h.Get("Content-Type"); got != want {
			t.Errorf("%s: Content-Type %q, want %q", name, got, want)
		}
	}
}

// An extension the platform knows but mediaContentType does not list (.webm)
// keeps the platform's type rather than being flattened to octet-stream.
func TestMediaHeadersFallBackToThePlatformTypeBeforeOctetStream(t *testing.T) {
	want := mime.TypeByExtension(".webm")
	if want == "" {
		want = "application/octet-stream" // a platform with no table: the documented fallback
	}
	h := http.Header{}
	setMediaHeaders(h, "clip.webm")
	if got := h.Get("Content-Type"); got != want {
		t.Fatalf("Content-Type %q, want %q", got, want)
	}
}

// A request that has been cancelled counts no strike, fails no slot and writes
// nothing, however many strikes live requests have recorded: the third strike
// belongs to a live request only.
func TestCancelledPastEOFRequestAddsNoStrikeAndFailsNothing(t *testing.T) {
	server, resolved := newPastEOFTestServer(t)
	resolved.size = 4096
	closeStream := func(string) {}
	const past = "bytes=5000-"
	live := func() (bool, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil)
		return server.failSlotOnRepeatedPastEOFRanges(w, r, nil, resolved, past, servedFor(past, resolved.size), closeStream), w
	}
	for i := 1; i < maxPastEOFRangesBeforeFailover; i++ {
		if answered, _ := live(); answered {
			t.Fatalf("live request %d answered early", i)
		}
	}
	if got := resolved.session.CountEvent(countPastEOFRanges); got != maxPastEOFRangesBeforeFailover {
		t.Fatalf("strikes = %d, want %d (CountEvent reads +1)", got-1, maxPastEOFRangesBeforeFailover-1)
	}
	// CountEvent above added a strike of its own; take the baseline from it.
	base := resolved.session.CountEvent(countPastEOFRanges)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil).WithContext(ctx)
	if answered := server.failSlotOnRepeatedPastEOFRanges(w, r, nil, resolved, past, servedFor(past, resolved.size), closeStream); !answered {
		t.Fatal("a cancelled request must end here, not go on to be served")
	}
	if got := resolved.session.CountEvent(countPastEOFRanges); got != base+1 {
		t.Fatalf("the cancelled request counted a strike (%d after %d)", got, base)
	}
	if server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
		t.Fatal("a cancelled request failed the slot")
	}
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Location") != "" {
		t.Fatalf("something was written for an abandoned request: %d %q %v", w.Code, w.Body.String(), w.Header())
	}

	// A valid range is no strike and serves.
	valid := "bytes=0-9"
	if server.failSlotOnRepeatedPastEOFRanges(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), nil, resolved, valid, servedFor(valid, resolved.size), closeStream) {
		t.Fatal("a valid range was treated as past the end")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Range", valid)
	http.ServeContent(rec, req, "v.mkv", time.Time{}, bytes.NewReader(make([]byte, 4096)))
	if rec.Code != http.StatusPartialContent || rec.Body.Len() != 10 {
		t.Fatalf("valid range: %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

// Control: a third strike from a live request keeps the established escalation.
func TestLiveThirdPastEOFRequestStillFailsTheSlot(t *testing.T) {
	server, resolved := newPastEOFTestServer(t)
	resolved.size = 4096
	const past = "bytes=5000-"
	var answered bool
	for i := 0; i < maxPastEOFRangesBeforeFailover; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/play/"+resolved.sessionID, nil)
		answered = server.failSlotOnRepeatedPastEOFRanges(w, r, nil, resolved, past, servedFor(past, resolved.size), func(string) {})
	}
	if !answered || !server.sessionManager.GetSlotFailedDuringPlayback(resolved.sessionID) {
		t.Fatal("the live third strike must fail the slot")
	}
	// Malformed and ignored ranges never count.
	for _, bad := range []string{"bytes=9000-10", "Bytes=5000-", "bytes=abc-"} {
		before := resolved.session.CountEvent(countPastEOFRanges)
		server.failSlotOnRepeatedPastEOFRanges(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), nil, resolved, bad, servedFor(bad, resolved.size), func(string) {})
		if got := resolved.session.CountEvent(countPastEOFRanges); got != before+1 {
			t.Fatalf("%q counted a strike", bad)
		}
	}
}
