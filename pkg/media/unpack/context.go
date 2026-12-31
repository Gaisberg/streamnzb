package unpack

import (
	"context"
	"errors"
	"fmt"
	"streamnzb/pkg/media/ffprobe"
	"streamnzb/pkg/media/loader"
	"sync/atomic"
)

type archiveScanIOTraceContextKey struct{}

const MaxNestDepth = 3

type nestDepthContextKey struct{}

func WithNestDepth(ctx context.Context, depth int) context.Context {
	return context.WithValue(ctx, nestDepthContextKey{}, depth)
}

func NestDepthFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	depth, _ := ctx.Value(nestDepthContextKey{}).(int)
	return depth
}

type probeConfigContextKey struct{}

type probeConfig struct {
	ffprobePath string
	quick       bool
}

// WithProbeConfig records which ffprobe binary content probes should use and
// whether they must bound their read window (the serve path, where a probe
// precedes the first byte). It rides the context so nested-archive recursion
// and the direct-candidate probe inherit it for free — the alternative was
// threading two parameters through every scan signature.
func WithProbeConfig(ctx context.Context, ffprobePath string, quick bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, probeConfigContextKey{}, probeConfig{ffprobePath: ffprobePath, quick: quick})
}

// probeConfigFrom returns the configured ffprobe path and quick-window flag,
// or zero values when the caller never set them (tests, legacy entry points).
func probeConfigFrom(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	cfg, _ := ctx.Value(probeConfigContextKey{}).(probeConfig)
	return cfg.ffprobePath, cfg.quick
}

func WithArchiveScanIOTrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, archiveScanIOTraceContextKey{}, true)
}

func IsArchiveScanIOTraceEnabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, _ := ctx.Value(archiveScanIOTraceContextKey{}).(bool)
	return enabled
}

// playbackSegmentMapCtx returns a context for on-demand segment-map detection during
// playback reads/seeks. It skips expensive gap probing that is only needed for
// one-time archive sizing.
func playbackSegmentMapCtx(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return loader.WithSkipGapProbing(ctx, true)
}

var ErrArchiveFastProbe = errors.New("archive fast probe incomplete")

func markArchiveFastProbe(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrArchiveFastProbe, err)
}

// definitiveArchiveErrs are structural verdicts about the release itself:
// reproducible from the same bytes on every provider, every retry, forever.
// The fast-probe caveat exists for scans that may simply not have looked hard
// enough, which is not what these say.
var definitiveArchiveErrs = []error{ErrCompressedArchive, ErrNoMediaInArchive, ErrArchiveVolumesMissing}

func isDefinitiveArchiveErr(err error) bool {
	for _, sentinel := range definitiveArchiveErrs {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

// maybeMarkArchiveFastProbe wraps non-nil errors with ErrArchiveFastProbe.
// Fast failover mode is always enabled, so archive scan errors are marked as
// fast-probe incomplete so callers can avoid reporting them to AvailNZB as
// definitive bad-release signals.
//
// Errors that already carry a definitive sentinel are passed through untouched:
// marking them tells callers to fail open, which leaves a permanently
// unstreamable release unmarked and re-offered on every single search.
//
// Cancellations pass through too: they are no verdict of any kind, and the
// marker flattens what it wraps, so a marked one no longer reads as a
// cancellation to the callers that must treat it as one.
func maybeMarkArchiveFastProbe(_ context.Context, err error) error {
	if err == nil {
		return err
	}
	if isDefinitiveArchiveErr(err) || isContextErr(err) {
		return err
	}
	return markArchiveFastProbe(err)
}

type contextAwareSegmentMapEnsurer interface {
	EnsureSegmentMapCtx(ctx context.Context) error
}

func ensureSegmentMap(ctx context.Context, f UnpackableFile) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if ensurer, ok := f.(contextAwareSegmentMapEnsurer); ok {
		return noteInterrupt(ctx, ensurer.EnsureSegmentMapCtx(ctx))
	}
	return noteInterrupt(ctx, f.EnsureSegmentMap())
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

type interruptRecorderKey struct{}

// interruptRecorder holds the cancel or deadline errors that cut short work
// whose outcome is still unknown. Archive analysis swallows or flattens such
// errors on the way up (a skipped PAR2 read, a failed volume folded into a
// count), so a failure verdict cannot be judged from the error it returns.
//
// listing is the one other open question a scan can leave: a pinned entry that
// may sit in a volume whose header could not be read (ErrArchiveListingIncomplete).
// It stays open for the rest of the attempt, whatever a later pass finds: that
// pass is not known to have read what the earlier one could not. Unlike the
// interruption evidence it is never settled, only discarded with the attempt.
//
// Recorders nest. The attempt owns the root; a stage whose own result can settle
// what it saw (the first-volume scan, the numeric 7z signature read) records into a
// child and decides, once it is done, whether that evidence stays: end(true) drops it,
// end(false) hands it to the parent (listing evidence moves either way). Evidence
// only ever moves up, and nothing
// clears a recorder's interruption evidence, so a stage can never erase what an
// earlier stage left in its parent.
type interruptRecorder struct {
	parent  *interruptRecorder
	hit     atomic.Bool
	listing atomic.Bool
}

func recorderFrom(ctx context.Context) *interruptRecorder {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(interruptRecorderKey{}).(*interruptRecorder)
	return r
}

// withInterruptRecorder opens an attempt. A context that is already recording
// is reused, so a nested scan reports to the call that owns the verdict.
func withInterruptRecorder(ctx context.Context) (context.Context, *interruptRecorder) {
	if r := recorderFrom(ctx); r != nil {
		return ctx, r
	}
	r := new(interruptRecorder)
	return context.WithValue(ctx, interruptRecorderKey{}, r), r
}

// beginStage opens a child recorder under ctx's. Its owner must call end once the
// stage's workers have joined.
func beginStage(ctx context.Context) (context.Context, *interruptRecorder) {
	r := &interruptRecorder{parent: recorderFrom(ctx)}
	return context.WithValue(ctx, interruptRecorderKey{}, r), r
}

// end closes a stage. resolved says the stage's own outcome settles the
// interruptions it saw; otherwise they are still open and move to the parent.
// Listing evidence is never settled by a stage, so it always moves.
func (r *interruptRecorder) end(resolved bool) {
	if r == nil || r.parent == nil {
		return
	}
	if r.listing.Load() {
		r.parent.listing.Store(true)
	}
	if !resolved && r.hit.Load() {
		r.parent.hit.Store(true)
	}
}

// noteInterrupt records err in ctx's innermost recorder when it is a cancel or
// deadline, or an ffprobe run its own deadline killed (which reports only an exit
// status), and returns err unchanged so it can wrap any error already being
// swallowed or returned.
func noteInterrupt(ctx context.Context, err error) error {
	if err != nil && (isContextErr(err) || errors.Is(err, ffprobe.ErrInterrupted)) {
		if r := recorderFrom(ctx); r != nil {
			r.hit.Store(true)
		}
	}
	return err
}

// unresolvedInterrupt reports whether ctx's stage, or any stage enclosing it,
// holds evidence nobody has settled.
func unresolvedInterrupt(ctx context.Context) bool {
	for r := recorderFrom(ctx); r != nil; r = r.parent {
		if r.hit.Load() || r.listing.Load() {
			return true
		}
	}
	return false
}
