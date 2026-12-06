package playback

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/media/unpack"
)

// The test binary doubles as the ffprobe executable: when fakeFFprobeEnv is set it
// answers like ffprobe (stdin in, JSON out) and exits instead of running tests.
// That gives the production quick-probe path a real subprocess without shipping
// or downloading one.
const fakeFFprobeEnv = "STREAMNZB_TEST_FAKE_FFPROBE"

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
	// One segment is as much as any mode here looks at: readiness never waits on a big fixture.
	in, _ := io.ReadAll(io.LimitReader(os.Stdin, 2<<20))
	switch mode {
	case "fail": // an ordinary failure: a non-zero exit with nothing to do with time
		os.Exit(1)
	case "hang": // never answers: only a kill ends it
		time.Sleep(time.Minute)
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
