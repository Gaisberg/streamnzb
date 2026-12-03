package playback

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"sync/atomic"
	"testing"
	"unicode/utf16"

	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// Interruptions that earlier or later work does, and does not, settle. Fixtures
// and helpers live in blueprint_cache_interrupt_test.go and
// blueprint_cache_verdict_test.go.

type sevenZipFile struct {
	name string
	data []byte
}

// sevenNum is the 7z variable-length NUMBER: the leading ones of the first byte
// count the extra bytes, the rest of it holds the high bits.
func sevenNum(v uint64) []byte {
	switch {
	case v < 0x80:
		return []byte{byte(v)}
	case v < 0x4000:
		return []byte{0x80 | byte(v>>8), byte(v)}
	case v < 0x200000:
		return []byte{0xC0 | byte(v>>16), byte(v), byte(v >> 8)}
	}
	return []byte{0xE0 | byte(v>>24), byte(v), byte(v >> 8), byte(v >> 16)}
}

// storedSevenZip is a single-folder 7z that stores (Copy coder) every file.
func storedSevenZip(files ...sevenZipFile) []byte {
	var packed []byte
	for _, f := range files {
		packed = append(packed, f.data...)
	}
	total := uint64(len(packed))
	h := []byte{0x01, 0x04, 0x06, 0x00, 0x01, 0x09}
	h = append(h, sevenNum(total)...)
	h = append(h, 0x00, 0x07, 0x0B, 0x01, 0x00, 0x01, 0x01, 0x00, 0x0C)
	h = append(h, sevenNum(total)...)
	h = append(h, 0x00, 0x08, 0x0D)
	h = append(h, sevenNum(uint64(len(files)))...)
	if len(files) > 1 {
		h = append(h, 0x09)
		for _, f := range files[:len(files)-1] {
			h = append(h, sevenNum(uint64(len(f.data)))...)
		}
	}
	h = append(h, 0x00, 0x00, 0x05)
	h = append(h, sevenNum(uint64(len(files)))...)
	names := []byte{0}
	for _, f := range files {
		for _, u := range utf16.Encode([]rune(f.name + "\x00")) {
			names = binary.LittleEndian.AppendUint16(names, u)
		}
	}
	h = append(h, 0x11)
	h = append(h, sevenNum(uint64(len(names)))...)
	h = append(h, names...)
	h = append(h, 0x00, 0x00)

	start := binary.LittleEndian.AppendUint64(nil, total)
	start = binary.LittleEndian.AppendUint64(start, uint64(len(h)))
	start = binary.LittleEndian.AppendUint32(start, crc32.ChecksumIEEE(h))
	out := []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C, 0, 4}
	out = binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(start))
	out = append(out, start...)
	out = append(out, packed...)
	return append(out, h...)
}

func isSevenZipPlan(bp unpack.Blueprint) bool {
	_, ok := bp.(*unpack.SevenZipBlueprint)
	return ok
}

// serveAt answers a ReadAt from data the way a file does.
func serveAt(data []byte, p []byte, off int64) (int, error) {
	if off >= int64(len(data)) {
		return 0, io.EOF
	}
	n := copy(p, data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// uncachedVerdict requires a request that fails, on a live parent, to publish
// nothing and a fresh request to read the inputs again. A non-nil want must also
// be the outward error; some failures are flattened and cannot be matched.
func uncachedVerdict(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, want error, probed ...*scriptedFile) {
	t.Helper()
	uncachedVerdictFor(t, files, hints, unpack.EpisodeTarget{}, want, probed...)
}

// uncachedVerdictFor is uncachedVerdict for any target.
func uncachedVerdictFor(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, target unpack.EpisodeTarget, want error, probed ...*scriptedFile) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess := &session.Session{ID: "s"}
	if err := prepareFor(ctx, sess, files, hints, target); err == nil || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("outward error: got %v, want %v", err, want)
	}
	if got := sess.Blueprint(); got != nil {
		t.Fatalf("published %T although unresolved interrupted work could change the verdict", got)
	}
	if ctx.Err() != nil {
		t.Fatal("parent context must have stayed live")
	}
	before := totalReads(probed...)
	_ = prepareFor(context.Background(), sess, files, hints, target)
	if totalReads(probed...) == before {
		t.Fatal("fresh request replayed instead of reading the inputs again")
	}
}

// F10: the header of a 7z holding the requested episode is cut short. Nested
// expansion then finds only another episode, and that mismatch must not be
// published as the release's verdict.
func TestInterruptedDirect7zIsNotCachedAsNestedMismatch(t *testing.T) {
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	nested := singleVolumeRAR("Show.S02E02.mkv", bytes.Repeat([]byte{2}, 4096), 0)

	t.Run("interrupted", func(t *testing.T) {
		archive := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{1}, 4096)}, sevenZipFile{"extras.rar", nested})
		var armed atomic.Bool
		armed.Store(true)
		sz := &scriptedFile{name: "release.7z", data: archive}
		sz.readAt = func(p []byte, off int64) (int, error) {
			if armed.Load() && off == 0 && len(p) == 6 {
				return 0, context.DeadlineExceeded
			}
			return serveAt(archive, p, off)
		}
		files := []unpack.UnpackableFile{sz}

		// The outward error stays the nested mismatch.
		if err := prepareFor(context.Background(), &session.Session{ID: "e"}, files, bigHints, target); !errors.Is(err, unpack.ErrEpisodeTargetNotFound) {
			t.Fatalf("outward error: got %v, want the episode mismatch", err)
		}
		transientFor(t, files, bigHints, target, isSevenZipPlan, func() { armed.Store(false) }, sz)
	})

	t.Run("control: a mismatch no interrupted read could change is cached", func(t *testing.T) {
		archive := storedSevenZip(sevenZipFile{"Show.S03E03.mkv", bytes.Repeat([]byte{1}, 4096)}, sevenZipFile{"extras.rar", nested})
		sz := &scriptedFile{name: "release.7z", data: archive}
		cachedAndReplayedFor(t, []unpack.UnpackableFile{sz}, bigHints, target, unpack.ErrEpisodeTargetNotFound, sz)
	})
}

// F11: a generic header read returns one byte together with a deadline. The byte
// is kept (nothing recognises a 7z by it), the deadline must not be lost.
func TestInterruptedPartialGenericHeaderIsNotCached(t *testing.T) {
	archive := storedSevenZip(sevenZipFile{"Movie.mkv", bytes.Repeat([]byte{1}, 4096)})
	var armed atomic.Bool
	armed.Store(true)
	split := &scriptedFile{name: "extra.001", data: archive, fail: plainFail}
	split.readAt = func(p []byte, off int64) (int, error) {
		if armed.Load() && off == 0 && len(p) > 6 {
			p[0] = '7'
			return 1, context.DeadlineExceeded
		}
		return serveAt(archive, p, off)
	}
	files := []unpack.UnpackableFile{genericFile{split}}

	transientFor(t, files, bigHints, unpack.EpisodeTarget{}, isSevenZipPlan, func() { armed.Store(false) }, split)

	t.Run("control: a complete header that is not a 7z caches", func(t *testing.T) {
		other := &scriptedFile{name: "extra.001", data: bytes.Repeat([]byte{3}, 4096), fail: plainFail}
		cachedAndReplayed(t, []unpack.UnpackableFile{genericFile{other}}, bigHints, unpack.ErrArchiveFastProbe, other)
	})
}

func compressedObfuscatedRAR(yenc func(context.Context) (string, error)) *scriptedFile {
	data := singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), 3)
	return &scriptedFile{
		name:   "d41d8cd98f00b204e9800998ecf8427e.rar",
		data:   data,
		header: func(context.Context) ([]byte, error) { return data, nil },
		yenc:   yenc,
	}
}

// F12, under the revised T05: a yEnc name lookup cut short stays open even when the
// content signature names the file as the RAR volume it looks like. The poster's
// name can route the same bytes differently (the same file under a .part02.rar name
// is a continuation, not a first volume), and nothing available here says it did
// not. The outward error is the compressed verdict as before; only its reuse is
// withheld, and the uninterrupted lookup caches and replays without reads.
func TestInterruptedNameLookupKeepsCompressedVerdictOutOfTheCache(t *testing.T) {
	t.Run("yEnc interrupted, signature recovers", func(t *testing.T) {
		vol := compressedObfuscatedRAR(func(context.Context) (string, error) { return "", context.DeadlineExceeded })
		uncachedVerdict(t, []unpack.UnpackableFile{vol}, bigHints, unpack.ErrCompressedArchive, vol)
	})
	t.Run("control: yEnc answers", func(t *testing.T) {
		vol := compressedObfuscatedRAR(func(context.Context) (string, error) { return "Movie.part01.rar", nil })
		cachedAndReplayed(t, []unpack.UnpackableFile{vol}, bigHints, unpack.ErrCompressedArchive, vol)
	})
}

// A name that was cut short and not recovered, or recovered only as something
// that cannot say what the file is, keeps failure verdicts out of the cache,
// even beside a volume whose header settles its own question.
func TestUnresolvedNamingKeepsFailureVerdictsOutOfTheCache(t *testing.T) {
	unknown := func() *scriptedFile {
		return &scriptedFile{
			name:   "e9800998ecf8427ed41d8cd98f00b204.bin",
			size:   1024,
			header: func(context.Context) ([]byte, error) { return make([]byte, 64), nil },
			yenc:   func(context.Context) (string, error) { return "", context.DeadlineExceeded },
		}
	}

	t.Run("yEnc interrupted, content classifies nothing", func(t *testing.T) {
		a, compressed := unknown(), newRAR("a.rar", 3)
		uncachedVerdict(t, []unpack.UnpackableFile{a, compressed}, bigHints, unpack.ErrCompressedArchive, a, compressed)
	})

	t.Run("header read interrupted", func(t *testing.T) {
		a := &scriptedFile{
			name:   "e9800998ecf8427ed41d8cd98f00b204.bin",
			size:   1024,
			header: func(ctx context.Context) ([]byte, error) { return nil, childDeadline(ctx) },
		}
		compressed := newRAR("a.rar", 3)
		uncachedVerdict(t, []unpack.UnpackableFile{a, compressed}, bigHints, unpack.ErrCompressedArchive, a, compressed)
	})

	t.Run("control: the same release with the lookup answering caches", func(t *testing.T) {
		a := unknown()
		a.yenc = func(context.Context) (string, error) { return "", nil }
		compressed := newRAR("a.rar", 3)
		cachedAndReplayed(t, []unpack.UnpackableFile{a, compressed}, bigHints, unpack.ErrCompressedArchive, a, compressed)
	})
}

// par2ForCompressedFirstVolume describes a missing release.part01.rar (the given
// bytes) and a present release.part02.rar, with the one recovery slice that
// rebuilds it. The first volume's MD5 is recorded, so a rebuild is verifiable.
func par2ForCompressedFirstVolume(first []byte) (par2, second []byte) {
	sliceSize := (len(first) + 3) &^ 3
	second = bytes.Repeat([]byte{'B'}, sliceSize)
	id := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }
	main := binary.LittleEndian.AppendUint64(nil, uint64(sliceSize))
	main = binary.LittleEndian.AppendUint32(main, 2)
	main = append(append(main, id(1)...), id(2)...)
	desc := func(fid byte, sum [16]byte, length int, name string) []byte {
		b := append(id(fid), sum[:]...)
		b = append(b, make([]byte, 16)...)
		b = binary.LittleEndian.AppendUint64(b, uint64(length))
		return append(b, name...)
	}
	recv := binary.LittleEndian.AppendUint32(nil, 0)
	for i := 0; i < sliceSize; i++ {
		var a byte
		if i < len(first) {
			a = first[i]
		}
		recv = append(recv, a^second[i])
	}
	par2 = par2Packet("PAR 2.0\x00Main\x00\x00\x00\x00", main)
	par2 = append(par2, par2Packet("PAR 2.0\x00FileDesc", desc(1, md5.Sum(first), len(first), "release.part01.rar"))...)
	par2 = append(par2, par2Packet("PAR 2.0\x00FileDesc", desc(2, [16]byte{}, sliceSize, "release.part02.rar"))...)
	return append(par2, par2Packet("PAR 2.0\x00RecvSlic", recv)...), second
}

// A PAR2 metadata source that was cut short stays unresolved beside a repair that
// verified. The rebuilt volume's MD5 establishes that volume's bytes, not what the
// unread source described (another file list, another set), and the scan of the
// repaired volume settles only what the scan itself read. So an earlier PAR2
// interruption survives a later volume-stage resolution while it can still matter.
//
// Limitation, not a proof: a source that is in fact a byte-identical duplicate is
// treated the same, since nothing cheap shows it identical without reading it.
func TestInterruptedPAR2MetadataSourceSurvivesVolumeStageResolution(t *testing.T) {
	first := singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), 3)
	par2, second := par2ForCompressedFirstVolume(first)
	build := func(withInterrupted bool) ([]unpack.UnpackableFile, []*scriptedFile) {
		cont := &scriptedFile{name: "release.part02.rar", data: second}
		index := &scriptedFile{name: "release.par2", data: par2}
		files := []unpack.UnpackableFile{cont, index}
		probed := []*scriptedFile{cont, index}
		if withInterrupted {
			extra := &scriptedFile{name: "release.vol0+1.par2", size: 1 << 20, fail: childDeadline}
			files = append(files, extra)
			probed = append(probed, extra)
		}
		return files, probed
	}

	t.Run("an unread PAR2 source beside the verified rebuild", func(t *testing.T) {
		files, probed := build(true)
		uncachedVerdict(t, files, bigHints, unpack.ErrCompressedArchive, probed...)
	})

	t.Run("control: nothing interrupted caches the compressed verdict", func(t *testing.T) {
		files, probed := build(false)
		cachedAndReplayed(t, files, bigHints, unpack.ErrCompressedArchive, probed...)
	})
}

// A preparation that was interrupted leaves nothing behind for the next one.
func TestIndependentPreparationsDoNotShareInterruptEvidence(t *testing.T) {
	var interrupt atomic.Bool
	interrupt.Store(true)
	vol := &scriptedFile{name: "release.part01.rar", fail: func(ctx context.Context) error {
		if interrupt.Load() {
			return childDeadline(ctx)
		}
		return plainFail(ctx)
	}}
	files := []unpack.UnpackableFile{vol}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess := &session.Session{ID: "s"}

	if err := prepare(ctx, sess, files, bigHints); err == nil {
		t.Fatal("expected failure")
	}
	if got := sess.Blueprint(); got != nil {
		t.Fatalf("interrupted attempt published %T", got)
	}

	interrupt.Store(false)
	if err := prepare(ctx, sess, files, bigHints); err == nil {
		t.Fatal("expected failure")
	}
	if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
		t.Fatalf("a later attempt with no interruption of its own must cache its failure, got %T", sess.Blueprint())
	}
}

// Playable media found after an interruption is a success, and caches as one.
func TestSuccessfulFallbackAfterInterruptionIsCached(t *testing.T) {
	vol := &scriptedFile{name: "release.part01.rar", fail: childDeadline}
	big := &scriptedFile{name: "abc12345", size: bigSize}
	sess := &session.Session{ID: "s"}
	if err := prepare(context.Background(), sess, []unpack.UnpackableFile{vol, big}, bigHints); err != nil {
		t.Fatal(err)
	}
	if _, ok := sess.Blueprint().(*unpack.DirectBlueprint); !ok {
		t.Fatalf("expected the fallback's direct plan, got %T", sess.Blueprint())
	}
}
