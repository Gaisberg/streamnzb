package decode

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"syscall"
	"testing"
)

// failAfter yields the first n bytes of its source and then fails as a dropped
// connection does.
type failAfter struct {
	src []byte
	n   int
	err error
}

func (f *failAfter) Read(p []byte) (int, error) {
	if f.n == 0 {
		return 0, f.err
	}
	n := copy(p, f.src[:min(len(p), f.n)])
	f.src, f.n = f.src[n:], f.n-n
	return n, nil
}

// A connection that resets mid-article is a failure to read, not damage: the
// decoder words it as a bad article, but the transport's error must be the one
// returned, and it must never type as corruption (which retires the copy,
// persists a bad-release verdict and reports it).
func TestTransportFailureMidArticleIsNotCorruption(t *testing.T) {
	wire := yencArticle(t, bytes.Repeat([]byte("payload "), 4096))
	reset := &netErr{syscall.ECONNRESET}
	for _, cut := range []int{len(wire) / 3, len(wire) * 9 / 10} {
		_, err := DecodeToBytes(&failAfter{src: wire, n: cut, err: reset})
		if err == nil || !errors.Is(err, reset) {
			t.Fatalf("cut at %d: err = %v, want the transport error", cut, err)
		}
		if IsCorrupt(err) || errors.Is(err, ErrCorrupt) {
			t.Fatalf("cut at %d: a connection reset was typed as corruption: %v", cut, err)
		}
	}
	// io.ErrUnexpectedEOF from the reader is a transport truncation as well.
	if _, err := DecodeToBytes(&failAfter{src: wire, n: len(wire) / 2, err: io.ErrUnexpectedEOF}); errors.Is(err, ErrCorrupt) {
		t.Fatalf("a truncated read was typed as corruption: %v", err)
	}
}

type netErr struct{ error }

func (e *netErr) Unwrap() error { return e.error }

// The positive control: a body that ends cleanly with a failing checksum is
// damaged, and stays definitive.
func TestChecksumFailureOnACleanBodyStaysCorruption(t *testing.T) {
	wire := yencArticle(t, bytes.Repeat([]byte("payload "), 4096))
	re := regexp.MustCompile(`crc32=[0-9a-fA-F]+`)
	if !re.Match(wire) {
		t.Skip("encoder emitted no crc32 to break")
	}
	_, err := DecodeToBytes(bytes.NewReader(re.ReplaceAll(wire, []byte("crc32=deadbeef"))))
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt for a genuine checksum failure", err)
	}
}
