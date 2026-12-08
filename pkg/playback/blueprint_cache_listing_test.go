package playback

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// A pinned entry (library season-pack rows name the video they want) that no
// readable volume holds is no verdict while a volume could not be read: the
// entry may be in it. The failure is withheld, so the same session recovers
// once the volume reads again; an entry that is absent from a fully readable
// set is still a verdict and still cached.
func TestUnreadableVolumeKeepsPinnedListingVerdictOffTheSession(t *testing.T) {
	target := unpack.EpisodeTarget{File: "Ep02.mkv"}
	vol := func(name, media string) *scriptedFile {
		return &scriptedFile{name: name, data: singleVolumeRAR(media, bytes.Repeat([]byte{7}, 4096), 0)}
	}
	lost := func() *scriptedFile { v := vol("pack.part2.rar", "Ep02.mkv"); v.fail = plainFail; return v }

	t.Run("recovers on the same session", func(t *testing.T) {
		sess := &session.Session{ID: "s"}
		a, b := vol("pack.part1.rar", "Ep01.mkv"), lost()
		files := []unpack.UnpackableFile{a, b}

		err := prepareFor(context.Background(), sess, files, noHints, target)
		if !errors.Is(err, unpack.ErrArchiveFastProbe) {
			t.Fatalf("outward error must stay the inconclusive fast-probe one, got %v", err)
		}
		if bp := sess.Blueprint(); bp != nil {
			t.Fatalf("published %T although the unread volume may hold the entry", bp)
		}

		b.fail = nil // the loss was transient
		before := b.reads.Load()
		if err := prepareFor(context.Background(), sess, files, noHints, target); err != nil {
			t.Fatalf("request after the volume healed: %v", err)
		}
		if b.reads.Load() == before {
			t.Fatal("request replayed instead of reading the healed volume")
		}
		ab, ok := sess.Blueprint().(*unpack.ArchiveBlueprint)
		if !ok || ab.MainFileName != "Ep02.mkv" {
			t.Fatalf("session plan after recovery: %T", sess.Blueprint())
		}
	})

	t.Run("each request while it stays unreadable reads the same amount", func(t *testing.T) {
		sess := &session.Session{ID: "s"}
		a, b := vol("pack.part1.rar", "Ep01.mkv"), lost()
		files := []unpack.UnpackableFile{a, b}
		var cost []int32
		for i := 0; i < 3; i++ {
			before := totalReads(a, b)
			if err := prepareFor(context.Background(), sess, files, noHints, target); !errors.Is(err, unpack.ErrArchiveFastProbe) {
				t.Fatalf("request %d: %v", i, err)
			}
			cost = append(cost, totalReads(a, b)-before)
		}
		if cost[0] == 0 || cost[1] != cost[0] || cost[2] != cost[0] {
			t.Fatalf("reads per request %v: want one constant full header scan plus the retry", cost)
		}
		t.Logf("reads per request while the volume stays unreadable: %v", cost)
	})

	t.Run("a late withheld result cannot replace a good plan", func(t *testing.T) {
		sess := &session.Session{ID: "s"}
		good := &unpack.DirectBlueprint{FileName: "Ep02.mkv", Target: target}
		sess.SetBlueprint(good)
		_, _, _, bp, err := unpack.GetMediaStreamForEpisodeWithHints(context.Background(),
			[]unpack.UnpackableFile{vol("pack.part1.rar", "Ep01.mkv"), lost()}, nil, "", target, noHints)
		if err == nil {
			t.Fatal("expected the listing failure")
		}
		CacheReturnedBlueprint(sess, bp)
		if sess.Blueprint() != unpack.Blueprint(good) {
			t.Fatalf("good plan replaced by %T", sess.Blueprint())
		}
	})

	t.Run("control: entry absent from a fully readable set is still cached", func(t *testing.T) {
		a, c := vol("pack.part1.rar", "Ep01.mkv"), vol("pack.part2.rar", "Ep03.mkv")
		cachedAndReplayedFor(t, []unpack.UnpackableFile{a, c}, noHints, target, nil, a, c)
	})

	t.Run("control: entry in a readable volume still plays beside an unreadable one", func(t *testing.T) {
		sess := &session.Session{ID: "s"}
		// Both are first volumes, so the fast scan does look at the failing one.
		a := vol("a.rar", "Ep02.mkv")
		b := vol("b.part1.rar", "Ep03.mkv")
		b.fail = plainFail
		if err := prepareFor(context.Background(), sess, []unpack.UnpackableFile{a, b}, noHints, target); err != nil {
			t.Fatal(err)
		}
		if b.reads.Load() == 0 {
			t.Fatal("the failing volume was never inspected, so this proves nothing")
		}
		if _, ok := sess.Blueprint().(*unpack.ArchiveBlueprint); !ok {
			t.Fatalf("got %T", sess.Blueprint())
		}
	})

	// The fast first-volume scan fails on a volume that the full scan then reads
	// fine, and the entry is absent from the whole set. Withheld all the same: the
	// full scan is not known to have covered what the fast one could not read.
	// Accepted cost: one more scan on the next request.
	t.Run("a gap the full scan happens to read stays withheld", func(t *testing.T) {
		var calls atomic.Int32
		flaky := vol("b.part1.rar", "Ep03.mkv")
		flaky.fail = func(context.Context) error {
			if calls.Add(1) == 1 {
				return errPlain
			}
			return nil
		}
		a := vol("a.rar", "Ep01.mkv")
		uncachedVerdictFor(t, []unpack.UnpackableFile{a, flaky}, noHints, target, nil, a, flaky)
	})
}
