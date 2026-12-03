package unpack

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"testing"
	"time"
)

func expiredChild(ctx context.Context) error {
	child, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
	defer cancel()
	return child.Err()
}

func canceledChild(ctx context.Context) error {
	child, cancel := context.WithCancel(ctx)
	cancel()
	return child.Err()
}

// Evidence only moves up, and only when its stage leaves it open.
func TestStageEvidenceMovesUpAndIsNeverCleared(t *testing.T) {
	t.Run("a resolved stage drops what it saw", func(t *testing.T) {
		ctx, _ := withInterruptRecorder(context.Background())
		stageCtx, stage := beginStage(ctx)
		noteInterrupt(stageCtx, context.DeadlineExceeded)
		stage.end(true)
		if unresolvedInterrupt(ctx) {
			t.Fatal("a resolved stage left evidence on the attempt")
		}
	})

	t.Run("an open stage hands what it saw to its parent", func(t *testing.T) {
		ctx, _ := withInterruptRecorder(context.Background())
		stageCtx, stage := beginStage(ctx)
		noteInterrupt(stageCtx, context.Canceled)
		stage.end(false)
		if !unresolvedInterrupt(ctx) {
			t.Fatal("an open stage's evidence did not reach the attempt")
		}
	})

	t.Run("a stage that saw nothing hands up nothing", func(t *testing.T) {
		ctx, _ := withInterruptRecorder(context.Background())
		stageCtx, stage := beginStage(ctx)
		noteInterrupt(stageCtx, errors.New("plain"))
		stage.end(false)
		if unresolvedInterrupt(ctx) {
			t.Fatal("a plain error counted as an interruption")
		}
	})

	t.Run("a resolved stage cannot clear its parent's earlier evidence", func(t *testing.T) {
		ctx, _ := withInterruptRecorder(context.Background())
		noteInterrupt(ctx, context.DeadlineExceeded)
		stageCtx, stage := beginStage(ctx)
		noteInterrupt(stageCtx, context.DeadlineExceeded)
		stage.end(true)
		if !unresolvedInterrupt(ctx) {
			t.Fatal("resolving a stage erased evidence that was not its own")
		}
	})

	t.Run("nested stages cannot clear what an enclosing one holds", func(t *testing.T) {
		ctx, _ := withInterruptRecorder(context.Background())
		outerCtx, outer := beginStage(ctx)
		noteInterrupt(outerCtx, context.DeadlineExceeded)
		innerCtx, inner := beginStage(outerCtx)
		noteInterrupt(innerCtx, context.DeadlineExceeded)
		inner.end(true)
		if !unresolvedInterrupt(outerCtx) {
			t.Fatal("an inner stage's resolution erased the outer stage's evidence")
		}
		outer.end(false)
		if !unresolvedInterrupt(ctx) {
			t.Fatal("the outer stage's evidence did not reach the attempt")
		}
	})

	t.Run("a verdict taken inside a stage sees the enclosing evidence", func(t *testing.T) {
		ctx, _ := withInterruptRecorder(context.Background())
		noteInterrupt(ctx, context.DeadlineExceeded)
		stageCtx, _ := beginStage(ctx)
		if bp := failedBlueprint(stageCtx, errors.New("x"), EpisodeTarget{}); bp != nil {
			t.Fatalf("published %T beside unresolved evidence in the enclosing attempt", bp)
		}
	})

	t.Run("no recorder: nothing to note, nothing to resolve", func(t *testing.T) {
		// beginStage installs a recorder of its own, so noteInterrupt gets a bare context.
		_, stage := beginStage(context.Background())
		noteInterrupt(context.Background(), context.DeadlineExceeded)
		stage.end(false)
		if bp := failedBlueprint(context.Background(), errors.New("x"), EpisodeTarget{}); bp == nil {
			t.Fatal("a call outside any attempt must keep its failure")
		}
	})

	t.Run("an attempt does not inherit its caller's evidence", func(t *testing.T) {
		first, _ := withInterruptRecorder(context.Background())
		noteInterrupt(first, context.DeadlineExceeded)
		second, _ := withInterruptRecorder(context.Background())
		if unresolvedInterrupt(second) {
			t.Fatal("a new attempt started with another attempt's evidence")
		}
	})
}

// partialReadFile hands back a few bytes together with an error, the way a read
// cut short by a deadline does. It has no first-segment reader.
type partialReadFile struct {
	name string
	data []byte
	size int64 // the file's real size; len(data) when zero
	err  error
}

func (f *partialReadFile) Name() string { return f.name }
func (f *partialReadFile) Size() int64 {
	if f.size > 0 {
		return f.size
	}
	return int64(len(f.data))
}
func (f *partialReadFile) EnsureSegmentMap() error                { return nil }
func (f *partialReadFile) OpenStream() (io.ReadSeekCloser, error) { return nil, io.EOF }
func (f *partialReadFile) OpenStreamCtx(context.Context) (io.ReadSeekCloser, error) {
	return nil, io.EOF
}
func (f *partialReadFile) OpenReaderAt(context.Context, int64) (io.ReadCloser, error) {
	return nil, io.EOF
}
func (f *partialReadFile) ReadAt(p []byte, off int64) (int, error) {
	return copy(p, f.data), f.err
}

// F11 and F13: a header read that returns bytes and a deadline keeps the bytes and
// notes the deadline, whether the file is read directly or through the wrapper
// deobfuscation puts around a renamed one.
func TestPartialHeaderReadKeepsBytesAndNotesInterruption(t *testing.T) {
	newFile := func(err error, size int64) *partialReadFile {
		return &partialReadFile{name: "extra.001", data: []byte("7z"), size: size, err: err}
	}
	for name, wrap := range map[string]func(UnpackableFile) UnpackableFile{
		"generic file": func(f UnpackableFile) UnpackableFile { return f },
		"renamed file": func(f UnpackableFile) UnpackableFile { return &renamedFile{UnpackableFile: f, name: "movie.001"} },
	} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				err  error
				size int64
				want bool
			}{
				{context.DeadlineExceeded, 4096, true},
				{context.Canceled, 4096, true},
				{io.EOF, 4096, false},
				// Every byte the file has arrived with the deadline: nothing was lost.
				{context.DeadlineExceeded, 2, false},
			} {
				ctx, _ := withInterruptRecorder(context.Background())
				header, err := readFileHeader(ctx, wrap(newFile(tc.err, tc.size)))
				if err != nil || string(header) != "7z" {
					t.Fatalf("err %v: header %q, %v; the bytes read must stay available", tc.err, header, err)
				}
				if got := unresolvedInterrupt(ctx); got != tc.want {
					t.Fatalf("err %v, size %d: interruption noted = %v, want %v", tc.err, tc.size, got, tc.want)
				}
			}
		})
	}
}

// F20: the numeric signature read needs len(sevenZipMagic) bytes, far fewer than the
// header window. A deadline after those bytes has not hidden the answer, whichever
// way it goes; a deadline before them has, and evidence from earlier stages is
// never the signature read's to settle.
func TestNumericSignatureReadSettlesItsOwnEvidenceOnly(t *testing.T) {
	magic := append([]byte(nil), sevenZipMagic...)
	plain := []byte{1, 1, 1, 1, 1, 1}
	for _, tc := range []struct {
		name       string
		data       []byte
		earlier    bool
		wantParts  bool
		wantOpen   bool // evidence still unresolved
		wantNoFile bool
	}{
		{"six bytes that are not the signature", plain, false, false, false, true},
		{"six bytes that are the signature", magic, false, true, false, false},
		{"one byte", plain[:1], false, false, true, true},
		{"six bytes after earlier unresolved evidence", plain, true, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := withInterruptRecorder(context.Background())
			if tc.earlier {
				noteInterrupt(ctx, context.DeadlineExceeded)
			}
			part := &partialReadFile{name: "split.001", data: tc.data, size: 4096, err: context.DeadlineExceeded}
			parts, err := Identify7zSplitPartsBySignature(ctx, []UnpackableFile{part})
			if (len(parts) == 1) != tc.wantParts || errors.Is(err, ErrNo7zFiles) != tc.wantNoFile {
				t.Fatalf("parts %d, err %v", len(parts), err)
			}
			if got := unresolvedInterrupt(ctx); got != tc.wantOpen {
				t.Fatalf("unresolved = %v, want %v", got, tc.wantOpen)
			}
		})
	}
}

// scanFailFile is a RAR volume whose segment-map probe fails with a scripted
// error on every read, so a test can drive the RAR scan to a chosen failure without a provider.
type scanFailFile struct {
	*memoryUnpackableFile
	fail  func(ctx context.Context) error
	calls int
}

func (f *scanFailFile) EnsureSegmentMapCtx(ctx context.Context) error {
	f.calls++
	return f.fail(ctx)
}

func (f *scanFailFile) OpenStreamCtx(ctx context.Context) (io.ReadSeekCloser, error) {
	f.calls++
	return nil, f.fail(ctx)
}

func (f *scanFailFile) OpenReaderAt(ctx context.Context, _ int64) (io.ReadCloser, error) {
	f.calls++
	return nil, f.fail(ctx)
}

// Unpack-level check: a scan failure caused by the caller going away yields no
// blueprint. The session-level replay is covered in pkg/playback.
func TestGetMediaStreamForEpisodeDoesNotCacheContextDerivedScanFailure(t *testing.T) {
	cases := []struct {
		name          string
		fail          func(ctx context.Context, cancelOuter func()) error
		outerCanceled bool
	}{
		{"outer cancel", func(ctx context.Context, cancelOuter func()) error { cancelOuter(); return ctx.Err() }, true},
		{"nested cancel, outer alive", func(ctx context.Context, _ func()) error { return canceledChild(ctx) }, false},
		{"nested deadline, outer alive", func(ctx context.Context, _ func()) error { return expiredChild(ctx) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vol := &scanFailFile{memoryUnpackableFile: &memoryUnpackableFile{name: "release.part01.rar", data: []byte("x")}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			vol.fail = func(c context.Context) error { return tc.fail(c, cancel) }

			_, _, _, bp, err := GetMediaStreamForEpisode(ctx, []UnpackableFile{vol}, nil, "", EpisodeTarget{})
			if err == nil {
				t.Fatal("expected scan failure")
			}
			if bp != nil {
				t.Fatalf("context-derived failure must not be published as a blueprint, got %T", bp)
			}
			if got := ctx.Err() != nil; got != tc.outerCanceled {
				t.Fatalf("outer context canceled = %v, want %v", got, tc.outerCanceled)
			}

			// Handing the (nil) result to a fresh call must probe the volume again.
			first := vol.calls
			vol.fail = func(context.Context) error { return errors.New("probe ran again") }
			_, _, _, _, _ = GetMediaStreamForEpisode(context.Background(), []UnpackableFile{vol}, bp, "", EpisodeTarget{})
			if vol.calls == first {
				t.Fatal("fresh request did not repeat preparation")
			}
		})
	}
}

// Non-cancellation fast-probe failures keep their cached verdict.
func TestGetMediaStreamForEpisodeStillCachesNonContextScanFailure(t *testing.T) {
	vol := &scanFailFile{
		memoryUnpackableFile: &memoryUnpackableFile{name: "release.part01.rar", data: []byte("x")},
		fail:                 func(context.Context) error { return errors.New("segment map unavailable") },
	}
	_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{vol}, nil, "", EpisodeTarget{})
	if !errors.Is(err, ErrArchiveFastProbe) {
		t.Fatalf("expected ErrArchiveFastProbe, got %v", err)
	}
	if _, ok := bp.(*FailedBlueprint); !ok {
		t.Fatalf("expected cached FailedBlueprint, got %T", bp)
	}
	calls := vol.calls
	_, _, _, _, err = GetMediaStreamForEpisode(context.Background(), []UnpackableFile{vol}, bp, "", EpisodeTarget{})
	if err == nil || vol.calls != calls {
		t.Fatalf("expected cached failure replay without rescan (calls %d→%d, err %v)", calls, vol.calls, err)
	}
}

// An interrupted nested scan that is the reason a build fails is recorded.
func TestBuildBlueprintRecordsInterruptedNestedScan(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(context.Context) error
		want bool
	}{
		{"deadline", expiredChild, true},
		{"plain", func(context.Context) error { return errors.New("segment map unavailable") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := withInterruptRecorder(context.Background())
			vol := &scanFailFile{memoryUnpackableFile: &memoryUnpackableFile{name: "outer.rar", data: []byte("x")}, fail: tc.fail}
			parts := []filePart{{name: "inner.part01.rar", unpackedSize: 100, packedSize: 100, volFile: vol, volName: vol.Name()}}
			if _, err := buildBlueprint(ctx, parts, []UnpackableFile{vol}, "", EpisodeTarget{}); err == nil {
				t.Fatal("expected nested scan failure")
			}
			if vol.calls == 0 {
				t.Fatal("nested archive was never read")
			}
			if got := unresolvedInterrupt(ctx); got != tc.want {
				t.Fatalf("unresolved interruption = %v, want %v", got, tc.want)
			}
		})
	}
}

// The branch that discards a nested scan's error: the outer archive holds only
// another episode's media, so selection fails, the nested set matching the
// request is tried, and its interrupted scan is dropped in favour of the original
// mismatch. The interruption must survive that, and the outward error not change.
func TestBuildBlueprintKeepsInterruptionOfNestedScanDiscardedAfterEpisodeMismatch(t *testing.T) {
	ctx, _ := withInterruptRecorder(context.Background())
	inner := &scanFailFile{memoryUnpackableFile: &memoryUnpackableFile{name: "outer.rar", data: []byte("x")}, fail: expiredChild}
	parts := []filePart{
		{name: "Show.S02E05.mkv", unpackedSize: 100, packedSize: 100, isMedia: true, volFile: inner, volName: inner.Name()},
		{name: "Show.S01E01.part01.rar", unpackedSize: 100, packedSize: 100, volFile: inner, volName: inner.Name()},
	}
	_, err := buildBlueprint(ctx, parts, []UnpackableFile{inner}, "", EpisodeTarget{Season: 1, Episode: 1})
	if !errors.Is(err, ErrEpisodeTargetNotFound) {
		t.Fatalf("outward error must stay the episode mismatch, got %v", err)
	}
	if inner.calls == 0 {
		t.Fatal("the nested set was never read")
	}
	if !unresolvedInterrupt(ctx) {
		t.Fatal("the discarded nested scan's interruption was lost")
	}
}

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
	out := binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(framed))
	return append(out, framed...)
}

// compressedRAR5 is a one-file RAR5 volume whose file is marked compressed.
func compressedRAR5(name string) []byte {
	payload := bytes.Repeat([]byte{7}, 64)
	out := append([]byte("Rar!\x1A\x07"), 0x01, 0x00)
	out = append(out, rarBlock(1, 0, 0, rarVint(0))...)
	body := rarVint(0)
	body = append(body, rarVint(uint64(len(payload)))...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(3<<7)...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(uint64(len(name)))...)
	body = append(body, name...)
	out = append(out, rarBlock(2, 0x0002, int64(len(payload)), body)...)
	out = append(out, payload...)
	return append(out, rarBlock(5, 0, 0, rarVint(0))...)
}

// A header that proves the set compressed settles the volumes scanned beside it
// at the top level only. A nested set's verdict can hinge on a volume the outer
// scan lost, so there the sibling's interruption stays open.
func TestCompressedHeaderSettlesSiblingInterruptionAtTopLevelOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		depth int
		want  bool
	}{
		{"top level", 0, false},
		{"nested", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := withInterruptRecorder(WithNestDepth(context.Background(), tc.depth))
			compressed := &memoryUnpackableFile{name: "a.rar", data: compressedRAR5("Movie.mkv")}
			sibling := &scanFailFile{memoryUnpackableFile: &memoryUnpackableFile{name: "b.part01.rar", data: []byte("x")}, fail: expiredChild}
			_, err := ScanArchive(ctx, []UnpackableFile{compressed, sibling}, "", EpisodeTarget{})
			if !errors.Is(err, ErrCompressedArchive) {
				t.Fatalf("expected the compressed verdict, got %v", err)
			}
			if sibling.calls == 0 {
				t.Fatal("the sibling volume was never read")
			}
			if got := unresolvedInterrupt(ctx); got != tc.want {
				t.Fatalf("unresolved interruption = %v, want %v", got, tc.want)
			}
		})
	}
}
