package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/media/ffprobe"
)

// A preload cut short says nothing about the release and is not logged as a
// rejection; a failure of the release itself still is.
func TestInterruptedPreloadIsNotLoggedAsARejection(t *testing.T) {
	previous := logger.Log
	t.Cleanup(func() { logger.Log = previous })
	const rejection = "Preloading rejected the stream"
	for _, c := range []struct {
		name     string
		err      error
		rejected bool
	}{
		{"a play took over", fmt.Errorf("ffprobe execution failed (signal: killed): : %w: %w", ffprobe.ErrInterrupted, context.Canceled), false},
		{"out of time", fmt.Errorf("article census: %w", context.DeadlineExceeded), false},
		{"audio only", errors.New("missing video track"), true},
	} {
		var buf bytes.Buffer
		logger.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		logPreloadFailure(rejection, "slot", "movie.mkv", c.err)
		got := buf.String()
		if strings.Contains(got, rejection) != c.rejected || strings.Contains(got, "level=WARN") != c.rejected {
			t.Errorf("%s: logged %q", c.name, got)
		}
	}
}
