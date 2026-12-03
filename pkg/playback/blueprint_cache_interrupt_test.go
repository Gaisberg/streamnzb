package playback

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// scriptedFile is an unpack input whose reads fail as scripted, counting every
// attempt so a test can prove the archive was read again rather than replayed.
type scriptedFile struct {
	name string
	size int64
	data []byte                          // served on every read when set
	fail func(ctx context.Context) error // content opens and range reads; nil succeeds
	// header answers the first-segment read (nil: end of file).
	header func(ctx context.Context) ([]byte, error)
	// open replaces OpenStreamCtx, for reads that return bytes together with an error.
	open func(ctx context.Context) (io.ReadSeekCloser, error)
	// readAt replaces ReadAt, likewise.
	readAt func(p []byte, off int64) (int, error)
	// yenc answers the poster's file name (nil: the articles carry none).
	yenc  func(ctx context.Context) (string, error)
	reads atomic.Int32
}

// YencFileName is the optional naming capability the segment layer offers.
func (f *scriptedFile) YencFileName(ctx context.Context) (string, error) {
	if f.yenc == nil {
		return "", nil
	}
	return f.yenc(ctx)
}

// genericFile hides scriptedFile's first-segment reader and name capabilities, so
// header reads go through the generic ReadAt path, as a nested virtual file's do.
type genericFile struct{ unpack.UnpackableFile }

func (f *scriptedFile) Name() string { return f.name }
func (f *scriptedFile) Size() int64 {
	switch {
	case f.data != nil:
		return int64(len(f.data))
	case f.size > 0:
		return f.size
	}
	return 16
}
func (f *scriptedFile) bytes() []byte {
	if f.data != nil {
		return f.data
	}
	return make([]byte, 16)
}
func (f *scriptedFile) EnsureSegmentMap() error { return nil }
func (f *scriptedFile) OpenStream() (io.ReadSeekCloser, error) {
	return f.OpenStreamCtx(context.Background())
}
func (f *scriptedFile) OpenStreamCtx(ctx context.Context) (io.ReadSeekCloser, error) {
	f.reads.Add(1)
	if f.open != nil {
		return f.open(ctx)
	}
	if f.fail != nil {
		if err := f.fail(ctx); err != nil {
			return nil, err
		}
	}
	return nopSeekCloser{bytes.NewReader(f.bytes())}, nil
}
func (f *scriptedFile) OpenReaderAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	f.reads.Add(1)
	if f.fail != nil {
		if err := f.fail(ctx); err != nil {
			return nil, err
		}
	}
	b := f.bytes()
	if off > int64(len(b)) {
		off = int64(len(b))
	}
	return io.NopCloser(bytes.NewReader(b[off:])), nil
}
func (f *scriptedFile) ReadAt(p []byte, off int64) (int, error) {
	f.reads.Add(1)
	if f.readAt != nil {
		return f.readAt(p, off)
	}
	if f.data != nil {
		if off >= int64(len(f.data)) {
			return 0, io.EOF
		}
		n := copy(p, f.data[off:])
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	return 0, io.EOF
}
func (f *scriptedFile) ReadFirstSegment(ctx context.Context) ([]byte, error) {
	f.reads.Add(1)
	if f.header != nil {
		return f.header(ctx)
	}
	return nil, io.EOF
}

// partialStream hands back its bytes and then the error, the way a read cut
// short by a deadline does.
type partialStream struct {
	r   *bytes.Reader
	err error
}

func (s *partialStream) Read(p []byte) (int, error) {
	if n, _ := s.r.Read(p); n > 0 {
		return n, nil
	}
	return 0, s.err
}
func (s *partialStream) Seek(o int64, w int) (int64, error) { return s.r.Seek(o, w) }
func (s *partialStream) Close() error                       { return nil }

type nopSeekCloser struct{ *bytes.Reader }

func (nopSeekCloser) Close() error { return nil }

var (
	errPlain = errors.New("segment map unavailable")
	noHints  = unpack.StreamSelectionHints{}
	bigHints = unpack.StreamSelectionHints{AllowLargestDirectFallback: true}
)

const bigSize = 80 * 1024 * 1024

func outerCancel(cancel func()) func(context.Context) error {
	return func(ctx context.Context) error { cancel(); return ctx.Err() }
}

// childDeadline fails the way a per-operation timeout does: the error is a
// deadline, the caller's own context is still live.
func childDeadline(ctx context.Context) error {
	child, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
	defer cancel()
	return child.Err()
}

func plainFail(context.Context) error { return errPlain }

// prepare is one request's preparation exactly as playback.Service runs it:
// map the stream from the session's cached blueprint, then publish what comes back.
func prepare(ctx context.Context, sess *session.Session, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints) error {
	return prepareFor(ctx, sess, files, hints, unpack.EpisodeTarget{})
}

func prepareFor(ctx context.Context, sess *session.Session, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, target unpack.EpisodeTarget) error {
	stream, _, _, bp, err := unpack.GetMediaStreamForEpisodeWithHints(ctx, files, sess.Blueprint(), "", target, hints)
	if stream != nil {
		_ = stream.Close()
	}
	CacheReturnedBlueprint(sess, bp)
	return err
}

func totalReads(files ...*scriptedFile) (n int32) {
	for _, f := range files {
		n += f.reads.Load()
	}
	return n
}

// interruptedThenRetried runs an interrupted request, then a fresh live one on the
// same session, and requires the second to read the archive again. It returns the
// first request's error.
func interruptedThenRetried(t *testing.T, sess *session.Session, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints,
	first context.Context, probed ...*scriptedFile) error {
	t.Helper()
	firstErr := prepare(first, sess, files, hints)
	if firstErr == nil {
		t.Fatal("interrupted request should fail")
	}
	if bp := sess.Blueprint(); bp != nil {
		t.Fatalf("interrupted request published %T onto the session", bp)
	}
	before := totalReads(probed...)
	_ = prepare(context.Background(), sess, files, hints)
	if totalReads(probed...) == before {
		t.Fatal("fresh request replayed instead of reading the archive again")
	}
	return firstErr
}

func TestInterruptedPreparationIsNotCachedOnSession(t *testing.T) {
	t.Run("rar scan, outer cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		vol := &scriptedFile{name: "release.part01.rar", fail: outerCancel(cancel)}
		interruptedThenRetried(t, &session.Session{ID: "s"}, []unpack.UnpackableFile{vol}, bigHints, ctx, vol)
		if ctx.Err() == nil {
			t.Fatal("scenario should have canceled the outer context")
		}
	})

	// A child deadline, not an outer cancel: a caller that has left returns before the
	// fallback is reached, so only a live parent gets to the refusal.
	t.Run("disabled fallback after child deadline, parent live", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		vol := &scriptedFile{name: "release.part01.rar", fail: childDeadline}
		big := &scriptedFile{name: "abc12345", size: bigSize}
		err := interruptedThenRetried(t, &session.Session{ID: "s"}, []unpack.UnpackableFile{vol, big}, noHints, ctx, vol)
		if !errors.Is(err, io.EOF) || !strings.Contains(err.Error(), "largest direct fallback disabled") {
			t.Fatalf("outward error should be the fallback refusal, got %v", err)
		}
		if ctx.Err() != nil {
			t.Fatal("parent context must have stayed live")
		}
	})

	t.Run("suspicious fallback after child deadline, parent live", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		vol := &scriptedFile{name: "release.part01.rar", fail: childDeadline}
		big := &scriptedFile{name: "0)", size: bigSize}
		interruptedThenRetried(t, &session.Session{ID: "s"}, []unpack.UnpackableFile{vol, big}, bigHints, ctx, vol)
		if ctx.Err() != nil {
			t.Fatal("parent context must have stayed live")
		}
	})

	t.Run("PAR2 metadata read interrupted", func(t *testing.T) {
		// A continuation volume alone sends the scan to PAR2 repair; the skipped
		// metadata read must not turn into a replayable ErrPAR2RepairRequired.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cont := &scriptedFile{name: "release.part02.rar"}
		par2 := &scriptedFile{name: "release.par2", size: 1024, fail: childDeadline}
		interruptedThenRetried(t, &session.Session{ID: "s"}, []unpack.UnpackableFile{cont, par2}, bigHints, ctx, par2)
		if ctx.Err() != nil {
			t.Fatal("parent context must have stayed live")
		}
	})

	// Two first volumes, one cut short by a deadline and one failing plainly. The
	// aggregate keeps only one volume's error and the callbacks below fix only the
	// order the reads start in, so this proves the deadline counts whichever error
	// the aggregate ends up keeping, not which one that is.
	for _, order := range []string{"deadline first", "plain first"} {
		t.Run("mixed volume failures, "+order, func(t *testing.T) {
			firstDone := make(chan struct{})
			var once sync.Once
			first := func(fail func(context.Context) error) func(context.Context) error {
				return func(ctx context.Context) error { defer once.Do(func() { close(firstDone) }); return fail(ctx) }
			}
			second := func(fail func(context.Context) error) func(context.Context) error {
				return func(ctx context.Context) error { <-firstDone; return fail(ctx) }
			}
			dead, plain := childDeadline, plainFail
			a := &scriptedFile{name: "a.rar"}
			b := &scriptedFile{name: "b.part01.rar"}
			if order == "deadline first" {
				a.fail, b.fail = first(dead), second(plain)
			} else {
				a.fail, b.fail = second(dead), first(plain)
			}
			interruptedThenRetried(t, &session.Session{ID: "s"}, []unpack.UnpackableFile{a, b}, bigHints, context.Background(), a, b)
		})
	}

	// Independent of which volume's error the aggregate keeps: one volume reads fine
	// but holds another episode, so the scan ends in a mismatch and only the other
	// volume's own deadline, noted by its worker, keeps that verdict from being cached.
	t.Run("a readable volume's mismatch beside a volume cut short", func(t *testing.T) {
		target := unpack.EpisodeTarget{Season: 1, Episode: 1}
		episode := func(name, media string) *scriptedFile {
			return &scriptedFile{name: name, data: singleVolumeRAR(media, bytes.Repeat([]byte{7}, 4096), 0)}
		}
		a, b := episode("a.rar", "Show.S02E02.mkv"), &scriptedFile{name: "b.part01.rar", fail: childDeadline}
		uncachedVerdictFor(t, []unpack.UnpackableFile{a, b}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a, b)

		// Control: the same shape with the second volume readable is cached as before.
		a, c := episode("a.rar", "Show.S02E02.mkv"), episode("b.part01.rar", "Show.S02E03.mkv")
		cachedAndReplayedFor(t, []unpack.UnpackableFile{a, c}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a, c)
	})
}

// A request that was cut short must leave an earlier good plan alone.
func TestInterruptedPreparationKeepsEarlierBlueprint(t *testing.T) {
	sess := &session.Session{ID: "s"}
	good := &unpack.DirectBlueprint{FileName: "Show.S01E04.mkv", FileIndex: 0, Target: unpack.EpisodeTarget{Season: 1, Episode: 4}}
	sess.SetBlueprint(good)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vol := &scriptedFile{name: "release.part01.rar", fail: outerCancel(cancel)}
	big := &scriptedFile{name: "abc12345", size: bigSize}
	_, _, _, bp, err := unpack.GetMediaStreamForEpisodeWithHints(ctx, []unpack.UnpackableFile{vol, big}, sess.Blueprint(), "", unpack.EpisodeTarget{Season: 1, Episode: 1}, noHints)
	CacheReturnedBlueprint(sess, bp)
	if err == nil {
		t.Fatal("interrupted request should fail")
	}
	if sess.Blueprint() != unpack.Blueprint(good) {
		t.Fatalf("session blueprint replaced by %T", sess.Blueprint())
	}
}

// What is not tied to interrupted work keeps being cached.
func TestUninterruptedVerdictsStillCachedOnSession(t *testing.T) {
	t.Run("successful fallback", func(t *testing.T) {
		sess := &session.Session{ID: "s"}
		vol := &scriptedFile{name: "release.part01.rar", fail: plainFail}
		big := &scriptedFile{name: "abc12345", size: bigSize}
		if err := prepare(context.Background(), sess, []unpack.UnpackableFile{vol, big}, bigHints); err != nil {
			t.Fatal(err)
		}
		if _, ok := sess.Blueprint().(*unpack.DirectBlueprint); !ok {
			t.Fatalf("expected cached direct blueprint, got %T", sess.Blueprint())
		}
	})

	failedAndReplayed := func(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, probed ...*scriptedFile) {
		t.Helper()
		sess := &session.Session{ID: "s"}
		if err := prepare(context.Background(), sess, files, hints); err == nil {
			t.Fatal("expected failure")
		}
		if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
			t.Fatalf("expected cached failure, got %T", sess.Blueprint())
		}
		before := totalReads(probed...)
		if err := prepare(context.Background(), sess, files, hints); err == nil {
			t.Fatal("expected replayed failure")
		}
		if totalReads(probed...) != before {
			t.Fatal("cached failure should replay without reading the archive")
		}
	}

	t.Run("non-cancellation fast-probe failure", func(t *testing.T) {
		vol := &scriptedFile{name: "release.part01.rar", fail: plainFail}
		failedAndReplayed(t, []unpack.UnpackableFile{vol}, bigHints, vol)
	})

	t.Run("structural: refused fallback, no interruption", func(t *testing.T) {
		big := &scriptedFile{name: "0)", size: bigSize}
		failedAndReplayed(t, []unpack.UnpackableFile{big}, bigHints, big)
	})
}
