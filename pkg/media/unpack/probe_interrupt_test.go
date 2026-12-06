package unpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"streamnzb/pkg/media/ffprobe"
)

// The probe's own context ends while the request's stays live, which is what its private
// deadline does. The probe never starts (the context is done first), so nothing here
// waits on a subprocess; the kill itself is covered where it happens, in pkg/media/ffprobe.
// What matters here is what the caller above the probe gets: the interruption in the
// recorder in both modes, and in strict mode the error with both causes.
func TestProbeEndedByItsOwnContextReachesTheRequestsRecorder(t *testing.T) {
	exe, err := os.Executable() // any executable file: it is never run
	if err != nil {
		t.Skipf("no executable to name as ffprobe: %v", err)
	}
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("strict=%v", strict), func(t *testing.T) {
			request, _ := withInterruptRecorder(context.Background())
			probe, cancel := context.WithCancel(request)
			cancel()
			stream := nopSeekCloser{bytes.NewReader(make([]byte, 64))}

			_, err := ValidateMediaStreamWithOptions(probe, stream, "x.mkv", exe, ValidateOptions{QuickHeader: true, StrictFFprobe: strict})

			if contextErr(request) != nil {
				t.Fatal("the request's own context ended")
			}
			if !unresolvedInterrupt(request) {
				t.Fatal("the probe's interruption never reached the request's recorder")
			}
			if strict != (err != nil) || (strict && (!errors.Is(err, ffprobe.ErrInterrupted) || !errors.Is(err, context.Canceled))) {
				t.Fatalf("strict=%v returned %v", strict, err)
			}
		})
	}
}

// A kill beside the input's own failure carries no context error, only the marker, and
// is still an interruption. An ordinary probe failure is not, and the error passes through
// untouched either way.
func TestInterruptedProbeBesideAStreamErrorIsNoted(t *testing.T) {
	killedBesideInputError := fmt.Errorf("ffprobe execution failed (signal: killed): : %w: %w", errors.New("segment"), ffprobe.ErrInterrupted)
	ordinary := errors.New("ffprobe execution failed (exit status 1): ")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"killed beside an input error", killedBesideInputError, true},
		{"ordinary failure", ordinary, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := withInterruptRecorder(context.Background())
			if got := noteInterrupt(ctx, tc.err); got != tc.err {
				t.Fatalf("the error was changed: %v", got)
			}
			if got := unresolvedInterrupt(ctx); got != tc.want {
				t.Fatalf("noted = %v, want %v", got, tc.want)
			}
		})
	}
}
