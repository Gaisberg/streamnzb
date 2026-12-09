package unpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

type rarEntry struct {
	name string
	data []byte
}

// rar5Files is a stored RAR5 volume holding several entries.
func rar5Files(entries ...rarEntry) []byte {
	out := append([]byte("Rar!\x1A\x07"), 0x01, 0x00)
	out = append(out, rarBlock(1, 0, 0, rarVint(0))...)
	for _, e := range entries {
		body := rarVint(0)
		body = append(body, rarVint(uint64(len(e.data)))...)
		body = append(body, rarVint(0)...)
		body = append(body, rarVint(0)...) // method 0: stored
		body = append(body, rarVint(0)...)
		body = append(body, rarVint(uint64(len(e.name)))...)
		body = append(body, e.name...)
		out = append(out, rarBlock(2, 0x0002, int64(len(e.data)), body)...)
		out = append(out, e.data...)
	}
	return append(out, rarBlock(5, 0, 0, rarVint(0))...)
}

// nestedSet is an outer volume holding the inner set in.part1.rar (Ep01.mkv) and
// in.part2.rar (Ep02.mkv). With corruptPart2 the inner second volume's header
// cannot be parsed, so the nested listing is incomplete.
func nestedSet(corruptPart2 bool) []byte {
	payload := bytes.Repeat([]byte{1}, 4096)
	p1 := rar5Files(rarEntry{"Ep01.mkv", payload})
	p2 := rar5Files(rarEntry{"Ep02.mkv", payload})
	if corruptPart2 {
		for i := 8; i < 40; i++ {
			p2[i] ^= 0xff
		}
	}
	return rar5Files(rarEntry{"in.part1.rar", p1}, rarEntry{"in.part2.rar", p2})
}

// healingNestedVolume serves the nested set as `bad` until its content is opened
// the second time, which is the full scan's header pass, and as `good` after:
// what the fast scan could not read, the full scan may read, or read worse.
type healingNestedVolume struct {
	name string
	bad  []byte
	good []byte
	// failReopen makes every open after the first fail outright, as a volume lost
	// between the fast and the full scan does.
	failReopen bool
	streams    atomic.Int32
}

func (f *healingNestedVolume) cur() []byte {
	if f.streams.Load() >= 2 {
		return f.good
	}
	return f.bad
}
func (f *healingNestedVolume) Name() string            { return f.name }
func (f *healingNestedVolume) Size() int64             { return int64(len(f.good)) }
func (f *healingNestedVolume) EnsureSegmentMap() error { return nil }
func (f *healingNestedVolume) OpenStream() (io.ReadSeekCloser, error) {
	return f.OpenStreamCtx(context.Background())
}
func (f *healingNestedVolume) OpenStreamCtx(context.Context) (io.ReadSeekCloser, error) {
	if f.streams.Add(1) >= 2 && f.failReopen {
		return nil, errors.New("volume lost between scans")
	}
	return &nopReadSeekCloser{Reader: bytes.NewReader(f.cur())}, nil
}
func (f *healingNestedVolume) OpenReaderAt(_ context.Context, off int64) (io.ReadCloser, error) {
	d := f.cur()
	if off > int64(len(d)) {
		off = int64(len(d))
	}
	return io.NopCloser(bytes.NewReader(d[off:])), nil
}
func (f *healingNestedVolume) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(f.cur()).ReadAt(p, off)
}

func nestedPlan(t *testing.T, files ...UnpackableFile) (Blueprint, error) {
	t.Helper()
	_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(context.Background(), files, nil, "", EpisodeTarget{File: "Ep02.mkv"}, StreamSelectionHints{})
	return bp, err
}

// A nested set's listing gap is the same open question as an outer one: nothing
// is cached while the full scan still cannot read it.
func TestNestedUnreadableListingIsNotCached(t *testing.T) {
	t.Run("nested volume unreadable", func(t *testing.T) {
		bp, err := nestedPlan(t, &memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(true)})
		if err == nil || bp != nil {
			t.Fatalf("blueprint %T, err %v", bp, err)
		}
		if !errors.Is(err, ErrArchiveFastProbe) {
			t.Fatalf("outward error changed: %v", err)
		}
	})
	t.Run("and the entry absent from the readable outer volumes", func(t *testing.T) {
		other := rar5Files(rarEntry{"Ep03.mkv", bytes.Repeat([]byte{2}, 4096)})
		bp, err := nestedPlan(t,
			&memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(true)},
			&memoryUnpackableFile{name: "outer.part2.rar", data: other})
		if err == nil || bp != nil {
			t.Fatalf("blueprint %T, err %v", bp, err)
		}
	})
	t.Run("control: readable nested set plays", func(t *testing.T) {
		if bp, err := nestedPlan(t, &memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(false)}); err != nil || bp == nil {
			t.Fatalf("blueprint %T, err %v", bp, err)
		}
	})
}

// A nested listing gap stays open for the rest of the attempt. The full scan is
// not known to have read what the fast scan could not, so each of these ends
// without a cached failure.
func TestNestedListingGapStaysOpenThroughFullScan(t *testing.T) {
	target := EpisodeTarget{File: "Ep02.mkv"}
	plan := func(t *testing.T, tg EpisodeTarget, files ...UnpackableFile) (Blueprint, error) {
		t.Helper()
		_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(context.Background(), files, nil, "", tg, StreamSelectionHints{})
		return bp, err
	}
	mustWithhold := func(t *testing.T, bp Blueprint, err error) {
		t.Helper()
		if err == nil || bp != nil {
			t.Fatalf("blueprint %T, err %v", bp, err)
		}
	}

	t.Run("full scan reads the gap and finds the entry absent", func(t *testing.T) {
		// Accepted cost: one more scan on the next request.
		vol := &healingNestedVolume{name: "outer.part1.rar", bad: nestedSet(true), good: nestedSet(false)}
		bp, err := plan(t, EpisodeTarget{File: "Ep09.mkv"}, vol)
		mustWithhold(t, bp, err)
		if vol.streams.Load() < 2 {
			t.Fatal("the full scan never ran")
		}
	})

	t.Run("full scan selects another nested candidate", func(t *testing.T) {
		larger := rar5Files(rarEntry{"zz.part1.rar", rar5Files(rarEntry{"Ep03.mkv", bytes.Repeat([]byte{3}, 30000)})})
		bp, err := plan(t, target,
			&memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(true)},
			&memoryUnpackableFile{name: "outer.part2.rar", data: larger})
		mustWithhold(t, bp, err)
	})

	t.Run("full scan cannot reopen the set at all", func(t *testing.T) {
		payload := bytes.Repeat([]byte{1}, 4096)
		p1, p2 := rar5Files(rarEntry{"Ep01.mkv", payload}), rar5Files(rarEntry{"Ep02.mkv", payload})
		for i := 8; i < 40; i++ {
			p1[i] ^= 0xff
			p2[i] ^= 0xff
		}
		vol := &healingNestedVolume{name: "outer.part1.rar", bad: nestedSet(true),
			good: rar5Files(rarEntry{"in.part1.rar", p1}, rarEntry{"in.part2.rar", p2})}
		bp, err := plan(t, target, vol)
		mustWithhold(t, bp, err)
	})

	t.Run("full scan cannot reopen the outer volume", func(t *testing.T) {
		vol := &healingNestedVolume{name: "outer.part1.rar", bad: nestedSet(true), good: nestedSet(false), failReopen: true}
		bp, err := plan(t, target, vol)
		mustWithhold(t, bp, err)
		if vol.streams.Load() < 2 {
			t.Fatal("the full scan never tried to reopen the volume")
		}
	})

	t.Run("full scan switches to a candidate that hits the nesting limit", func(t *testing.T) {
		// zz holds only another archive, so reading it needs one more level than
		// the limit allows; the gapped set is never looked at again.
		deeper := rar5Files(rarEntry{"zz.part1.rar", rar5Files(rarEntry{"q.part1.rar", bytes.Repeat([]byte{4}, 30000)})})
		ctx := WithNestDepth(context.Background(), MaxNestDepth-1)
		_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(ctx, []UnpackableFile{
			&memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(true)},
			&memoryUnpackableFile{name: "outer.part2.rar", data: deeper}}, nil, "", target, StreamSelectionHints{})
		mustWithhold(t, bp, err)
	})

	t.Run("direct-file fallback refused after a gap", func(t *testing.T) {
		big := &sizedUnpackableFile{memoryUnpackableFile: &memoryUnpackableFile{name: "abc12345", data: []byte("x")}, size: 80 << 20}
		bp, err := plan(t, target, &memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(true)}, big)
		mustWithhold(t, bp, err)
	})

	t.Run("nesting limit reached after a gap", func(t *testing.T) {
		files := func() []UnpackableFile {
			return []UnpackableFile{&memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(false)}}
		}
		limit := func(open bool) context.Context {
			ctx, rec := withInterruptRecorder(context.Background())
			rec.listing.Store(open)
			return WithNestDepth(ctx, MaxNestDepth)
		}
		_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(limit(true), files(), nil, "", target, StreamSelectionHints{})
		mustWithhold(t, bp, err)
		// Control: the same limit failure with no earlier gap is cached as ever.
		_, _, _, bp, err = GetMediaStreamForEpisodeWithHints(limit(false), files(), nil, "", target, StreamSelectionHints{})
		if _, ok := bp.(*FailedBlueprint); !ok || err == nil {
			t.Fatalf("control: blueprint %T, err %v", bp, err)
		}
	})

	t.Run("control: structural failure without a gap is cached", func(t *testing.T) {
		bp, err := plan(t, EpisodeTarget{File: "Ep09.mkv"}, &memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(false)})
		if _, ok := bp.(*FailedBlueprint); !ok || err == nil {
			t.Fatalf("blueprint %T, err %v", bp, err)
		}
	})
}

// Without a gap a top-level compressed header is an ordinary structural verdict:
// cached, and replayed without reading the archive.
func TestCompressedWithoutGapIsCachedAndReplayed(t *testing.T) {
	var opened atomic.Int64
	vol := &countingUnpackableFile{memoryUnpackableFile: &memoryUnpackableFile{name: "outer.part1.rar", data: compressedRAR5("Ep02.mkv")}, opened: &opened}
	files := []UnpackableFile{vol}
	target := EpisodeTarget{File: "Ep02.mkv"}
	_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(context.Background(), files, nil, "", target, StreamSelectionHints{})
	if _, ok := bp.(*FailedBlueprint); !ok || !errors.Is(err, ErrCompressedArchive) {
		t.Fatalf("blueprint %T, err %v", bp, err)
	}
	before := opened.Load()
	_, _, _, _, err = GetMediaStreamForEpisodeWithHints(context.Background(), files, bp, "", target, StreamSelectionHints{})
	if !errors.Is(err, ErrCompressedArchive) || opened.Load() != before {
		t.Fatalf("replay: err %v, opens %d to %d", err, before, opened.Load())
	}
}

// A compressed header found by the full scan after a gap in an outer first
// volume is no verdict the gap can be set aside for. (The nested-gap form is
// TestReviewCompressedBranchMustNotForgetPriorListing.)
func TestCompressedSiblingDoesNotSettleOuterListingGap(t *testing.T) {
	target := EpisodeTarget{File: "Ep02.mkv"}
	compressed := func() UnpackableFile {
		return &memoryUnpackableFile{name: "c.part2.rar", data: compressedRAR5("Ep02.mkv")}
	}
	t.Run("outer first volume unreadable", func(t *testing.T) {
		ok := rar5Files(rarEntry{"Ep01.mkv", bytes.Repeat([]byte{1}, 4096)})
		broken := append([]byte(nil), rar5Files(rarEntry{"Ep02.mkv", bytes.Repeat([]byte{1}, 4096)})...)
		for i := 8; i < 40; i++ {
			broken[i] ^= 0xff
		}
		files := []UnpackableFile{&memoryUnpackableFile{name: "a.rar", data: ok}, &memoryUnpackableFile{name: "b.part1.rar", data: broken}, compressed()}
		_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(context.Background(), files, nil, "", target, StreamSelectionHints{})
		if bp != nil || !errors.Is(err, ErrCompressedArchive) {
			t.Fatalf("blueprint %T, err %v", bp, err)
		}
	})
}

// A stage whose own outcome settles interruptions still hands up the listing gap a
// nested scan left in it, and only that.
func TestReviewResolvedStagePassesListingOnly(t *testing.T) {
	ctx, root := withInterruptRecorder(context.Background())
	stageCtx, stage := beginStage(ctx)
	_, err := ScanArchive(WithNestDepth(stageCtx, 1),
		[]UnpackableFile{&memoryUnpackableFile{name: "inner.part1.rar", data: nestedSet(true)}}, "", EpisodeTarget{File: "Ep02.mkv"})
	if !errors.Is(err, ErrArchiveListingIncomplete) || !stage.listing.Load() {
		t.Fatalf("stage did not receive nested listing evidence: %v, listing %t", err, stage.listing.Load())
	}
	noteInterrupt(stageCtx, context.DeadlineExceeded)
	stage.end(true)
	if !root.listing.Load() || root.hit.Load() {
		t.Fatalf("parent after settling interruption: listing %t, interruption %t", root.listing.Load(), root.hit.Load())
	}
}

type reviewArchiveBackedInput struct {
	*memoryUnpackableFile
	sawGap atomic.Bool
}

func (f *reviewArchiveBackedInput) OpenStreamCtx(ctx context.Context) (io.ReadSeekCloser, error) {
	_, err := ScanArchive(WithNestDepth(ctx, 1),
		[]UnpackableFile{&memoryUnpackableFile{name: "inner.part1.rar", data: nestedSet(true)}}, "", EpisodeTarget{File: "Ep02.mkv"})
	f.sawGap.Store(errors.Is(err, ErrArchiveListingIncomplete))
	return f.memoryUnpackableFile.OpenStreamCtx(ctx)
}

func TestReviewCompressedStageKeepsListingRecordedByInput(t *testing.T) {
	vol := &reviewArchiveBackedInput{memoryUnpackableFile: &memoryUnpackableFile{name: "outer.rar", data: compressedRAR5("Extra.mkv")}}
	bp, err := nestedPlan(t, vol)
	if !vol.sawGap.Load() || !errors.Is(err, ErrCompressedArchive) {
		t.Fatalf("fixture did not reach nested gap and compression: %t %v", vol.sawGap.Load(), err)
	}
	if bp != nil {
		t.Fatalf("settled compression stage discarded an observed listing gap and cached %T", bp)
	}
}

func TestReviewCompressedBranchMustNotForgetPriorListing(t *testing.T) {
	target := EpisodeTarget{Season: 1, Episode: 2, File: "Ep02.mkv"}
	for _, directFallback := range []bool{false, true} {
		t.Run(fmt.Sprint(directFallback), func(t *testing.T) {
			outer := &memoryUnpackableFile{name: "outer.part1.rar", data: nestedSet(true)}
			compressed := &memoryUnpackableFile{name: "outer.part2.rar", data: compressedRAR5("Extra.mkv")}
			files := []UnpackableFile{outer, compressed}
			want := ErrCompressedArchive
			if directFallback {
				files = append(files, &memoryUnpackableFile{name: "Wrong.S02E02.mkv", data: []byte("untouched")})
				want = ErrEpisodeTargetNotFound
			}
			mapStream := func(cached Blueprint) (string, Blueprint, error) {
				s, name, _, bp, err := GetMediaStreamForEpisodeWithHints(context.Background(), files, cached, "", target, StreamSelectionHints{})
				if s != nil {
					s.Close()
				}
				return name, bp, err
			}
			_, bp, err := mapStream(nil)
			t.Logf("first request: bp=%T err=%v", bp, err)
			if !errors.Is(err, want) || (directFallback && !strings.Contains(err.Error(), "scope=direct_media")) {
				t.Fatalf("fixture returned %v, want %v", err, want)
			}
			outer.data = nestedSet(false)
			name, _, err := mapStream(nil)
			if err != nil || name != "Ep02.mkv" {
				t.Fatalf("fresh preparation after healing: name=%s err=%v", name, err)
			}
			name, _, err = mapStream(bp)
			if bp != nil || err != nil || name != "Ep02.mkv" {
				t.Errorf("compression caused %T to be replayed after healing: name=%s err=%v", bp, name, err)
			}
		})
	}
}
