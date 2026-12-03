package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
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

// F23: ffprobe's own 15 s deadline kills a subprocess that has read its input and
// never answers, while the request, the parent context and the stream are all fine.
// The kill leaves only an exit status. The permissive fallback then judges the
// header, rejects an audio-only one, and the disabled largest-file fallback ends
// the attempt with io.EOF. That EOF says nothing about the release, and must not
// be published. Everything here runs the production route: OpenSource, a real
// session manager, the real loader, and the real deadline (no test hook shortens it).
func TestFFprobePrivateDeadlineIsNotAVerdict(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out ffprobe's real 15 s deadline")
	}
	marks := t.TempDir()
	t.Setenv(fakeFFprobeMarkEnv, marks)
	useFakeFFprobe(t, "hang")
	exe := fakeFFprobePath(t)

	mgr := session.NewManager(nil, time.Hour)
	t.Cleanup(mgr.Shutdown)
	svc := &Service{Sessions: mgr, FFprobePath: func() string { return exe }}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// A has nothing published and will retry. B is a request whose good plan lands
	// while its own probe is still hanging. E's header holds video, so the permissive
	// fallback accepts it after its probe was killed.
	docA, fetchA, bodyA := probeRelease("soun")
	sessA, err := mgr.CreateSessionWithFetcher("a", docA, nil, nil, fetchA, nil)
	if err != nil {
		t.Fatal(err)
	}
	docB, fetchB, _ := probeRelease("soun")
	sessB, err := mgr.CreateSessionWithFetcher("b", docB, nil, nil, fetchB, nil)
	if err != nil {
		t.Fatal(err)
	}
	docE, fetchE, _ := probeRelease("vide")
	fileE := loader.NewFile(context.Background(), &docE.Files[0], loader.NewSegmentSizeEstimator(), fetchE)
	// M's input also fails on its own: the second segment errors out, and the probe, which
	// has taken everything it will get, is killed all the same.
	docM, bodyM := segmentedRelease()
	fetchM := &slowSegmentFetcher{body: bodyM, err: errSegment}
	sessM, err := mgr.CreateSessionWithFetcher("m", docM, nil, nil, fetchM, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessM.File().EnsureSegmentMapCtx(context.Background()); err != nil {
		t.Fatal(err)
	}
	fetchM.slow.Store(true)

	var wg sync.WaitGroup
	var errA, errB, errE, errM error
	var bpE unpack.Blueprint
	started := time.Now()
	for _, run := range []func(){
		func() {
			s, _, _, e := svc.OpenSource(ctx, sessA)
			closeIfOpen(s)
			errA = e
		},
		func() {
			s, _, _, e := svc.OpenSource(ctx, sessB)
			closeIfOpen(s)
			errB = e
		},
		func() {
			s, _, _, bp, e := unpack.GetMediaStreamForEpisodeWithHints(unpack.WithProbeConfig(ctx, exe, true),
				[]unpack.UnpackableFile{fileE}, nil, "", unpack.EpisodeTarget{}, noHints)
			closeIfOpen(s)
			bpE, errE = bp, e
		},
		func() {
			s, _, _, e := svc.OpenSource(ctx, sessM)
			closeIfOpen(s)
			errM = e
		},
	} {
		wg.Add(1)
		go func() { defer wg.Done(); run() }()
	}

	// All four subprocesses have read their input and hang. B's other request
	// finishes now, before B's own attempt does.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if entries, _ := os.ReadDir(marks); len(entries) == 4 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("only %d of 4 subprocesses reached their read", len(entries))
		}
	}
	t.Logf("all four probes had read their input after %v", time.Since(started))
	sessB.SetBlueprint(seededPlan)
	wg.Wait()
	took := time.Since(started)

	// The subprocesses were killed by the probe's own deadline: they sleep for a
	// minute, the parent is live, and the scripted fetchers never fail.
	if ctx.Err() != nil || took < 14*time.Second || took > 40*time.Second {
		t.Fatalf("expected the private 15 s deadline under a live parent: took %v, parent %v", took, ctx.Err())
	}

	// The outward error is the existing fallback refusal, and nothing is published.
	if !errors.Is(errA, io.EOF) || errors.Is(errA, context.DeadlineExceeded) {
		t.Fatalf("outward error changed: %v", errA)
	}
	if bp := sessA.Blueprint(); bp != nil {
		t.Fatalf("the private deadline published %T", bp)
	}

	// Another request's good plan survives the attempt that finished after it.
	if !errors.Is(errB, io.EOF) || sessB.Blueprint() != unpack.Blueprint(seededPlan) {
		t.Fatalf("late attempt: %v, plan is %T", errB, sessB.Blueprint())
	}

	// F25: the stream's own error beside the kill does not make the refusal a verdict.
	if fetchM.delays.Load() == 0 || !errors.Is(errM, io.EOF) || sessM.Blueprint() != nil {
		t.Fatalf("killed beside a stream error: %d failed reads, %v, published %T", fetchM.delays.Load(), errM, sessM.Blueprint())
	}

	// A killed probe followed by a header that shows video is still a success.
	if _, ok := bpE.(*unpack.DirectBlueprint); !ok || errE != nil {
		t.Fatalf("fallback after the kill: %T, %v", bpE, errE)
	}

	// Same session, probe restored: preparation runs again and plays the media.
	useFakeFFprobe(t, "late")
	before := quiet(fetchA.fetches.Load)
	stream, name, size, err := svc.OpenSource(ctx, sessA)
	if err != nil || stream == nil {
		t.Fatalf("retry on the same session: %v", err)
	}
	defer stream.Close()
	if fetchA.fetches.Load() == before {
		t.Fatal("retry replayed instead of reading the release again")
	}
	if _, ok := sessA.Blueprint().(*unpack.DirectBlueprint); !ok || size != int64(len(bodyA)) {
		t.Fatalf("retry published %T for %q (%d bytes)", sessA.Blueprint(), name, size)
	}
	if _, err := stream.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 1<<20)
	off := 0
	for {
		n, readErr := stream.Read(chunk)
		if off+n > len(bodyA) || !bytes.Equal(chunk[:n], bodyA[off:off+n]) {
			t.Fatalf("recovered payload differs at offset %d", off)
		}
		off += n
		if readErr == io.EOF {
			break
		} else if readErr != nil {
			t.Fatal(readErr)
		}
	}
	if off != len(bodyA) {
		t.Fatalf("recovered %d of %d bytes", off, len(bodyA))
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

// slowSegmentFetcher serves a healthy release whose second segment, once slow is set,
// takes wait to arrive or, when err is set, fails with it.
type slowSegmentFetcher struct {
	body   []byte
	wait   time.Duration
	err    error
	slow   atomic.Bool
	delays atomic.Int32
}

func (f *slowSegmentFetcher) FetchSegment(ctx context.Context, s *nzb.Segment, _ []string) (pool.SegmentData, error) {
	if s.Number == 2 && f.slow.Load() {
		f.delays.Add(1)
		if f.err != nil {
			return pool.SegmentData{}, f.err
		}
		select {
		case <-ctx.Done():
			return pool.SegmentData{}, ctx.Err()
		case <-time.After(f.wait):
		}
	}
	return pool.SegmentData{Body: f.body, Size: slowChunk, YencFileSize: bigSize, FileName: "payload.bin"}, nil
}

// segmentedRelease is an obfuscated 80 MB file in 2 MB segments whose header, and so the
// permissive fallback's verdict, says audio only.
func segmentedRelease() (*nzb.NZB, []byte) {
	body := make([]byte, slowChunk)
	copy(body[128:], "ftyp")
	copy(body[256:], "soun")
	copy(body[unpack.ProbeSize:], "late video track")
	doc := &nzb.NZB{Files: []nzb.File{{Subject: "a0aa177beafe242ec358d073ca990abc.bin", Groups: []string{"alt.test"}}}}
	for n := 1; n <= bigSize/slowChunk; n++ {
		doc.Files[0].Segments = append(doc.Files[0].Segments, nzb.Segment{Number: n, ID: fmt.Sprint(n), Bytes: slowChunk})
	}
	return doc, body
}

// F24: the probe ends on its own with exit status 17 within a moment, but the loader
// is slow to deliver the next segment, and the command does not return until the
// copy of its input has. When that outlasts ffprobe's 15 s deadline the context is
// done by the time the command returns, yet nothing was interrupted: the audio-only
// fallback refusal is the same failure as in the fast case, and caches the same way.
func TestFFprobeOrdinaryExitAfterSlowHealthyReadStaysCacheable(t *testing.T) {
	doc, body := segmentedRelease()

	for _, tc := range []struct {
		name string
		wait time.Duration
		long bool
	}{
		{"a slow read that ends inside the deadline", 350 * time.Millisecond, false},
		{"a slow read that outlasts the deadline", 16 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.long && testing.Short() {
				t.Skip("waits out ffprobe's real 15 s deadline")
			}
			marks := t.TempDir()
			t.Setenv(fakeFFprobeMarkEnv, marks)
			useFakeFFprobe(t, "exit")
			exe := fakeFFprobePath(t)
			mgr := session.NewManager(nil, time.Hour)
			t.Cleanup(mgr.Shutdown)
			svc := &Service{Sessions: mgr, FFprobePath: func() string { return exe }}
			f := &slowSegmentFetcher{body: body, wait: tc.wait}
			sess, err := mgr.CreateSessionWithFetcher("s", doc, nil, nil, f, nil)
			if err != nil {
				t.Fatal(err)
			}
			// The segment map is built before the delay is switched on.
			if err := sess.File().EnsureSegmentMapCtx(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.slow.Store(true)

			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			started := time.Now()
			stream, _, _, err := svc.OpenSource(ctx, sess)
			closeIfOpen(stream)
			took := time.Since(started)

			// The case is what it claims: the probe exited on its own, long before the 15 s
			// deadline (a loaded machine may take seconds just to start it), the healthy
			// read made the command wait, and the parent never ended.
			entries, _ := os.ReadDir(marks)
			if len(entries) != 1 {
				t.Fatalf("the probe did not reach its exit: %d markers", len(entries))
			}
			info, _ := entries[0].Info()
			if ctx.Err() != nil || f.delays.Load() == 0 || took+100*time.Millisecond < tc.wait || info.ModTime().Sub(started) > 10*time.Second {
				t.Fatalf("invalid case: parent %v, delayed reads %d, took %v, exited after %v", ctx.Err(), f.delays.Load(), took, info.ModTime().Sub(started))
			}

			// The outward error is the fallback refusal, and it is the same verdict
			// the fast case caches: it is cached, and replays without another read.
			if !errors.Is(err, io.EOF) {
				t.Fatalf("outward error: %v", err)
			}
			if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
				t.Fatalf("an ordinary probe failure must cache, got %T (took %v)", sess.Blueprint(), took)
			}
		})
	}
}

// F25's counterpart: a probe that fails on its own while the input also errors is an
// ordinary failure, and still caches and replays.
func TestFFprobeOrdinaryFailureBesideAStreamErrorStaysCacheable(t *testing.T) {
	useFakeFFprobe(t, "fail")
	doc, body := segmentedRelease()
	f := &slowSegmentFetcher{body: body, err: errSegment}
	mgr := session.NewManager(nil, time.Hour)
	t.Cleanup(mgr.Shutdown)
	exe := fakeFFprobePath(t)
	svc := &Service{Sessions: mgr, FFprobePath: func() string { return exe }}
	sess, err := mgr.CreateSessionWithFetcher("s", doc, nil, nil, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.File().EnsureSegmentMapCtx(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.slow.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	stream, _, _, first := svc.OpenSource(ctx, sess)
	closeIfOpen(stream)
	if f.delays.Load() == 0 || !errors.Is(first, io.EOF) {
		t.Fatalf("the input did not fail as scripted: %d failed reads, %v", f.delays.Load(), first)
	}
	if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
		t.Fatalf("an ordinary failure must cache, got %T", sess.Blueprint())
	}
	before := quiet(f.delays.Load)
	stream, _, _, replay := svc.OpenSource(ctx, sess)
	closeIfOpen(stream)
	if replay != first || f.delays.Load() != before {
		t.Fatalf("replay: %v, failed reads %d to %d", replay, before, f.delays.Load())
	}
}
