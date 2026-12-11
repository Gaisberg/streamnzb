package loader

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"testing"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/usenet/pool"
)

// Provider text is not evidence. A message id or a provider's wording can
// contain the decoder's name, "canceled", "430" or "segment unavailable"
// without any article having been decoded or any caller having given up.
func TestProviderTextIsNeverCorruptionOrCancellationEvidence(t *testing.T) {
	const size = 1024
	for name, cause := range map[string]error{
		"typed 430 naming a rapidyenc id":     fmt.Errorf("fetch segment <rapidyenc@x>: %w", &textproto.Error{Code: 430, Msg: "No Such Article"}),
		"typed 430 naming a =yend id":         fmt.Errorf("fetch segment <=yend@x>: %w", &textproto.Error{Code: 430, Msg: "No Such Article"}),
		"id containing canceled":              fmt.Errorf("fetch segment <canceled-1@x>: %w", &textproto.Error{Code: 502, Msg: "service unavailable"}),
		"provider words that sound like loss": errors.New("segment unavailable: expected size 430 but got 431"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newGatingFile(8, size, newIndexErrFetcher(size, map[int]error{3: cause}))
			data, err := f.DownloadSegment(playbackCtx(), 3)
			if err == nil || data != nil {
				t.Fatalf("an unproven failure must fail the read, got %d bytes, %v", len(data), err)
			}
			if !errors.Is(err, ErrSegmentInconclusive) {
				t.Fatalf("want ErrSegmentInconclusive, got %v", err)
			}
			if errors.Is(err, decode.ErrCorrupt) || errors.Is(err, context.Canceled) || errors.Is(err, ErrSegmentMissing) {
				t.Fatalf("provider text was taken for evidence: %v", err)
			}
			if f.isZeroFilled(3) || len(f.ZeroFilledRanges()) != 0 {
				t.Fatal("a hole was recorded on provider text")
			}
		})
	}
}

// Typed corruption is still corruption: not tagged inconclusive, so the existing
// corruption policy applies to it.
func TestTypedDecoderCorruptionKeepsItsOwnPolicy(t *testing.T) {
	cause := fmt.Errorf("fetch segment <a@b>: %w", decode.ErrCorrupt)
	f := newGatingFile(8, 1024, newIndexErrFetcher(1024, map[int]error{3: cause}))
	_, err := f.DownloadSegment(playbackCtx(), 3)
	if !errors.Is(err, decode.ErrCorrupt) || errors.Is(err, ErrSegmentInconclusive) {
		t.Fatalf("typed corruption must stay corruption, untagged: %v", err)
	}
}

// A provider deadline beside the pool's marker is a deadline: the operation did
// not finish looking, so no hole, no verdict, and the marker stays on the chain.
func TestProviderDeadlineBesideMissingMarkerAdmitsNoHole(t *testing.T) {
	cause := fmt.Errorf("fetch segment <a@b>: %w: %w", context.DeadlineExceeded, pool.ErrArticleMissingEverywhere)
	f := newGatingFile(8, 1024, newIndexErrFetcher(1024, map[int]error{3: cause}))
	data, err := f.DownloadSegment(playbackCtx(), 3)
	if err == nil || data != nil || f.isZeroFilled(3) {
		t.Fatalf("a deadline beside the marker admitted a hole: %d bytes, %v", len(data), err)
	}
	if errors.Is(err, ErrSegmentMissing) {
		t.Fatalf("a verdict was attached to a timed-out attempt: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, pool.ErrArticleMissingEverywhere) {
		t.Fatalf("both causes must stay on the chain: %v", err)
	}
}
