package stremio

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/usenet/pool"
)

// A release that cannot play because of its own shape (an NZB that lacks articles,
// a spent hole budget, a PAR2 set that cannot rebuild it) fails locally and fails
// over, but no provider said anything about it, so nothing may be reported to a
// shared database as if one had. Enforced where the report is made, so a caller
// that skips an earlier gate cannot skip the evidence requirement either.

// statCounter answers STATs as present and counts them, so a test can show that no
// provider was asked.
type statCounter struct{ stats atomic.Int64 }

func (s *statCounter) FetchSegment(context.Context, *nzb.Segment, []string) (pool.SegmentData, error) {
	return pool.SegmentData{}, errors.New("not used")
}
func (s *statCounter) StatSegment(context.Context, string, []string) (bool, error) {
	s.stats.Add(1)
	return true, nil
}
func (s *statCounter) StatConcurrency() int { return 2 }

// blankIDVolume is an archive volume of ten articles of which count, from the
// second on, carry no message id.
func blankIDVolume(fetcher loader.SegmentFetcher, blank int) *loader.File {
	segs := make([]nzb.Segment, 10)
	for i := range segs {
		segs[i] = nzb.Segment{Number: i + 1, Bytes: 1024, ID: fmt.Sprintf("seg-%d@x", i+1)}
		if i >= 1 && i < 1+blank {
			segs[i].ID = ""
		}
	}
	return loader.NewFile(context.Background(), &nzb.File{Subject: `"Movie.rar" yEnc (1/10)`, Groups: []string{"alt.test"}, Segments: segs}, nil, fetcher)
}

// Five consecutive blank message ids: the startup check refuses the release with
// its own cause, having asked no provider anything, and that cause is not the STAT
// sentinel.
func TestBlankMessageIDsFailStartupWithAStructuralCauseAndNoSTAT(t *testing.T) {
	fetcher := &statCounter{}
	_, err := playback.VerifyRequiredArchivesExist(context.Background(), []*loader.File{blankIDVolume(fetcher, 5)})
	if !errors.Is(err, ErrNZBStructurallyIncomplete) {
		t.Fatalf("want the structural cause, got %v", err)
	}
	if errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("a structural gap was aliased to the STAT verdict: %v", err)
	}
	if n := fetcher.stats.Load(); n != 0 {
		t.Fatalf("%d STAT requests were made for a release the NZB itself cannot deliver", n)
	}
	if !isStructuralFailure(err) || isTemporaryFailure(err) || !conclusiveBadRelease(err) || !isSegmentUnavailableErr(err) {
		t.Fatalf("locally the release must fail conclusively: structural=%v temporary=%v conclusive=%v", isStructuralFailure(err), isTemporaryFailure(err), conclusiveBadRelease(err))
	}
}

// Every structural cause, with both the ordinary gate and the bypassed one: no
// report leaves, the description names no provider, and the local failure is as
// final as ever.
func TestStructuralFailuresAreNeverReportedAsProviderAbsence(t *testing.T) {
	blank := func() error {
		_, err := playback.VerifyRequiredArchivesExist(context.Background(), []*loader.File{blankIDVolume(&statCounter{}, 5)})
		return err
	}()
	for name, err := range map[string]error{
		"five blank message ids":   blank,
		"NZB numbering gap budget": errors.Join(unpack.ErrTooManyZeroFills, unpack.ErrSegmentNotInNZB),
		"hole budget exhausted":    fmt.Errorf("too many failed segments: %w", errors.Join(unpack.ErrTooManyZeroFills, unpack.ErrSegmentMissing)),
		"article not in the NZB":   fmt.Errorf("segment unavailable: %w", unpack.ErrSegmentNotInNZB),
	} {
		for gate, requireGate := range map[string]bool{"gate on": true, "gate bypassed": false} {
			t.Run(name+"/"+gate, func(t *testing.T) {
				f, _, _ := slotFixture(t, 1)
				counts := withAvailNZB(t, f)
				sess := reportable(f.resolve(t, "NZBGeek"))

				f.server.reportBadReleaseOutcome(sess, err, requireGate, false)
				if good, bad := counts.get(); good != 0 || bad != 0 {
					t.Fatalf("AvailNZB received good=%d bad=%d for a structural failure", good, bad)
				}
				if isReportableEvidence(err) {
					t.Fatal("a structural failure was classified as reportable evidence")
				}
				reason := strings.ToLower(availOutcomeForFailure(err).Reason)
				for _, claim := range []string{"missing on every provider", "every provider you use", "all providers", "not found (430)"} {
					if strings.Contains(reason, claim) {
						t.Fatalf("the description claims provider absence (%q): %s", claim, reason)
					}
				}
				if !conclusiveBadRelease(err) {
					t.Fatal("the local verdict must stay conclusive")
				}
			})
		}
	}
}

// Provider evidence still reports as established, through the ordinary gate and
// the bypassed one where the policy has always allowed it.
func TestSupportedProviderEvidenceStillReports(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		gateOn     int32 // bad reports expected with the ordinary gate
		gateBypass int32 // and with the caller's own gate bypassed
	}{
		"confirmed STAT miss":      {fmt.Errorf("startup: %w", ErrFirstSegmentUnavailable), 1, 1},
		"typed decoder corruption": {fmt.Errorf("read: %w", decode.ErrCorrupt), 1, 1},
		// Verified BODY absence is reported only where the caller has chosen not to
		// gate (the preload sweep), exactly as before.
		"verified BODY absence": {fmt.Errorf("segment unavailable: %w", unpack.ErrSegmentMissing), 0, 1},
	} {
		for gate, requireGate := range map[string]bool{"gate on": true, "gate bypassed": false} {
			t.Run(name+"/"+gate, func(t *testing.T) {
				f, mgr, urls := slotFixture(t, 1)
				counts := withAvailNZB(t, f)
				sess := reportable(f.resolve(t, "NZBGeek"))
				want := tc.gateBypass
				if requireGate {
					want = tc.gateOn
				}
				f.server.reportBadReleaseOutcome(sess, tc.err, requireGate, false)
				if _, bad := counts.get(); bad != want {
					t.Fatalf("bad reports = %d, want %d", bad, want)
				}
				if !badReleaseRecorded(t, mgr, urls[0]) {
					t.Fatal("the local verdict must be recorded whether or not a report is sent")
				}
			})
		}
	}
}

// Through the real startup: an NZB with five consecutive blank message ids is
// refused locally (conclusive, failed over, remembered) and nothing is sent to
// AvailNZB, though the session is one a report could be sent for.
func TestBlankMessageIDNZBIsRefusedLocallyAndNotReported(t *testing.T) {
	f, idx, mgr, urls, _ := newStartupFixture(t, time.Minute)
	counts := withAvailNZB(t, f)
	reportable(f.manager.PeekSession(f.slot))

	var segs strings.Builder
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("seg-%d@x", i)
		if i >= 2 && i <= 6 {
			id = ""
		}
		fmt.Fprintf(&segs, `<segment bytes="1024" number="%d">%s</segment>`, i, id)
	}
	doc := `<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p@x" date="1700000000" subject="&quot;Movie.rar&quot; yEnc (1/10)"><groups><group>alt.test</group></groups><segments>` + segs.String() + `</segments></file></nzb>`
	idx.set(func(context.Context, string) ([]byte, error) { return []byte(doc), nil })

	rec := f.requestSlot(t, f.slot)
	if rec.Code == 503 {
		t.Fatalf("a structurally unplayable release was answered as a retryable outage")
	}
	if !badReleaseRecorded(t, mgr, urls[0]) {
		t.Fatal("the release must be refused locally and remembered")
	}
	if _, bad := counts.get(); bad != 0 {
		t.Fatalf("%d bad reports reached AvailNZB for a gap in the NZB itself", bad)
	}
}

// The reason stored with a structural failure names what the NZB actually lacks. One
// missing header article, with both hole budgets untouched, is not "too many
// articles, or too long a run of them".
func TestStructuralOutcomeNamesWhatTheNZBLacks(t *testing.T) {
	headerGap := func() *loader.File {
		segs := make([]nzb.Segment, 10)
		for i := range segs {
			segs[i] = nzb.Segment{Number: i + 1, Bytes: 1024, ID: fmt.Sprintf("seg-%d@x", i+1)}
		}
		segs[0].ID = ""
		return loader.NewFile(context.Background(), &nzb.File{Subject: `"Movie.rar" yEnc (1/10)`, Groups: []string{"alt.test"}, Segments: segs}, nil, &statCounter{})
	}
	for name, tc := range map[string]struct {
		volume  *loader.File
		want    string
		notWant string
	}{
		"one header article":       {headerGap(), "header of an archive volume", "too many articles"},
		"hole budget spent (5/10)": {blankIDVolume(&statCounter{}, 5), "too many articles, or too long a run", "header"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := playback.VerifyRequiredArchivesExist(context.Background(), []*loader.File{tc.volume})
			if !errors.Is(err, ErrNZBStructurallyIncomplete) {
				t.Fatalf("want the structural cause, got %v", err)
			}
			got := availOutcomeForFailure(err)
			if got.Status != "skipped" || !strings.Contains(got.Reason, tc.want) || strings.Contains(got.Reason, tc.notWant) {
				t.Fatalf("stored reason = %q, want it to say %q and not %q", got.Reason, tc.want, tc.notWant)
			}
		})
	}
}
