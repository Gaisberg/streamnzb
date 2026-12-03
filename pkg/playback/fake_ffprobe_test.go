package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/media/ffprobe"
	"streamnzb/pkg/media/unpack"
)

// The test binary doubles as the ffprobe executable: when fakeFFprobeEnv is set it
// answers like ffprobe (stdin in, JSON out) and exits instead of running tests.
// That gives the production quick-probe path a real subprocess without shipping
// or downloading one.
const fakeFFprobeEnv = "STREAMNZB_TEST_FAKE_FFPROBE"

// fakeFFprobeMarkEnv names a directory where the "hang" mode leaves one file, named
// for its process, once it has read the input it was given.
const fakeFFprobeMarkEnv = "STREAMNZB_TEST_FAKE_FFPROBE_MARKS"

// asFFprobe is true only for the re-executed binary: the flag is set and ffprobe's
// own "-show_entries" argument is present. A flag left exported in a shell, with the
// binary run directly or by go test, therefore never turns the tests into ffprobe.
func asFFprobe() bool {
	return os.Getenv(fakeFFprobeEnv) != "" && slices.Contains(os.Args[1:], "-show_entries")
}

func TestMain(m *testing.M) {
	if asFFprobe() {
		mode := os.Getenv(fakeFFprobeEnv)
		runFakeFFprobe(mode)
	}
	os.Exit(m.Run())
}

func runFakeFFprobe(mode string) {
	switch mode {
	case "hang":
		hangLikeAWedgedProbe()
	case "exit":
		exitLikeAFailedProbe()
	}
	// One segment is as much as any mode here looks at; reading the whole of an 80 MB
	// input would make a loaded machine slower than the deadlines the tests wait out.
	in, _ := io.ReadAll(io.LimitReader(os.Stdin, slowChunk))
	switch mode {
	case "fail": // an ordinary failure: a non-zero exit with nothing to do with time
		os.Exit(1)
	case "inconclusive":
		fmt.Print(`{"streams":[],"format":{}}`)
	case "duration":
		fmt.Print(`{"streams":[],"format":{"duration":"5"}}`)
	case "force":
		if !slices.Contains(os.Args, "-count_frames") {
			os.Exit(3)
		}
		fmt.Print(`{"streams":[],"format":{"duration":"5"}}`)
	default: // "late": sees video only once the whole stream has arrived
		if !bytes.Contains(in, []byte("late video track")) {
			os.Exit(1)
		}
		fmt.Print(`{"streams":[{"codec_type":"video","codec_name":"h264"}],"format":{"duration":"5"}}`)
	}
	os.Exit(0)
}

func useFakeFFprobe(t *testing.T, mode string) { t.Setenv(fakeFFprobeEnv, mode) }

func fakeFFprobePath(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Skipf("no test executable to act as ffprobe: %v", err)
	}
	return path
}

// The validation options keep their meaning: this is the compatibility ground the
// F15 fix has to leave alone.
func TestFFprobeValidationOptionsKeepTheirBehaviour(t *testing.T) {
	for _, tc := range []struct {
		name, mode, text    string
		strict, force, fail bool
	}{
		{"permissive passes an inconclusive probe", "inconclusive", "", false, false, false},
		{"strict alone keeps the inconclusive branch", "inconclusive", "", true, false, false},
		{"ingest rejects an inconclusive probe", "inconclusive", "no video track and no container duration", true, false, true},
		{"strict rejects a duration without video", "duration", "no decodable video stream", true, false, false},
		{"forced decode rejects it too", "force", "could not decode any video frames", true, true, false},
		{"force alone keeps the inconclusive branch", "inconclusive", "", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFFprobe(t, tc.mode)
			res, err := unpack.ValidateMediaStreamWithOptions(context.Background(), nopSeekCloser{bytes.NewReader(nil)}, "file.mkv",
				fakeFFprobePath(t), unpack.ValidateOptions{QuickHeader: true, StrictFFprobe: tc.strict, ForceDecode: tc.force, FailInconclusive: tc.fail})
			if res == nil || (tc.text == "") != (err == nil) || (tc.text != "" && !strings.Contains(err.Error(), tc.text)) {
				t.Fatalf("result %v, error %v, want %q", res, err, tc.text)
			}
		})
	}
}

// slowChunk is one segment of the releases whose second segment is slow to arrive.
const slowChunk = 2 << 20

// exitLikeAFailedProbe takes the first segment, then ends on its own with status 17 well
// before any deadline. The caller's copy of the rest of the input is another matter.
func exitLikeAFailedProbe() {
	if _, err := io.ReadFull(os.Stdin, make([]byte, slowChunk)); err != nil {
		os.Exit(3)
	}
	time.Sleep(300 * time.Millisecond) // the copy has moved on to the slow segment
	if dir := os.Getenv(fakeFFprobeMarkEnv); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o600)
	}
	os.Exit(17)
}

// hangLikeAWedgedProbe takes the first segment of its input (or what there is of it before
// the end or the error that ends it), says so, and never answers: the only way out is
// the kill its caller's deadline sends. The segment boundary is all it needs: the marker
// sits well inside it, and the copy of the next segment is what the input's own failure,
// where a test scripts one, is read from. Draining more only makes the report late.
func hangLikeAWedgedProbe() {
	in, _ := io.ReadAll(io.LimitReader(os.Stdin, slowChunk))
	if !bytes.Contains(in, []byte("late video track")) {
		os.Exit(3)
	}
	if dir := os.Getenv(fakeFFprobeMarkEnv); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o600)
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

// What ProbeStreamWithOptions says about its own deadline, with no wait for the real
// one: a parent deadline reaches the same kill, and the error must say "interrupted"
// without claiming a context identity that callers classify, and an ordinary failure
// must say nothing of the kind.
func TestFFprobeKilledByItsContextReportsTheInterruption(t *testing.T) {
	body := make([]byte, 1<<20)
	copy(body[unpack.ProbeSize:], "late video track")

	t.Run("killed", func(t *testing.T) {
		useFakeFFprobe(t, "hang")
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		_, err := ffprobe.ProbeStreamWithOptions(ctx, bytes.NewReader(body), fakeFFprobePath(t), ffprobe.ProbeOptions{QuickHeader: true})
		if !errors.Is(err, ffprobe.ErrInterrupted) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want ErrInterrupted and no context identity, got %v", err)
		}
		if !strings.Contains(err.Error(), "ffprobe execution failed (") {
			t.Fatalf("the process failure is no longer in the message: %v", err)
		}
	})

	// F25: the probe is killed by its own deadline after the input also failed on its own.
	// Both causes stay in the error.
	t.Run("killed after a stream error", func(t *testing.T) {
		useFakeFFprobe(t, "hang")
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		in := io.MultiReader(bytes.NewReader(body), errReader{errSegment})
		_, err := ffprobe.ProbeStreamWithOptions(ctx, in, fakeFFprobePath(t), ffprobe.ProbeOptions{QuickHeader: true})
		if !errors.Is(err, ffprobe.ErrInterrupted) || !errors.Is(err, errSegment) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the interruption and the stream error, no context identity: %v", err)
		}
	})

	t.Run("ordinary failure beside a stream error", func(t *testing.T) {
		useFakeFFprobe(t, "fail")
		in := io.MultiReader(bytes.NewReader(body), errReader{errSegment})
		_, err := ffprobe.ProbeStreamWithOptions(context.Background(), in, fakeFFprobePath(t), ffprobe.ProbeOptions{QuickHeader: true})
		if !errors.Is(err, errSegment) || errors.Is(err, ffprobe.ErrInterrupted) {
			t.Fatalf("want the stream error alone: %v", err)
		}
	})

	t.Run("ordinary failure", func(t *testing.T) {
		useFakeFFprobe(t, "fail")
		_, err := ffprobe.ProbeStreamWithOptions(context.Background(), bytes.NewReader(body), fakeFFprobePath(t), ffprobe.ProbeOptions{QuickHeader: true})
		if err == nil || errors.Is(err, ffprobe.ErrInterrupted) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("an exit status is no interruption: %v", err)
		}
	})
}

// stallingReader hands over its data, then makes the next read wait: input that is
// healthy but slow, while the probe has long since ended on its own.
type stallingReader struct {
	data  []byte
	stall time.Duration
	n     int
}

func (r *stallingReader) Read(p []byte) (int, error) {
	if r.n < len(r.data) {
		n := copy(p, r.data[r.n:])
		r.n += n
		return n, nil
	}
	if r.n == len(r.data) {
		r.n++
		time.Sleep(r.stall)
		p[0] = 1
		return 1, nil
	}
	return 0, io.EOF
}

// F24: the probe exits with status 17 at once, and Run then waits out the copy of a
// slow input, which finishes after the context is already done. Nothing killed the
// process, so the exit status stays an ordinary failure.
func TestFFprobeOrdinaryExitIsNotAnInterruptionWhateverTheCopyDoes(t *testing.T) {
	useFakeFFprobe(t, "exit")
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	_, err := ffprobe.ProbeStreamWithOptions(ctx, &stallingReader{data: make([]byte, slowChunk), stall: time.Second}, fakeFFprobePath(t), ffprobe.ProbeOptions{QuickHeader: true})
	if ctx.Err() == nil {
		t.Fatal("the context should be done by the time the copy ends")
	}
	if err == nil || errors.Is(err, ffprobe.ErrInterrupted) || !strings.Contains(err.Error(), "exit status 17") {
		t.Fatalf("an exit nobody forced was called an interruption: %v", err)
	}
}

// errSegment stands for a segment the loader could not deliver; errReader is input that ends with it.
var errSegment = errors.New("ordinary upstream segment read failure")

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
