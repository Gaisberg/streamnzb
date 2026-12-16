package playback

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/release"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// These tests run the real preparation path (Service.Prepare and OpenSource over
// a real session, real loader files and the real archive scan); only the
// provider behind the segment fetcher is scripted.

// scriptedFetcher answers every article with answer, counting the fetches, and
// answers STATs as the stat function says (nil: every article exists).
type scriptedFetcher struct {
	answer func(ctx context.Context) (pool.SegmentData, error)
	stat   func(msgID string) (bool, error)
	calls  atomic.Int64
}

func (f *scriptedFetcher) FetchSegment(ctx context.Context, _ *nzb.Segment, _ []string) (pool.SegmentData, error) {
	f.calls.Add(1)
	return f.answer(ctx)
}

func (f *scriptedFetcher) StatSegment(_ context.Context, msgID string, _ []string) (bool, error) {
	if f.stat == nil {
		return true, nil
	}
	return f.stat(msgID)
}

func (f *scriptedFetcher) StatConcurrency() int { return 2 }

const rarNZB = `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p@x" date="1700000000" subject="&quot;Movie.rar&quot; yEnc (1/3)"><groups><group>alt.test</group></groups><segments>
<segment bytes="4096" number="1">rar-1@x</segment><segment bytes="4096" number="2">rar-2@x</segment><segment bytes="4096" number="3">rar-3@x</segment>
</segments></file></nzb>`

func realSession(t *testing.T, id string, fetcher loader.SegmentFetcher) (*Service, *session.Manager, *session.Session) {
	t.Helper()
	mgr := session.NewManager(nil, time.Minute)
	t.Cleanup(mgr.Shutdown)
	parsed, err := nzb.Parse(strings.NewReader(rarNZB))
	if err != nil {
		t.Fatalf("parsing the test NZB: %v", err)
	}
	sess, err := mgr.CreateSessionWithFetcher(id, parsed, &release.Release{Title: "Movie", DetailsURL: "https://idx.invalid/" + id}, nil, fetcher, nil)
	if err != nil {
		t.Fatalf("creating the session: %v", err)
	}
	return &Service{Sessions: mgr, StartupTimeout: func() time.Duration { return 5 * time.Second }}, mgr, sess
}

// A recoverable retrieval failure during the real fast RAR scan is neither a
// verdict nor a cached plan: the typed cause survives to the caller, no failed
// blueprint is left on the session, and the next preparation scans again.
func TestFastRARPreparationDoesNotCacheARecoverableFailure(t *testing.T) {
	for name, cause := range map[string]error{
		"provider timeout":     fmt.Errorf("read tcp: i/o timeout"),
		"unverified 430":       errors.New("430 No Such Article"),
		"provider unavailable": errors.New("502 service unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			fetcher := &scriptedFetcher{answer: func(context.Context) (pool.SegmentData, error) {
				return pool.SegmentData{}, cause
			}}
			svc, _, sess := realSession(t, "fast-"+strings.ReplaceAll(name, " ", "-"), fetcher)

			_, _, _, err := svc.OpenSource(context.Background(), sess)
			if err == nil {
				t.Fatal("an unreadable archive opened")
			}
			if !errors.Is(err, unpack.ErrSegmentInconclusive) {
				t.Fatalf("the typed inconclusive cause did not survive preparation: %v", err)
			}
			if errors.Is(err, unpack.ErrSegmentMissing) {
				t.Fatalf("an unproven failure was classified as missing: %v", err)
			}
			if bp := sess.Blueprint(); bp != nil {
				t.Fatalf("a recoverable failure was cached on the session as %T", bp)
			}
			first := fetcher.calls.Load()
			if first == 0 {
				t.Fatal("the archive was never read")
			}

			// The next preparation looks again.
			if _, _, _, err := svc.OpenSource(context.Background(), sess); err == nil {
				t.Fatal("an unreadable archive opened")
			}
			if fetcher.calls.Load() <= first {
				t.Fatalf("the second preparation replayed a cached failure (fetches %d then %d)", first, fetcher.calls.Load())
			}
		})
	}
}

// CacheReturnedBlueprint refuses a failed plan that only records a failure to
// look, and still keeps one that is a fact about the release.
func TestCacheReturnedBlueprintRefusesUnsettledFailures(t *testing.T) {
	sess := &session.Session{ID: "cache"}
	CacheReturnedBlueprint(sess, &unpack.FailedBlueprint{Err: fmt.Errorf("scan: %w", unpack.ErrSegmentInconclusive)})
	CacheReturnedBlueprint(sess, &unpack.FailedBlueprint{Err: fmt.Errorf("scan: %w", context.Canceled)})
	if sess.Blueprint() != nil {
		t.Fatal("an unsettled failure was cached")
	}
	CacheReturnedBlueprint(sess, &unpack.FailedBlueprint{Err: errors.New("no suitable media stream")})
	if sess.Blueprint() == nil {
		t.Fatal("a failure that is a fact about the release must still be cached")
	}
}

// A startup that runs out of budget is a timeout, and the cause underneath it is
// still on the chain. Run on the real Prepare over a fetcher that never answers.
func TestStartupTimeoutKeepsItsUnderlyingCause(t *testing.T) {
	var once sync.Once
	entered := make(chan struct{})
	fetcher := &scriptedFetcher{answer: func(ctx context.Context) (pool.SegmentData, error) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return pool.SegmentData{}, ctx.Err()
	}}
	svc, _, sess := realSession(t, "timeout", fetcher)
	svc.StartupTimeout = func() time.Duration { return 100 * time.Millisecond }

	_, err := svc.Prepare(context.Background(), sess)
	select {
	case <-entered:
	default:
		t.Fatal("the gate was never reached")
	}
	if !errors.Is(err, ErrPlaybackStartupTimeout) {
		t.Fatalf("want the startup timeout, got %v", err)
	}
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the typed cause under the timeout was flattened to text: %v", err)
	}
	if sess.Blueprint() != nil {
		t.Fatalf("a startup timeout cached %T", sess.Blueprint())
	}
}

// The wrapper itself, with each typed cause a startup can carry.
func TestStartupTimeoutErrKeepsTypedCauses(t *testing.T) {
	for name, cause := range map[string]error{
		"inconclusive":  fmt.Errorf("x: %w", loader.ErrSegmentInconclusive),
		"missing":       fmt.Errorf("x: %w", loader.ErrSegmentMissing),
		"deadline":      context.DeadlineExceeded,
		"first segment": fmt.Errorf("x: %w", ErrFirstSegmentUnavailable),
	} {
		got := StartupTimeoutErr(time.Second, "probe", cause)
		if !errors.Is(got, ErrPlaybackStartupTimeout) || !errors.Is(got, cause) {
			t.Errorf("%s: timeout and cause must both be matchable: %v", name, got)
		}
	}
	if got := StartupTimeoutErr(time.Second, "open", nil); !errors.Is(got, ErrPlaybackStartupTimeout) {
		t.Errorf("a timeout with no cause: %v", got)
	}
}

// Control: a startup STAT sweep that proves an archive volume missing is still a
// verdict, with its own sentinel, whatever else the startup carried.
func TestConfirmedSTATRejectionStillFailsStartup(t *testing.T) {
	fetcher := &scriptedFetcher{
		answer: func(context.Context) (pool.SegmentData, error) { return pool.SegmentData{}, errors.New("unused") },
		stat:   func(string) (bool, error) { return false, nil }, // 430 everywhere
	}
	svc, _, sess := realSession(t, "stat", fetcher)
	_, _, _, err := svc.OpenSource(context.Background(), sess)
	if !errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("a proven-missing volume must still fail startup with its verdict, got %v", err)
	}
	if errors.Is(err, unpack.ErrSegmentInconclusive) {
		t.Fatalf("the verdict was marked inconclusive: %v", err)
	}
}
