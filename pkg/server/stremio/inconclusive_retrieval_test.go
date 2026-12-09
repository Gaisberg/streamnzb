package stremio

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"strings"
	"testing"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/release"
)

// A retrieval the loader could not settle reads, through every layer a read
// error crosses, as an attempt that failed and nothing more: not fatal to the
// stream, not a bad release, not worth telling a shared database about.

func inconclusiveErr() error {
	// What loader.doDownloadSegmentViaFetcher returns for a 430 the pool could
	// not vouch for: the verdict wraps the original cause.
	return fmt.Errorf("%w: segment fetch failed: fetch segment <a@b>: %w", unpack.ErrSegmentInconclusive,
		&textproto.Error{Code: 430, Msg: "No Such Article"})
}

// wrapped puts err through the kinds of wrapping a read error meets on its way
// up: the archive reader, the volume map, the preload probe and a join.
func wrapped(err error) []error {
	return []error{
		err,
		fmt.Errorf("read volume 3: %w", err),
		fmt.Errorf("speculative pre-probing rejected stream: FFprobe validation failed: ffprobe execution failed (exit 1): : %w", err),
		errors.Join(errors.New("context"), fmt.Errorf("archive: %w", err)),
	}
}

func TestInconclusiveRetrievalClassification(t *testing.T) {
	s := &Server{}
	for i, err := range wrapped(inconclusiveErr()) {
		t.Run(fmt.Sprintf("wrapping %d", i), func(t *testing.T) {
			if !isInconclusiveRetrievalErr(err) {
				t.Fatal("the classification did not survive wrapping")
			}
			if isFatalStreamErr(err) || isSegmentUnavailableErr(err) {
				t.Fatal("an inconclusive retrieval read as a fatal missing article")
			}
			if conclusiveBadRelease(err) {
				t.Fatal("an inconclusive retrieval earned a durable verdict")
			}
			if s.preloadConfirmsBadRelease(err) || s.shouldReportBadReleaseToAvailNZB(err) || shouldReportBadReleaseAllProviders(err) {
				t.Fatal("an inconclusive retrieval was treated as a confirmed bad release")
			}
			outcome := availOutcomeForFailure(err)
			if outcome.Status != "skipped" || !strings.Contains(outcome.Reason, "inconclusive") {
				t.Fatalf("outcome = %+v, want a skip that says the retrieval was inconclusive", outcome)
			}
			if strings.Contains(outcome.Reason, "missing on every provider") {
				t.Fatalf("an unverified 430 was described as missing everywhere: %q", outcome.Reason)
			}
		})
	}
}

// Everything that is evidence keeps its policy: a definitive miss, confirmed
// corruption, an exhausted zero-fill budget and the startup STAT verdict.
func TestEvidenceKeepsItsExistingPolicy(t *testing.T) {
	s := &Server{}
	missing := fmt.Errorf("%w: segment unavailable: fetch segment <a@b>: %w", unpack.ErrSegmentMissing,
		&textproto.Error{Code: 430, Msg: "No Such Article"})
	cases := []struct {
		name                       string
		err                        error
		fatal, conclusive, startup bool // startup: reported to AvailNZB as a startup verdict
		allProviders               bool
	}{
		{"definitive missing article", missing, true, true, false, false},
		{"structural NZB gap", fmt.Errorf("segment unavailable: %w", unpack.ErrSegmentNotInNZB), true, true, false, false},
		{"confirmed corruption", fmt.Errorf("read: %w", decode.ErrCorrupt), true, true, true, false},
		{"zero-fill budget exhausted", fmt.Errorf("too many failed segments (11/10): %w", errors.Join(unpack.ErrTooManyZeroFills, missing)), true, true, false, true},
		{"startup STAT verdict", fmt.Errorf("archive volume segment unavailable: %w", ErrFirstSegmentUnavailable), true, true, true, true},
	}
	for _, tc := range cases {
		for i, err := range wrapped(tc.err) {
			if got := isFatalStreamErr(err); got != tc.fatal {
				t.Errorf("%s/%d: isFatalStreamErr = %v, want %v", tc.name, i, got, tc.fatal)
			}
			if got := conclusiveBadRelease(err); got != tc.conclusive {
				t.Errorf("%s/%d: conclusiveBadRelease = %v, want %v", tc.name, i, got, tc.conclusive)
			}
			if got := s.shouldReportBadReleaseToAvailNZB(err); got != tc.startup {
				t.Errorf("%s/%d: shouldReportBadReleaseToAvailNZB = %v, want %v", tc.name, i, got, tc.startup)
			}
			if got := shouldReportBadReleaseAllProviders(err); got != tc.allProviders {
				t.Errorf("%s/%d: shouldReportBadReleaseAllProviders = %v, want %v", tc.name, i, got, tc.allProviders)
			}
		}
	}
}

// Text that merely contains 430, and a cancellation, establish nothing about
// the article or the release.
func TestTextOnly430AndCancellationAreNotEvidence(t *testing.T) {
	for _, err := range []error{
		errors.New("fetch segment <a@b>: 430 No Such Article"),
		errors.New("yenc: expected size 430 but got 431"),
		&textproto.Error{Code: 430, Msg: "No Such Article"}, // a bare typed 430 that never passed the loader
		context.Canceled,
		fmt.Errorf("read: %w", context.Canceled),
		// A provider's own words, with every typed marker already gone: nothing
		// about "segment unavailable" in a message says the article is missing.
		errors.New("no suitable media stream: RAR scan failed: 502 segment unavailable, retry later"),
		fmt.Errorf("archive volume 3 segment unavailable: %v", errors.New("read tcp: i/o timeout")),
	} {
		if isSegmentUnavailableErr(err) || isFatalStreamErr(err) {
			t.Errorf("%v read as a fatal missing article", err)
		}
		if (&Server{}).preloadConfirmsBadRelease(err) {
			t.Errorf("%v confirmed a bad release on preload", err)
		}
	}
	if conclusiveBadRelease(context.Canceled) {
		t.Error("a cancellation earned a durable verdict")
	}
}

func uniqueRelease(t *testing.T) *release.Release {
	return &release.Release{
		Title:      "Movie.2160p-GRP",
		DetailsURL: "https://indexer.invalid/details/" + strings.ReplaceAll(t.Name(), "/", "_"),
	}
}

// runFailedStartup reports a failed startup on a fixture of its own (a failed
// startup with no copy left fails the slot, so cases cannot share one) and
// returns what it left behind: the AvailNZB reports sent, whether a durable
// bad-release verdict was stored for the release, and the History rows.
func runFailedStartup(t *testing.T, err error, suffix string) (counts *availCounts, recorded bool, rows []string) {
	t.Helper()
	f, mgr := newHistoryFixture(t, 1)
	f = f.withoutCopyWalking()
	counts = withAvailNZB(t, f)
	sess := reportable(f.resolve(t, "NZBGeek"))
	rel := uniqueRelease(t)
	rel.DetailsURL += "/" + suffix
	rel.Indexer = "NZBGeek"
	sess.SetRelease(rel)
	f.server.recordPreloadAttempt(sess)
	f.server.reportFailedStartup(sess, err, false)
	for _, row := range historyRows(t, mgr, f.slot) {
		rows = append(rows, row.IndexerName+" "+rowState(row))
	}
	return counts, badReleaseRecorded(t, mgr, rel.DetailsURL), rows
}

// A startup that fails on an inconclusive retrieval is still a failed attempt,
// and History says so, as it does for any failed startup. What it earns is no
// durable verdict and no AvailNZB report: the attempt failed, the release was not
// shown to be bad. The same startup failing on evidence records the verdict.
func TestInconclusiveStartupFailureIsNotAVerdict(t *testing.T) {
	for i, err := range wrapped(inconclusiveErr()) {
		t.Run(fmt.Sprintf("wrapping %d", i), func(t *testing.T) {
			counts, recorded, rows := runFailedStartup(t, err, fmt.Sprintf("w%d", i))
			requireAvail(t, counts, 0, 0)
			if recorded {
				t.Fatal("an inconclusive retrieval left a persistent bad-release verdict")
			}
			if strings.Join(rows, ", ") != "NZBGeek failed" {
				t.Fatalf("History = %v, want exactly the one failed attempt", rows)
			}
		})
	}

	// Control: confirmed corruption keeps reporting and recording.
	t.Run("control: confirmed corruption", func(t *testing.T) {
		counts, recorded, rows := runFailedStartup(t, errCorruptRead, "control")
		requireAvail(t, counts, 0, 1)
		if !recorded {
			t.Fatal("confirmed corruption must still record a persistent verdict")
		}
		if strings.Join(rows, ", ") != "NZBGeek failed" {
			t.Fatalf("History = %v, want the failed attempt", rows)
		}
	})
}

// A preload that ends on an inconclusive retrieval walks on to the next
// candidate without retiring the copy it tried.
func TestInconclusivePreloadIsNotAConfirmedBadRelease(t *testing.T) {
	s := &Server{}
	for i, err := range wrapped(inconclusiveErr()) {
		if s.preloadConfirmsBadRelease(err) {
			t.Fatalf("wrapping %d: a preload ending on an inconclusive retrieval retired its copy", i)
		}
	}
	// The same probe ending on evidence still does.
	missing := fmt.Errorf("%w: segment unavailable", unpack.ErrSegmentMissing)
	if !s.preloadConfirmsBadRelease(fmt.Errorf("probe: %w", missing)) {
		t.Fatal("control: a definitive miss past the header must still confirm a bad release")
	}
}

// A read that fails inconclusively mid-serve is not a verdict: the copy stays,
// the slot stays, and nothing reaches AvailNZB.
func TestInconclusiveServeReadIsNotAFailureOfTheCopy(t *testing.T) {
	f := newCopyRetireFixture(t, 2)
	t.Cleanup(f.server.Shutdown)
	counts := withAvailNZB(t, f)
	served := reportable(f.resolve(t, "NZBGeek"))

	for i, err := range wrapped(inconclusiveErr()) {
		if f.server.failServedCopy(f.stream, served, err) {
			t.Fatalf("wrapping %d: an inconclusive read recorded a failure for the served copy", i)
		}
	}
	if f.manager.PeekSession(f.slot) != served || f.manager.SlotCopyIndex(f.slot) != 0 {
		t.Fatal("an inconclusive read moved the slot off its copy")
	}
	if f.manager.GetSlotFailedDuringPlayback(f.slot) {
		t.Fatal("an inconclusive read failed the slot")
	}
	requireAvail(t, counts, 0, 0)
}

// A scan that was only a fast probe is no verdict, and what it now keeps on its
// chain (a missing article, a decoder failure, an exhausted zero-fill budget) is
// evidence about the article that was read, not about the release. It must not
// retire anything locally and must not reach AvailNZB whatever gate the caller
// applied first: the preload sweep applies none, so the exclusion has to hold
// where a report leaves the process as well.
func TestFastProbeWrappingAnEvidenceCauseNeitherRetiresNorReports(t *testing.T) {
	causes := map[string]error{
		"missing article":    fmt.Errorf("segment unavailable: %w", unpack.ErrSegmentMissing),
		"decoder corruption": fmt.Errorf("read: %w", decode.ErrCorrupt),
		"budget exhausted":   fmt.Errorf("too many failed segments: %w", errors.Join(unpack.ErrTooManyZeroFills, unpack.ErrSegmentMissing)),
	}
	fastProbed := func(cause error) error {
		return fmt.Errorf("no suitable media stream: RAR scan failed: %w", fmt.Errorf("%w: %w", unpack.ErrArchiveFastProbe, cause))
	}
	report := func(t *testing.T, err error, requireGate bool) *availCounts {
		f, _ := newHistoryFixture(t, 1)
		f = f.withoutCopyWalking()
		counts := withAvailNZB(t, f)
		sess := reportable(f.resolve(t, "NZBGeek"))
		f.server.reportBadReleaseOutcome(sess, err, requireGate, false)
		return counts
	}

	for name, cause := range causes {
		t.Run(name, func(t *testing.T) {
			err := fastProbed(cause)
			if (&Server{}).preloadConfirmsBadRelease(err) {
				t.Fatal("a fast probe retired a preloaded copy")
			}
			for _, gate := range []bool{true, false} {
				counts := report(t, err, gate)
				requireAvail(t, counts, 0, 0)
			}
		})
		// The same cause outside a fast probe is evidence and is treated as it
		// always was: it retires the preloaded copy, and the preload sweep (no
		// gate) reports it.
		if name == "decoder corruption" || name == "missing article" {
			t.Run("control without the fast probe: "+name, func(t *testing.T) {
				if !(&Server{}).preloadConfirmsBadRelease(fmt.Errorf("probe: %w", cause)) {
					t.Fatal("evidence outside a fast probe must still confirm a bad release on preload")
				}
				counts := report(t, fmt.Errorf("probe: %w", cause), false)
				requireAvail(t, counts, 0, 1)
			})
		}
	}

	t.Run("control: the typed STAT startup verdict still reports", func(t *testing.T) {
		err := fmt.Errorf("archive volume segment unavailable: %w", ErrFirstSegmentUnavailable)
		if !(&Server{}).preloadConfirmsBadRelease(err) {
			t.Fatal("the STAT startup verdict must still confirm a bad release")
		}
		requireAvail(t, report(t, err, true), 0, 1)
	})
	t.Run("control: a compressed archive keeps its durable verdict and stays off AvailNZB", func(t *testing.T) {
		err := fmt.Errorf("no suitable media stream: RAR scan failed: %w", unpack.ErrCompressedArchive)
		if !conclusiveBadRelease(err) {
			t.Fatal("a structural failure must stay conclusive")
		}
		// The serve path applies the gate; the preload sweep never reaches the report
		// for a structural failure, because preloadConfirmsBadRelease says no.
		if (&Server{}).preloadConfirmsBadRelease(err) {
			t.Fatal("a compressed archive must not be a preload verdict")
		}
		requireAvail(t, report(t, err, true), 0, 0)
	})
}

// What an outcome says it found is what established it, and nothing else:
// verified BODY evidence is the only thing that speaks for every provider, the
// startup check says it is a startup check, the NZB's own gap says so, a decoder
// failure says corruption, and an unsettled retrieval says that.
func TestOutcomeDescriptionsNameWhatEstablishedThem(t *testing.T) {
	cases := []struct {
		name         string
		err          error
		mustContain  string
		mustNotMatch []string
	}{
		{"verified BODY evidence", fmt.Errorf("segment unavailable: %w", unpack.ErrSegmentMissing),
			"missing on every provider you use", []string{"NZB has no article", "startup", "corruption"}},
		{"typed STAT startup verdict", fmt.Errorf("archive volume segment unavailable: %w", ErrFirstSegmentUnavailable),
			"startup availability check", []string{"NZB has no article", "numbering", "every provider you use (430"}},
		{"article the NZB never carried", fmt.Errorf("segment unavailable: article missing from NZB (segment 7): %w", unpack.ErrSegmentNotInNZB),
			"This NZB has no article", []string{"every provider", "startup", "corruption"}},
		{"decoder corruption", fmt.Errorf("read: %w", decode.ErrCorrupt),
			"corruption, not a missing article", []string{"every provider", "NZB has no article", "startup"}},
		{"typed corruption naming a 430-byte mismatch", fmt.Errorf("segment fetch failed: %w", fmt.Errorf("%w: expected size 430 but got 431", decode.ErrCorrupt)),
			"corruption, not a missing article", []string{"every provider", "NZB has no article"}},
		{"inconclusive retrieval", fmt.Errorf("segment fetch failed: %w: 430 No Such Article", unpack.ErrSegmentInconclusive),
			"retrieval was inconclusive", []string{"every provider", "NZB has no article", "corruption"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := availOutcomeForFailure(tc.err)
			if got.Status != "skipped" || !strings.Contains(got.Reason, tc.mustContain) {
				t.Fatalf("outcome = %+v, want a skip that says %q", got, tc.mustContain)
			}
			for _, bad := range tc.mustNotMatch {
				if strings.Contains(got.Reason, bad) {
					t.Fatalf("outcome %q wrongly mentions %q", got.Reason, bad)
				}
			}
		})
	}
}
