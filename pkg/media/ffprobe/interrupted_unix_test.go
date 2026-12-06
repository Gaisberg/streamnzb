//go:build unix

package ffprobe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"
)

// gated is input whose next read waits for the test: the copy of it is what Run is
// still waiting for once the probe has exited.
type gated struct{ open chan struct{} }

func (g gated) Read([]byte) (int, error) { <-g.open; return 0, io.EOF }

// waitUntilGone returns once the process has exited and been waited for: a signal sent to
// its pid then finds nothing. The command reaps it before it starts waiting for the input
// copy, so from here on no kill can reach it, whatever the context does.
func waitUntilGone(t *testing.T, pid int) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) != syscall.ESRCH; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the fake probe did not exit")
		}
	}
}

// F24, whole: the probe ends on its own with status 17, the context ends only afterwards
// (the test waits until the process is gone), and the command is still waiting for the
// slow input. Run returns with the context done, yet nothing was interrupted: the error
// is the ordinary failure it would be in the fast case, with no context error beside it.
func TestOrdinaryExitBeforeTheContextEndsIsNotAnInterruption(t *testing.T) {
	exe, marks := useFake(t, "exit")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slow := gated{make(chan struct{})}
	in := io.MultiReader(bytes.NewReader(make([]byte, inputSize)), slow)

	err := probe(t, ctx, exe, in, func() {
		// Released whatever the polling does, so a failed wait cannot strand the worker on the gate.
		defer func() { cancel(); close(slow.open) }()
		waitUntilGone(t, waitForMark(t, marks))
	})
	if err == nil || !strings.Contains(err.Error(), "exit status 17") {
		t.Fatalf("the probe should have failed on its own exit: %v", err)
	}
	if errors.Is(err, ErrInterrupted) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an exit that came before the context ended was read as an interruption: %v", err)
	}
}
