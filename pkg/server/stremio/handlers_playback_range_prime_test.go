package stremio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"streamnzb/pkg/media/decode"
	"testing"

	"streamnzb/pkg/media/unpack"
)

// primeTestStream answers the priming read with a canned outcome and records the
// offset it was asked to start from.
type primeTestStream struct {
	size      int64
	readErr   error
	offset    int64
	seekCalls []int64
	readCalls int
}

func (s *primeTestStream) Read(p []byte) (int, error) {
	s.readCalls++
	if s.readErr != nil {
		return 0, s.readErr
	}
	if s.offset >= s.size {
		return 0, io.EOF
	}
	n := copy(p, make([]byte, 1))
	s.offset += int64(n)
	return n, nil
}

func (s *primeTestStream) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("unexpected whence")
	}
	s.seekCalls = append(s.seekCalls, offset)
	s.offset = offset
	return offset, nil
}

func missingArticleErr() error {
	return fmt.Errorf("segment unavailable: %w: %w", unpack.ErrSegmentMissing, &textproto.Error{Code: 430, Msg: "No Such Article"})
}

func TestPrimeRangeStartSurfacesAnUnservableRange(t *testing.T) {
	stream := &primeTestStream{size: 4096, readErr: missingArticleErr()}

	err := primeRangeStart(stream, "bytes=1024-", stream.size)
	if !isFatalStreamErr(err) {
		t.Fatalf("primeRangeStart err = %v, want a fatal stream error", err)
	}
	if len(stream.seekCalls) == 0 || stream.seekCalls[0] != 1024 {
		t.Fatalf("primed from %v, want the range start 1024", stream.seekCalls)
	}
}

func TestPrimeRangeStartPassesAServableRange(t *testing.T) {
	stream := &primeTestStream{size: 4096}

	if err := primeRangeStart(stream, "bytes=2048-4095", stream.size); err != nil {
		t.Fatalf("primeRangeStart returned error: %v", err)
	}
	if stream.readCalls != 1 {
		t.Fatalf("read %d times, want exactly one primed byte", stream.readCalls)
	}
	// The stream must be handed back rewound: ServeContent sizes it from a seek
	// to the end and then re-seeks itself, so a primed offset must not leak.
	if got := stream.seekCalls[len(stream.seekCalls)-1]; got != 0 {
		t.Fatalf("stream left at offset %d, want it rewound to 0", got)
	}
}

// Ranges http.ServeContent answers from the size alone are never read: it
// answers 416 for them, whatever the stream would say.
func TestPrimeRangeStartSkipsRangesServeContentAnswersAlone(t *testing.T) {
	for name, rangeHeader := range map[string]string{
		"past EOF":                "bytes=8192-",
		"malformed tail":          "bytes=2048-nope",
		"malformed start":         "bytes=abc-",
		"inverted":                "bytes=100-50",
		"suffix longer than zero": "bytes=-0",
		"unsatisfiable multi":     "bytes=8192-9000,9001-9100",
		"not the bytes unit":      "items=0-10",
	} {
		t.Run(name, func(t *testing.T) {
			stream := &primeTestStream{size: 4096, readErr: missingArticleErr()}
			if err := primeRangeStart(stream, rangeHeader, stream.size); err != nil {
				t.Fatalf("primeRangeStart returned error: %v", err)
			}
			if stream.readCalls != 0 || len(stream.seekCalls) != 0 {
				t.Fatalf("the stream was touched (%d reads, seeks %v) for a range ServeContent answers alone", stream.readCalls, stream.seekCalls)
			}
		})
	}
}

// Every range ServeContent will read is primed at the first byte it will send,
// which is the standard library's own answer: suffix and multipart included.
func TestPrimeRangeStartPrimesTheFirstByteServeContentWouldSend(t *testing.T) {
	const size = int64(4096)
	for name, tc := range map[string]struct {
		rangeHeader string
		want        int64
	}{
		"no range":                           {"", 0},
		"open ended":                         {"bytes=1024-", 1024},
		"bounded":                            {"bytes=2048-4095", 2048},
		"suffix":                             {"bytes=-500", size - 500},
		"suffix longer than the file":        {"bytes=-9999", 0},
		"multipart starts at the first part": {"bytes=100-199,0-9", 100},
		"multipart whose first part is past EOF is trimmed": {"bytes=9000-9100,200-299", 200},
	} {
		t.Run(name, func(t *testing.T) {
			stream := &primeTestStream{size: size}
			if err := primeRangeStart(stream, tc.rangeHeader, size); err != nil {
				t.Fatalf("primeRangeStart: %v", err)
			}
			if stream.readCalls != 1 || len(stream.seekCalls) == 0 || stream.seekCalls[0] != tc.want {
				t.Fatalf("primed %d times from %v, want one read at %d", stream.readCalls, stream.seekCalls, tc.want)
			}
		})
	}
}

// A retrieval failure that happens to wrap io.EOF is a failure, not the end of
// the file: it must reach the caller before a 206 does.
func TestPrimeRangeStartDoesNotMistakeAWrappedEOFForTheEnd(t *testing.T) {
	wrapped := fmt.Errorf("%w: read segment: %w", unpack.ErrSegmentInconclusive, io.EOF)
	for _, rangeHeader := range []string{"", "bytes=1024-", "bytes=-500", "bytes=0-9,100-109"} {
		stream := &primeTestStream{size: 4096, readErr: wrapped}
		err := primeRangeStart(stream, rangeHeader, stream.size)
		if !isInconclusiveRetrievalErr(err) {
			t.Fatalf("range %q: primeRangeStart = %v, want the inconclusive retrieval error", rangeHeader, err)
		}
	}
}

func TestPrimeRangeStartTreatsEOFAsServable(t *testing.T) {
	stream := &primeTestStream{size: 4096, readErr: io.EOF}

	if err := primeRangeStart(stream, "", stream.size); err != nil {
		t.Fatalf("primeRangeStart returned error: %v", err)
	}
}

func TestIsFatalStreamErrSeparatesVerdictsFromBlips(t *testing.T) {
	fatal := map[string]error{
		"missing article": missingArticleErr(),
		"corrupt data":    fmt.Errorf("read: %w", decode.ErrCorrupt),
		"past zero-fill":  fmt.Errorf("too many failed segments: %w", unpack.ErrTooManyZeroFills),
	}
	for name, err := range fatal {
		if !isFatalStreamErr(err) {
			t.Fatalf("%s: isFatalStreamErr = false, want true", name)
		}
	}

	inconclusive := map[string]error{
		"none":      nil,
		"canceled":  context.Canceled,
		"deadline":  context.DeadlineExceeded,
		"transient": errors.New("connection reset by peer"),
	}
	for name, err := range inconclusive {
		if isFatalStreamErr(err) {
			t.Fatalf("%s: isFatalStreamErr = true, want false", name)
		}
	}
}
