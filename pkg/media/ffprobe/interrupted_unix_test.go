//go:build unix

package ffprobe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// gated is input whose next read waits for the test and then fails with err: the copy of
// it is what Run is still waiting for once the probe has exited.
type gated struct {
	open chan struct{}
	err  error
}

func (g gated) Read([]byte) (int, error) { <-g.open; return 0, g.err }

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

// F24, whole: the probe ends on its own, the context ends only afterwards (the test waits
// until the process is gone), and the command is still waiting for the slow input. Run
// returns with the context done, yet nothing was interrupted: the error is the ordinary
// one it would be in the fast case, with no marker beside it. That holds when the probe
// failed (status 17, the input then ends normally) and when it answered (status 0, the
// input's own read then fails with the context's error, which Run reports).
func TestOrdinaryExitBeforeTheContextEndsIsNotAnInterruption(t *testing.T) {
	for _, tc := range []struct {
		name, mode, want string
		inputErr         error
	}{
		{"failed", "exit", "exit status 17", io.EOF},
		{"answered", "ok", "context canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, marks := useFake(t, tc.mode)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			slow := gated{make(chan struct{}), tc.inputErr}
			in := io.MultiReader(bytes.NewReader(make([]byte, inputSize)), slow)

			err := probe(t, ctx, exe, in, func() {
				// Released whatever the polling does, so a failed wait cannot strand the worker on the gate.
				defer func() { cancel(); close(slow.open) }()
				waitUntilGone(t, waitForMark(t, marks))
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the probe should have failed with %q: %v", tc.want, err)
			}
			if errors.Is(err, ErrInterrupted) {
				t.Fatalf("an exit that came before the context ended was read as an interruption: %v", err)
			}
			if tc.inputErr == io.EOF && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				t.Fatalf("an ordinary failure carries a context error: %v", err)
			}
		})
	}
}

// A child that has already exited with status 0 but is not reaped accepts the kill. The
// cancellation must not turn that answer into the context's error: Wait reports how the
// process ended, and only a kill that really landed shows in the wait status. The test
// waits until the kill was sent before it waits for the child, so the order is fixed.
func TestKillThatReachesAnAnsweredChildLeavesItsExit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the exited-but-unreaped state can only be observed through /proc")
	}
	exe, _ := useFake(t, "ok")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-show_entries")
	var sent atomic.Bool
	killed := make(chan struct{})
	cmd.Cancel = func() error { defer close(killed); return killForContext(cmd.Process, &sent) }
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitUntilExited(t, cmd.Process.Pid)
	cancel()
	<-killed

	err := cmd.Wait()
	if !sent.Load() {
		t.Fatal("the kill was never sent, so nothing here was exercised")
	}
	if err != nil || !cmd.ProcessState.Success() {
		t.Fatalf("the child's own exit was replaced: %v (%v)", err, cmd.ProcessState)
	}
}
