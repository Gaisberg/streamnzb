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

// When is a recovered name, a recovered header or a signature enough to say that
// what an interrupted read lost cannot change the verdict? Only when nothing else
// in the release depends on it, and not on facts the interrupted read supplied
// itself. These tests vary that dependency (another file, another packet, a
// shorter window), not just the names.

// fileDescPacket is a PAR2 FileDesc naming the file whose first 16 KiB, or whole
// content when shorter, is b.
func fileDescPacket(id byte, b []byte, name string) []byte {
	desc := make([]byte, 32)
	desc[0] = id
	sum := md5.Sum(b)
	desc = append(desc, sum[:]...)
	desc = binary.LittleEndian.AppendUint64(desc, uint64(len(b)))
	return par2Packet("PAR 2.0\x00FileDesc", append(desc, name...))
}

// staleVerdict is the interrupted request every F18/F19 case starts with: the
// outward error is the one an uninterrupted failure gives, nothing reusable is
// published, an earlier plan survives, a fresh request reads again, and the input
// recovering produces a plan.
func staleVerdict(t *testing.T, files []unpack.UnpackableFile, target unpack.EpisodeTarget, outward func(error) bool,
	playable func(unpack.Blueprint) bool, restore func(), probed ...*scriptedFile) {
	t.Helper()
	if err := prepareFor(context.Background(), &session.Session{ID: "outward"}, files, bigHints, target); err == nil || !outward(err) {
		t.Fatalf("outward error: %v", err)
	}
	transientFor(t, files, bigHints, target, playable, restore, probed...)
}

func errHas(text string) func(error) bool {
	return func(err error) bool { return err != nil && strings.Contains(err.Error(), text) }
}

func isDirectPlan(bp unpack.Blueprint) bool {
	_, ok := bp.(*unpack.DirectBlueprint)
	return ok
}

// F18: naming read cut short beside other files. A signature, a sole counted
// participant and a lower-priority name each leave the PAR2 answer open.
func TestInterruptedPAR2NamingIsNotSettledByNamesFromElsewhere(t *testing.T) {
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}

	// The 7z first part is named other.txt by yEnc, so the only counted archive
	// participant is its continuation, and the file that carries the signature is
	// not that participant. The PAR2 answer names it feature.7z.001.
	t.Run("another file carries the signature", func(t *testing.T) {
		archive := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{7}, 4096)})
		a := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive[:128]}
		a.header = func(context.Context) ([]byte, error) { return a.data, nil }
		a.yenc = func(context.Context) (string, error) { return "other.txt", nil }
		b := &scriptedFile{name: "feature.7z.002", data: archive[128:]}
		par := &scriptedFile{name: "movie.par2", data: fileDescPacket(1, a.data, "feature.7z.001"), fail: childDeadline}
		staleVerdict(t, []unpack.UnpackableFile{a, b, par}, target, errHas("missing part .001"), isSevenZipPlan,
			func() { par.fail = nil }, a, b, par)
	})

	// The file is the only counted participant, and its yEnc name routes a RAR
	// holding another episode into archive selection. The PAR2 answer gives it an
	// auxiliary name, and the separate direct file for the requested episode plays.
	t.Run("the lower-priority name routes the file into selection", func(t *testing.T) {
		a := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: singleVolumeRAR("Show.S02E02.mkv", bytes.Repeat([]byte{7}, 4096), 0)}
		a.header = func(context.Context) ([]byte, error) { return a.data, nil }
		a.yenc = func(context.Context) (string, error) { return "other.rar", nil }
		par := &scriptedFile{name: "movie.par2", data: fileDescPacket(1, a.data, "archive.txt"), fail: childDeadline}
		direct := &scriptedFile{name: "Show.S01E01.mkv", data: bytes.Repeat([]byte{1}, 4096)}
		staleVerdict(t, []unpack.UnpackableFile{a, par, direct}, target,
			func(err error) bool { return errors.Is(err, unpack.ErrEpisodeTargetNotFound) }, isDirectPlan,
			func() { par.fail = nil }, a, par, direct)
	})

	// Packets read before the deadline named the file other.7z.001. A later FileDesc
	// in the unread remainder names the same header hash feature.7z.001.
	t.Run("an unread FileDesc renames what an early packet named", func(t *testing.T) {
		archive := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{7}, 4096)})
		a := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive[:128]}
		a.header = func(context.Context) ([]byte, error) { return a.data, nil }
		b := &scriptedFile{name: "feature.7z.002", data: archive[128:]}
		main := binary.LittleEndian.AppendUint64(nil, 128)
		main = binary.LittleEndian.AppendUint32(main, 2)
		id1, id2 := make([]byte, 16), make([]byte, 16)
		id1[0], id2[0] = 1, 2
		main = append(append(main, id1...), id2...)
		prefix := append(par2Packet("PAR 2.0\x00Main\x00\x00\x00\x00", main), fileDescPacket(1, a.data, "other.7z.001")...)
		whole := append(bytes.Clone(prefix), fileDescPacket(2, a.data, "feature.7z.001")...)
		par := &scriptedFile{name: "movie.par2", data: whole}
		par.open = func(ctx context.Context) (io.ReadSeekCloser, error) {
			return &partialStream{r: bytes.NewReader(prefix), err: childDeadline(ctx)}, nil
		}
		staleVerdict(t, []unpack.UnpackableFile{a, b, par}, target, errHas("missing part .001"), isSevenZipPlan,
			func() { par.open = nil }, a, b, par)
	})

	// The same file with the PAR2 answer complete is the control that the name
	// matters: it opens the requested episode.
	t.Run("control: a complete PAR2 answer", func(t *testing.T) {
		archive := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{7}, 4096)})
		a := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive[:128]}
		a.header = func(context.Context) ([]byte, error) { return a.data, nil }
		a.yenc = func(context.Context) (string, error) { return "other.txt", nil }
		b := &scriptedFile{name: "feature.7z.002", data: archive[128:]}
		par := &scriptedFile{name: "movie.par2", data: fileDescPacket(1, a.data, "feature.7z.001")}
		sess := &session.Session{ID: "s"}
		if err := prepareFor(context.Background(), sess, []unpack.UnpackableFile{a, b, par}, bigHints, target); err != nil {
			t.Fatal(err)
		}
		if !isSevenZipPlan(sess.Blueprint()) {
			t.Fatalf("expected a 7z plan, got %T", sess.Blueprint())
		}
	})
}

// Under the revised T05 an interrupted name lookup is never settled by what the
// release looks like: not by how many files it has, nor by a signature that names
// the file as an archive's opening volume. Each case below fails with the same
// outward error as an uninterrupted one and is withheld from the cache; the
// uninterrupted control with the same bytes caches and replays without reads.
func TestInterruptedNameLookupIsNotSettledByTheShapeOfTheRelease(t *testing.T) {
	nfo := func() *scriptedFile { return &scriptedFile{name: "release.nfo", size: 64} }
	t.Run("a compressed RAR volume beside another file", func(t *testing.T) {
		vol := compressedObfuscatedRAR(func(context.Context) (string, error) { return "", context.DeadlineExceeded })
		other := nfo()
		uncachedVerdict(t, []unpack.UnpackableFile{vol, other}, bigHints, unpack.ErrCompressedArchive, vol, other)
	})

	archive := storedSevenZip(sevenZipFile{"Show.S02E02.mkv", bytes.Repeat([]byte{7}, 4096)},
		sevenZipFile{"extra.rar", singleVolumeRAR("Show.S02E02.mkv", bytes.Repeat([]byte{8}, 4096), 0)})
	build := func(interrupt bool) *scriptedFile {
		a := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive}
		a.header = func(context.Context) ([]byte, error) { return archive, nil }
		a.yenc = func(ctx context.Context) (string, error) {
			if interrupt {
				return "", childDeadline(ctx)
			}
			return "movie.7z", nil
		}
		return a
	}
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	t.Run("a lone 7z structural failure", func(t *testing.T) {
		a := build(true)
		uncachedVerdictFor(t, []unpack.UnpackableFile{a}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a)
	})
	t.Run("a 7z beside another file", func(t *testing.T) {
		a, other := build(true), nfo()
		uncachedVerdictFor(t, []unpack.UnpackableFile{a, other}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a, other)
	})
	t.Run("control: the lookup answers", func(t *testing.T) {
		a := build(false)
		cachedAndReplayedFor(t, []unpack.UnpackableFile{a}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a)
	})
}

// rangeFile cuts the read that opens at one offset short, as a deadline does.
type rangeFile struct {
	*scriptedFile
	at     int64
	prefix []byte
	armed  atomic.Bool
}

func (f *rangeFile) OpenReaderAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	if off == f.at && f.armed.Load() {
		f.reads.Add(1)
		return &partialStream{r: bytes.NewReader(f.prefix), err: childDeadline(ctx)}, nil
	}
	return f.scriptedFile.OpenReaderAt(ctx, off)
}

// F19: the production nested route. The outer 7z holds an inner file whose
// 64-byte header read is cut short, and a PAR2 index whose FileDesc for those
// 64 bytes names the wrong episode. The complete header matches another FileDesc,
// naming the playable inner 7z. A name recovered from the cut window cannot say
// the window was irrelevant.
func TestPartialHashMatchDoesNotSettleItsOwnHeader(t *testing.T) {
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	first := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{1}, 4096)})
	prefix := first[:64]
	meta := append(fileDescPacket(1, first, "feature.7z"), fileDescPacket(2, prefix, "Show.S02E02.mkv")...)
	outer := storedSevenZip(sevenZipFile{"abc.xyz.start.zip", first}, sevenZipFile{"abc.xyz.parity.zip", meta})

	t.Run("cut header, partial match", func(t *testing.T) {
		a := &rangeFile{scriptedFile: &scriptedFile{name: "outer.7z", data: outer}, at: 32, prefix: prefix}
		a.armed.Store(true)
		staleVerdict(t, []unpack.UnpackableFile{a}, target,
			func(err error) bool { return errors.Is(err, unpack.ErrEpisodeTargetNotFound) }, isSevenZipPlan,
			func() { a.armed.Store(false) }, a.scriptedFile)
	})

	// Without the interruption the full header matches the FileDesc of the inner 7z
	// and the requested episode opens: the wrong name was only the cut window's.
	t.Run("control: complete header", func(t *testing.T) {
		a := &rangeFile{scriptedFile: &scriptedFile{name: "outer.7z", data: outer}, at: 32, prefix: prefix}
		sess := &session.Session{ID: "s"}
		if err := prepareFor(context.Background(), sess, []unpack.UnpackableFile{a}, bigHints, target); err != nil {
			t.Fatal(err)
		}
		if !isSevenZipPlan(sess.Blueprint()) {
			t.Fatalf("expected a 7z plan, got %T", sess.Blueprint())
		}
	})
}

// F19, synthetic: a one-byte header can conceal that a file is the PAR2 source. The
// reported absence of a source is no evidence while a cut header could have hidden
// one. This needs a generic reader that also answers yEnc names, a combination no
// production file is known to have.
func TestInterruptedHeaderCanHideThePAR2SourceItNeverSaw(t *testing.T) {
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	archive := storedSevenZip(sevenZipFile{"Show.S01E01.mkv", bytes.Repeat([]byte{7}, 4096)})
	a := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: archive[:128]}
	a.header = func(context.Context) ([]byte, error) { return a.data, nil }
	a.yenc = func(context.Context) (string, error) { return "other.7z.001", nil }
	b := &scriptedFile{name: "feature.7z.002", data: archive[128:]}
	par := &scriptedFile{name: "bbaa177beafe242ec358d073ca990aaa", data: fileDescPacket(1, a.data, "feature.7z.001")}
	var armed atomic.Bool
	armed.Store(true)
	par.readAt = func(p []byte, off int64) (int, error) {
		if armed.Load() && off == 0 {
			p[0] = par.data[0]
			return 1, context.DeadlineExceeded
		}
		return serveAt(par.data, p, off)
	}
	files := []unpack.UnpackableFile{a, b, namedGeneric{genericFile{par}, "info.txt"}}
	staleVerdict(t, files, target, errHas("missing part .001"), isSevenZipPlan, func() { armed.Store(false) }, a, b, par)
}

// signatureFile cuts reads of the nested file that starts at offset at after take
// bytes. only picks which: the nth read there, or every read when it is zero.
// Nested preparation reads that file three times, in this order: the RAR scan, the
// debug preview of a failed scan, then the numeric 7z signature (the last resort
// once name-based routing has found nothing). Only the third is the consumer
// under test; the scan is a different one, with a requirement of its own.
type signatureFile struct {
	*scriptedFile
	at    int64
	take  int
	only  int32
	seen  atomic.Int32
	fired atomic.Bool
}

func (f *signatureFile) OpenReaderAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	if off == f.at && f.take > 0 {
		if n := f.seen.Add(1); f.only == 0 || n == f.only {
			f.fired.Store(true)
			f.reads.Add(1)
			return &partialStream{r: bytes.NewReader(f.data[off : off+int64(f.take)]), err: childDeadline(ctx)}, nil
		}
	}
	return f.scriptedFile.OpenReaderAt(ctx, off)
}

// F20: numeric 7z identification needs six bytes. When they arrive with a
// deadline the answer is complete, and an independent failure behind it is
// cached as it would be without the deadline. Fewer than six bytes is not.
func TestCompleteNumericSignatureAnswerKeepsIndependentVerdictCached(t *testing.T) {
	t.Run("nested episode mismatch", func(t *testing.T) {
		target := unpack.EpisodeTarget{Season: 1, Episode: 1}
		media := bytes.Repeat([]byte{3}, 64)
		outer := storedSevenZip(sevenZipFile{"data.001", bytes.Repeat([]byte{1}, 4096)},
			sevenZipFile{"abc.xyz.parity.zip", fileDescPacket(1, media, "Show.S02E02.mkv")},
			sevenZipFile{"abc.xyz.episode.zip", media})
		build := func(take int, only int32) *signatureFile {
			return &signatureFile{scriptedFile: &scriptedFile{name: "outer.7z", data: outer}, at: 32, take: take, only: only}
		}
		published := func(t *testing.T, a *signatureFile) unpack.Blueprint {
			t.Helper()
			sess := &session.Session{ID: "s"}
			if err := prepareFor(context.Background(), sess, []unpack.UnpackableFile{a}, bigHints, target); !errors.Is(err, unpack.ErrEpisodeTargetNotFound) {
				t.Fatalf("outward error: %v", err)
			}
			return sess.Blueprint()
		}

		t.Run("six bytes and a deadline on the signature read", func(t *testing.T) {
			a := build(6, 3)
			cachedAndReplayedFor(t, []unpack.UnpackableFile{a}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a.scriptedFile)
			if !a.fired.Load() {
				t.Fatal("the signature read was never cut: the read order changed")
			}
		})
		t.Run("control: no deadline", func(t *testing.T) {
			a := build(0, 0)
			cachedAndReplayedFor(t, []unpack.UnpackableFile{a}, bigHints, target, unpack.ErrEpisodeTargetNotFound, a.scriptedFile)
		})
		t.Run("one byte and a deadline on the signature read", func(t *testing.T) {
			a := build(1, 3)
			if bp := published(t, a); bp != nil || !a.fired.Load() {
				t.Fatalf("published %T from a signature read that stopped at one byte (cut: %v)", bp, a.fired.Load())
			}
		})
		// The RAR scan reads the same bytes first and needs more of them than the
		// signature does. Its own deadline is its own evidence, and stays.
		t.Run("control: the RAR scan of the same bytes is cut as well", func(t *testing.T) {
			if bp := published(t, build(6, 0)); bp != nil {
				t.Fatalf("published %T although the RAR scan's read was interrupted", bp)
			}
		})
	})

	t.Run("independent compressed RAR", func(t *testing.T) {
		build := func(take int) (*scriptedFile, *scriptedFile, []unpack.UnpackableFile) {
			rar := newRAR("packed.rar", 3)
			data := &scriptedFile{name: "data.001", data: bytes.Repeat([]byte{1}, 4096), fail: plainFail}
			if take > 0 {
				data.readAt = func(p []byte, _ int64) (int, error) { return copy(p, data.data[:take]), context.DeadlineExceeded }
			}
			return rar, data, []unpack.UnpackableFile{rar, genericFile{data}}
		}

		t.Run("six bytes and a deadline", func(t *testing.T) {
			rar, data, files := build(6)
			cachedAndReplayed(t, files, bigHints, unpack.ErrCompressedArchive, rar, data)
		})
		t.Run("one byte and a deadline", func(t *testing.T) {
			rar, data, files := build(1)
			uncachedVerdict(t, files, bigHints, unpack.ErrCompressedArchive, rar, data)
		})
		// Evidence from an earlier stage (here a name lookup that was cut short for a
		// file nothing classifies) is not the signature stage's to settle.
		t.Run("six bytes and a deadline beside earlier unresolved evidence", func(t *testing.T) {
			rar, data, files := build(6)
			earlier := &scriptedFile{
				name:   "e9800998ecf8427ed41d8cd98f00b204.bin",
				size:   1024,
				header: func(context.Context) ([]byte, error) { return make([]byte, 64), nil },
				yenc:   func(context.Context) (string, error) { return "", context.DeadlineExceeded },
			}
			uncachedVerdict(t, append(files, earlier), bigHints, unpack.ErrCompressedArchive, rar, data, earlier)
		})
	})
}

// F22, accepted under the revised T05: after an interrupted initial header read the
// failure is withheld even where a sufficient prefix and a separate complete scan
// would have established it, since saying so is the settlement the review rejected.
// The cost is bounded and visible here: the interrupted attempt reads no more than
// an uninterrupted one, publishes nothing, and the next request pays one full
// preparation, after which the verdict caches and replays with no reads.
func TestAcceptedConservativeMissAfterInterruptedHeaderRead(t *testing.T) {
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	wrong := singleVolumeRAR("Show.S02E02.mkv", bytes.Repeat([]byte{7}, 4096), 0)
	zip := sevenZipFile{"notes.zip", []byte{'P', 'K', 5, 6, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}}

	for _, withAux := range []bool{false, true} {
		entries := []sevenZipFile{{"abc.xyz.volume.zip", wrong}}
		if withAux {
			entries = append(entries, zip)
		}
		outer := storedSevenZip(entries...)
		name := map[bool]string{false: "nested RAR", true: "nested RAR with an auxiliary ZIP"}[withAux]
		t.Run(name, func(t *testing.T) {
			// 128 bytes and a deadline on the first read of the nested file, which is
			// the header read of its obfuscated name.
			build := func(take int) *signatureFile {
				return &signatureFile{scriptedFile: &scriptedFile{name: "outer.7z", data: outer}, at: 32, take: take, only: 1}
			}
			reads := func(a *signatureFile, sess *session.Session) (int32, error) {
				before := a.reads.Load()
				err := prepareFor(context.Background(), sess, []unpack.UnpackableFile{a}, bigHints, target)
				return a.reads.Load() - before, err
			}

			clean := build(0)
			cleanSess := &session.Session{ID: "clean"}
			cleanReads, cleanErr := reads(clean, cleanSess)
			if !errors.Is(cleanErr, unpack.ErrEpisodeTargetNotFound) || cleanSess.Blueprint() == nil {
				t.Fatalf("baseline: %v, %T", cleanErr, cleanSess.Blueprint())
			}

			cut := build(128)
			sess := &session.Session{ID: "cut"}
			cutReads, err := reads(cut, sess)
			if !cut.fired.Load() || !errors.Is(err, unpack.ErrEpisodeTargetNotFound) || err.Error() != cleanErr.Error() {
				t.Fatalf("interrupted attempt: fired %v, %v", cut.fired.Load(), err)
			}
			if sess.Blueprint() != nil {
				t.Fatalf("published %T", sess.Blueprint())
			}
			if cutReads > cleanReads {
				t.Fatalf("the interrupted attempt read more than an uninterrupted one: %d > %d", cutReads, cleanReads)
			}

			retryReads, err := reads(cut, sess)
			if !errors.Is(err, unpack.ErrEpisodeTargetNotFound) || retryReads == 0 {
				t.Fatalf("retry: %v after %d reads", err, retryReads)
			}
			if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
				t.Fatalf("an uninterrupted retry must cache, got %T", sess.Blueprint())
			}
			replayReads, _ := reads(cut, sess)
			if replayReads != 0 {
				t.Fatalf("replay read %d times", replayReads)
			}
			t.Logf("interrupted attempt %d reads (uninterrupted %d), one retry %d reads, replay %d", cutReads, cleanReads, retryReads, replayReads)
		})
	}

	// The same cost with a generic reader and an authoritative yEnc name. The miss
	// comes from the interrupted one-byte header itself: it is the same with an
	// auxiliary file beside the volume, which is never read, and without one.
	for _, withNFO := range []bool{false, true} {
		t.Run(map[bool]string{false: "generic reader and yEnc name", true: "generic reader, yEnc name and an unread NFO"}[withNFO], func(t *testing.T) {
			data := singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), 3)
			vol := &scriptedFile{name: "a0aa177beafe242ec358d073ca990abc", data: data}
			var cut atomic.Bool
			vol.readAt = func(p []byte, off int64) (int, error) {
				if !cut.Swap(true) {
					p[0] = data[0]
					return 1, context.DeadlineExceeded
				}
				return serveAt(data, p, off)
			}
			files := []unpack.UnpackableFile{namedGeneric{genericFile{vol}, "Movie.part01.rar"}}
			if withNFO {
				files = append(files, &scriptedFile{name: "release.nfo", size: 64, fail: func(context.Context) error { t.Error("auxiliary file was read"); return io.EOF }})
			}
			sess := &session.Session{ID: "s"}
			if err := prepare(context.Background(), sess, files, bigHints); !errors.Is(err, unpack.ErrCompressedArchive) || sess.Blueprint() != nil {
				t.Fatalf("interrupted: %v, %T", err, sess.Blueprint())
			}
			before := vol.reads.Load()
			if err := prepare(context.Background(), sess, files, bigHints); !errors.Is(err, unpack.ErrCompressedArchive) || vol.reads.Load() == before {
				t.Fatalf("retry: %v", err)
			}
			if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
				t.Fatalf("an uninterrupted retry must cache, got %T", sess.Blueprint())
			}
			before = vol.reads.Load()
			_ = prepare(context.Background(), sess, files, bigHints)
			if vol.reads.Load() != before {
				t.Fatal("replay read the volume")
			}
		})
	}
}
