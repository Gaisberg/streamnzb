//go:build unix

package ffprobe

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitUntilExited returns once the child has exited and not been reaped: its pid is
// still there, and a signal can still be sent to it. Only Linux shows that state (Z)
// in /proc; elsewhere nothing can be polled without reaping, so callers skip there.
func waitUntilExited(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			t.Fatalf("the child cannot be inspected before it is reaped: %v", err)
		}
		// The state is the field after the parenthesised command name.
		if s := string(b); strings.HasPrefix(s[strings.LastIndexByte(s, ')')+1:], " Z") {
			return
		}
	}
	t.Fatal("the child did not exit")
}

// F26: on Unix a child that has exited but not been waited for is a zombie, and a kill
// sent to it succeeds. A successful Kill therefore says nothing about how the process
// ended; the wait status does.
func TestDiedOfKillFollowsTheWaitStatusNotTheKill(t *testing.T) {
	t.Run("an ordinary exit that a late kill reached", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("the exited-but-unreaped state can only be observed through /proc")
		}
		cmd := exec.Command("/bin/sh", "-c", "exit 17")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitUntilExited(t, cmd.Process.Pid)
		killErr := cmd.Process.Kill()
		if killErr != nil {
			t.Fatalf("Linux accepts a kill for a child that has exited but is not reaped, which is the whole premise: %v", killErr)
		}
		var exit *exec.ExitError
		if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 17 {
			t.Fatalf("the child should have exited with status 17 on its own: %v", err)
		}
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !ws.Exited() || ws.Signaled() {
			t.Fatalf("the wait status should be an ordinary exit: %v", cmd.ProcessState)
		}
		if diedOfKill(cmd.ProcessState) {
			t.Fatal("an exit with status 17 was taken for a kill")
		}
	})

	t.Run("a kill", func(t *testing.T) {
		cmd := exec.Command("sleep", "30")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		if cmd.ProcessState == nil {
			t.Fatal("no wait status for a process that was waited for")
		}
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Fatalf("the wait status should show SIGKILL, got %v", cmd.ProcessState)
		}
		if !diedOfKill(cmd.ProcessState) {
			t.Fatalf("a process that died of SIGKILL was not recognised: %v", cmd.ProcessState)
		}
	})

	t.Run("no wait status", func(t *testing.T) {
		if !diedOfKill(nil) {
			t.Fatal("with no status to go on the kill that was sent stands")
		}
	})
}
