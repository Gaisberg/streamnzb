package rar

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
)

// errReader returns its prefix, then err.
type errReader struct {
	data []byte
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

var (
	errInconclusive = errors.New("segment retrieval inconclusive")
	errCorrupt      = errors.New("typed corruption")
)

// Only the reader's own bare end of file says "no RAR signature here"; a retrieval
// failure that merely wraps or joins an EOF keeps its identity.
func TestSignatureReadKeepsRetrievalFailuresThatWrapEOF(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		noSig  bool
		wantIs error
	}{
		{"bare EOF", io.EOF, true, nil},
		{"bare unexpected EOF", io.ErrUnexpectedEOF, true, io.ErrUnexpectedEOF},
		{"wrapped EOF with inconclusive", fmt.Errorf("fetch: %w: %w", errInconclusive, io.EOF), false, errInconclusive},
		{"joined EOF and retrieval failure", errors.Join(io.EOF, errInconclusive), false, errInconclusive},
		{"deadline", fmt.Errorf("read: %w", context.DeadlineExceeded), false, context.DeadlineExceeded},
		{"deadline wrapping EOF", fmt.Errorf("read: %w: %w", context.DeadlineExceeded, io.EOF), false, context.DeadlineExceeded},
		{"typed corruption", fmt.Errorf("decode: %w", errCorrupt), false, errCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newBufVolumeReader(&errReader{err: tc.err}, 0)
			if err == nil {
				t.Fatal("expected a failure")
			}
			// With no byte read at all, an unexpected EOF is returned as it always was
			// (the unpack layer counts it as truncation evidence); it is the cut-off
			// signature below that becomes "no signature".
			if tc.err != io.ErrUnexpectedEOF && errors.Is(err, ErrNoSig) != tc.noSig {
				t.Fatalf("ErrNoSig = %v, want %v (%v)", errors.Is(err, ErrNoSig), tc.noSig, err)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("the cause was lost: %v", err)
			}
			// The same through a signature cut off mid-way by the failure.
			_, err = newBufVolumeReader(&errReader{data: []byte("Rar"), err: tc.err}, 0)
			if errors.Is(err, ErrNoSig) != tc.noSig {
				t.Fatalf("after a partial signature: ErrNoSig = %v, want %v (%v)", errors.Is(err, ErrNoSig), tc.noSig, err)
			}
		})
	}
	t.Run("fully readable invalid bytes", func(t *testing.T) {
		if _, err := newBufVolumeReader(bytes.NewReader(bytes.Repeat([]byte("x"), 4096)), 0); !errors.Is(err, ErrNoSig) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("valid signature", func(t *testing.T) {
		data := append([]byte("Rar!\x1A\x07\x01\x00"), make([]byte, 64)...)
		if _, err := newBufVolumeReader(bytes.NewReader(data), 0); err != nil {
			t.Fatalf("%v", err)
		}
	})
}

// withErrReader returns its bytes together with err in one Read, then a bare EOF
// forever: the shape of a retrieval failure that arrives beside partial data.
type withErrReader struct {
	data []byte
	err  error
	done bool
}

func (r *withErrReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, r.data)
	return n, r.err
}

// A pending error that arrived beside part of the signature is consumed before the
// reader is asked for more, so a following bare EOF cannot turn it into "no signature".
func TestPendingErrorBesideAPartialSignatureKeepsItsCause(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  string
		err   error
		noSig bool
		is    error
	}{
		{"inconclusive", "Rar", errInconclusive, false, errInconclusive},
		{"deadline", "Rar", context.DeadlineExceeded, false, context.DeadlineExceeded},
		{"cancellation", "Rar", context.Canceled, false, context.Canceled},
		{"typed corruption", "Rar", errCorrupt, false, errCorrupt},
		{"verified absence", "Rar!", fmt.Errorf("article: %w", errMissing), false, errMissing},
		{"ordinary truncated signature", "Rar", io.EOF, true, nil},
		{"ordinary truncated unexpected EOF", "Rar", io.ErrUnexpectedEOF, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newBufVolumeReader(&withErrReader{data: []byte(tc.data), err: tc.err}, 0)
			if err == nil {
				t.Fatal("expected a failure")
			}
			if errors.Is(err, ErrNoSig) != tc.noSig {
				t.Fatalf("ErrNoSig = %v, want %v (%v)", errors.Is(err, ErrNoSig), tc.noSig, err)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("the cause was lost: %v", err)
			}
		})
	}
	t.Run("complete signature with an error", func(t *testing.T) {
		r := &withErrReader{data: []byte("Rar!\x1A\x07\x01\x00"), err: errInconclusive}
		br, err := newBufVolumeReader(r, 0)
		if err != nil {
			t.Fatalf("a complete signature must be recognized: %v", err)
		}
		if _, err := br.ReadByte(); !errors.Is(err, errInconclusive) {
			t.Fatalf("the pending error must surface afterwards: %v", err)
		}
	})
	t.Run("signature split across successful reads", func(t *testing.T) {
		data := append([]byte("Rar!\x1A\x07\x01\x00"), make([]byte, 16)...)
		if _, err := newBufVolumeReader(&oneByteReader{data: data}, 0); err != nil {
			t.Fatalf("%v", err)
		}
	})
}

var errMissing = errors.New("article missing everywhere")

type oneByteReader struct{ data []byte }

func (r *oneByteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return 1, nil
}
