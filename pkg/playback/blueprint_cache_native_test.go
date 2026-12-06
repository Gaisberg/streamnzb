package playback

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// The production NZB selection and loader.File with a scripted segment fetcher.
// The article carries the complete bytes; whether it also carries the poster's
// file name is what the tests vary.

type nativeFetcher struct {
	data    []byte
	name    string
	named   atomic.Bool  // articles carry the name from now on
	cutOn   int32        // the fetch with this ordinal hits a child deadline (0: none)
	fetches atomic.Int32 // every attempt, successful or not
}

func (f *nativeFetcher) FetchSegment(ctx context.Context, _ *nzb.Segment, _ []string) (pool.SegmentData, error) {
	n := f.fetches.Add(1)
	name := ""
	if f.named.Load() {
		name = f.name
	} else if n == f.cutOn {
		return pool.SegmentData{}, childDeadline(ctx)
	}
	return pool.SegmentData{Body: f.data, Size: int64(len(f.data)), YencFileSize: int64(len(f.data)), FileName: name}, nil
}

// nativeFile is an obfuscated single-file release read through the production
// loader. name is what the articles say once they say anything; cutOn is the fetch
// that fails. The first fetch is the header, the second the yEnc name lookup.
func nativeFile(data []byte, name string, cutOn int32) (*loader.File, *nativeFetcher) {
	f := &nativeFetcher{data: data, name: name, cutOn: cutOn}
	doc := &nzb.NZB{Files: []nzb.File{{
		Subject:  "a0aa177beafe242ec358d073ca990abc.rar",
		Groups:   []string{"alt.test"},
		Segments: []nzb.Segment{{Number: 1, ID: "segment", Bytes: int64(len(data))}},
	}}}
	inputs := doc.GetSessionContentFilesForEpisode(unpack.EpisodeTarget{Season: 1, Episode: 1})
	return loader.NewFile(context.Background(), inputs[0].File, loader.NewSegmentSizeEstimator(), f), f
}

// A RAR holding the requested episode, wrapped as the first entry of a 7z whose
// other entries only hold another episode. Routed as a 7z (what a signature name
// gives) it finds only the wrong episode; routed as a RAR (what the .rar name
// gives) the RAR signature search finds the requested one.
func nativeArchive() (archive, wanted []byte) {
	other := bytes.Repeat([]byte{7}, 4096)
	wanted = bytes.Repeat([]byte{8}, 4096)
	return storedSevenZip(
		sevenZipFile{"opaque.bin", singleVolumeRAR("Show.S01E01.mkv", wanted, 0)},
		sevenZipFile{"Show.S02E02.mkv", other},
		sevenZipFile{"extra.rar", singleVolumeRAR("Show.S02E02.mkv", other, 0)}), wanted
}

// F21: the yEnc lookup of a lone file hits a child deadline while the parent stays
// live. The signature then names the file a 7z, and that route cannot open the
// requested episode, which the authoritative .rar name does. The mismatch is the
// outward error, as it always was, but it is no verdict on the release.
func TestInterruptedNativeNameLookupDoesNotPublishTheSignatureRoute(t *testing.T) {
	archive, wanted := nativeArchive()
	target := unpack.EpisodeTarget{Season: 1, Episode: 1}
	ctx := context.Background()

	t.Run("interrupted", func(t *testing.T) {
		v, f := nativeFile(archive, "feature.rar", 2)
		files := []unpack.UnpackableFile{v}

		// The immediate outward error is the unchanged mismatch, and nothing
		// reusable comes back.
		stream, _, _, interrupted, err := unpack.GetMediaStreamForEpisodeWithHints(ctx, files, nil, "", target, bigHints)
		if stream != nil {
			stream.Close()
		}
		if !errors.Is(err, unpack.ErrEpisodeTargetNotFound) || interrupted != nil || f.fetches.Load() < 2 {
			t.Fatalf("outward %v, blueprint %T, fetches %d", err, interrupted, f.fetches.Load())
		}

		// An earlier successful plan survives the interrupted request.
		kept := &session.Session{ID: "plan"}
		kept.SetBlueprint(seededPlan)
		CacheReturnedBlueprint(kept, interrupted)
		if kept.Blueprint() != unpack.Blueprint(seededPlan) {
			t.Fatalf("earlier plan replaced by %T", kept.Blueprint())
		}

		// A fresh request on the same session fetches again, and with the name back
		// opens the requested episode with its exact bytes.
		sess := &session.Session{ID: "same-slot"}
		CacheReturnedBlueprint(sess, interrupted)
		f.named.Store(true)
		before := f.fetches.Load()
		stream, name, _, good, err := unpack.GetMediaStreamForEpisodeWithHints(ctx, files, sess.Blueprint(), "", target, bigHints)
		if err != nil || stream == nil {
			t.Fatalf("restored request: %T %v", good, err)
		}
		defer stream.Close()
		if f.fetches.Load() == before {
			t.Fatal("restored request replayed instead of fetching again")
		}
		got, readErr := io.ReadAll(stream)
		if readErr != nil || !bytes.Equal(got, wanted) || name != "Show.S01E01.mkv" {
			t.Fatalf("payload %q: %d bytes, err %v", name, len(got), readErr)
		}

		// The interrupted request finishing late cannot replace the good plan.
		CacheReturnedBlueprint(sess, good)
		CacheReturnedBlueprint(sess, interrupted)
		if sess.Blueprint() != good {
			t.Fatalf("late interrupted result replaced the plan with %T", sess.Blueprint())
		}
	})

	// Without an interruption the same failure is an ordinary structural one: it
	// is published and replayed with no further fetch.
	t.Run("control: no interruption", func(t *testing.T) {
		v, f := nativeFile(archive, "feature.rar", 0)
		files := []unpack.UnpackableFile{v}
		sess := &session.Session{ID: "s"}
		err := prepareFor(ctx, sess, files, bigHints, target)
		if !errors.Is(err, unpack.ErrEpisodeTargetNotFound) {
			t.Fatalf("outward error: %v", err)
		}
		if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
			t.Fatalf("expected the failure to be cached, got %T", sess.Blueprint())
		}
		before := f.fetches.Load()
		if err := prepareFor(ctx, sess, files, bigHints, target); !errors.Is(err, unpack.ErrEpisodeTargetNotFound) || f.fetches.Load() != before {
			t.Fatalf("replay: %v, fetches %d to %d", err, before, f.fetches.Load())
		}
	})
}

// The premise of F21: the same bytes under a different name are a different
// release to prepare. A name the interrupted lookup could not read is information
// the attempt does not have.
func TestAuthoritativeNameChangesTheOutcomeForTheSameBytes(t *testing.T) {
	t.Run("a first RAR volume or a continuation", func(t *testing.T) {
		data := singleVolumeRAR("Movie.mkv", bytes.Repeat([]byte{7}, 4096), 3)
		unnamed, _ := nativeFile(data, "feature.part02.rar", 0)
		named, nf := nativeFile(data, "feature.part02.rar", 0)
		nf.named.Store(true)
		if err := prepare(context.Background(), &session.Session{ID: "a"}, []unpack.UnpackableFile{unnamed}, bigHints); !errors.Is(err, unpack.ErrCompressedArchive) {
			t.Fatalf("synthetic first volume: %v", err)
		}
		err := prepare(context.Background(), &session.Session{ID: "b"}, []unpack.UnpackableFile{named}, bigHints)
		if !errors.Is(err, unpack.ErrArchiveFastProbe) || !strings.Contains(err.Error(), "first RAR volume") {
			t.Fatalf("authoritative continuation: %v", err)
		}
	})

	t.Run("a first 7z part or a continuation", func(t *testing.T) {
		other := bytes.Repeat([]byte{7}, 4096)
		data := storedSevenZip(sevenZipFile{"Show.S02E02.mkv", other}, sevenZipFile{"extra.rar", singleVolumeRAR("Show.S02E02.mkv", other, 0)})
		target := unpack.EpisodeTarget{Season: 1, Episode: 1}
		unnamed, _ := nativeFile(data, "feature.7z.002", 0)
		named, nf := nativeFile(data, "feature.7z.002", 0)
		nf.named.Store(true)
		if err := prepareFor(context.Background(), &session.Session{ID: "a"}, []unpack.UnpackableFile{unnamed}, bigHints, target); !errors.Is(err, unpack.ErrEpisodeTargetNotFound) {
			t.Fatalf("synthetic first part: %v", err)
		}
		err := prepareFor(context.Background(), &session.Session{ID: "b"}, []unpack.UnpackableFile{named}, bigHints, target)
		if err == nil || !strings.Contains(err.Error(), "missing part .001") {
			t.Fatalf("authoritative continuation: %v", err)
		}
	})
}

// F23. One obfuscated 80 MB file read through the production loader. Its header says
// what the permissive fallback judges by (track), and ffprobe's marker sits where
// only a probe that reads on far enough sees it.
func probeRelease(track string) (*nzb.NZB, *nativeFetcher, []byte) {
	body := make([]byte, bigSize)
	copy(body[128:], "ftyp")
	copy(body[256:], track)
	copy(body[unpack.ProbeSize:], "late video track")
	f := &nativeFetcher{data: body, name: "payload.bin"}
	f.named.Store(true)
	doc := &nzb.NZB{Files: []nzb.File{{
		Subject:  "a0aa177beafe242ec358d073ca990abc.bin",
		Groups:   []string{"alt.test"},
		Segments: []nzb.Segment{{Number: 1, ID: "segment", Bytes: int64(len(body))}},
	}}}
	return doc, f, body
}

// quiet waits until a fetcher's counter has stopped moving: an attempt leaves reads
// draining behind it, and a replay is judged against what follows.
func quiet(load func() int32) int32 {
	last, still := load(), 0
	for deadline := time.Now().Add(5 * time.Second); still < 5 && time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
		if n := load(); n != last {
			last, still = n, 0
		} else {
			still++
		}
	}
	return last
}

func closeIfOpen(s io.Closer) {
	if s != nil {
		_ = s.Close()
	}
}

// privateDeadlineEnv opts in to the one test that waits out ffprobe's real 15 s deadline,
// like STREAMNZB_RAR_CORPUS: normal builds and CI leave it unset and skip.
const privateDeadlineEnv = "STREAMNZB_TEST_FFPROBE_DEADLINE"

// F23 end to end: the probe's private deadline ends a hung ffprobe while the request's
// own context is live. That is an interruption, not a verdict: the refusal the caller
// sees is the ordinary one, nothing is published, and the same session prepares again.
// Run it with STREAMNZB_TEST_FFPROBE_DEADLINE=1; the interruption's parts are covered
// without the wait in pkg/media/ffprobe and pkg/media/unpack.
func TestFFprobePrivateDeadlineIsNotAVerdict(t *testing.T) {
	if os.Getenv(privateDeadlineEnv) == "" {
		t.Skipf("waits out ffprobe's real 15 s deadline; set %s=1 to run", privateDeadlineEnv)
	}
	useFakeFFprobe(t, "hang")
	exe := fakeFFprobePath(t)
	mgr := session.NewManager(nil, time.Hour)
	t.Cleanup(mgr.Shutdown)
	svc := &Service{Sessions: mgr, FFprobePath: func() string { return exe }}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	doc, fetch, body := probeRelease("soun")
	sess, err := mgr.CreateSessionWithFetcher("a", doc, nil, nil, fetch, nil)
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	stream, _, _, err := svc.OpenSource(ctx, sess)
	closeIfOpen(stream)
	took := time.Since(started)

	// Only the probe's deadline can have ended it: the fake sleeps for a minute and the
	// request's context is live.
	if ctx.Err() != nil || took < 14*time.Second || took > 40*time.Second {
		t.Fatalf("expected the private 15 s deadline under a live parent: took %v, parent %v", took, ctx.Err())
	}
	if !errors.Is(err, io.EOF) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("outward error changed: %v", err)
	}
	if bp := sess.Blueprint(); bp != nil {
		t.Fatalf("the private deadline published %T", bp)
	}

	// Same session, probe restored: the release is read again and plays.
	useFakeFFprobe(t, "late")
	before := quiet(fetch.fetches.Load)
	stream, _, size, err := svc.OpenSource(ctx, sess)
	if err != nil || stream == nil {
		t.Fatalf("retry on the same session: %v", err)
	}
	defer stream.Close()
	if fetch.fetches.Load() == before {
		t.Fatal("retry replayed instead of reading the release again")
	}
	if _, ok := sess.Blueprint().(*unpack.DirectBlueprint); !ok || size != int64(len(body)) {
		t.Fatalf("retry published %T (%d bytes)", sess.Blueprint(), size)
	}
}

// The cases F23 must leave alone: an ordinary subprocess failure is a structural
// verdict that caches and replays without another read, as before, and a probe
// that answers publishes its plan.
func TestFFprobeOrdinaryOutcomesKeepTheirBaselinePublication(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, tc := range []struct{ name, mode string }{
		{"a subprocess that fails", "fail"},
		{"a probe that answers", "late"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFFprobe(t, tc.mode)
			mgr := session.NewManager(nil, time.Hour)
			t.Cleanup(mgr.Shutdown)
			exe := fakeFFprobePath(t)
			svc := &Service{Sessions: mgr, FFprobePath: func() string { return exe }}
			doc, fetch, _ := probeRelease("soun")
			sess, err := mgr.CreateSessionWithFetcher("s", doc, nil, nil, fetch, nil)
			if err != nil {
				t.Fatal(err)
			}
			stream, _, _, first := svc.OpenSource(ctx, sess)
			closeIfOpen(stream)
			if tc.mode == "late" {
				if first != nil {
					t.Fatal(first)
				}
				if _, ok := sess.Blueprint().(*unpack.DirectBlueprint); !ok {
					t.Fatalf("published %T", sess.Blueprint())
				}
				return
			}
			if !errors.Is(first, io.EOF) {
				t.Fatalf("outward error: %v", first)
			}
			if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
				t.Fatalf("an ordinary failure must cache, got %T", sess.Blueprint())
			}
			before := quiet(fetch.fetches.Load)
			stream, _, _, replay := svc.OpenSource(ctx, sess)
			closeIfOpen(stream)
			if replay != first || fetch.fetches.Load() != before {
				t.Fatalf("replay: %v, fetches %d to %d", replay, before, fetch.fetches.Load())
			}
		})
	}
}
