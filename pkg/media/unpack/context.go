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
	// Both stay on the chain: the marker says the scan was a fast probe, and the
	// cause says why it failed. Flattening the cause to text lost its typed
	// verdict (an inconclusive retrieval, a cancellation) and left only words
	// for later layers to guess from.
	return fmt.Errorf("%w: %w", ErrArchiveFastProbe, err)
}

// definitiveArchiveErrs are structural verdicts about the release itself:
// reproducible from the same bytes on every provider, every retry, forever.
// The fast-probe caveat exists for scans that may simply not have looked hard
// enough, which is not what these say.
var definitiveArchiveErrs = []error{ErrCompressedArchive}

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
	// cause is the first typed error recorded, so the verdict that finally returns can
	// carry it even when a later layer swallowed or replaced it.
	cause atomic.Pointer[error]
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
		r.parent.cause.CompareAndSwap(nil, r.cause.Load())
	}
}

// noteInterrupt records err in ctx's innermost recorder when it is a cancel or
// deadline, or an ffprobe run its own deadline killed (which reports only an exit
// status), and returns err unchanged so it can wrap any error already being
// swallowed or returned.
func noteInterrupt(ctx context.Context, err error) error {
	if err != nil && isInterruptErr(err) {
		if r := recorderFrom(ctx); r != nil {
			r.hit.Store(true)
			// The flag above is for any interruption. The cause is narrower: the first
			// failure to retrieve, which the final error can replace with a parser result
			// or a wrong-episode miss. A killed ffprobe run has no such cause to carry.
			if IsUnsettledRetrieval(err) {
				r.cause.CompareAndSwap(nil, &err)
			}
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

// The segment retrieval verdicts are re-exported: the loader decides them, and the
// layers above only classify on them.
var (
	ErrSegmentInconclusive = loader.ErrSegmentInconclusive
	ErrSegmentMissing      = loader.ErrSegmentMissing
	ErrSegmentNotInNZB     = loader.ErrSegmentNotInNZB
)

// IsUnsettledRetrieval reports a failure that says only that this attempt could not
// read the release: the loader found a retrieval inconclusive, or the caller's
// context ended. It is not a fact about the release, so it must not be cached as a
// failed blueprint or counted against a copy.
func IsUnsettledRetrieval(err error) bool {
	return errors.Is(err, loader.ErrSegmentInconclusive) || isContextErr(err)
}

// isInterruptErr is what the recorder keeps: a failure to look, as opposed to a
// finding about bytes that were read.
func isInterruptErr(err error) bool {
	return IsUnsettledRetrieval(err) || errors.Is(err, ffprobe.ErrInterrupted)
}

// unresolvedCause returns the first unsettled error recorded in ctx's stage or any
// stage enclosing it, or nil.
func unresolvedCause(ctx context.Context) error {
	for r := recorderFrom(ctx); r != nil; r = r.parent {
		if p := r.cause.Load(); p != nil {
			return *p
		}
	}
	return nil
}

// withUnresolvedCause keeps a failure to look on the chain of an error that may
// have replaced it: a volume that could not be read can end up reported as a
// parser result, a wrong episode or a missing first volume, each of them a finding
// about bytes nobody saw. The returned error still matches both causes with
// errors.Is; classifiers must check the unsettled one first. No verdict is exempt: a
// definitive result about one candidate does not settle a sibling that could not be
// read and might have played.
func withUnresolvedCause(ctx context.Context, err error) error {
	if err == nil || IsUnsettledRetrieval(err) {
		return err
	}
	cause := unresolvedCause(ctx)
	if cause == nil {
		return err
	}
	if isContextErr(cause) {
		// A deadline or cancellation keeps the message the result always had; only the
		// chain changes, so classifiers see it.
		return &unresolvedError{err: err, cause: cause}
	}
	return fmt.Errorf("%w (unresolved: %w)", cause, err)
}

// unresolvedError is err, matching its unsettled cause as well.
type unresolvedError struct{ err, cause error }

func (e *unresolvedError) Error() string   { return e.err.Error() }
func (e *unresolvedError) Unwrap() []error { return []error{e.cause, e.err} }
