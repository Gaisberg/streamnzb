package ffprobe

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// probeStreamServer serves one io.ReadSeeker over a loopback HTTP listener so
// ffprobe can probe it as a seekable input. A pipe forces ffprobe to read
// strictly forward, which makes moov-at-end MP4/MOV unprobeable and pays for
// the whole -probesize window even when the header is tiny; over ranges it
// fetches exactly the boxes it needs.
//
// The listener binds 127.0.0.1 on an ephemeral port and answers only a
// random-token path, so nothing else on the host can fetch the stream during
// the probe window.
//
// Every response is a section reader over ReadAt, which takes the seeker's
// lock for one read only. No handler holds the seeker for a whole response:
// ffmpeg's http seek opens the new connection before closing the old one,
// and a handler that kept the seeker while blocked writing to the abandoned
// connection would deadlock that seek. Answering open-ended ranges in short
// chunks instead is not an option — ffmpeg reads the end of a 206 as the end
// of the file and stops there, so a probe would see only the chunk.
type probeStreamServer struct {
	ln   net.Listener
	srv  *http.Server
	path string
	size int64

	mu     sync.Mutex // guards rs, pos and closed; held for one ReadAt at a time
	rs     io.ReadSeeker
	pos    int64
	closed bool

	errMu   sync.Mutex
	lastErr error
}

var errProbeServerClosed = errors.New("probe stream server closed")

func newProbeStreamServer(rs io.ReadSeeker) (*probeStreamServer, error) {
	size, err := rs.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	// Rewind at once: a caller whose listener fails falls back to a pipe and
	// reads the stream from where it is.
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		_ = ln.Close()
		return nil, err
	}
	s := &probeStreamServer{
		rs:   rs,
		pos:  0,
		size: size,
		ln:   ln,
		path: "/" + hex.EncodeToString(token[:]),
	}
	s.srv = &http.Server{Handler: http.HandlerFunc(s.handle)}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

func (s *probeStreamServer) URL() string {
	return fmt.Sprintf("http://%s%s", s.ln.Addr().String(), s.path)
}

// probeWriteStallBudget is how long one Write to ffprobe may sit on a full
// socket before the handler gives up on that connection. Since no handler
// holds the seeker across a write, this only bounds how long an abandoned
// connection's handler lingers.
var probeWriteStallBudget = 3 * time.Second

func (s *probeStreamServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != s.path {
		http.NotFound(w, r)
		return
	}
	// Explicit type skips ServeContent's sniffing read; ffprobe identifies the
	// container from content, not the header.
	w.Header().Set("Content-Type", "application/octet-stream")
	dw := &stallGuardedWriter{w: w, rc: http.NewResponseController(w)}
	http.ServeContent(dw, r, "", time.Time{}, io.NewSectionReader(s, 0, s.size))
}

// ReadAt reads from the shared seeker under its lock. It seeks only when the
// request is not where the previous read left off, so a sequential response
// reads the stream without disturbing its read-ahead.
func (s *probeStreamServer) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, errProbeServerClosed
	}
	if off != s.pos {
		if _, err := s.rs.Seek(off, io.SeekStart); err != nil {
			s.recordErr(err)
			return 0, err
		}
		s.pos = off
	}
	n, err := io.ReadFull(s.rs, p)
	s.pos += int64(n)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	s.recordErr(err)
	return n, err
}

// stallGuardedWriter arms a fresh write deadline before every Write, so a
// connection whose client stopped reading fails within probeWriteStallBudget.
type stallGuardedWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func (g *stallGuardedWriter) Header() http.Header { return g.w.Header() }

func (g *stallGuardedWriter) WriteHeader(code int) { g.w.WriteHeader(code) }

func (g *stallGuardedWriter) Write(p []byte) (int, error) {
	_ = g.rc.SetWriteDeadline(time.Now().Add(probeWriteStallBudget))
	return g.w.Write(p)
}

// recordErr keeps the underlying stream's failure so it survives ffprobe's
// opaque non-zero exit, exactly like recordingReader does on the pipe path.
func (s *probeStreamServer) recordErr(err error) {
	if err == nil || err == io.EOF {
		return
	}
	s.errMu.Lock()
	if s.lastErr == nil {
		s.lastErr = err
	}
	s.errMu.Unlock()
}

func (s *probeStreamServer) LastErr() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.lastErr
}

// Close stops the listener and its connections, waits out any read still
// holding the seeker, and refuses the reads of handlers that have not noticed
// yet, so the caller can rewind the stream without racing.
func (s *probeStreamServer) Close() error {
	err := s.srv.Close()
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return err
}
