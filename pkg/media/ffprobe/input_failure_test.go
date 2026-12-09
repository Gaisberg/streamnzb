package ffprobe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// A probe that exits 0 on the part of the file it managed to read has not looked at
// the file. When its input failed under it and its answer is empty or shows no
// video, the input's failure is returned, so a caller does not read the answer as a
// negative verdict about the release.
func TestCleanExitOnAFailedInputReturnsTheInputFailure(t *testing.T) {
	body := make([]byte, 1<<20)
	run := func(t *testing.T, in io.Reader) error {
		t.Helper()
		exe, marks := useFake(t, "ok")
		return probe(t, context.Background(), exe, in, func() { waitForMark(t, marks) })
	}

	t.Run("input failed", func(t *testing.T) {
		err := run(t, io.MultiReader(bytes.NewReader(body), errReader{errSegment}))
		if !errors.Is(err, errSegment) {
			t.Fatalf("the input's failure was lost behind a clean exit: %v", err)
		}
	})
	t.Run("control: input read in full keeps its own answer", func(t *testing.T) {
		err := run(t, bytes.NewReader(body))
		if err == nil || errors.Is(err, errSegment) || !strings.Contains(err.Error(), "parse ffprobe json output") {
			t.Fatalf("a clean input must not report an input failure: %v", err)
		}
	})
}
