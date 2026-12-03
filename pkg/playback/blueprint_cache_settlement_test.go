package playback

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// What recovered work does and does not prove. Fixtures and helpers live in the
// other blueprint_cache_*_test.go files.

// namedGeneric is a file read through the generic header path that can also be
// asked for the poster's yEnc name.
type namedGeneric struct {
	genericFile
	yencName string
}

func (f namedGeneric) YencFileName(context.Context) (string, error) { return f.yencName, nil }

// A signature names the first part of a split 7z, but it cannot say which set the
// part belongs to. The sibling already carries the real set's name, so the file the
// lost lookup would have joined to it is now a different archive.
func TestSplitSevenZipNameRecoveryDoesNotSettleDivergentGrouping(t *testing.T) {
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	archive := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{7}, 4096)})
	build := func(lookup func(context.Context) (string, error)) (*scriptedFile, *scriptedFile, []unpack.UnpackableFile) {
		first := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive[:128], yenc: lookup}
		first.header = func(context.Context) ([]byte, error) { return first.data, nil }
		last := &scriptedFile{name: "feature.7z.002", data: archive[128:]}
		return first, last, []unpack.UnpackableFile{first, last}
	}

	t.Run("lookup interrupted, signature recovers a different grouping", func(t *testing.T) {
		var armed atomic.Bool
		armed.Store(true)
		first, last, files := build(func(ctx context.Context) (string, error) {
			if armed.Load() {
				return "", childDeadline(ctx)
			}
			return "feature.7z.001", nil
		})
		// The outward error is the same invalid-set error as always.
		err := prepareFor(context.Background(), &session.Session{ID: "e"}, files, bigHints, target)
		if err == nil || !strings.Contains(err.Error(), "missing part .001") {
			t.Fatalf("outward error: %v", err)
		}
		transientFor(t, files, bigHints, target, isSevenZipPlan, func() { armed.Store(false) }, first, last)
	})

	t.Run("control: lookup answers, the set is whole", func(t *testing.T) {
		_, _, files := build(func(context.Context) (string, error) { return "feature.7z.001", nil })
		sess := &session.Session{ID: "s"}
		if err := prepareFor(context.Background(), sess, files, bigHints, target); err != nil {
			t.Fatal(err)
		}
		if !isSevenZipPlan(sess.Blueprint()) {
			t.Fatalf("expected a 7z plan, got %T", sess.Blueprint())
		}
	})

	t.Run("control: a lone 7z whose lookup is interrupted still opens (success caches as before)", func(t *testing.T) {
		only := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive, size: int64(len(archive))}
		only.header = func(context.Context) ([]byte, error) { return only.data, nil }
		only.yenc = func(context.Context) (string, error) { return "", context.DeadlineExceeded }
		sess := &session.Session{ID: "s"}
		if err := prepareFor(context.Background(), sess, []unpack.UnpackableFile{only}, bigHints, target); err != nil {
			t.Fatal(err)
		}
		if !isSevenZipPlan(sess.Blueprint()) {
			t.Fatalf("expected a 7z plan, got %T", sess.Blueprint())
		}
	})
}

// PAR2 names outrank yEnc names. A yEnc name recovered while the PAR2 read was cut
// short is not the name the PAR2 FileDesc would have given, and here it puts the
// first part in a different set from its sibling.
func TestPAR2NamingInterruptionIsNotSettledByALowerPriorityName(t *testing.T) {
	archive := storedSevenZip(sevenZipFile{"Movie.mkv", bytes.Repeat([]byte{1}, 4096)})
	build := func(par2Fail func(context.Context) error) (*scriptedFile, *scriptedFile, *scriptedFile, []unpack.UnpackableFile) {
		first := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive[:128]}
		first.header = func(context.Context) ([]byte, error) { return first.data, nil }
		first.yenc = func(context.Context) (string, error) { return "other.7z.001", nil }
		last := &scriptedFile{name: "movie.7z.002", data: archive[128:]}
		sum := md5.Sum(first.data)
		desc := append(make([]byte, 32), sum[:]...)
		desc = binary.LittleEndian.AppendUint64(desc, uint64(len(first.data)))
		desc = append(desc, "movie.7z.001"...)
		par := &scriptedFile{name: "movie.par2", data: par2Packet("PAR 2.0\x00FileDesc", desc), fail: par2Fail}
		return first, last, par, []unpack.UnpackableFile{first, last, par}
	}

	t.Run("PAR2 read interrupted", func(t *testing.T) {
		var armed atomic.Bool
		armed.Store(true)
		first, last, par, files := build(func(ctx context.Context) error {
			if armed.Load() {
				return childDeadline(ctx)
			}
			return nil
		})
		err := prepare(context.Background(), &session.Session{ID: "e"}, files, bigHints)
		if err == nil || !strings.Contains(err.Error(), "missing part .001") {
			t.Fatalf("outward error: %v", err)
		}
		transientFor(t, files, bigHints, unpack.EpisodeTarget{}, isSevenZipPlan, func() { armed.Store(false) }, first, last, par)
	})

	t.Run("control: PAR2 answers and joins the set", func(t *testing.T) {
		_, _, _, files := build(nil)
		sess := &session.Session{ID: "s"}
		if err := prepare(context.Background(), sess, files, bigHints); err != nil {
			t.Fatal(err)
		}
		if !isSevenZipPlan(sess.Blueprint()) {
			t.Fatalf("expected a 7z plan, got %T", sess.Blueprint())
		}
	})
}

// F16 case A: every byte of the slice the repair uses arrives, the deadline comes
// with the last of them. Nothing was lost, so the verdict the verified repair and
// the volume's own header establish is cached as before.
func TestCompletePAR2SliceWithDeadlineKeepsStructuralVerdictCached(t *testing.T) {
	first := singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), 3)
	par2, second := par2ForCompressedFirstVolume(first)

	t.Run("complete bytes and a deadline", func(t *testing.T) {
		cont := &scriptedFile{name: "release.part02.rar", data: second}
		cont.readAt = func(p []byte, off int64) (int, error) {
			n, err := serveAt(second, p, off)
			if err == nil && n == len(p) {
				return n, context.DeadlineExceeded
			}
			return n, err
		}
		index := &scriptedFile{name: "release.par2", data: par2}
		cachedAndReplayed(t, []unpack.UnpackableFile{cont, index}, bigHints, unpack.ErrCompressedArchive, cont, index)
	})

	t.Run("incomplete bytes and a deadline", func(t *testing.T) {
		cont := &scriptedFile{name: "release.part02.rar", data: second}
		cont.readAt = func(p []byte, off int64) (int, error) {
			n, _ := serveAt(second, p, off)
			return n / 2, context.DeadlineExceeded
		}
		index := &scriptedFile{name: "release.par2", data: par2}
		uncachedVerdict(t, []unpack.UnpackableFile{cont, index}, bigHints, nil, cont, index)
	})
}

// F17, under the revised T05: the initial header read of an obfuscated compressed RAR
// is cut short. A header read that returned every byte the file has lost nothing and
// caches as before. One that stopped short stays open, however the name was then
// recovered: whether the missing bytes could have changed PAR2 discovery or
// matching, classification or selection is not something this attempt established,
// and proving it would need the settlement rules the review rejected (a recovered
// name, a signature, a file count). The outward error is unchanged.
func TestIncompleteHeaderReadStaysOpenAfterNameRecovery(t *testing.T) {
	data := singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), 3)
	build := func(take int, yenc string, extra ...unpack.UnpackableFile) (*scriptedFile, []unpack.UnpackableFile) {
		vol := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: data}
		var cut atomic.Bool
		if take != 0 {
			vol.readAt = func(p []byte, off int64) (int, error) {
				if cut.Swap(true) {
					return serveAt(data, p, off)
				}
				if take > 0 {
					copy(p, data[:take])
					return take, context.DeadlineExceeded
				}
				return copy(p, data), context.DeadlineExceeded
			}
		}
		return vol, append([]unpack.UnpackableFile{namedGeneric{genericFile{vol}, yenc}}, extra...)
	}

	for _, tc := range []struct {
		name string
		take int
	}{
		{"uninterrupted", 0},
		{"the whole file and a deadline", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vol, files := build(tc.take, "movie.part01.rar")
			cachedAndReplayed(t, files, bigHints, unpack.ErrCompressedArchive, vol)
		})
	}

	t.Run("one byte and a deadline, name recovered", func(t *testing.T) {
		vol, files := build(1, "movie.part01.rar")
		uncachedVerdict(t, files, bigHints, unpack.ErrCompressedArchive, vol)
	})

	t.Run("one byte and a deadline, no name recovered", func(t *testing.T) {
		vol, files := build(1, "")
		uncachedVerdict(t, files, bigHints, nil, vol)
	})

	t.Run("one byte and a deadline, PAR2 matching could have named it differently", func(t *testing.T) {
		par2 := &scriptedFile{name: "movie.par2", data: par2Packet("PAR 2.0\x00FileDesc", make([]byte, 64))}
		vol, files := build(1, "movie.part01.rar", par2)
		uncachedVerdict(t, files, bigHints, unpack.ErrCompressedArchive, vol, par2)
	})
}

// fakeStream hands back its content, failing the first read with err.
type fakeStream struct {
	*bytes.Reader
	firstErr error
}

func (s *fakeStream) Read(p []byte) (int, error) {
	if err := s.firstErr; err != nil {
		s.firstErr = nil
		return 0, err
	}
	return s.Reader.Read(p)
}
func (s *fakeStream) Close() error { return nil }

// F15: a deadline on ffprobe's first read reaches the permissive fallback, which
// replaces it with a verdict from the short header. The refusal of the disabled
// largest-file fallback that follows must not be cached.
func TestFFprobeFallbackKeepsStreamDeadline(t *testing.T) {
	useFakeFFprobe(t, "late")
	ctx := unpack.WithProbeConfig(context.Background(), fakeFFprobePath(t), true)

	content := make([]byte, unpack.ProbeSize+16)
	copy(content, []byte{0x1A, 0x45, 0xDF, 0xA3, 0x83, 0x01, 0x02})
	copy(content[unpack.ProbeSize:], "late video track")
	var armed atomic.Bool
	armed.Store(true)
	f := &scriptedFile{name: "payload.bin", size: bigSize}
	f.open = func(ctx context.Context) (io.ReadSeekCloser, error) {
		s := &fakeStream{Reader: bytes.NewReader(content)}
		if armed.Load() {
			s.firstErr = childDeadline(ctx)
		}
		return s, nil
	}
	files := []unpack.UnpackableFile{f}

	// Outward error is the disabled-fallback refusal, as before.
	if err := prepare(ctx, &session.Session{ID: "e"}, files, noHints); !errors.Is(err, io.EOF) {
		t.Fatalf("outward error: %v", err)
	}
	transientForCtx(t, ctx, files, noHints, unpack.EpisodeTarget{}, func(bp unpack.Blueprint) bool {
		_, ok := bp.(*unpack.DirectBlueprint)
		return ok
	}, func() { armed.Store(false) }, f)
}
