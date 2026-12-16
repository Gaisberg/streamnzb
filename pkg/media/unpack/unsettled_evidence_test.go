package unpack

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/ffprobe"
	"streamnzb/pkg/media/loader"
)

// An archive attempt that could not read part of the release has not judged it:
// whatever a later step concludes about the bytes it did read (a compressed
// archive, a wrong episode, a parser result, a missing article beside it) must not
// replace the failure to look, and no failed plan may be cached for it.

var errInconclusiveRead = fmt.Errorf("segment fetch failed: %w: read tcp: i/o timeout", ErrSegmentInconclusive)

func testVint(v uint64) []byte {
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

func testRarBlock(htype, flags uint64, dataSize int64, body []byte) []byte {
	b := append(testVint(htype), testVint(flags)...)
	if flags&0x02 != 0 {
		b = append(b, testVint(uint64(dataSize))...)
	}
	b = append(b, body...)
	framed := append(testVint(uint64(len(b))), b...)
	out := make([]byte, 4, 4+len(framed))
	binary.LittleEndian.PutUint32(out, crc32.ChecksumIEEE(framed))
	return append(out, framed...)
}

// storedRar5 is one RAR5 volume holding name stored, behind prefix bytes (an SFX stub).
func storedRar5(prefix []byte, name string, payload []byte) []byte {
	out := append([]byte(nil), prefix...)
	out = append(out, "Rar!\x1A\x07\x01\x00"...)
	out = append(out, testRarBlock(1, 0, 0, append(testVint(0), testVint(0)...))...)
	var body []byte
	body = append(body, testVint(0)...)
	body = append(body, testVint(uint64(len(payload)))...)
	body = append(body, testVint(0)...)
	body = append(body, testVint(0)...)
	body = append(body, testVint(0)...)
	body = append(body, testVint(uint64(len(name)))...)
	body = append(body, name...)
	out = append(out, testRarBlock(2, 0x02, int64(len(payload)), body)...)
	out = append(out, payload...)
	out = append(out, testRarBlock(5, 0, 0, testVint(0))...)
	return out
}

func mkvBytes(n int) []byte {
	return append([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81, 0x01}, bytes.Repeat([]byte{0x7e}, n)...)
}

// A temporary RAR retrieval failure, then the direct-file fallback meets verified
// absence. The later failure must not erase the earlier unresolved cause: nothing
// is cached and the result is not a verdict about the release.
func TestDirectOpenFailureKeepsAnEarlierTemporaryRARFailure(t *testing.T) {
	rar := newScripted("Release.rar", storedRar5(nil, "Show.mkv", mkvBytes(4096)), errInconclusiveRead)
	direct := newScripted("Movie.mkv", mkvBytes(4096), fmt.Errorf("fetch: %w", loader.ErrSegmentMissing))

	_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{rar, direct}, nil, "", EpisodeTarget{})
	if err == nil {
		t.Fatal("nothing was readable, yet a stream opened")
	}
	if !errors.Is(err, loader.ErrSegmentInconclusive) || !IsUnsettledRetrieval(err) {
		t.Fatalf("the earlier temporary cause was erased: %v", err)
	}
	if bp != nil {
		t.Fatalf("a plan was cached for a temporary outcome: %T", bp)
	}
	// Recovery performs a new preparation and plays.
	rar.set(nil)
	direct.set(nil)
	if _, _, _, _, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{rar, direct}, nil, "", EpisodeTarget{}); err != nil {
		t.Fatalf("recovered preparation: %v", err)
	}
	// Control: the direct failure alone, with nothing unresolved before it, is itself.
	direct2 := newScripted("Movie.mkv", mkvBytes(4096), fmt.Errorf("fetch: %w", loader.ErrSegmentMissing))
	if _, _, _, _, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{direct2}, nil, "", EpisodeTarget{}); !errors.Is(err, loader.ErrSegmentMissing) || IsUnsettledRetrieval(err) {
		t.Fatalf("verified absence alone must stay itself: %v", err)
	}
}

// rarWith builds one RAR5 volume of the named files; the first is marked compressed.
func rarWith(compressedFirst bool, names []string, datas [][]byte) []byte {
	out := []byte("Rar!\x1A\x07\x01\x00")
	out = append(out, testRarBlock(1, 0, 0, append(testVint(0), testVint(0)...))...)
	for i, name := range names {
		comp := uint64(0)
		if compressedFirst && i == 0 {
			comp = 3 << 7
		}
		var body []byte
		for _, v := range []uint64{0, uint64(len(datas[i])), 0, comp, 0, uint64(len(name))} {
			body = append(body, testVint(v)...)
		}
		body = append(body, name...)
		out = append(out, testRarBlock(2, 0x02, int64(len(datas[i])), body)...)
		out = append(out, datas[i]...)
	}
	return append(out, testRarBlock(5, 0, 0, testVint(0))...)
}

// cutStream hands out a prefix and then fails every read with err.
type cutStream struct {
	data []byte
	pos  int64
	err  error
}

func (s *cutStream) Read(p []byte) (int, error) {
	if s.pos < int64(len(s.data)) {
		n := copy(p, s.data[s.pos:])
		s.pos += int64(n)
		return n, nil
	}
	return 0, s.err
}
func (s *cutStream) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		s.pos = off
	case io.SeekCurrent:
		s.pos += off
	case io.SeekEnd:
		s.pos = 1<<20 + off
	}
	return s.pos, nil
}
func (s *cutStream) Close() error { return nil }

// signatureCutFile is a first volume whose reads fail after the first four bytes.
type signatureCutFile struct {
	*memoryUnpackableFile
	err error
}

func (f *signatureCutFile) OpenStreamCtx(context.Context) (io.ReadSeekCloser, error) {
	return &cutStream{data: f.data[:4], err: f.err}, nil
}
func (f *signatureCutFile) OpenReaderAt(_ context.Context, off int64) (io.ReadCloser, error) {
	return io.NopCloser(&cutStream{data: f.data[min(off, 4):4], err: f.err}), nil
}
func (f *signatureCutFile) ReadAt(p []byte, off int64) (int, error) { return 0, f.err }

// A disconnect while the RAR signature is read is a failure to look. It keeps its
// retrieval cause even though the chain also carries an EOF, and never becomes the
// conclusive "no RAR signature" finding or a cached failed plan.
func TestWrappedEOFDuringSignatureReadStaysARetrievalFailure(t *testing.T) {
	rarBytes := []byte("Rar!\x1A\x07\x01\x00 and the rest of the volume")
	for name, cause := range map[string]error{
		"wrapped EOF with inconclusive": fmt.Errorf("fetch: %w: %w", ErrSegmentInconclusive, io.EOF),
		"joined EOF and retrieval":      errors.Join(io.EOF, ErrSegmentInconclusive),
		"deadline over EOF":             fmt.Errorf("read: %w: %w", context.DeadlineExceeded, io.EOF),
	} {
		t.Run(name, func(t *testing.T) {
			vol := &signatureCutFile{memoryUnpackableFile: &memoryUnpackableFile{name: "Movie.part01.rar", data: rarBytes}, err: cause}
			_, err := ScanArchive(context.Background(), []UnpackableFile{vol}, "", EpisodeTarget{})
			if err == nil {
				t.Fatalf("a disconnect scanned clean: %v", err)
			}
			if !IsUnsettledRetrieval(err) {
				t.Fatalf("the retrieval cause was lost: %v", err)
			}
			_, _, _, bp, mediaErr := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{vol}, nil, "", EpisodeTarget{})
			if !IsUnsettledRetrieval(mediaErr) {
				t.Fatalf("selection: %v", mediaErr)
			}
			if bp != nil {
				t.Fatalf("a plan was cached: %T", bp)
			}
		})
	}
	t.Run("a bare end of file is a finding about the bytes, not a failure to look", func(t *testing.T) {
		vol := &signatureCutFile{memoryUnpackableFile: &memoryUnpackableFile{name: "Movie.part01.rar", data: []byte("not a rar at all, sorry")}, err: io.EOF}
		_, err := ScanArchive(context.Background(), []UnpackableFile{vol}, "", EpisodeTarget{})
		if err == nil || IsUnsettledRetrieval(err) {
			t.Fatalf("%v", err)
		}
	})
}

// scriptedFile reads as data while err is nil and fails every access with err
// otherwise; opens counts the attempts to open it.
type scriptedFile struct {
	*memoryUnpackableFile
	err   atomic.Pointer[error]
	opens atomic.Int64
	// partial makes ReadAt hand back some bytes with the error, as a stream that
	// breaks mid-read does.
	partial bool
}

func newScripted(name string, data []byte, err error) *scriptedFile {
	f := &scriptedFile{memoryUnpackableFile: &memoryUnpackableFile{name: name, data: data}}
	f.set(err)
	return f
}

func (f *scriptedFile) set(err error) {
	if err == nil {
		f.err.Store(nil)
		return
	}
	f.err.Store(&err)
}

func (f *scriptedFile) failure() error {
	if p := f.err.Load(); p != nil {
		return *p
	}
	return nil
}

func (f *scriptedFile) EnsureSegmentMap() error { return f.failure() }
func (f *scriptedFile) OpenStream() (io.ReadSeekCloser, error) {
	return f.OpenStreamCtx(context.Background())
}
func (f *scriptedFile) OpenStreamCtx(ctx context.Context) (io.ReadSeekCloser, error) {
	f.opens.Add(1)
	if err := f.failure(); err != nil {
		return nil, err
	}
	return f.memoryUnpackableFile.OpenStreamCtx(ctx)
}
func (f *scriptedFile) OpenReaderAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	f.opens.Add(1)
	if err := f.failure(); err != nil {
		if f.partial {
			// A stream that breaks mid-read: some bytes, then the failure.
			head := f.data[min(off, int64(len(f.data))):]
			if len(head) > 4 {
				head = head[:4]
			}
			return io.NopCloser(io.MultiReader(bytes.NewReader(head), failingReader{err})), nil
		}
		return nil, err
	}
	return f.memoryUnpackableFile.OpenReaderAt(ctx, off)
}
func (f *scriptedFile) ReadAt(p []byte, off int64) (int, error) {
	if err := f.failure(); err != nil {
		if f.partial && len(p) > 4 {
			return 4, err
		}
		return 0, err
	}
	return f.memoryUnpackableFile.ReadAt(p, off)
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// The recorder keeps the first typed cause, so a result that a later layer replaced
// still carries it; a result that already is the unsettled failure is not wrapped.
func TestWithUnresolvedCauseKeepsBothCausesOnTheChain(t *testing.T) {
	ctx, _ := withInterruptRecorder(context.Background())
	if got := withUnresolvedCause(ctx, ErrCompressedArchive); got != ErrCompressedArchive {
		t.Fatalf("nothing was recorded, the error must pass through: %v", got)
	}
	noteInterrupt(ctx, errInconclusiveRead)
	noteInterrupt(ctx, context.Canceled) // the first cause stays
	got := withUnresolvedCause(ctx, ErrCompressedArchive)
	if !errors.Is(got, ErrSegmentInconclusive) || !errors.Is(got, ErrCompressedArchive) || errors.Is(got, context.Canceled) {
		t.Fatalf("both causes, and only the first recorded, must stay on the chain: %v", got)
	}
	if again := withUnresolvedCause(ctx, errInconclusiveRead); again != errInconclusiveRead {
		t.Fatalf("an unsettled error is not wrapped again: %v", again)
	}
	// A stage that settled what it saw hands nothing to its parent.
	parent, _ := withInterruptRecorder(context.Background())
	stage, rec := beginStage(parent)
	noteInterrupt(stage, errInconclusiveRead)
	rec.end(true)
	if unresolvedCause(parent) != nil {
		t.Fatal("a resolved stage leaked its cause")
	}
	stage, rec = beginStage(parent)
	noteInterrupt(stage, errInconclusiveRead)
	rec.end(false)
	if !errors.Is(unresolvedCause(parent), ErrSegmentInconclusive) {
		t.Fatal("an unresolved stage must hand its cause up")
	}
}

// A volume that cannot be read beside a readable one that holds another episode:
// the unreadable volume may hold the requested one, so "episode not found" is a
// finding about the bytes that were read and not about the release. The failure to
// look stays on the chain, no plan is cached, and a fresh preparation once the
// volume reads maps the requested episode. Control: the same wrong-episode set read
// in full is conclusive and its failed plan is cached.
func TestUnreadableVolumeBesideWrongEpisodeStaysUnsettled(t *testing.T) {
	target := EpisodeTarget{Season: 1, Episode: 1}
	other := &memoryUnpackableFile{name: "B.part01.rar", data: storedRar5(nil, "Show.S01E02.mkv", mkvBytes(8<<10))}
	wanted := newScripted("A.part01.rar", storedRar5(nil, "Show.S01E01.mkv", mkvBytes(8<<10)), errInconclusiveRead)

	_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{wanted, other}, nil, "", target)
	if err == nil {
		t.Fatal("a set with an unreadable volume opened")
	}
	if !IsUnsettledRetrieval(err) {
		t.Fatalf("the failure to look was replaced by the episode miss: %v", err)
	}
	if bp != nil {
		t.Fatalf("a failed plan was cached for an unresolved read: %T", bp)
	}

	wanted.set(nil)
	stream, name, _, _, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{wanted, other}, nil, "", target)
	if err != nil {
		t.Fatalf("recovered preparation: %v", err)
	}
	defer stream.Close()
	if name != "Show.S01E01.mkv" {
		t.Fatalf("recovered preparation mapped %q", name)
	}

	_, _, _, bp, err = GetMediaStreamForEpisode(context.Background(), []UnpackableFile{other}, nil, "", target)
	if !errors.Is(err, ErrEpisodeTargetNotFound) || IsUnsettledRetrieval(err) || bp == nil {
		t.Fatalf("a wrong-episode set read in full is conclusive and cached: %v (%T)", err, bp)
	}
}

// A release whose first RAR volume is missing is repaired from its PAR2. When
// that PAR2 read ends in the caller's deadline, the repair never ran: nothing was
// learned about the release, even though a readable file of a different episode
// sits beside it and would otherwise settle the answer as "episode not found".
// The deadline stays on the chain (the startup handler answers a retryable 503),
// the message is the one the result always had, and no failed plan is cached.
func TestPAR2ReadDeadlineBesideWrongEpisodeStaysUnsettled(t *testing.T) {
	target := EpisodeTarget{Season: 1, Episode: 1}
	other := &memoryUnpackableFile{name: "Show.S01E02.mkv", data: mkvBytes(8 << 10)}
	orphan := &memoryUnpackableFile{name: "A.part02.rar", data: make([]byte, 4096)}
	par2 := newScripted("A.par2", make([]byte, 4096), context.DeadlineExceeded)
	files := []UnpackableFile{orphan, par2, other}

	_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), files, nil, "", target)
	if err == nil {
		t.Fatal("a set missing its first volume opened")
	}
	if !errors.Is(err, context.DeadlineExceeded) || !IsUnsettledRetrieval(err) {
		t.Fatalf("the PAR2 read deadline was replaced by a settled answer: %v (par2 opens=%d)", err, par2.opens.Load())
	}
	if bp != nil {
		t.Fatalf("a failed plan was cached for an unresolved read: %T", bp)
	}

	// Control: the same PAR2 answering (with nothing to repair from) settles as before.
	par2.set(nil)
	_, _, _, _, err = GetMediaStreamForEpisode(context.Background(), files, nil, "", target)
	if err == nil || IsUnsettledRetrieval(err) {
		t.Fatalf("with the PAR2 readable the answer is a settled one, got %v", err)
	}
}

// A scan that was cut short for a reason that is no failure to retrieve (a killed
// ffprobe run) marks the attempt unresolved without a cause to carry.
func TestInterruptFlagIsSeparateFromTheRetrievalCause(t *testing.T) {
	ctx, _ := withInterruptRecorder(context.Background())
	noteInterrupt(ctx, ffprobe.ErrInterrupted)
	if !unresolvedInterrupt(ctx) {
		t.Fatal("a killed ffprobe run must leave the attempt unresolved")
	}
	if unresolvedCause(ctx) != nil {
		t.Fatalf("a killed ffprobe run is not a retrieval failure: %v", unresolvedCause(ctx))
	}
	if got := withUnresolvedCause(ctx, ErrEpisodeTargetNotFound); got != ErrEpisodeTargetNotFound {
		t.Fatalf("nothing to carry, the result must be itself: %v", got)
	}
}

// The first thing that interrupts an attempt must not decide what it is reported as.
// A probe cut short by its own deadline, carrying the stream's corruption error,
// raises the flag (nothing is cached) but is no retrieval failure; the failure to
// retrieve that a second candidate then hits is the cause the result must carry, in
// either order, and the result must not read as corruption.
func TestInterruptedProbeCarryingCorruptionDoesNotHideALaterRetrievalFailure(t *testing.T) {
	probe := fmt.Errorf("ffprobe execution failed (killed): %w: %w", decode.ErrCorrupt, ffprobe.ErrInterrupted)
	for name, order := range map[string][]error{
		"probe first":     {probe, errInconclusiveRead},
		"retrieval first": {errInconclusiveRead, probe},
		"deadline, probe": {context.DeadlineExceeded, probe},
		"probe, deadline": {probe, context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, _ := withInterruptRecorder(context.Background())
			for _, err := range order {
				noteInterrupt(ctx, err)
			}
			if !unresolvedInterrupt(ctx) {
				t.Fatal("the interruption flag must stay raised")
			}
			got := withUnresolvedCause(ctx, ErrEpisodeTargetNotFound)
			if !IsUnsettledRetrieval(got) || !errors.Is(got, ErrEpisodeTargetNotFound) {
				t.Fatalf("the retrieval failure was lost: %v", got)
			}
			if errors.Is(got, decode.ErrCorrupt) {
				t.Fatalf("an interrupted probe's corruption error became the result's evidence: %v", got)
			}
		})
	}
}

// A definitive finding about one candidate must not settle the release while a
// sibling that could not be read might have played: the unreadable sibling's
// failure stays on the result, nothing is cached, and once it reads the sibling
// plays. Each definitive kind, in both candidate orders.
func TestDefinitiveCandidateBesideAnUnreadableSiblingStaysUnsettled(t *testing.T) {
	// Obfuscated names say nothing about the episode, so both are candidates for it.
	const obfA, obfB = "a1b2c3d4e5f60718293a4b5c6d7e8f90.mkv", "0f9e8d7c6b5a49382716f5e4d3c2b1a0.mkv"
	target := EpisodeTarget{Season: 1, Episode: 1}
	compressed := func() UnpackableFile {
		return &memoryUnpackableFile{name: "A.part01.rar", data: rarWith(true, []string{obfA}, [][]byte{mkvBytes(8 << 10)})}
	}
	broken := func(err error) func() UnpackableFile {
		return func() UnpackableFile { return newScripted(obfA, mkvBytes(8<<10), err) }
	}
	for name, definitive := range map[string]func() UnpackableFile{
		"compressed archive":   compressed,
		"damaged data":         broken(fmt.Errorf("read: %w", decode.ErrCorrupt)),
		"structurally invalid": broken(fmt.Errorf("x: %w", ErrSegmentNotInNZB)),
	} {
		for _, siblingFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/sibling first=%v", name, siblingFirst), func(t *testing.T) {
				sibling := newScripted(obfB, mkvBytes(8<<10), errInconclusiveRead)
				files := []UnpackableFile{definitive(), sibling}
				if siblingFirst {
					files = []UnpackableFile{sibling, definitive()}
				}
				_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), files, nil, "", target)
				if err == nil {
					t.Fatal("nothing playable was expected")
				}
				if !IsUnsettledRetrieval(err) {
					t.Fatalf("the unreadable sibling's failure was hidden by the definitive candidate: %v", err)
				}
				if bp != nil {
					t.Fatalf("a failed plan was cached while a candidate was unread: %T", bp)
				}
			})
		}
	}
}

// An encrypted two-volume set whose scan produced no AES key is read through the
// decoder. When that reopen cannot read, the answer is the failure to read: falling
// back to the plaintext stream would hand the player the packed bytes as media,
// which it rejects as an invalid container and the copy is condemned for.
func TestEncryptedRARDecoderReadFailureIsNotServedAsPlaintext(t *testing.T) {
	mk := func(err error) *twoVolumes {
		a := newScripted("E.part01.rar", storedRar5(nil, "Show.mkv", mkvBytes(8<<10)), err)
		b := newScripted("E.part02.rar", storedRar5(nil, "Show.mkv", mkvBytes(8<<10)), err)
		return &twoVolumes{a, b}
	}
	build := func(v *twoVolumes) *ArchiveBlueprint {
		return &ArchiveBlueprint{
			MainFileName: "Show.mkv", TotalSize: 16 << 10, AnyEncrypted: true,
			Parts: []VirtualPartDef{
				{VirtualStart: 0, VirtualEnd: 8 << 10, VolFile: v.a},
				{VirtualStart: 8 << 10, VirtualEnd: 16 << 10, VolFile: v.b},
			},
		}
	}
	for name, cause := range map[string]error{"inconclusive": errInconclusiveRead, "deadline": context.DeadlineExceeded} {
		t.Run(name, func(t *testing.T) {
			ctx, _ := withInterruptRecorder(context.Background())
			s, _, _, err := StreamFromBlueprint(ctx, build(mk(cause)), "pw")
			if s != nil {
				_ = s.Close()
			}
			if err == nil || !IsUnsettledRetrieval(err) {
				t.Fatalf("the decoder's failure to read was served as plaintext: stream=%v err=%v", s != nil, err)
			}
			if !unresolvedInterrupt(ctx) {
				t.Fatal("the attempt must stay unresolved")
			}
		})
	}

	// Control: a decoder failure that is no retrieval failure still falls back.
	ctx, _ := withInterruptRecorder(context.Background())
	s, _, _, err := StreamFromBlueprint(ctx, build(mk(nil)), "pw")
	if err != nil || s == nil {
		t.Fatalf("control: the plaintext fallback must still serve: %v", err)
	}
	_ = s.Close()
}

type twoVolumes struct{ a, b *scriptedFile }

// The upstream listing flag (a pinned entry that may sit in a volume whose header
// could not be read) and this change's retrieval cause are separate evidence kept by
// the same recorder: a stage always hands the listing flag up, but hands up the
// interruption and its cause only when its own result leaves them open.
func TestListingFlagAndRetrievalCauseTravelIndependently(t *testing.T) {
	both := func(t *testing.T) (context.Context, *interruptRecorder) {
		t.Helper()
		parent, _ := withInterruptRecorder(context.Background())
		stage, rec := beginStage(parent)
		noteInterrupt(stage, errInconclusiveRead)
		rec.listing.Store(true)
		return parent, rec
	}

	parent, rec := both(t)
	rec.end(true) // the stage settled what it read
	if p := recorderFrom(parent); !p.listing.Load() || p.hit.Load() || unresolvedCause(parent) != nil {
		t.Fatal("a resolved stage must hand up the listing flag and nothing else")
	}

	parent, rec = both(t)
	rec.end(false)
	if p := recorderFrom(parent); !p.listing.Load() || !p.hit.Load() || !errors.Is(unresolvedCause(parent), ErrSegmentInconclusive) {
		t.Fatal("an unresolved stage must hand up the listing flag, the interruption and its cause")
	}

	// Listing evidence alone keeps the attempt open (no failed plan cached) but names
	// no retrieval failure, so the result is not rewritten.
	only, _ := withInterruptRecorder(context.Background())
	recorderFrom(only).listing.Store(true)
	if !unresolvedInterrupt(only) || withUnresolvedCause(only, ErrArchiveListingIncomplete) != ErrArchiveListingIncomplete {
		t.Fatal("listing-only evidence must stay open without inventing a cause")
	}
}

// A pinned entry sits in a volume that cannot be read because of a retrieval failure:
// the listing gap keeps the plan uncached, and the retrieval failure it came from stays
// on the result, so the answer is a retry and not an episode or listing verdict.
func TestPinnedEntryInUnreadableVolumeKeepsBothKindsOfEvidence(t *testing.T) {
	target := EpisodeTarget{File: "Ep02.mkv"}
	a := &memoryUnpackableFile{name: "pack.part1.rar", data: storedRar5(nil, "Ep01.mkv", mkvBytes(4096))}
	b := newScripted("pack.part2.rar", storedRar5(nil, "Ep02.mkv", mkvBytes(4096)), errInconclusiveRead)

	_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{a, b}, nil, "", target)
	if err == nil || !IsUnsettledRetrieval(err) {
		t.Fatalf("the unread volume's retrieval failure was lost: %v", err)
	}
	if bp != nil {
		t.Fatalf("a failed plan was cached over an unread volume: %T", bp)
	}

	b.set(nil) // the loss was transient
	s, name, _, _, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{a, b}, nil, "", target)
	if err != nil || name != "Ep02.mkv" {
		t.Fatalf("after the volume healed the pinned entry must open: %q, %v", name, err)
	}
	_ = s.Close()
}
