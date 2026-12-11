package stremio

import (
	"fmt"
	"strings"
	"testing"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/media/unpack"
)

// A stored NZB whose header article is missing from the NZB itself was never
// checked against a provider: it is bad for a local, structural reason, said
// so, and written through the same snapshot guard as every other sweep verdict.
func TestSweepStructuralVerdictIsAppliedLocallyAndNamedAsSuch(t *testing.T) {
	f := newSweepFixture(t, func([]byte) (bool, error) {
		return false, fmt.Errorf("header: %w", unpack.ErrSegmentNotInNZB)
	})
	f.sweep()

	got := f.get(t)
	reason := strings.ToLower(got.StatusReason)
	if got.Status != persistence.LibraryStatusBad || !strings.Contains(reason, "structurally invalid") ||
		strings.Contains(reason, "no longer available") || strings.Contains(reason, "expired") {
		t.Fatalf("status=%q reason=%q, want bad for its own structural reason, not a provider finding", got.Status, got.StatusReason)
	}
}

// The structural write is conditional on the snapshot it was judged from: a
// row replaced during verification is neither marked bad nor made ineligible.
func TestSweepStructuralVerdictDoesNotMarkAReplacementBad(t *testing.T) {
	var replacement *persistence.LibraryItem
	f := sweepWithChange(t, func(f *sweepFixture) {
		f.save(t, sweepTestTitle, "new", persistence.LibraryStatusGood)
		replacement = f.get(t)
	}, func([]byte) (bool, error) {
		return false, fmt.Errorf("header: %w", unpack.ErrSegmentNotInNZB)
	})

	got := f.get(t)
	if got.Status != persistence.LibraryStatusGood || string(got.NZBData) != "new" || got.StatusReason != replacement.StatusReason {
		t.Fatalf("replacement status=%q nzb=%q, want it untouched by the stale structural verdict", got.Status, got.NZBData)
	}
}

// A temporary failure to look still leaves the row alone for the next sweep.
func TestSweepInconclusiveVerificationStaysUnmarked(t *testing.T) {
	f := newSweepFixture(t, func([]byte) (bool, error) {
		return false, fmt.Errorf("verify: %w", unpack.ErrSegmentInconclusive)
	})
	before := f.get(t)
	f.sweep()
	got := f.get(t)
	if got.Status == persistence.LibraryStatusBad || !got.LastVerifiedAt.Equal(before.LastVerifiedAt) {
		t.Fatalf("an inconclusive verification changed the row: status=%q", got.Status)
	}
}
