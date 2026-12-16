package ffprobe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as the ffprobe executable: when fakeEnv is set it answers like
// a probe that took its input and either failed, exited on its own or never answered, then
// exits instead of running tests. A real subprocess without shipping or downloading one.
const (
	fakeEnv   = "STREAMNZB_TEST_FAKE_FFPROBE"
	marksEnv  = "STREAMNZB_TEST_FAKE_FFPROBE_MARKS"
	inputSize = 2 << 20 // all a fake probe takes of its input: one segment, so readiness never waits on a big fixture
)

// asFFprobe is true only for the re-executed binary: the mode is set and ffprobe's own
// "-show_entries" argument is present, so a mode left exported in a shell never turns
// a normal test run into the fake.
func asFFprobe() bool {
	return os.Getenv(fakeEnv) != "" && slices.Contains(os.Args[1:], "-show_entries")
}

func TestMain(m *testing.M) {
	if asFFprobe() {
		mode := os.Getenv(fakeEnv)
		_, _ = io.ReadAll(io.LimitReader(os.Stdin, inputSize))
		// The marker says the input has been delivered, which is when a test may end the run.
		if dir := os.Getenv(marksEnv); dir != "" {
			_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o600)
		}
		switch mode {
		case "fetch-ok": // reads what its loopback URL serves, answers with no video stream and exits 0
			if resp, err := http.Get(os.Args[len(os.Args)-1]); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			_, _ = os.Stdout.WriteString(`{"streams":[],"format":{}}`)
			os.Exit(0)
		case "hang": // never answers: the only way out is a kill
			time.Sleep(time.Minute)
		case "ok": // answers and ends on its own, whatever the input does next
			os.Exit(0)
		case "exit": // ends on its own, whatever the input does next
			os.Exit(17)
		}
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func useFake(t *testing.T, mode string) (exe, marks string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("no test executable to act as ffprobe: %v", err)
	}
	marks = t.TempDir()
	t.Setenv(fakeEnv, mode)
	t.Setenv(marksEnv, marks)
	return exe, marks
}

// waitForMark blocks until the fake has taken its input and returns its pid.
func waitForMark(t *testing.T, dir string) int {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if entries, _ := os.ReadDir(dir); len(entries) > 0 {
			pid, err := strconv.Atoi(entries[0].Name())
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		if time.Now().After(end) {
			t.Fatal("the fake probe never took its input")
		}
	}
}

// errSegment stands for a segment the loader could not deliver; errReader is input that ends with it.
var errSegment = errors.New("ordinary upstream segment read failure")

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// probe runs ProbeStreamWithOptions on its own goroutine and returns what it returned once
// the test, having seen the fake's marker, has done what it wants to the run.
func probe(t *testing.T, ctx context.Context, exe string, in io.Reader, whenReady func()) error {
	t.Helper()
	var err error
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err = ProbeStreamWithOptions(ctx, in, exe, ProbeOptions{QuickHeader: true})
	}()
	// Also when whenReady fails the test (Goexit): the worker is cancelled and joined first.
	defer func() { cancel(); <-done }()
	whenReady()
	<-done
	return err
}

// The errors a probe returns, whole: what a caller can tell from them is what these assert.
// A kill, a deadline that was already past, and the input's own failure beside a kill all say
// the probe was interrupted; the context's error rides along unless the input failed on its
// own (a missing article is not a timeout). An ordinary exit says neither.
func TestProbeReturnsTheCauseOfItsEnd(t *testing.T) {
	body := make([]byte, 1<<20)

	t.Run("killed by its context", func(t *testing.T) {
		exe, marks := useFake(t, "hang")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := probe(t, ctx, exe, bytes.NewReader(body), func() { waitForMark(t, marks); cancel() })
		if !errors.Is(err, ErrInterrupted) || !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the interruption and the context's own error: %v", err)
		}
		if !strings.Contains(err.Error(), "ffprobe execution failed (") {
			t.Fatalf("the process failure is no longer in the message: %v", err)
		}
	})

	t.Run("killed beside a stream error", func(t *testing.T) {
		exe, marks := useFake(t, "hang")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := probe(t, ctx, exe, io.MultiReader(bytes.NewReader(body), errReader{errSegment}), func() { waitForMark(t, marks); cancel() })
		if !errors.Is(err, ErrInterrupted) || !errors.Is(err, errSegment) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the interruption and the stream's error, no context error: %v", err)
		}
	})

	t.Run("deadline already past", func(t *testing.T) {
		exe, _ := useFake(t, "hang") // never started: the context is done first
		ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
		defer cancel()
		err := probe(t, ctx, exe, bytes.NewReader(body), func() {})
		if !errors.Is(err, ErrInterrupted) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the interruption and the deadline: %v", err)
		}
	})

	t.Run("ordinary failure", func(t *testing.T) {
		exe, _ := useFake(t, "fail")
		err := probe(t, context.Background(), exe, bytes.NewReader(body), func() {})
		if err == nil || !strings.Contains(err.Error(), "exit status 1") ||
			errors.Is(err, ErrInterrupted) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("an exit status is no interruption: %v", err)
		}
	})

	t.Run("ordinary failure beside a stream error", func(t *testing.T) {
		exe, _ := useFake(t, "fail")
		err := probe(t, context.Background(), exe, io.MultiReader(bytes.NewReader(body), errReader{errSegment}), func() {})
		if !errors.Is(err, errSegment) || errors.Is(err, ErrInterrupted) || errors.Is(err, context.Canceled) {
			t.Fatalf("want the stream's error alone: %v", err)
		}
	})
}

// cutShort decides which of those errors is returned. The process state is a real one,
// the exit of a fake that ended with status 17 and was waited for, so nothing here depends
// on timing: the question is only what is made of a context that is done when Run returns.
func TestCutShortIsNotJustAContextThatIsDone(t *testing.T) {
	exe, _ := useFake(t, "exit")
	failed := exec.Command(exe, "-show_entries")
	runErr := failed.Run()
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("the fake should have exited with status 17 on its own: %v", runErr)
	}
	useFake(t, "ok")
	answered := exec.Command(exe, "-show_entries")
	if err := answered.Run(); err != nil {
		t.Fatalf("the fake should have exited with status 0 on its own: %v", err)
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	for _, tc := range []struct {
		name string
		err  error
		sent bool
		ps   *os.ProcessState
		want bool
		skip bool
	}{
		{"an ordinary exit after the deadline passed (F24)", runErr, false, failed.ProcessState, false, false},
		{"an ordinary exit under a live context", runErr, false, failed.ProcessState, false, false},
		// F26: Linux accepts a kill for a child that has exited but is not reaped, so a kill
		// that was sent proves nothing; Windows has no signal status and treats it as proof.
		{"a late kill that reached an exited child (F26)", runErr, true, failed.ProcessState, false, runtime.GOOS == "windows"},
		// Run returns the context's error for a child that exited with status 0, because the
		// kill or the input copy reported it; the process itself was not cut short.
		{"a late kill that reached a child that had answered", expired.Err(), true, answered.ProcessState, false, runtime.GOOS == "windows"},
		{"the input copy failed with the context's error after an answer", expired.Err(), false, answered.ProcessState, false, false},
		{"never started, the context was done", expired.Err(), false, nil, true, false},
		{"no error", nil, false, failed.ProcessState, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skip {
				t.Skip("Windows treats a sent kill as proof")
			}
			if got := cutShort(expired, tc.err, tc.sent, tc.ps); got != tc.want {
				t.Fatalf("cutShort = %v, want %v", got, tc.want)
			}
		})
	}
}
