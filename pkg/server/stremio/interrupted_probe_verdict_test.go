package stremio

import (
	"context"
	"fmt"
	"testing"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/ffprobe"
	"streamnzb/pkg/media/unpack"
)

// A probe its own context cut short did not finish looking. When the input failed under
// it, ffprobe returns the input's error beside ErrInterrupted and no context error (a
// missing article is not rebranded as a timeout), so the marker is the only thing that
// says the probe was cut short. Whatever the input's error is, the result is a failure
// to look: no copy retired, no durable verdict, no report to AvailNZB.
func TestProbeCutShortBesideTheInputsFailureIsNoVerdict(t *testing.T) {
	probe := func(inner error) error {
		return fmt.Errorf("preloading rejected stream: FFprobe validation failed (file=x.mkv): %w",
			fmt.Errorf("ffprobe execution failed (signal: killed): : segment 7: %w: %w", inner, ffprobe.ErrInterrupted))
	}
	s := &Server{}
	for name, err := range map[string]error{
		"beside decoder corruption": probe(decode.ErrCorrupt),
		"beside a missing article":  probe(unpack.ErrSegmentMissing),
		"alone":                     fmt.Errorf("ffprobe execution failed: %w", ffprobe.ErrInterrupted),
	} {
		t.Run(name, func(t *testing.T) {
			if !isTemporaryFailure(err) {
				t.Fatalf("a probe cut short is a failure to look: %v", err)
			}
			if s.preloadConfirmsBadRelease(err) {
				t.Fatal("the preload sweep would retire the copy")
			}
			if conclusiveBadRelease(err) || isReportableEvidence(err) || s.shouldReportBadReleaseToAvailNZB(err) || isDataCorruptErr(err) || isFatalStreamErr(err) {
				t.Fatalf("a durable verdict or a report would follow: %v", err)
			}
			if !ingestFailureInconclusive(err) {
				t.Fatal("library ingest would reject the release")
			}
		})
	}

	// Controls: the same evidence from a probe that was not cut short stays a verdict.
	for name, err := range map[string]error{
		"corruption":      fmt.Errorf("ffprobe execution failed (exit status 1): : segment 7: %w", decode.ErrCorrupt),
		"missing article": fmt.Errorf("ffprobe execution failed (exit status 1): : segment 7: %w", unpack.ErrSegmentMissing),
	} {
		t.Run("control: "+name, func(t *testing.T) {
			if isTemporaryFailure(err) || !s.preloadConfirmsBadRelease(err) {
				t.Fatalf("a finished probe's evidence must still count: %v", err)
			}
		})
	}
	// And a deadline beside the same evidence was already a deadline.
	if !isTemporaryFailure(fmt.Errorf("%w: %w", decode.ErrCorrupt, context.DeadlineExceeded)) {
		t.Fatal("a deadline beside corruption is a deadline")
	}
}
