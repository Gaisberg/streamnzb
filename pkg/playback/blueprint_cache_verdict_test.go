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
