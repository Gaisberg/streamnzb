package stremio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/ebml"
	"streamnzb/pkg/media/unpack"
)

// sniffStream is a stream over bytes that counts its Read calls, can fail reads
// that start below failBelow, and can report loader-made ranges.
type sniffStream struct {
	r         *bytes.Reader
	reads     atomic.Int64
	failBelow int64
	failErr   error
	holes     []ebml.Range
}

func newSniffStream(data []byte) *sniffStream { return &sniffStream{r: bytes.NewReader(data)} }

func (s *sniffStream) Read(p []byte) (int, error) {
	s.reads.Add(1)
	pos, _ := s.r.Seek(0, io.SeekCurrent)
	if s.failErr != nil && pos < s.failBelow {
		return 0, s.failErr
	}
	return s.r.Read(p)
}
func (s *sniffStream) Seek(off int64, whence int) (int64, error) { return s.r.Seek(off, whence) }
func (s *sniffStream) Close() error                              { return nil }
func (s *sniffStream) ZeroFilledRanges() []ebml.Range            { return s.holes }

func mp4Bytes(n int) []byte {
	head := []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2', 0, 0, 0, 0, 'm', 'p', '4', '2', 'i', 's', 'o', 'm'}
	return append(head, bytes.Repeat([]byte{0x11}, n-len(head))...)
}

func matroskaBytes(n int) []byte {
	return append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81, 0x01}, bytes.Repeat([]byte{0x22}, n-9)...)
}

// baselineServe is what the code did before the explicit fallback: a type only when
// the extension table names one, otherwise http.ServeContent sniffs.
func baselineServe(method, name, rangeHdr string, data []byte) (*httptest.ResponseRecorder, int64) {
	rec := httptest.NewRecorder()
	if ct := mediaContentType(name); ct != "" {
		rec.Header().Set("Content-Type", ct)
	}
	req := httptest.NewRequest(method, "/play/slot", nil)
	if rangeHdr != "" {
		req.Header.Set("Range", rangeHdr)
	}
	st := newSniffStream(data)
	http.ServeContent(rec, req, name, time.Time{}, st)
	return rec, st.reads.Load()
}

func (f copyRetireFixture) serveSniff(t *testing.T, method, name, rangeHdr string, st *sniffStream, size int64) *httptest.ResponseRecorder {
	t.Helper()
	// A committed play saves to the library on a goroutine that outlives the test and
	// logs while a later test re-initialises the logger (see withAvailNZB).
	autoSave := false
	f.server.config.LibraryAutoSave = &autoSave
	sess := f.resolve(t, "NZBGeek")
	sess.Once(onceFallbackPrefetched)
	startup := f.manager.BeginSessionStartup(sess)
	if startup == nil {
		t.Fatal("startup should register")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/play/"+f.slot, nil)
	if rangeHdr != "" {
		req.Header.Set("Range", rangeHdr)
	}
	var pctx context.Context
	var cancel context.CancelFunc
	// Started under the test label so the watcher it spawns is joined before the test ends.
	labeled(t, func() { pctx, cancel = f.server.playbackContext(req, sess) })
	defer drainLabeled(t)
	defer cancel()
	defer startup.Release()
	// A serve that ends below the good threshold schedules a deferred attempt resolution
	// that would touch the attempt store after the test; cancelling it makes it return.
	defer sess.CancelDeferred()
	f.server.servePlaybackStream(deadlineRecorder{rec}, req, f.stream, &resolvedPlayback{
		session: sess, sessionID: sess.ID, stream: st,
		name: name, size: size, ctx: pctx, cancel: cancel, startup: startup,
	}, time.Now())
	return rec
}

// A name the platform cannot place keeps the content-derived type it had before,
// for every request that sends a body, as http.ServeContent answers; requests that
// send none read nothing.
func TestExtensionlessMediaKeepsItsContentDerivedType(t *testing.T) {
	mp4, mkv := mp4Bytes(8192), matroskaBytes(8192)
	unknown := bytes.Repeat([]byte{0xA5, 0x00, 0x11, 0xF0}, 2048)
	const multi = "bytes=0-9,4000-4009"
	for _, tc := range []struct {
		name, file string
		data       []byte
		method     string
		rng        string
		bodyless   bool // no body is sent, so nothing may be read
		sameType   bool // Content-Type must equal the baseline's
	}{
		{"extensionless mp4 GET", "movie", mp4, "GET", "", false, true},
		{"extensionless matroska GET", "movie", mkv, "GET", "", false, true},
		{"unknown binary", "movie", unknown, "GET", "", false, true},
		{"known .mp4", "movie.mp4", mp4, "GET", "", false, true},
		{"known .webm", "movie.webm", mkv, "GET", "", false, true},
		{"range at a nonzero offset", "movie", mp4, "GET", "bytes=4096-8191", false, true},
		{"suffix range", "movie", mp4, "GET", "bytes=-500", false, true},
		{"multipart range", "movie", mp4, "GET", multi, false, false},
		{"HEAD", "movie", mp4, "HEAD", "", true, false},
		{"malformed range", "movie", mp4, "GET", "bytes=abc-", true, false},
		{"unsatisfiable range", "movie", mp4, "GET", "bytes=99999-", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newHistoryFixture(t, 1)
			base, baseReads := baselineServe(tc.method, tc.file, tc.rng, tc.data)
			st := newSniffStream(tc.data)
			rec := f.serveSniff(t, tc.method, tc.file, tc.rng, st, int64(len(tc.data)))
			t.Logf("%s: status %d (baseline %d), Content-Type %q (baseline %q), stream reads %d (baseline %d)",
				tc.name, rec.Code, base.Code, rec.Header().Get("Content-Type"), base.Header().Get("Content-Type"), st.reads.Load(), baseReads)
			if rec.Code != base.Code {
				t.Fatalf("status %d, baseline %d", rec.Code, base.Code)
			}
			if tc.method != "HEAD" && tc.rng != multi && !bytes.Equal(rec.Body.Bytes(), base.Body.Bytes()) {
				t.Fatalf("body differs from ServeContent's (%d vs %d bytes)", rec.Body.Len(), base.Body.Len())
			}
			if tc.sameType && rec.Header().Get("Content-Type") != base.Header().Get("Content-Type") {
				t.Fatalf("Content-Type %q, baseline %q", rec.Header().Get("Content-Type"), base.Header().Get("Content-Type"))
			}
			if tc.bodyless && st.reads.Load() != 0 {
				t.Fatalf("a request that sends no body read the stream %d times", st.reads.Load())
			}
			if rec.Header().Get("Content-Type") == "" {
				t.Fatal("no Content-Type was sent")
			}
		})
	}
}

// Bytes the loader made up are not evidence of a type; and a read that cannot be
// completed before anything is committed is a retryable 503, not a guess.
func TestContentTypeIsNotInferredFromMadeUpBytesOrAFailedRead(t *testing.T) {
	t.Run("loader-made zeros", func(t *testing.T) {
		f, _ := newHistoryFixture(t, 1)
		data := mp4Bytes(8192)
		st := newSniffStream(data)
		st.holes = []ebml.Range{{Start: 0, End: 4096}}
		rec := f.serveSniff(t, "GET", "movie", "", st, int64(len(data)))
		if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
			t.Fatalf("a type was inferred from synthetic bytes: %q", got)
		}
	})
	t.Run("temporary failure while obtaining the type", func(t *testing.T) {
		f, _ := newHistoryFixture(t, 1)
		data := mp4Bytes(8192)
		st := newSniffStream(data)
		st.failBelow, st.failErr = 1024, fmt.Errorf("fetch: %w", unpack.ErrSegmentInconclusive)
		rec := f.serveSniff(t, "GET", "movie", "bytes=4096-", st, int64(len(data)))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
			t.Fatalf("status %d Retry-After %q, want a retryable 503", rec.Code, rec.Header().Get("Retry-After"))
		}
		if rec.Body.Len() > len("playback temporarily unavailable\n") {
			t.Fatalf("media was committed: %d body bytes", rec.Body.Len())
		}
	})
	t.Run("a type known from the name is never sniffed", func(t *testing.T) {
		f, _ := newHistoryFixture(t, 1)
		data := mp4Bytes(8192)
		st := newSniffStream(data)
		st.failBelow, st.failErr = 1024, errors.New("must not be read below the range")
		rec := f.serveSniff(t, "GET", "movie.mp4", "bytes=4096-", st, int64(len(data)))
		if rec.Code != http.StatusPartialContent || rec.Header().Get("Content-Type") != "video/mp4" {
			t.Fatalf("status %d type %q", rec.Code, rec.Header().Get("Content-Type"))
		}
	})
}

// deadlineRecorder is a recorder that accepts write deadlines, as a real connection
// does; without it the serve's write-timeout wrapper refuses every write.
type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }
