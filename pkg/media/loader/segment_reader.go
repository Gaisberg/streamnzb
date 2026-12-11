package loader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/media/ebml"
)

// DefaultReadAhead is how many segments ahead of the current read position
// the reader will pre-download using parallel connections. This warms the
// pool-level segment cache so subsequent Read calls don't block on I/O.
const DefaultReadAhead = 8

type SegmentReader struct {
	file    *File
	ctx     context.Context
	cancel  context.CancelFunc
	traceID uint64

	mu               sync.Mutex
	segIdx           int
	segOff           int64
	offset           int64
	closed           bool
	readAheadSize    int
	readAheadCtx     context.Context
	readAheadCancel  context.CancelFunc
	lastReadAheadSeg int // last segment index we triggered read-ahead from (-1 = none)
	// raWinFrom/raWinTo is the window this reader most recently asked
	// read-ahead to cover. When a READ establishes a disjoint new window the
	// old one is provably abandoned and its fetches are cancelled; seeks alone
	// never cancel, because ServeContent seeks to EOF and back on every
	// request before reading a byte.
	raWinFrom int
	raWinTo   int

	currentSegIdx int    // cached segment index (-1 if invalid)
	currentData   []byte // cached data slice for currentSegIdx
}

var liveSegmentReaders atomic.Int64
var nextSegmentReaderID atomic.Uint64
var liveSegmentReaderRegistry sync.Map

func LiveSegmentReaders() int64 {
	return liveSegmentReaders.Load()
}

func LiveSegmentReaderDetails() []string {
	details := make([]string, 0)
	liveSegmentReaderRegistry.Range(func(_, value any) bool {
		r, ok := value.(*SegmentReader)
		if !ok || r == nil {
			return true
		}
		details = append(details, r.traceDetail())
		return true
	})
	sort.Strings(details)
	return details
}

func NewSegmentReaderWithReadAhead(parent context.Context, f *File, startOffset int64, readAhead int) *SegmentReader {
	sr := newSegmentReader(parent, f, startOffset)
	if readAhead > 0 {
		sr.readAheadSize = readAhead
	}
	return sr
}

func NewSegmentReader(parent context.Context, f *File, startOffset int64) *SegmentReader {
	return newSegmentReader(parent, f, startOffset)
}

func newSegmentReader(parent context.Context, f *File, startOffset int64) *SegmentReader {
	if parent == nil {
		parent = context.Background()
	}

	ctx, cancel := context.WithCancel(parent)
	raCtx, raCancel := context.WithCancel(ctx)
	sr := &SegmentReader{
		file:             f,
		ctx:              ctx,
		cancel:           cancel,
		traceID:          nextSegmentReaderID.Add(1),
		offset:           startOffset,
		readAheadSize:    DefaultReadAhead,
		readAheadCtx:     raCtx,
		readAheadCancel:  raCancel,
		lastReadAheadSeg: -1,
		currentSegIdx:    -1,
	}

	idx := f.FindSegmentIndex(startOffset)
	if idx == -1 {
		if startOffset >= f.Size() {
			sr.segIdx = len(f.segments)
		} else {
			sr.segIdx = 0
		}
	} else {
		sr.segIdx = idx
		sr.segOff = startOffset - f.segments[idx].StartOffset
	}

	liveSegmentReaders.Add(1)
	liveSegmentReaderRegistry.Store(sr.traceID, sr)

	return sr
}

func (r *SegmentReader) traceDetail() string {
	r.mu.Lock()
	id := r.traceID
	segIdx := r.segIdx
	segOff := r.segOff
	offset := r.offset
	closed := r.closed
	r.mu.Unlock()

	sessionID := "unknown"
	fileName := ""
	if r.file != nil {
		fileName = r.file.Name()
		if ownerID := r.file.OwnerSessionID(); ownerID != "" {
			sessionID = ownerID
		}
	}

	return fmt.Sprintf("id=%d session=%s file=%q offset=%d seg=%d seg_off=%d closed=%t", id, sessionID, fileName, offset, segIdx, segOff, closed)
}

func (r *SegmentReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	// Return available bytes before waiting for another article. HTTP copying
	// can write this segment's tail while read-ahead fetches the next one;
	// filling p here stalls those bytes behind the next network round trip.
	return r.readInto(p)
}

func (r *SegmentReader) readInto(p []byte) (int, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	if r.segIdx >= len(r.file.segments) || r.offset >= r.file.Size() {
		r.logEOFBeforeVirtualSize()
		r.mu.Unlock()
		return 0, io.EOF
	}
	segIdx := r.segIdx
	segOff := r.segOff
	r.mu.Unlock()

	decodedLen := r.file.segmentDecodedLen(segIdx)
	if segOff >= decodedLen {
		r.mu.Lock()
		r.segIdx++
		r.segOff = 0
		r.currentSegIdx = -1
		r.currentData = nil
		r.mu.Unlock()
		return r.readInto(p)
	}

	var data []byte
	var err error

	r.mu.Lock()
	if r.currentSegIdx == segIdx && r.currentData != nil {
		data = r.currentData
	}
	r.mu.Unlock()

	if data == nil {
		// Release connections held by abandoned windows before waiting for the
		// seek target. Doing this only after the read can starve the target of
		// every connection it needs to finish that very read.
		r.prepareReadAhead(segIdx)
		logger.Trace("SegmentReader readInto: calling DownloadSegment", "file", r.file.Name(), "segIdx", segIdx, "segOff", segOff)
		data, err = r.file.DownloadSegment(r.ctx, segIdx)
		logger.Trace("SegmentReader readInto: DownloadSegment returned", "file", r.file.Name(), "segIdx", segIdx, "err", err, "dataLen", len(data))
		if err != nil {
			return 0, err
		}
		if err := r.file.verifyMappedSegmentLength(segIdx, data); err != nil {
			return 0, err
		}
		r.mu.Lock()
		if !r.closed && r.segIdx == segIdx {
			r.currentSegIdx = segIdx
			r.currentData = data
		}
		r.mu.Unlock()
	}

	remain := decodedLen - segOff
	avail := int64(len(data)) - segOff
	if avail < 0 {
		avail = 0
	}
	toCopy := int64(len(p))
	if remain < toCopy {
		toCopy = remain
	}
	if avail < toCopy {
		toCopy = avail
	}
	if toCopy <= 0 {
		if remain > 0 && avail == 0 {
			return 0, fmt.Errorf("segment %d data shorter than mapped size (have %d decoded %d at off %d)",
				segIdx, len(data), decodedLen, segOff)
		}
		r.mu.Lock()
		r.segIdx++
		r.segOff = 0
		r.currentSegIdx = -1
		r.currentData = nil
		r.mu.Unlock()
		return r.readInto(p)
	}

	n := copy(p, data[segOff:segOff+toCopy])

	r.mu.Lock()
	r.segOff += int64(n)
	r.offset += int64(n)
	if r.segOff >= decodedLen {
		r.segIdx++
		r.segOff = 0
		r.currentSegIdx = -1
		r.currentData = nil
	}
	currentSeg := r.segIdx
	r.mu.Unlock()

	r.triggerReadAhead(currentSeg)

	return n, nil
}

func (r *SegmentReader) logEOFBeforeVirtualSize() {
	if r.file == nil || r.offset >= r.file.Size() {
		return
	}
	logger.Debug("SegmentReader EOF before virtual size",
		"file", r.file.Name(),
		"offset", r.offset,
		"virtual_size", r.file.Size(),
		"seg_idx", r.segIdx,
		"seg_off", r.segOff)
}

// prepareReadAhead frees abandoned connections before the foreground fetch.
// Seeks alone do not run this: ServeContent probes EOF and rewinds before
// reading, so only an actual read proves which window it needs.
func (r *SegmentReader) prepareReadAhead(fromSeg int) {
	if r.readAheadSize <= 0 {
		return
	}
	r.mu.Lock()
	oldFrom, oldTo := r.raWinFrom, r.raWinTo
	end := min(fromSeg+r.readAheadSize, len(r.file.segments))
	r.mu.Unlock()
	if oldTo > oldFrom && (fromSeg >= oldTo || end <= oldFrom) {
		r.file.cancelAbandonedReadAheadIn(oldFrom, oldTo)
	}
	r.file.reapAbandonedReadAhead(fromSeg, end)
}

// triggerReadAhead fires background downloads for the next readAheadSize
// segments. Repeated calls from the same segment are a no-op.
func (r *SegmentReader) triggerReadAhead(fromSeg int) {
	if r.readAheadSize <= 0 {
		return
	}

	r.mu.Lock()
	if r.closed || fromSeg == r.lastReadAheadSeg {
		r.mu.Unlock()
		return
	}
	r.lastReadAheadSeg = fromSeg
	raCtx := r.readAheadCtx
	end := fromSeg + r.readAheadSize
	if totalSegs := len(r.file.segments); end > totalSegs {
		end = totalSegs
	}
	oldFrom, oldTo := r.raWinFrom, r.raWinTo
	r.raWinFrom, r.raWinTo = fromSeg, end
	r.mu.Unlock()
	if oldTo > oldFrom && (fromSeg >= oldTo || end <= oldFrom) {
		r.file.cancelAbandonedReadAheadIn(oldFrom, oldTo)
	}

	r.file.ReadAheadRange(raCtx, fromSeg, end)
}

func (r *SegmentReader) Seek(offset int64, whence int) (int64, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return 0, io.ErrClosedPipe
	}

	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = r.offset + offset
	case io.SeekEnd:
		target = r.file.Size() + offset
	default:
		r.mu.Unlock()
		return 0, errors.New("invalid whence")
	}

	if target < 0 {
		r.mu.Unlock()
		return 0, errors.New("seek out of bounds")
	}
	if fileSize := r.file.Size(); target > fileSize {
		// Be tolerant of callers that seek slightly past EOF (some archive
		// parsers probe layout this way). Clamp to EOF instead of failing.
		target = fileSize
	}

	if target == r.offset {
		r.mu.Unlock()
		return target, nil
	}

	// A seek that stays inside the current segment keeps everything: the cached
	// segment bytes and the in-flight read-ahead are exactly as useful at the
	// new position. Demuxers wiggle constantly — and the encrypted-RAR path
	// used to step back one AES block per read — so treating every small seek
	// as a window reset held those streams to a serial fetch.
	if target < r.file.Size() {
		if idx := r.file.FindSegmentIndex(target); idx != -1 && idx == r.segIdx {
			r.offset = target
			r.segOff = target - r.file.segments[idx].StartOffset
			r.mu.Unlock()
			return target, nil
		}
	}

	r.offset = target
	r.currentSegIdx = -1
	r.currentData = nil
	if target >= r.file.Size() {
		r.segIdx = len(r.file.segments)
		r.segOff = 0
	} else {
		idx := r.file.FindSegmentIndex(target)
		if idx == -1 {
			r.segIdx = len(r.file.segments)
			r.segOff = 0
		} else {
			r.segIdx = idx
			r.segOff = target - r.file.segments[idx].StartOffset
		}
	}

	// Cancel pending read-ahead goroutines and create a fresh context so
	// new read-ahead starts from the seek target.
	r.readAheadCancel()
	raCtx, raCancel := context.WithCancel(r.ctx)
	r.readAheadCtx = raCtx
	r.readAheadCancel = raCancel
	r.lastReadAheadSeg = -1

	r.mu.Unlock()

	return target, nil
}

func (r *SegmentReader) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.currentSegIdx = -1
	r.currentData = nil
	winFrom, winTo := r.raWinFrom, r.raWinTo
	r.raWinFrom, r.raWinTo = 0, 0
	r.readAheadCancel()
	r.mu.Unlock()

	// Read-ahead runs on the file context, so cancelling this reader's own
	// context leaves its window downloading. Hand the window over rather than
	// killing it: serving is per-request, and the next request is as likely to
	// be the rest of the same read as a seek away from it.
	r.file.abandonReadAheadWindow(winFrom, winTo)

	logger.Debug("loader SegmentReader Close", "file", r.file.Name())
	r.cancel()
	liveSegmentReaderRegistry.Delete(r.traceID)
	liveSegmentReaders.Add(-1)
	return nil
}

// isContextErr reports a typed context cancellation or deadline. It never reads
// the error's text: a provider failure whose message or article id happens to
// contain "canceled" is an ordinary failure, not the caller giving up.
func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// ZeroFilledRanges reports the file's zero-filled byte ranges. A reader over a
// whole file shares its coordinates, so the ranges pass straight through.
func (r *SegmentReader) ZeroFilledRanges() []ebml.Range {
	return r.file.ZeroFilledRanges()
}

// ReadAt reads without moving the position this reader is serving from, so the
// container repair can look at structure around a hole while playback
// continues.
//
// Speculative: these bytes are read on the chance they explain the damage, not
// because the player asked for them, so a miss found here must not spend the
// zero-fill budget the served reads are measured against.
func (r *SegmentReader) ReadAt(p []byte, off int64) (int, error) {
	return r.file.ReadAtCtx(WithSpeculativeRead(r.ctx, true), p, off)
}
