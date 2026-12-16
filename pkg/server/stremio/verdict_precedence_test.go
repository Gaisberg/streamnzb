package stremio

import (
	"context"
	"fmt"
	"net/http"
	"net/textproto"
	"testing"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/usenet/pool"
)

// A temporary operation outranks evidence that merely shares its error chain.
// These run through the real play route and the real report path, over a session
// an AvailNZB report can really be sent for, with a control that proves a report
// does go out for genuine corruption, so a zero count means something.

// Deadline beside corruption or beside the pool's missing marker, before the
// response is committed: a retryable 503, and the copy is exactly as it was.
func TestTemporaryOperationOutranksEvidenceInTheSameChain(t *testing.T) {
	for name, cause := range map[string]error{
		"deadline and corruption":           fmt.Errorf("fetch segment <seg-1>: %w: %w", context.DeadlineExceeded, decode.ErrCorrupt),
		"deadline and missing marker":       fmt.Errorf("fetch segment <seg-1>: %w: %w", context.DeadlineExceeded, pool.ErrArticleMissingEverywhere),
		"inconclusive and corruption":       fmt.Errorf("fetch: %w: %w", unpack.ErrSegmentInconclusive, decode.ErrCorrupt),
		"rapidyenc id behind a bare 430":    fmt.Errorf("fetch segment <rapidyenc@x>: %w", &textproto.Error{Code: 430, Msg: "No Such Article"}),
		"canceled id behind a provider 502": fmt.Errorf("fetch segment <canceled-1@x>: %w", &textproto.Error{Code: 502, Msg: "unavailable"}),
	} {
		t.Run(name, func(t *testing.T) {
			c, articles, f, mgr, urls, counts := historyCopy(t, map[int]error{1: cause})
			rng := articleRange(1)

			if rec := c.get(t, rng); rec.Code != http.StatusServiceUnavailable || rec.Header.Get("Retry-After") != "1" {
				t.Fatalf("status %d Retry-After %q, want a retryable 503", rec.Code, rec.Header.Get("Retry-After"))
			}
			requireCopyUntouched(t, f, c.sess, counts)
			requireNoDurableVerdict(t, mgr, urls)

			articles.set(1, nil)
			if rec := c.get(t, rng); rec.Code != http.StatusPartialContent || len(rec.Body) != 1024 || rec.Body[0] != 2 {
				t.Fatalf("after recovery: status %d, %d bytes", rec.Code, len(rec.Body))
			}
		})
	}
}

// The report path itself, with the caller's own gate bypassed (the preload sweep
// passes none): no chain that carries a temporary operation reaches AvailNZB, a
// durable verdict or the caches, and the control proves a report would have gone.
func TestReportPathHonoursTemporaryOperationsEvenWithTheGateBypassed(t *testing.T) {
	for name, requireGate := range map[string]bool{"gate on": true, "gate bypassed": false} {
		t.Run(name, func(t *testing.T) {
			f, mgr, urls := slotFixture(t, 1)
			counts := withAvailNZB(t, f)
			sess := reportable(f.resolve(t, "NZBGeek"))

			for label, err := range map[string]error{
				"deadline and corruption":     fmt.Errorf("read: %w: %w", context.DeadlineExceeded, decode.ErrCorrupt),
				"deadline and missing marker": fmt.Errorf("read: %w: %w", context.DeadlineExceeded, unpack.ErrSegmentMissing),
				"canceled and corruption":     fmt.Errorf("read: %w: %w", context.Canceled, decode.ErrCorrupt),
				"inconclusive and missing":    fmt.Errorf("read: %w: %w", unpack.ErrSegmentInconclusive, unpack.ErrSegmentMissing),
			} {
				f.server.reportBadReleaseOutcome(sess, err, requireGate, false)
				if good, bad := counts.get(); good != 0 || bad != 0 {
					t.Fatalf("%s: AvailNZB received good=%d bad=%d", label, good, bad)
				}
				if conclusiveBadRelease(err) || f.server.preloadConfirmsBadRelease(err) || isFatalStreamErr(err) {
					t.Fatalf("%s: classified as a verdict", label)
				}
			}
			requireNoDurableVerdict(t, mgr, urls)
			// Nor may the shared path touch the slot or the candidate caches.
			if f.manager.GetSlotFailedDuringPlayback(f.slot) {
				t.Fatal("a temporary error marked the slot failed")
			}
			if _, ok := f.server.playlistCache.Load(f.key.CacheKey()); !ok {
				t.Fatal("a temporary error filtered the candidate list")
			}
			if _, ok := f.server.rawSearchCache.Load(f.key.CacheKey()); !ok {
				t.Fatal("a temporary error filtered the raw search cache")
			}

			// A bare typed 430 whose message id names the decoder is neither corruption
			// nor absence evidence: no decision that rests on evidence takes it.
			bare := fmt.Errorf("fetch <rapidyenc@x>: %w", &textproto.Error{Code: 430, Msg: "No Such Article"})
			if isDataCorruptErr(bare) || isFatalStreamErr(bare) || isSegmentUnavailableErr(bare) ||
				f.server.preloadConfirmsBadRelease(bare) || f.server.shouldReportBadReleaseToAvailNZB(bare) {
				t.Fatal("provider text naming the decoder was taken for evidence")
			}

			// Control: typed corruption with nothing temporary in the chain is reported.
			f.server.reportBadReleaseOutcome(sess, fmt.Errorf("read: %w", decode.ErrCorrupt), requireGate, false)
			requireAvail(t, counts, 0, 1)
			if !badReleaseRecorded(t, mgr, urls[0]) {
				t.Fatal("control: genuine corruption must record its durable verdict")
			}
			if !f.manager.GetSlotFailedDuringPlayback(f.slot) {
				t.Fatal("control: genuine corruption must fail the slot, so the assertions above can see a mutation")
			}
		})
	}
}

// Genuine typed corruption with nothing temporary in the chain keeps the
// existing conclusive policy through the real route: reported and durable.
func TestGenuineCorruptionStaysConclusiveThroughTheRoute(t *testing.T) {
	c, _, _, mgr, urls, counts := historyCopy(t, map[int]error{1: fmt.Errorf("fetch segment <seg-1>: %w", decode.ErrCorrupt)})
	if got := c.get(t, articleRange(1)); got.Code == http.StatusServiceUnavailable {
		t.Fatal("genuine corruption was answered as a retryable outage")
	}
	if !badReleaseRecorded(t, mgr, urls[0]) {
		t.Fatal("genuine corruption must record its durable verdict")
	}
	requireAvail(t, counts, 0, 1)
}

// A cancellation that carries decoder corruption in its chain issues no verdict.
func TestCancellationBesideCorruptionIssuesNoVerdict(t *testing.T) {
	c, _, f, mgr, urls, counts := historyCopy(t, map[int]error{1: fmt.Errorf("read: %w: %w", context.Canceled, decode.ErrCorrupt)})
	c.get(t, articleRange(1))
	requireCopyUntouched(t, f, c.sess, counts)
	requireNoDurableVerdict(t, mgr, urls)
}
