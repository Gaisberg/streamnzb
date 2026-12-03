package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"testing"

	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// Verdicts that interrupted work can, and cannot, change. Fixtures and the
// prepare helper live in blueprint_cache_interrupt_test.go.

func rarVint(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func rarBlock(htype, flags uint64, dataSize int64, body []byte) []byte {
	b := append(rarVint(htype), rarVint(flags)...)
	if flags&0x0002 != 0 {
		b = append(b, rarVint(uint64(dataSize))...)
	}
	b = append(b, body...)
	framed := append(rarVint(uint64(len(b))), b...)
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, crc32.ChecksumIEEE(framed))
	return append(out, framed...)
}

// singleVolumeRAR is a one-file RAR5 volume. method 0 stores the payload; any
// other value marks the file compressed.
func singleVolumeRAR(name string, payload []byte, method uint64) []byte {
	out := append([]byte("Rar!\x1A\x07"), 0x01, 0x00)
	out = append(out, rarBlock(1, 0, 0, rarVint(0))...)
	body := rarVint(0)
	body = append(body, rarVint(uint64(len(payload)))...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(method<<7)...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(uint64(len(name)))...)
	body = append(body, name...)
	out = append(out, rarBlock(2, 0x0002, int64(len(payload)), body)...)
	out = append(out, payload...)
	return append(out, rarBlock(5, 0, 0, rarVint(0))...)
}

func newRAR(name string, method uint64) *scriptedFile {
	return &scriptedFile{name: name, data: singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), method)}
}

var seededPlan = &unpack.DirectBlueprint{FileName: "Other.S09E09.mkv", Target: unpack.EpisodeTarget{Season: 9, Episode: 9}}

// transient requires a live-parent interruption to leave nothing on the session:
// not over an earlier good plan, and not on an empty session, where a fresh
// request must read the inputs again and, once restore has repaired the
// interrupted input, succeed.
func transient(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, restore func(), probed ...*scriptedFile) {
	t.Helper()
	transientFor(t, files, hints, unpack.EpisodeTarget{}, func(bp unpack.Blueprint) bool {
		_, ok := bp.(*unpack.ArchiveBlueprint)
		return ok
	}, restore, probed...)
}

// transientFor is transient for any target; playable says which plan the
// recovered input must produce.
func transientFor(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, target unpack.EpisodeTarget,
	playable func(unpack.Blueprint) bool, restore func(), probed ...*scriptedFile) {
	t.Helper()
	transientForCtx(t, context.Background(), files, hints, target, playable, restore, probed...)
}

// transientForCtx is transientFor with every request made under base.
func transientForCtx(t *testing.T, base context.Context, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, target unpack.EpisodeTarget,
	playable func(unpack.Blueprint) bool, restore func(), probed ...*scriptedFile) {
	t.Helper()
	ctx, cancel := context.WithCancel(base)
	defer cancel()

	withPlan := &session.Session{ID: "plan"}
	withPlan.SetBlueprint(seededPlan)
	_, _, _, bp, err := unpack.GetMediaStreamForEpisodeWithHints(ctx, files, withPlan.Blueprint(), "", target, hints)
	CacheReturnedBlueprint(withPlan, bp)
	if err == nil {
		t.Fatal("interrupted request should fail")
	}
	if withPlan.Blueprint() != unpack.Blueprint(seededPlan) {
		t.Fatalf("earlier plan replaced by %T", withPlan.Blueprint())
	}

	sess := &session.Session{ID: "s"}
	if err := prepareFor(ctx, sess, files, hints, target); err == nil {
		t.Fatal("interrupted request should fail")
	}
	if got := sess.Blueprint(); got != nil {
		t.Fatalf("interrupted request published %T", got)
	}
	if ctx.Err() != nil {
		t.Fatal("parent context must have stayed live")
	}
	before := totalReads(probed...)
	_ = prepareFor(base, sess, files, hints, target)
	if totalReads(probed...) == before {
		t.Fatal("fresh request replayed instead of reading the inputs again")
	}
	if restore == nil {
		return
	}
	sess = &session.Session{ID: "restored"}
	_ = prepareFor(ctx, sess, files, hints, target)
	restore()
	if err := prepareFor(base, sess, files, hints, target); err != nil {
		t.Fatalf("request after the input recovered: %v", err)
	}
	if !playable(sess.Blueprint()) {
		t.Fatalf("expected a playable plan, got %T", sess.Blueprint())
	}
}

// cachedAndReplayed requires a failure to be published and then replayed with no
// further reads.
func cachedAndReplayed(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, want error, probed ...*scriptedFile) {
	t.Helper()
	cachedAndReplayedFor(t, files, hints, unpack.EpisodeTarget{}, want, probed...)
}

func cachedAndReplayedFor(t *testing.T, files []unpack.UnpackableFile, hints unpack.StreamSelectionHints, target unpack.EpisodeTarget, want error, probed ...*scriptedFile) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess := &session.Session{ID: "s"}
	err := prepareFor(ctx, sess, files, hints, target)
	if err == nil {
		t.Fatal("expected failure")
	}
	if want != nil && !errors.Is(err, want) {
		t.Fatalf("outward error: got %v, want %v", err, want)
	}
	if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
		t.Fatalf("expected the failure to be cached, got %T", sess.Blueprint())
	}
	if ctx.Err() != nil {
		t.Fatal("parent context must have stayed live")
	}
	before := totalReads(probed...)
	if err := prepareFor(context.Background(), sess, files, hints, target); err == nil || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("replayed error: got %v, want %v", err, want)
	}
	if totalReads(probed...) != before {
		t.Fatal("cached failure should replay without reading the inputs")
	}
}

// A playable RAR whose preparation was cut short must not be condemned by the
// invalid 7z set that happens to sit beside it.
func TestInterruptedPlayableRARIsNotCondemnedByInvalid7z(t *testing.T) {
	rar := newRAR("movie.rar", 0)
	rar.fail = childDeadline
	extras := &scriptedFile{name: "extras.7z.002", size: 1 << 20}
	transient(t, []unpack.UnpackableFile{rar, extras}, bigHints, func() { rar.fail = nil }, rar)

	t.Run("independently invalid 7z set stays cached", func(t *testing.T) {
		extras := &scriptedFile{name: "extras.7z.002", size: 1 << 20}
		cachedAndReplayed(t, []unpack.UnpackableFile{extras}, bigHints, nil, extras)
	})
}

// A PAR2 read that returns bytes and then a deadline.
func TestInterruptedPartialPAR2MetadataIsNotCached(t *testing.T) {
	cont := &scriptedFile{name: "release.part02.rar"}
	par2 := &scriptedFile{name: "release.par2", size: 1024}
	par2.open = func(ctx context.Context) (io.ReadSeekCloser, error) {
		return &partialStream{r: bytes.NewReader(make([]byte, 8)), err: childDeadline(ctx)}, nil
	}
	transient(t, []unpack.UnpackableFile{cont, par2}, bigHints, nil, par2)
}

func par2Packet(typ string, body []byte) []byte {
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	p := append([]byte("PAR2\x00PKT"), make([]byte, 8)...)
	binary.LittleEndian.PutUint64(p[8:], uint64(64+len(body)))
	p = append(p, make([]byte, 32)...) // packet hash, set id
	p = append(p, typ...)
	return append(p, body...)
}

// par2ForMissingFirstVolume describes release.part01.rar (missing, one 4-byte
// slice) and release.part02.rar (present, one slice), with one recovery slice.
func par2ForMissingFirstVolume() []byte {
	id := func(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }
	main := binary.LittleEndian.AppendUint64(nil, 4)
	main = binary.LittleEndian.AppendUint32(main, 2)
	main = append(append(main, id(1)...), id(2)...)
	desc := func(fid byte, name string) []byte {
		b := append(id(fid), make([]byte, 32)...)
		b = binary.LittleEndian.AppendUint64(b, 4)
		return append(b, name...)
	}
	recv := binary.LittleEndian.AppendUint32(nil, 0)
	recv = append(recv, 1, 2, 3, 4)
	out := par2Packet("PAR 2.0\x00Main\x00\x00\x00\x00", main)
	out = append(out, par2Packet("PAR 2.0\x00FileDesc", desc(1, "release.part01.rar"))...)
	out = append(out, par2Packet("PAR 2.0\x00FileDesc", desc(2, "release.part02.rar"))...)
	return append(out, par2Packet("PAR 2.0\x00RecvSlic", recv)...)
}

// A slice read of an intact volume that returns bytes and a deadline is
// zero-filled into the repair, so what the repair then fails on is not evidence
// about the release.
func TestInterruptedPartialPAR2ReconstructionIsNotCached(t *testing.T) {
	build := func(readAt func(p []byte, off int64) (int, error)) (*scriptedFile, []unpack.UnpackableFile) {
		cont := &scriptedFile{name: "release.part02.rar", size: 4, readAt: readAt}
		par2 := &scriptedFile{name: "release.par2", data: par2ForMissingFirstVolume()}
		return cont, []unpack.UnpackableFile{cont, par2}
	}

	t.Run("interrupted partial slice read", func(t *testing.T) {
		cont, files := build(func(p []byte, _ int64) (int, error) {
			copy(p, []byte{9, 9})
			return 2, context.DeadlineExceeded
		})
		transient(t, files, bigHints, nil, cont)
	})

	t.Run("control: complete slice read caches the repaired volume's failure", func(t *testing.T) {
		cont, files := build(func(p []byte, _ int64) (int, error) { copy(p, []byte{9, 9, 9, 9}); return 4, nil })
		cachedAndReplayed(t, files, bigHints, nil, cont)
	})
}

// The signature read of a numeric split set is cut short and reported as "no 7z
// here".
func TestInterruptedNumericSignatureReadIsNotCached(t *testing.T) {
	build := func(header func(context.Context) ([]byte, error)) (*scriptedFile, []unpack.UnpackableFile) {
		split := &scriptedFile{name: "split.001", size: 1 << 20, fail: plainFail, header: header}
		return split, []unpack.UnpackableFile{split}
	}

	t.Run("interrupted", func(t *testing.T) {
		split, files := build(func(ctx context.Context) ([]byte, error) { return nil, childDeadline(ctx) })
		transient(t, files, bigHints, nil, split)
	})

	t.Run("control: a readable non-7z header caches", func(t *testing.T) {
		split, files := build(func(context.Context) ([]byte, error) { return make([]byte, 16), nil })
		cachedAndReplayed(t, files, bigHints, nil, split)
	})
}

// One volume's header proves the archive compressed; an unrelated sibling is cut
// short. The verdict does not depend on the sibling, so it is cached as before.
func TestIndependentCompressedVerdictStaysCachedBesideInterruptedVolume(t *testing.T) {
	compressed := newRAR("a.rar", 3)
	sibling := &scriptedFile{name: "b.part01.rar", fail: childDeadline}
	cachedAndReplayed(t, []unpack.UnpackableFile{compressed, sibling}, bigHints, unpack.ErrCompressedArchive, compressed, sibling)
}

// The same final error is not independent when a later fallback was interrupted:
// the compressed archive may have sat beside a playable file the fallback missed.
func TestCompressedVerdictIsNotCachedWhenALaterFallbackWasInterrupted(t *testing.T) {
	compressed := newRAR("a.rar", 3)
	split := &scriptedFile{name: "extra.001", size: 1 << 20, fail: plainFail,
		header: func(ctx context.Context) ([]byte, error) { return nil, childDeadline(ctx) }}
	files := []unpack.UnpackableFile{compressed, split}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sess := &session.Session{ID: "s"}
	err := prepare(ctx, sess, files, bigHints)
	if !errors.Is(err, unpack.ErrCompressedArchive) {
		t.Fatalf("outward error must stay ErrCompressedArchive, got %v", err)
	}
	if got := sess.Blueprint(); got != nil {
		t.Fatalf("published %T although a fallback was interrupted", got)
	}
	before := totalReads(compressed, split)
	_ = prepare(context.Background(), sess, files, bigHints)
	if totalReads(compressed, split) == before {
		t.Fatal("fresh request replayed instead of reading again")
	}
}
