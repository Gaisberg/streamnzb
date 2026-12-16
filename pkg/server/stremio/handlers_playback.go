package stremio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/ebml"
	"streamnzb/pkg/media/ffprobe"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/release"
	searchparser "streamnzb/pkg/search/parser"
	"streamnzb/pkg/services/availnzb"
	"streamnzb/pkg/session"
)

type writeTimeoutResponseWriter struct {
	http.ResponseWriter
	timeout time.Duration
	rc      *http.ResponseController
}

func newWriteTimeoutResponseWriter(w http.ResponseWriter, timeout time.Duration) *writeTimeoutResponseWriter {
	return &writeTimeoutResponseWriter{
		ResponseWriter: w,
		timeout:        timeout,
		rc:             http.NewResponseController(w),
	}
}

func (w *writeTimeoutResponseWriter) Write(p []byte) (n int, err error) {
	if setErr := w.rc.SetWriteDeadline(time.Now().Add(w.timeout)); setErr != nil {
		return 0, setErr
	}
	return w.ResponseWriter.Write(p)
}

type bufferedResponseWriter struct {
	http.ResponseWriter
	bw           *bufio.Writer
	statusCode   int
	wroteHeader  bool
	bytesWritten int64
	writeCalls   int64
	flushCalls   int64
	flushError   string
	onFirstWrite func()
	writeBlocked atomic.Int64 // ns spent in Write (client/proxy backpressure)
}

func newBufferedResponseWriter(w http.ResponseWriter, size int) *bufferedResponseWriter {
	return &bufferedResponseWriter{
		ResponseWriter: w,
		bw:             bufio.NewWriterSize(w, size),
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (n int, err error) {
	if !b.wroteHeader {
		b.statusCode = http.StatusOK
		b.wroteHeader = true
		if b.onFirstWrite != nil {
			b.onFirstWrite()
		}
	}
	b.writeCalls++
	writeStart := time.Now()
	n, err = b.bw.Write(p)
	b.writeBlocked.Add(time.Since(writeStart).Nanoseconds())
	b.bytesWritten += int64(n)
	return n, err
}

func (b *bufferedResponseWriter) WriteHeader(statusCode int) {
	if !b.wroteHeader {
		b.statusCode = statusCode
		b.wroteHeader = true
		if b.onFirstWrite != nil {
			b.onFirstWrite()
		}
	}
	b.ResponseWriter.WriteHeader(statusCode)
}

func (b *bufferedResponseWriter) Flush() {
	b.flushCalls++
	if err := b.bw.Flush(); err != nil {
		b.flushError = err.Error()
	}
	if f, ok := b.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

type bufferedResponseSnapshot struct {
	StatusCode    int
	WroteHeader   bool
	ContentRange  string
	ContentLength string
	ContentType   string
	AcceptRanges  string
	BytesWritten  int64
	WriteCalls    int64
	FlushCalls    int64
	FlushError    string
	WriteBlocked  time.Duration
}

func (b *bufferedResponseWriter) Snapshot() bufferedResponseSnapshot {
	return bufferedResponseSnapshot{
		StatusCode:    b.statusCode,
		WroteHeader:   b.wroteHeader,
		ContentRange:  b.Header().Get("Content-Range"),
		ContentLength: b.Header().Get("Content-Length"),
		ContentType:   b.Header().Get("Content-Type"),
		AcceptRanges:  b.Header().Get("Accept-Ranges"),
		BytesWritten:  b.bytesWritten,
		WriteCalls:    b.writeCalls,
		FlushCalls:    b.flushCalls,
		FlushError:    b.flushError,
		WriteBlocked:  time.Duration(b.writeBlocked.Load()),
	}
}

type StreamMonitor struct {
	io.ReadSeekCloser
	// session is the one being served; its accounting goes to it, not to
	// whatever the slot id names by the time a read lands.
	session       *session.Session
	sessionID     string
	clientIP      string
	manager       *session.Manager
	onReadError   func(slotPath string, err error)
	onProgress    func()
	onServeWindow func()
	lastUpdate    time.Time
	mu            sync.Mutex
	readErrorOnce sync.Once
	bytesRead     atomic.Int64
	readCalls     atomic.Int64
	readBlocked   atomic.Int64 // ns spent in Read (usenet/reader backpressure)
	sawEOF        atomic.Bool
	lastReadErr   atomic.Value
	// pos/maxPos track the byte offset ServeContent has read up to, via the
	// Seek it performs for the Range header plus the reads that follow. maxPos
	// is the furthest offset this serve delivered — the watched-progress
	// signal, folded into the session by the serve bookkeeping.
	pos    atomic.Int64
	maxPos atomic.Int64
}

// errNoUnderlyingStream is what Seek/Read return when the monitor was handed
// a nil stream. ServeContent calls both on every request; without this check
// a nil ReadSeekCloser panics with "invalid memory address or nil pointer
// dereference" (a nil interface has no method table to call through), which
// takes down the whole connection instead of failing the request cleanly.
// This is a backstop, not the expected path: servePlaybackStream never hands
// StreamMonitor a nil stream in the ordinary cancel-during-playback case (see
// its own comment on why it closes rather than nils), so this logs at Debug
// rather than Error.
var errNoUnderlyingStream = errors.New("streamnzb: no underlying playback stream")

func (s *StreamMonitor) Seek(offset int64, whence int) (int64, error) {
	if s.ReadSeekCloser == nil {
		logger.Debug("StreamMonitor.Seek called with no underlying stream", "session", s.sessionID)
		return 0, errNoUnderlyingStream
	}
	n, err := s.ReadSeekCloser.Seek(offset, whence)
	if err == nil {
		s.pos.Store(n)
	}
	return n, err
}

func (s *StreamMonitor) Read(p []byte) (n int, err error) {
	if s.ReadSeekCloser == nil {
		logger.Debug("StreamMonitor.Read called with no underlying stream", "session", s.sessionID)
		return 0, errNoUnderlyingStream
	}
	s.readCalls.Add(1)
	readStart := time.Now()
	n, err = s.ReadSeekCloser.Read(p)
	s.readBlocked.Add(time.Since(readStart).Nanoseconds())
	if n > 0 {
		s.bytesRead.Add(int64(n))
		newPos := s.pos.Add(int64(n))
		for {
			max := s.maxPos.Load()
			if newPos <= max || s.maxPos.CompareAndSwap(max, newPos) {
				break
			}
		}
		s.session.AddBytesRead(int64(n))
		if s.onProgress != nil {
			s.onProgress()
		}
	}
	if errors.Is(err, io.EOF) {
		s.sawEOF.Store(true)
	} else if err != nil {
		s.lastReadErr.Store(err.Error())
	}
	if err != nil && s.onReadError != nil {
		s.readErrorOnce.Do(func() {
			s.onReadError(s.sessionID, err)
		})
	}
	if s.manager != nil && time.Since(s.lastUpdate) > 10*time.Second {
		windowElapsed := false
		s.mu.Lock()
		if time.Since(s.lastUpdate) > 10*time.Second {
			s.manager.KeepAlive(s.session, s.clientIP)
			s.lastUpdate = time.Now()
			windowElapsed = true
		}
		s.mu.Unlock()
		if windowElapsed && s.onServeWindow != nil {
			s.onServeWindow()
		}
	}
	return n, err
}

type streamMonitorSnapshot struct {
	BytesRead     int64
	ReadCalls     int64
	MaxPos        int64
	SawEOF        bool
	LastReadError string
	ReadBlocked   time.Duration
}

func (s *StreamMonitor) Snapshot() streamMonitorSnapshot {
	lastReadErr := ""
	if v := s.lastReadErr.Load(); v != nil {
		lastReadErr = v.(string)
	}
	return streamMonitorSnapshot{
		BytesRead:     s.bytesRead.Load(),
		ReadCalls:     s.readCalls.Load(),
		MaxPos:        s.maxPos.Load(),
		SawEOF:        s.sawEOF.Load(),
		LastReadError: lastReadErr,
		ReadBlocked:   time.Duration(s.readBlocked.Load()),
	}
}

func (s *StreamMonitor) Close() error {
	if s.ReadSeekCloser != nil {
		return s.ReadSeekCloser.Close()
	}
	return nil
}

func classifyProbeLikeServe(r *http.Request, size int64, effectiveRange string, responseStats bufferedResponseSnapshot, streamStats streamMonitorSnapshot, closeReason string) (bool, string) {
	if r == nil {
		return false, ""
	}
	if r.Method == http.MethodHead {
		return true, "head_request"
	}
	// A request starting within the last megabyte of the file is a player
	// sampling the container tail, not playback — at most a few seconds of
	// video sits in that window. The classification cannot wait for the reader
	// to report io.EOF: http.ServeContent copies an exact byte count, so the
	// read that finishes the request need not return one, and gating on it let
	// real tail probes fold into watched progress.
	if isNearEOFRange(effectiveRange, size) {
		if responseStats.BytesWritten == 0 && streamStats.BytesRead == 0 {
			return true, "tail_eof_probe"
		}
		if isSmallTailProbe(responseStats, streamStats) {
			return true, "tail_small_eof_probe"
		}
	}
	if responseStats.BytesWritten != 0 || streamStats.BytesRead != 0 {
		return false, ""
	}
	if errors.Is(r.Context().Err(), context.Canceled) || errors.Is(r.Context().Err(), context.DeadlineExceeded) || closeReason == "playback canceled" {
		return true, "empty_canceled_request"
	}
	return true, "empty_request"
}

func isSmallTailProbe(responseStats bufferedResponseSnapshot, streamStats streamMonitorSnapshot) bool {
	const smallTailProbeLimit int64 = 256 << 10

	probeBytes := responseStats.BytesWritten
	if streamStats.BytesRead > probeBytes {
		probeBytes = streamStats.BytesRead
	}
	return probeBytes > 0 && probeBytes <= smallTailProbeLimit
}

func isNearEOFRange(rangeHeader string, size int64) bool {
	if size <= 0 {
		return false
	}
	start, ok := parseRangeStart(rangeHeader)
	if !ok || start < 0 || start >= size {
		return false
	}
	const eofProbeWindow int64 = 1 << 20
	return size-start <= eofProbeWindow
}

func parseRangeStart(rangeHeader string) (int64, bool) {
	rangeHeader = strings.TrimSpace(rangeHeader)
	if !strings.HasPrefix(rangeHeader, "bytes=") { // ServeContent is case-sensitive about the unit
		return 0, false
	}
	spec := strings.TrimSpace(rangeHeader[len("bytes="):])
	if spec == "" || strings.Contains(spec, ",") {
		return 0, false
	}
	dash := strings.IndexByte(spec, '-')
	if dash <= 0 {
		return 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(spec[:dash]), 10, 64)
	if err != nil {
		return 0, false
	}
	// "N-" or "N-M" only. A tail that is not a number ("65536-nope") makes the
	// whole header malformed, and ServeContent answers it 416 rather than
	// serving from 65536; reading the start alone would call it a range.
	if end := strings.TrimSpace(spec[dash+1:]); end != "" {
		last, err := strconv.ParseInt(end, 10, 64)
		if err != nil || last < start {
			return 0, false // not a number, or inverted ("9000-10"): malformed
		}
	}
	return start, true
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *Server) buildStreamsForKey(ctx context.Context, key StreamSlotKey, stream *auth.Stream, baseURL string) ([]Stream, *playlistResult, error) {
	list, err := s.bootstrapPlaylistForPlay(ctx, key, stream)
	if err != nil {
		if strings.Contains(err.Error(), "no candidates found") {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	showAll := streamResultsMode(stream) == "display_all"
	// Custom formatting applies to plain Stremio responses only: AIOStreams
	// re-parses descriptions on its side, so its format stays fixed.
	var format *resultFormat
	if list != nil && !list.IsAIOStreams {
		format = s.resultFormatForStream(stream)
	}
	return buildStreamsFromPlaylist(list, key, streamDisplayName(stream), ServiceName(stream), baseURL, showAll, format), list, nil
}

// streamDisplayName is the label clients render next to each result. The
// stream config's name rides on a second line under the service name, so
// multiple installed configs are tellable apart in Stremio.
// streamDisplayName is the bold label on every result: the stream's service
// name, with the stream's own name under it. A stream that set an addon name
// gets that instead of the default, and drops the second line — the override is
// already the name it wants to be known by, so repeating the stream name under
// it would undo the point of setting one.
func streamDisplayName(stream *auth.Stream) string {
	service := ServiceName(stream)
	if stream != nil && NormalizeAddonName(stream.AddonName) != "" {
		return service
	}
	name := ""
	if stream != nil {
		name = strings.TrimSpace(stream.Username)
	}
	if name == "" {
		return service
	}
	return service + "\n" + name
}

// bootstrapPlaylistForPlay rebuilds the play list and deferred sessions the same way as /stream.
func (s *Server) bootstrapPlaylistForPlay(ctx context.Context, key StreamSlotKey, stream *auth.Stream) (*playlistResult, error) {
	if key.StreamID == "" {
		key.StreamID = defaultStreamID
	}
	isAIOStreams := streamUsesAIOStreamsProfile(stream)
	list, err := s.buildPlaylist(ctx, key, isAIOStreams, stream)
	if err != nil {
		return nil, err
	}
	if list == nil || len(list.Candidates) == 0 {
		return nil, fmt.Errorf("no candidates found")
	}
	list = s.applyExposedPlaylistOrder(list, key, stream)
	if list == nil || len(list.Candidates) == 0 {
		return nil, fmt.Errorf("no candidates found")
	}
	for _, slotPath := range list.SlotPaths {
		s.sessionManager.ClearSlotFailedDuringPlayback(slotPath)
	}
	s.refreshLiveDeferredSessionsForPlaylist(list, key, stream)
	return list, nil
}

// recoverPlaySessionAfterEviction re-runs the /stream bootstrap and resolves to a playable slot.
// The requested slot is tried first. If it can't be resolved (or isn't in the rebuilt list),
// recovery continues with the slots that follow it in the list's play order — the posted
// AIOStreams order when one applies, which is not slot index order — then wraps to the top.
func (s *Server) recoverPlaySessionAfterEviction(ctx context.Context, sessionID string, stream *auth.Stream) (*session.Session, string, error) {
	streamId, contentType, id, requestedIndex, ok := parseStreamSlotID(sessionID)
	if !ok {
		return nil, "", fmt.Errorf("invalid slot path %q", sessionID)
	}
	key := StreamSlotKey{StreamID: streamId, ContentType: contentType, ID: id}
	list, err := s.bootstrapPlaylistForPlay(ctx, key, stream)
	if err != nil {
		return nil, "", err
	}
	currentID := key.SlotPath(requestedIndex)
	currentIndex := requestedIndex
	nextID := ""
	scannedFromStart := false
	switch {
	case playlistHasSlot(list, currentID, requestedIndex):
		if !s.sessionManager.GetSlotFailedDuringPlayback(currentID) {
			nextID = currentID
		}
	case streamUsesAIOStreamsProfile(stream) && s.nextSlotPositionFromFailoverOrder(currentID, key, list, stream) < 0:
		// Neither the list nor the posted order places the requested slot, so there
		// is no "after it" — and comparing slot indexes against a list in posted
		// order would start somewhere in the middle. Start from the top instead.
		currentID, currentIndex = "", -1
		scannedFromStart = true
	}

	for {
		if nextID == "" {
			nextID = s.deriveNextSlotIDFromPlaylist(currentID, key, currentIndex, list, stream)
		}
		if nextID == "" {
			if !scannedFromStart {
				scannedFromStart = true
				currentID = ""
				currentIndex = -1
				continue
			}
			return nil, "", fmt.Errorf("no playable slot in rebuilt play list")
		}
		nextSess, err := s.sessionManager.GetSession(nextID)
		if err != nil {
			_, _, _, nextIndex, nextOK := parseStreamSlotID(nextID)
			if !nextOK {
				return nil, "", fmt.Errorf("invalid recovered slot %q", nextID)
			}
			nextSess, err = s.resolveStreamSlotFromPlaylist(key, nextIndex, list, stream)
		}
		if err == nil {
			return nextSess, nextID, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, "", err
		}
		logger.Debug("Play recovery skipped unresolvable slot", "slot", nextID, "err", err)
		s.sessionManager.SetSlotFailedDuringPlayback(nextID)
		currentID = nextID
		nextID = ""
		_, _, _, currentIndex, _ = parseStreamSlotID(currentID)
	}
}

// playlistHasSlot reports whether slotPath addresses a candidate in list. Slot paths,
// when present, are the authority (the list may be filtered and reordered); otherwise
// the slot index is the candidate index.
func playlistHasSlot(list *playlistResult, slotPath string, index int) bool {
	if len(list.SlotPaths) == len(list.Candidates) {
		return slices.Contains(list.SlotPaths, slotPath)
	}
	return index >= 0 && index < len(list.Candidates)
}

func (s *Server) applyExposedPlaylistOrder(list *playlistResult, key StreamSlotKey, stream *auth.Stream) *playlistResult {
	if list == nil {
		return nil
	}
	if !streamUsesAIOStreamsProfile(stream) {
		return list
	}
	list = filterPlaylistToAvailableForAIOStreams(list)
	if list == nil || len(list.Candidates) == 0 {
		return list
	}
	if order := s.sessionManager.GetStreamFailoverOrder(streamToken(stream), key.CacheKey()); len(order) > 0 {
		list = filterPlaylistByOrder(list, key, order)
	}
	return list
}

const defaultStreamID = "default"

func (s *Server) GetStreams(ctx context.Context, contentType, id string, stream *auth.Stream) ([]Stream, error) {
	const streamRequestTimeout = 30 * time.Second
	ctx, cancel := context.WithTimeout(ctx, streamRequestTimeout)
	defer cancel()
	baseURL := s.baseURLWithToken(stream)
	key := StreamSlotKey{StreamID: streamID(stream), ContentType: contentType, ID: id}
	streams, _, err := s.buildStreamsForKey(ctx, key, stream, baseURL)
	if err != nil {
		return nil, err
	}
	if sink := getStreamSinkFromContext(ctx); sink != nil {
		for _, st := range streams {
			if !sink(st) {
				break
			}
		}
	}
	return streams, nil
}

// failPlayback answers a request whose candidates have run out. A Stremio
// player gets the error video — a human sees "stream failed" instead of a
// spinner — but a direct-play session's consumer is an API client, a script
// or an external player: those need a real status code and a cause, not
// 2.4 MB of placeholder bytes behind a 200 that read as success. The split is
// by the session's origin (the /api/play surface stamps ContentType
// "direct") or by the request's PlayServeOptions (the Jellyfin layer asks for
// a status), never by sniffing the client.
func failPlayback(w http.ResponseWriter, r *http.Request, sess *session.Session, baseURL string, muted bool, cause error) {
	// Every caller reaches this after something that can block (a stream close, a
	// fallback lookup, a rebuilt slot): a client that left meanwhile is written nothing.
	if r.Context().Err() != nil {
		return
	}
	if (sess != nil && sess.ContentType == "direct") || playServeOptionsFromContext(r.Context()).FailWithStatus {
		msg := "playback failed: no playable stream and no remaining candidates"
		if cause != nil {
			msg = "playback failed: " + cause.Error()
		}
		sessionID := ""
		if sess != nil {
			sessionID = sess.ID
		}
		logger.Info("Playback failed; answering with an error status", "session", sessionID, "err", cause)
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		http.Error(w, msg, http.StatusBadGateway)
		return
	}
	forceDisconnect(w, r, baseURL, muted)
}

func forceDisconnect(w http.ResponseWriter, r *http.Request, baseURL string, muted bool) {
	filename := "failure.mp4"
	if muted {
		filename = "failure_muted.mp4"
	}
	errorVideoURL := strings.TrimSuffix(baseURL, "/") + "/error/" + filename
	logger.Info("Redirecting to error video", "url", errorVideoURL, "muted", muted)

	w.Header().Set("Connection", "close")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	http.Redirect(w, r, errorVideoURL, http.StatusTemporaryRedirect)
}

func addAPIKeyToDownloadURL(downloadURL string, indexers []config.IndexerConfig) string {
	if downloadURL == "" || len(indexers) == 0 {
		return downloadURL
	}
	u, err := url.Parse(downloadURL)
	if err != nil {
		return downloadURL
	}
	q := u.Query()
	if q.Get("t") == "get" && q.Get("id") == "" && q.Get("guid") != "" {
		q.Set("id", q.Get("guid"))
		u.RawQuery = q.Encode()
	}
	downloadHost := strings.ToLower(u.Hostname())
	for _, idx := range indexers {
		idxU, err := url.Parse(idx.URL)
		if err != nil || idx.APIKey == "" {
			continue
		}
		idxHost := strings.ToLower(idxU.Hostname())
		if idxHost == downloadHost ||
			strings.TrimPrefix(idxHost, "api.") == downloadHost ||
			strings.TrimPrefix(downloadHost, "api.") == idxHost {
			q := u.Query()
			q.Set("apikey", idx.APIKey)
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	return downloadURL
}

type streamSinkKeyType struct{}

var streamSinkKey = streamSinkKeyType{}

const streamSlotPrefix = "stream:"

var ErrPlaybackStartupTimeout = playback.ErrPlaybackStartupTimeout
var ErrFirstSegmentUnavailable = playback.ErrFirstSegmentUnavailable
var ErrNZBStructurallyIncomplete = playback.ErrNZBStructurallyIncomplete

func (s *Server) playbackStartupTimeout() time.Duration {
	s.mu.RLock()
	cfg := s.config
	s.mu.RUnlock()
	if cfg == nil {
		return time.Duration(config.DefaultPlaybackStartupTimeoutSeconds) * time.Second
	}
	return cfg.EffectivePlaybackStartupTimeout()
}

// preloadArticleCensus reports whether preloading STATs every article of the
// selected file rather than a sample (Settings → Advanced → Playback).
func (s *Server) preloadArticleCensus() bool {
	s.mu.RLock()
	cfg := s.config
	s.mu.RUnlock()
	return cfg.EffectivePreloadArticleCensus()
}

func (s *Server) effectiveFFprobePath() string {
	s.mu.RLock()
	cfg := s.config
	s.mu.RUnlock()
	if cfg == nil {
		return ""
	}
	return cfg.EffectiveFFprobePath()
}

// notePendingLibrarySave persists the pending (pre-verdict) library entry once
// per session. The gate matters because every HTTP range request re-runs the
// playback open path and each save gzips the full NZB.
func (s *Server) notePendingLibrarySave(sess *session.Session, bp unpack.Blueprint, name string, size int64) {
	if !sess.Once(oncePendingLibrarySaved) {
		return
	}
	go s.saveSessionToLibrary(sess, bp, name, size, persistence.LibraryStatusPending)
}

type StreamSlotKey struct {
	StreamID    string
	ContentType string
	ID          string
}

func (k StreamSlotKey) SlotPath(index int) string {
	return formatStreamSlotPath(k.StreamID, k.ContentType, k.ID, index)
}

func (k StreamSlotKey) CacheKey() string {
	return k.StreamID + ":" + k.ContentType + ":" + k.ID
}

func (s *Server) baseURLWithToken(stream *auth.Stream) string {
	rt := s.runtime()
	base := strings.TrimSuffix(rt.baseURL, "/")
	if stream != nil && stream.Token != "" {
		base += "/" + stream.Token
	}
	return base
}

func streamToken(stream *auth.Stream) string {
	if stream != nil {
		return stream.Token
	}
	return ""
}

func streamID(stream *auth.Stream) string {
	if stream != nil && strings.TrimSpace(stream.Username) != "" {
		return strings.TrimSpace(stream.Username)
	}
	return defaultStreamID
}

func streamSearchQueryNames(stream *auth.Stream, contentType string) []string {
	if stream == nil {
		return nil
	}
	if contentType == "movie" {
		return append([]string(nil), stream.MovieSearchQueries...)
	}
	return append([]string(nil), stream.SeriesSearchQueries...)
}

func allSearchQueryNames(queries []config.SearchQueryConfig) []string {
	names := make([]string, 0, len(queries))
	for _, query := range queries {
		name := strings.TrimSpace(query.Name)
		if name == "" {
			continue
		}
		names = append(names, name)
	}
	return names
}

func streamUsesAvailNZB(stream *auth.Stream) bool {
	if stream == nil || stream.UseAvailNZB == nil {
		return true
	}
	return *stream.UseAvailNZB
}

func streamUsesAIOStreamsProfile(stream *auth.Stream) bool {
	if stream == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(stream.FilterSortingMode), "aiostreams")
}

func streamIndexerMode(stream *auth.Stream) string {
	if stream == nil || strings.TrimSpace(stream.IndexerMode) == "" {
		return "combine"
	}
	mode := strings.ToLower(strings.TrimSpace(stream.IndexerMode))
	switch mode {
	case "failover":
		return "failover"
	default:
		return "combine"
	}
}

func streamFailoverEnabled(stream *auth.Stream) bool {
	if stream == nil || stream.EnableFailover == nil {
		return true
	}
	return *stream.EnableFailover
}

func streamIndexerSelections(stream *auth.Stream) []string {
	if stream == nil {
		return nil
	}
	return append([]string(nil), stream.IndexerSelections...)
}

func (s *Server) indexerHostsForStream(stream *auth.Stream) []string {
	rt := s.runtime()
	if len(rt.availNZBIndexerHosts) == 0 {
		return nil
	}
	selections := streamIndexerSelections(stream)
	if len(selections) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(selections))
	hosts := make([]string, 0, len(selections))
	for _, name := range selections {
		host := strings.TrimSpace(rt.availNZBIndexerHosts[name])
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		hosts = append(hosts, host)
	}
	return hosts
}

func streamResultsMode(stream *auth.Stream) string {
	if streamUsesAIOStreamsProfile(stream) {
		return "display_all"
	}
	if stream == nil || strings.TrimSpace(stream.ResultsMode) == "" {
		return "combined_stream"
	}
	mode := strings.ToLower(strings.TrimSpace(stream.ResultsMode))
	switch mode {
	case "display_all":
		return "display_all"
	default:
		return "combined_stream"
	}
}

func hasResolvedIdentifiers(req indexer.SearchRequest) bool {
	return strings.TrimSpace(req.IMDbID) != "" || strings.TrimSpace(req.TMDBID) != "" || strings.TrimSpace(req.TVDBID) != "" || strings.TrimSpace(req.KitsuID) != ""
}

func hasUsableIDSearchIdentifier(req indexer.SearchRequest, contentType string) bool {
	if strings.TrimSpace(req.KitsuID) != "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "movie":
		return strings.TrimSpace(req.IMDbID) != "" || strings.TrimSpace(req.TMDBID) != ""
	case "series", "anime":
		return strings.TrimSpace(req.TVDBID) != "" || strings.TrimSpace(req.TMDBID) != "" || strings.TrimSpace(req.IMDbID) != ""
	default:
		return hasResolvedIdentifiers(req)
	}
}

func hasPreparedTextQueries(req indexer.SearchRequest) bool {
	return strings.TrimSpace(req.Query) != ""
}

func applyStreamIndexerSelection(req *indexer.SearchRequest, stream *auth.Stream) {
	if req == nil {
		return
	}
	req.IndexerMode = streamIndexerMode(stream)
	if stream == nil || len(stream.IndexerOverrides) == 0 || len(req.EffectiveByIndexer) == 0 {
		return
	}

	selected := make(map[string]config.IndexerSearchConfig, len(stream.IndexerOverrides))
	for name, override := range stream.IndexerOverrides {
		selected[name] = override
	}

	disableID := true
	disableText := true

	for name, effective := range req.EffectiveByIndexer {
		override, isSelected := selected[name]
		if isSelected {
			if effective == nil {
				copyOverride := override
				req.EffectiveByIndexer[name] = &copyOverride
				continue
			}
			if override.DisableIdSearch != nil {
				effective.DisableIdSearch = override.DisableIdSearch
			}
			if override.DisableStringSearch != nil {
				effective.DisableStringSearch = override.DisableStringSearch
			}
			continue
		}
		if effective == nil {
			req.EffectiveByIndexer[name] = &config.IndexerSearchConfig{
				DisableIdSearch:     &disableID,
				DisableStringSearch: &disableText,
			}
			continue
		}
		effective.DisableIdSearch = &disableID
		effective.DisableStringSearch = &disableText
	}

}

func formatStreamSlotPath(streamID, contentType, id string, index int) string {
	return streamSlotPrefix + streamID + ":" + contentType + ":" + id + ":" + strconv.Itoa(index)
}

type StreamSink func(Stream) bool

func WithStreamSink(ctx context.Context, sink StreamSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, streamSinkKey, sink)
}

func getStreamSinkFromContext(ctx context.Context) StreamSink {
	if v := ctx.Value(streamSinkKey); v != nil {
		if f, ok := v.(StreamSink); ok {
			return f
		}
	}
	return nil
}

// refreshLiveDeferredSessionsForPlaylist re-binds the deferred sessions that
// already exist to a freshly built play list, so a slot whose release moved
// under it is replaced instead of serving what it was bound to before.
//
// Slots with no session are deliberately left alone. Creating one per candidate
// meant a hundred manager-lock round trips — plus a gzip inflate for every
// candidate the library had cached — on a play path that needs exactly one of
// them, and every route to a slot (the play request itself, the failover walk,
// the fallback prefetch) already resolves it from this same list on demand.
func (s *Server) refreshLiveDeferredSessionsForPlaylist(list *playlistResult, key StreamSlotKey, stream *auth.Stream) {
	rt := s.runtime()
	if list == nil || list.Params == nil {
		return
	}
	n := len(list.Candidates)
	createdCount := 0
	reusedCount := 0
	replacedCount := 0
	skippedCount := 0
	for i := 0; i < n; i++ {
		cand := list.Candidates[i]
		if cand.Release == nil || cand.Release.Link == "" {
			continue
		}
		playPath := key.SlotPath(i)
		if len(list.SlotPaths) == n {
			playPath = list.SlotPaths[i]
		}
		if s.sessionManager.PeekSession(playPath) == nil {
			skippedCount++
			continue
		}
		rel := s.slotCopyForPlay(playPath, cand.Release)
		downloadURL := addAPIKeyToDownloadURL(rel.Link, rt.config.Indexers)
		idx := rt.indexer
		if rel.SourceIndexer != nil {
			if ii, ok := rel.SourceIndexer.(indexer.Indexer); ok {
				idx = ii
			}
		}
		_, outcome, err := s.sessionManager.CreateDeferredSessionWithFetcherOutcome(playPath, downloadURL, rel, idx, list.Params.ContentIDs, list.Params.ContentType, list.Params.ID, list.Params.ContentTitle, streamID(stream), s.segmentFetcherForStream(stream), s.providerHostsForStream(stream))
		if err != nil {
			logger.Debug("Create deferred session for play list failed", "slot", playPath, "err", err)
			continue
		}
		switch outcome {
		case session.DeferredSessionCreateCreated:
			createdCount++
		case session.DeferredSessionCreateExisting:
			reusedCount++
		case session.DeferredSessionCreateReplaced:
			replacedCount++
		}
	}
	if createdCount > 0 || replacedCount > 0 || reusedCount > 0 {
		logger.Debug(
			"Deferred sessions refreshed",
			"stream", key.StreamID,
			"type", key.ContentType,
			"id", key.ID,
			"candidates", n,
			"created", createdCount,
			"reused", reusedCount,
			"replaced", replacedCount,
			"deferred_to_first_play", skippedCount,
		)
	}
}

func (s *Server) resolveStreamSlot(ctx context.Context, key StreamSlotKey, index int, stream *auth.Stream) (*session.Session, error) {
	if key.StreamID == "" {
		key.StreamID = defaultStreamID
	}
	isAIOStreams := streamUsesAIOStreamsProfile(stream)
	list, err := s.buildPlaylist(ctx, key, isAIOStreams, stream)
	if err != nil {
		return nil, fmt.Errorf("build play list: %w", err)
	}
	if list == nil {
		return nil, fmt.Errorf("build play list: no candidates found")
	}
	list = s.applyExposedPlaylistOrder(list, key, stream)
	if list == nil || len(list.Candidates) == 0 {
		return nil, fmt.Errorf("build play list: no candidates found")
	}
	return s.resolveStreamSlotFromPlaylist(key, index, list, stream)
}

// slotCopyForPlay picks which copy of a candidate's release the slot plays.
// The primary leads; a failed attempt moves the slot's cursor on to one of the
// same-release variants the merge kept, and the session is rebuilt against
// that NZB under the same slot id — so this switch, unlike the walk to a
// different release, never has to redirect the client.
func (s *Server) slotCopyForPlay(slotPath string, rel *release.Release) *release.Release {
	if rel == nil {
		return nil
	}
	s.sessionManager.NoteSlotCopies(slotPath, rel.CopyCount())
	if copyRel := rel.CopyAt(s.sessionManager.SlotCopyIndex(slotPath)); copyRel != nil {
		return copyRel
	}
	return rel
}

func (s *Server) resolveStreamSlotFromPlaylist(key StreamSlotKey, index int, list *playlistResult, stream *auth.Stream) (*session.Session, error) {
	rt := s.runtime()
	requestedSlotPath := key.SlotPath(index)
	candidateIndex := index
	if len(list.SlotPaths) == len(list.Candidates) {
		candidateIndex = -1
		for i, slotPath := range list.SlotPaths {
			if slotPath == requestedSlotPath {
				candidateIndex = i
				break
			}
		}
	}
	if candidateIndex < 0 || candidateIndex >= len(list.Candidates) {
		return nil, fmt.Errorf("slot %s not found in play list", requestedSlotPath)
	}
	cand := list.Candidates[candidateIndex]
	rel := s.slotCopyForPlay(requestedSlotPath, cand.Release)
	if rel == nil || rel.Link == "" {
		return nil, fmt.Errorf("no release at slot %s", requestedSlotPath)
	}
	downloadURL := addAPIKeyToDownloadURL(rel.Link, rt.config.Indexers)
	idx := rt.indexer
	if rel.SourceIndexer != nil {
		if i, ok := rel.SourceIndexer.(indexer.Indexer); ok {
			idx = i
		}
	}
	sessionID := requestedSlotPath
	_, _, err := s.sessionManager.CreateDeferredSessionWithFetcherOutcome(sessionID, downloadURL, rel, idx, list.Params.ContentIDs, list.Params.ContentType, list.Params.ID, list.Params.ContentTitle, streamID(stream), s.segmentFetcherForStream(stream), s.providerHostsForStream(stream))
	if err != nil {
		return nil, fmt.Errorf("create deferred session: %w", err)
	}
	sess, err := s.sessionManager.GetSession(sessionID)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// handleNextRelease redirects the client to the next non-failed slot.
// For slot :0 (the "next release" stream URL, which is always anchored to slot 0), a per-device cursor
// advances through releases so repeated clicks return :1, :2, :3, ... rather than always :1.
// For slot :N (direct progression from a known position), deriveNextSlotID is used as-is.
func (s *Server) handleNextRelease(w http.ResponseWriter, r *http.Request, stream *auth.Stream) {
	sessionID := strings.TrimPrefix(r.URL.Path, "/next/")
	if sessionID == "" {
		http.Error(w, "Missing stream slot", http.StatusBadRequest)
		return
	}
	streamId, contentType, id, currentIndex, ok := parseStreamSlotID(sessionID)
	if !ok {
		http.Error(w, "Invalid stream slot", http.StatusBadRequest)
		return
	}
	if streamId == "" {
		streamId = defaultStreamID
	}
	key := StreamSlotKey{StreamID: streamId, ContentType: contentType, ID: id}

	var nextSlotID string
	var err error
	if currentIndex == 0 {
		// The "next release" stream URL is always anchored to slot :0 regardless of how many times the
		// user has already clicked "next". Use a cursor so successive clicks advance through the list.
		nextSlotID, err = s.advanceNextReleaseCursor(r.Context(), key, stream, isResumeRange(r.Header.Get("Range")))
	} else {
		// Called from a specific non-zero slot (e.g. AIOStreams failover order progression).
		nextSlotID, err = s.deriveNextSlotID(r.Context(), sessionID, stream)
	}
	if err != nil || nextSlotID == "" {
		http.Error(w, "No next release available", http.StatusNotFound)
		return
	}
	nextURL := s.baseURLWithToken(stream) + "/play/" + nextSlotID + "?next=1"
	logger.Info("Next release redirect", "from", sessionID, "to", nextSlotID)
	w.Header().Set("Location", nextURL)
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	http.Redirect(w, r, nextURL, http.StatusTemporaryRedirect)
}

type nextReleaseCursor struct {
	mu          sync.Mutex
	pendingSlot string    // slot we last redirected to; held idempotent until it commits or fails
	nextIndex   int       // next index to search from when advancing; starts at 1
	lastTouched time.Time // when this cursor was last used; sweepSearchCaches drops idle ones
}

// advanceNextReleaseCursor returns the next non-failed slot for the given (device, key).
// It is commit-gated: after redirecting to a slot, all subsequent calls return the same slot
// until it either commits (was successfully served, tracked by onceSuccessRecorded) or
// fails (marked by SetSlotFailedDuringPlayback). This prevents Stremio's automatic re-requests
// of the /next/ URL from prematurely advancing through the playlist. A resuming request
// (see nextReleaseCursor.pick) stays on the pending slot even after it committed.
func (s *Server) advanceNextReleaseCursor(ctx context.Context, key StreamSlotKey, stream *auth.Stream, resuming bool) (string, error) {
	if key.StreamID == "" {
		key.StreamID = defaultStreamID
	}
	isAIOStreams := streamUsesAIOStreamsProfile(stream)
	list, err := s.buildPlaylist(ctx, key, isAIOStreams, stream)
	if err != nil || list == nil {
		return "", err
	}
	list = s.applyExposedPlaylistOrder(list, key, stream)
	if list == nil {
		return "", nil
	}
	slots := make([]string, len(list.Candidates))
	useSlotPaths := len(list.SlotPaths) == len(slots)
	for i := range slots {
		if useSlotPaths {
			slots[i] = list.SlotPaths[i]
		} else {
			slots[i] = key.SlotPath(i)
		}
	}

	stateKey := nextReleaseCursorKey(stream, key)
	// Stamped at creation, not left zero: the sweep reads lastTouched, and a
	// brand-new cursor would otherwise look idle forever between the store and
	// the lock below.
	v, _ := s.nextReleaseIndex.LoadOrStore(stateKey, &nextReleaseCursor{nextIndex: 1, lastTouched: time.Now()})
	cursor := v.(*nextReleaseCursor)

	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	cursor.lastTouched = time.Now()
	return cursor.pick(slots, s.sessionManager.GetSlotFailedDuringPlayback, s.slotCommitted, resuming), nil
}

func nextReleaseCursorKey(stream *auth.Stream, key StreamSlotKey) string {
	if key.StreamID == "" {
		key.StreamID = defaultStreamID
	}
	return streamToken(stream) + "|" + key.CacheKey()
}

// pick decides which slot the /next/ URL sends the client to. slots is the
// playlist in exposed order; slot 0 is the anchor the URL itself names and is
// never picked. Callers hold c.mu.
//
// The pending slot is held while it is still loading, and also while the
// client is resuming it: a Range that starts past zero is a byte offset into
// the file the client was already playing — a player re-opening the URL after
// a pause — and the same offset into another release is meaningless. Only a
// fresh open of a committed slot is the user asking for the next release.
func (c *nextReleaseCursor) pick(slots []string, failed, committed func(string) bool, resuming bool) string {
	start := c.nextIndex
	if c.pendingSlot != "" {
		if !failed(c.pendingSlot) && (resuming || !committed(c.pendingSlot)) {
			return c.pendingSlot
		}
		// Advance past where the pending slot sits rather than only past the
		// last pick: failover may have moved the client further down the list
		// than this cursor sent it.
		for i, slot := range slots {
			if slot == c.pendingSlot && i+1 > start {
				start = i + 1
			}
		}
		c.pendingSlot = ""
	}
	if start < 1 {
		start = 1
	}
	for i := start; i < len(slots); i++ {
		if !failed(slots[i]) {
			c.pendingSlot = slots[i]
			c.nextIndex = i + 1
			return slots[i]
		}
	}
	// All candidates exhausted. Reset so the next call starts fresh (e.g. after
	// failed states are cleared or the user circles back to try again).
	c.nextIndex = 1
	return ""
}

// follow moves the pending slot to where the client actually ended up. A
// /next/ redirect hands the client one slot, but failover can walk it on to
// another; without this the cursor still points at the failed one, and the
// client's next re-open of the /next/ URL (a resume after a pause) is sent
// past the release it was watching to yet another one.
//
// It moves only off a pending slot that failed: failover is the one thing that
// legitimately lands the client somewhere other than where the cursor sent it.
// A healthy pending slot stays put, so a straggling request for a release the
// user already moved on from — an old player's range retry still carrying
// ?next=1 — cannot drag the cursor back to it.
func (c *nextReleaseCursor) follow(slot string, failed func(string) bool) {
	if c.pendingSlot == "" || slot == "" || slot == c.pendingSlot {
		return
	}
	if failed(c.pendingSlot) {
		c.pendingSlot = slot
	}
}

// noteNextReleasePlay records that a play request reached slotID through a
// /next/ redirect (the ?next=1 marker, which failover redirects carry along).
// Only an existing cursor follows; a play never creates one.
func (s *Server) noteNextReleasePlay(r *http.Request, stream *auth.Stream, slotID string) {
	if r.URL.Query().Get("next") != "1" {
		return
	}
	streamId, contentType, id, index, ok := parseStreamSlotID(slotID)
	if !ok || index == 0 {
		return
	}
	v, ok := s.nextReleaseIndex.Load(nextReleaseCursorKey(stream, StreamSlotKey{StreamID: streamId, ContentType: contentType, ID: id}))
	if !ok {
		return
	}
	cursor, _ := v.(*nextReleaseCursor)
	if cursor == nil {
		return
	}
	cursor.mu.Lock()
	cursor.follow(slotID, s.sessionManager.GetSlotFailedDuringPlayback)
	cursor.lastTouched = time.Now()
	cursor.mu.Unlock()
}

// isResumeRange reports whether a request's Range starts past the beginning of
// the file, which is how a player resumes what it was playing.
func isResumeRange(rangeHeader string) bool {
	start, ok := parseRangeStart(rangeHeader)
	return ok && start > 0
}

func parseStreamSlotID(sessionID string) (streamId, contentType, id string, index int, ok bool) {
	if !strings.HasPrefix(sessionID, streamSlotPrefix) {
		return "", "", "", 0, false
	}
	rest := strings.TrimPrefix(sessionID, streamSlotPrefix)
	parts := strings.Split(rest, ":")
	if len(parts) < 3 {
		return "", "", "", 0, false
	}
	index, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return "", "", "", 0, false
	}
	if len(parts) == 3 {
		contentType = parts[0]
		id = parts[1]
		return "", contentType, id, index, true
	}
	streamId = parts[0]
	contentType = parts[1]
	id = strings.Join(parts[2:len(parts)-1], ":")
	return streamId, contentType, id, index, true
}

// isInconclusiveRetrievalErr reports a segment fetch the loader tagged unproven:
// the bytes may still be retrievable. It is one input to isTemporaryFailure,
// which is what decisions should ask.
func isInconclusiveRetrievalErr(err error) bool {
	return err != nil && errors.Is(err, unpack.ErrSegmentInconclusive)
}

// isTemporaryFailure is the one place that says a failure is a failure to look
// rather than a finding. Every consumer of a verdict (fatal-read handling, the
// bad-release decision, preload confirmation, the AvailNZB gates, the report
// itself, startup resolution and the Range prime) asks it first.
//
// Precedence, highest first:
//
//  1. The startup STAT verdict (ErrFirstSegmentUnavailable) is explicit evidence
//     and is never temporary.
//  2. A temporary operation dominates whatever else the chain carries: a
//     cancellation or deadline, a startup timeout, an unproven retrieval, a
//     heuristic fast probe, a probe cut short by its own context
//     (ffprobe.ErrInterrupted), an NZB that could not be downloaded, an indexer
//     limit. A deadline joined with decoder corruption or with a missing article
//     is still a deadline: the operation did not finish looking, so the
//     corruption or absence it saw is not a verdict. The causes stay on the chain
//     for diagnostics; only the decision ignores them.
//  3. Anything else is judged on its typed evidence (missing, not in the NZB,
//     typed corruption, too many holes).
//
// Typed causes only: no message text counts. A request whose client has gone is
// the callers' concern, checked against the request context before a verdict is
// issued.
func isTemporaryFailure(err error) bool {
	if err == nil || errors.Is(err, ErrFirstSegmentUnavailable) || errors.Is(err, ErrNZBStructurallyIncomplete) {
		return false
	}
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrPlaybackStartupTimeout) ||
		isInconclusiveRetrievalErr(err) ||
		errors.Is(err, unpack.ErrArchiveFastProbe) ||
		// A probe its own context cut short (see ffprobe.ErrInterrupted) did not finish
		// looking: what the input failed with beside it is not a finding.
		errors.Is(err, ffprobe.ErrInterrupted) ||
		errors.Is(err, indexer.ErrRateLimited)
}

// isStructuralFailure reports a failure that comes from the release's own shape and
// not from anything a provider said: articles the NZB never carried, a structural
// hole budget spent, or an NZB that cannot deliver the release. These fail the release locally (it cannot stream, so it fails
// over and is remembered here) but they are not evidence that any provider lacks
// an article, and are never reported or described as such. A compressed archive is
// local in the same way.
func isStructuralFailure(err error) bool {
	return errors.Is(err, ErrNZBStructurallyIncomplete) ||
		errors.Is(err, unpack.ErrSegmentNotInNZB) ||
		errors.Is(err, unpack.ErrTooManyZeroFills) ||
		// A compressed selection is a local finding: its articles are present. Whatever a
		// sibling volume said beside it is diagnostic, not evidence about the selection.
		errors.Is(err, unpack.ErrCompressedArchive)
}

// isReportableEvidence is what may leave this process in a bad-release report:
// provider evidence that is not temporary and not structural: the startup STAT
// verdict, typed decoder corruption, or an article the pool verified missing
// everywhere. A structural failure never qualifies, even when its chain also
// carries a provider verdict (a spent hole budget is built from missing articles).
func isReportableEvidence(err error) bool {
	if err == nil || isTemporaryFailure(err) || isStructuralFailure(err) {
		return false
	}
	return isDefinitiveUnavailableStartupErr(err) || isDataCorruptErr(err) || errors.Is(err, unpack.ErrSegmentMissing)
}

// isTemporaryStartupErr is isTemporaryFailure, named for the startup callers.
func isTemporaryStartupErr(err error) bool { return isTemporaryFailure(err) }

// isSegmentUnavailableErr reports an article proven absent, one the NZB never
// carried, or the startup STAT verdict. Only typed signals count. Error text is
// not evidence: a provider's own message can say "segment unavailable" or
// contain "430" while the article is perfectly retrievable, and a bare 430 is
// tagged ErrSegmentInconclusive by the loader.
func isSegmentUnavailableErr(err error) bool {
	if isTemporaryFailure(err) {
		return false
	}
	return errors.Is(err, unpack.ErrSegmentMissing) ||
		errors.Is(err, unpack.ErrSegmentNotInNZB) ||
		errors.Is(err, ErrFirstSegmentUnavailable) ||
		errors.Is(err, ErrNZBStructurallyIncomplete)
}

// isDataCorruptErr returns true for yEnc decode failures that indicate a segment is corrupt
// across all providers (i.e. the article data itself is damaged on Usenet). These should
// trigger slot failover and AvailNZB bad reporting just like missing articles.
//
// The decoder classifies its own failures, so this asks it rather than matching
// its wording — the answer decides whether a release is reported bad to a
// community database, which is not a decision to hang on a substring.
func isDataCorruptErr(err error) bool {
	// Typed only: a provider message or an article id can contain the decoder's
	// name without any article having been decoded. A temporary operation
	// outranks it (see isTemporaryFailure).
	return !isTemporaryFailure(err) && errors.Is(err, decode.ErrCorrupt)
}

// isFatalStreamErr reports whether a playback read error means this release
// will never deliver the bytes that were asked for: the article is gone from
// every provider, the data that came back was corrupt, or the file has more
// holes than the zero-fill policy tolerates. Isolated holes never reach here —
// the loader fills those and keeps the stream running.
func isFatalStreamErr(err error) bool {
	if err == nil || isTemporaryFailure(err) {
		return false
	}
	return isSegmentUnavailableErr(err) || isDataCorruptErr(err) || errors.Is(err, unpack.ErrTooManyZeroFills)
}

// primeRangeStart pulls the first byte of the range the client asked for before
// any status line is committed.
//
// http.ServeContent writes the 206 and its Content-Length up front and only then
// starts reading, so a release that cannot deliver the range answers with a
// full-length response that never produces a byte — the client sits on a promise
// nobody intends to keep. Reading first turns that into a verdict the handler can
// still act on, so a fatally damaged release fails over (or ends) promptly
// instead of stalling behind an honest-looking header.
//
// The byte comes from the same stream and the same segment ServeContent would
// fetch first, and the pool caches both hits and unanimous 430s, so a healthy
// stream pays a cache lookup rather than a second download.
//
// Which byte that is comes from http.ServeContent itself (see
// probeServedRange), not from a second reading of the Range syntax here: a
// suffix range starts at size-N, a multipart range at its first part, and a
// malformed or unsatisfiable range is answered 416 without reading anything.
func primeRangeStart(stream io.ReadSeeker, rangeHeader string, size int64) error {
	req := &http.Request{Method: http.MethodGet, Header: http.Header{}, URL: &url.URL{}}
	if strings.TrimSpace(rangeHeader) != "" {
		req.Header.Set("Range", rangeHeader)
	}
	return primeServedStart(stream, probeServedRange(req, http.Header{}, size), size)
}

// primeServedStart reads the first byte of served, the first byte
// http.ServeContent would send, over a stream of size bytes, reporting why it
// could not.
func primeServedStart(stream io.ReadSeeker, served servedRange, size int64) error {
	if stream == nil || size <= 0 {
		return nil
	}
	start := served.start
	if !served.reads {
		// ServeContent answers from the size alone: a 416 for a malformed or
		// unsatisfiable range, a 304, an empty body. Nothing is read, so there
		// is nothing to prove.
		return nil
	}
	if _, err := stream.Seek(start, io.SeekStart); err != nil {
		return err
	}
	var probe [1]byte
	_, err := stream.Read(probe[:])
	if _, seekErr := stream.Seek(0, io.SeekStart); err == nil {
		err = seekErr
	}
	// Only a bare end of file means the stream simply ended there. An error that
	// merely wraps io.EOF is a retrieval failure that says so: treating it as
	// the end of the file would let the 206 go out ahead of a read that cannot
	// deliver.
	if err == io.EOF {
		return nil
	}
	return err
}

var errRangeProbeDone = errors.New("range probe: first read reached")

// rangeProbe is the content http.ServeContent is run against to learn where its
// first read lands: it has a size, follows seeks, and ends the copy at the
// first Read, recording the position it was asked for. It never returns data.
type rangeProbe struct {
	mu      sync.Mutex
	size    int64
	pos     int64
	first   int64
	reading bool
}

func (p *rangeProbe) Seek(offset int64, whence int) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch whence {
	case io.SeekStart:
		p.pos = offset
	case io.SeekCurrent:
		p.pos += offset
	case io.SeekEnd:
		p.pos = p.size + offset
	}
	return p.pos, nil
}

func (p *rangeProbe) Read([]byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reading {
		p.reading, p.first = true, p.pos
	}
	return 0, errRangeProbeDone
}

func (p *rangeProbe) start() (int64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.first, p.reading
}

// discardResponse is the response http.ServeContent writes to when it is only
// being asked what it would do: it keeps the status and drops the body.
type discardResponse struct {
	header http.Header
	status int
}

func (d *discardResponse) Header() http.Header { return d.header }
func (d *discardResponse) Write(b []byte) (int, error) {
	if d.status == 0 {
		d.status = http.StatusOK
	}
	return len(b), nil
}
func (d *discardResponse) WriteHeader(code int) {
	if d.status == 0 {
		d.status = code
	}
}

// servedRange is what http.ServeContent would do for a request: the status it
// answers, the Content-Range it carries, and where its first read of the content
// lands (reads is false when it reads nothing).
type servedRange struct {
	status       int
	contentRange string
	start        int64
	reads        bool
}

// unsatisfiable reports a Range header ServeContent itself refuses with 416,
// which excludes a header it ignored (an If-Range that does not match answers
// the whole file with 200) and one it never reached.
func (r servedRange) unsatisfiable() bool { return r.status == http.StatusRequestedRangeNotSatisfiable }

// probeServedRange runs http.ServeContent for req against a content of size
// bytes that records where its first read lands, and reports what it did. The
// answer therefore follows the standard library's Range rules exactly (suffix,
// open-ended, multipart, If-Range, malformed and unsatisfiable alike) instead of
// a second interpretation of them that could drift from it.
//
// hdr is the header the real response will carry, content type included, so the
// probe and the serve decide alike: a response without a content type makes
// ServeContent sniff the content, and the probe's content must not be read.
func probeServedRange(req *http.Request, hdr http.Header, size int64) servedRange {
	if req == nil || size <= 0 {
		return servedRange{}
	}
	probeReq := req.Clone(req.Context())
	probeReq.Method = http.MethodGet
	h := hdr.Clone()
	if h == nil {
		h = http.Header{}
	}
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/octet-stream")
	}
	content := &rangeProbe{size: size}
	resp := &discardResponse{header: h}
	http.ServeContent(resp, probeReq, "", time.Time{}, content)
	start, reads := content.start()
	return servedRange{status: resp.status, contentRange: h.Get("Content-Range"), start: start, reads: reads}
}

func isPlayPrepareCancellation(err error) bool {
	if err == nil || errors.Is(err, ErrPlaybackStartupTimeout) {
		return false
	}
	return errors.Is(err, context.Canceled)
}

// isIndexerLimitErr reports whether a failure came from the indexer declining
// to serve us — a quota, a throttle, or a 429/5xx on the grab — rather than
// from anything wrong with the release.
//
// indexer.ErrRateLimited is the authoritative signal. The string matching below
// stays as a backstop for limit errors that reach us across a boundary that
// flattens the wrap chain (persisted attempt reasons, proxied indexers), which
// is also how a plain HTTP 429 used to slip through: it matched none of these
// phrases and so earned the release a full-TTL ban.
func isIndexerLimitErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, indexer.ErrRateLimited) {
		return true
	}
	value := strings.ToLower(err.Error())
	return strings.Contains(value, "download limit reached") ||
		strings.Contains(value, "api limit reached") ||
		strings.Contains(value, "request limit reached") ||
		strings.Contains(value, "returned status 429")
}

// redirectToNextSlotOrFail sends the client to the next failover slot, or
// disconnects it when no slot is left. Used on the two paths where a slot is
// already known to have failed before any response was written.
func (s *Server) redirectToNextSlotOrFail(w http.ResponseWriter, r *http.Request, sessionID string, streamConfig *auth.Stream, logMsg string) {
	rt := s.runtime()
	nextID, deriveErr := s.deriveNextSlotID(r.Context(), sessionID, streamConfig)
	// The lookup can block; a client that left during it is not redirected.
	if r.Context().Err() != nil {
		return
	}
	if nextID != "" && deriveErr == nil {
		logger.Info(logMsg, "from", sessionID, "to", nextID)
		w.Header().Set("Location", s.slotLocation(r, streamConfig, nextID))
		w.WriteHeader(http.StatusFound)
		return
	}
	sess, _ := s.sessionManager.GetSession(sessionID)
	failPlayback(w, r, sess, rt.baseURL, streamConfig.IsErrorVideoMuted(rt.config), nil)
}

// slotLocation renders the Location for a redirect to another slot. The
// request's PlayServeOptions win, because a client on another origin (the
// Jellyfin layer) has no use for the addon base URL; otherwise it is the
// token-scoped play URL with the query carried along, so whatever the client
// appended survives the hop.
func (s *Server) slotLocation(r *http.Request, streamConfig *auth.Stream, slotPath string) string {
	if opts := playServeOptionsFromContext(r.Context()); opts.SlotLocation != nil {
		return opts.SlotLocation(slotPath)
	}
	location := s.baseURLWithToken(streamConfig) + "/play/" + slotPath
	if r.URL.RawQuery != "" {
		location += "?" + r.URL.RawQuery
	}
	return location
}

// handlePlay serves /play/{slot} for a Stremio client.
func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request, streamConfig *auth.Stream) {
	s.servePlaySlot(w, r, streamConfig, strings.TrimPrefix(r.URL.Path, "/play/"))
}

// servePlaySlot: resolve session (by slot path or existing), recover after cache/session eviction,
// optionally redirect if slot previously failed, then loop: try play → on error/probe/seek failure switch to next fallback → serve content.
func (s *Server) servePlaySlot(w http.ResponseWriter, r *http.Request, streamConfig *auth.Stream, requestedSessionID string) {
	playStart := time.Now()
	logger.Debug("Play request", "session", requestedSessionID)
	s.noteNextReleasePlay(r, streamConfig, requestedSessionID)

	// The user committed to a stream; stop any preload sweep for
	// this content so it stops competing with interactive playback for NNTP
	// connections.
	s.cancelPreloadForContentSlot(requestedSessionID)

	resolved, ok := s.resolvePlaybackSlot(w, r, streamConfig, requestedSessionID)
	if !ok {
		// Already answered: a 404, a redirect to the slot that opened or to a
		// fallback another request is playing, a 503 when another request
		// holds the slot, or the error video once the candidates ran out.
		return
	}
	defer resolved.cancel()
	// The serve releases the startup once playing; this only covers a serve
	// that ends before that (a panic), which would otherwise hold the session.
	defer resolved.startup.Release()

	s.servePlaybackStream(w, r, streamConfig, resolved, playStart)
}

func mediaContentType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv":
		return "video/x-matroska"
	case ".avi":
		return "video/x-msvideo"
	case ".mp4", ".m4v":
		return "video/mp4"
	default:
		return ""
	}
}

// setMediaHeaders puts the headers a media response carries on h. The content
// type is always explicit: a stream with no type of its own gets
// application/octet-stream, because without one http.ServeContent sniffs the
// first bytes of the content, which for a playback stream is an article fetch a
// HEAD or a rejected range must not cause. The range probe uses these same
// headers, so it and the real serve decide alike.
func setMediaHeaders(h http.Header, name string) {
	contentType := mediaContentType(name)
	if contentType == "" {
		// An extension the platform knows (.webm, .ts) keeps its own type; only a
		// name it cannot place falls back, so ServeContent never sniffs the stream.
		contentType = mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	}
	if contentType == "" {
		// One the serve decided ahead of the response from the content (sniffMediaType).
		contentType = h.Get("Content-Type")
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, filepath.Base(name)))
	h.Set("Accept-Ranges", "bytes")
	h.Set("Access-Control-Allow-Origin", "*")
}

func applyMediaResponseHeaders(w http.ResponseWriter, name string) {
	setMediaHeaders(w.Header(), name)
}

func newMediaResponseWriter(w http.ResponseWriter, name string) *bufferedResponseWriter {
	applyMediaResponseHeaders(w, name)
	return newBufferedResponseWriter(newWriteTimeoutResponseWriter(w, 10*time.Minute), 256*1024)
}

// preparedPlaybackStream is the server-side name for playback.Prepared.
type preparedPlaybackStream = playback.Prepared

func (s *Server) preparePlaybackStream(ctx context.Context, sess *session.Session) (preparedPlaybackStream, error) {
	return s.playback.Prepare(ctx, sess)
}

// prefetchNextFallbackAfterStart warms the next fallback once the client has
// bytes in hand.
//
// Deriving the next slot and pulling its NZB used to happen before the stream
// was even opened, which put a second NZB download — and the archive scan
// behind it — in the way of the play the user is waiting on. Failover is a
// contingency; it can be warmed on the far side of first byte.
func (s *Server) prefetchNextFallbackAfterStart(sessionID string, stream *auth.Stream) {
	if sessionID == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		nextSlotID, err := s.deriveNextSlotID(ctx, sessionID, stream)
		if err != nil || nextSlotID == "" {
			return
		}
		s.prefetchNextFallbackNZB(nextSlotID, stream)
	}()
}

// prefetchNextFallbackNZB starts a background goroutine to resolve the next fallback slot and
// download its NZB so that when we fail over to it, tryPlaySlot may find the NZB already loaded.
func (s *Server) prefetchNextFallbackNZB(nextSlotID string, stream *auth.Stream) {
	if nextSlotID == "" {
		return
	}
	go func(id string, stream *auth.Stream) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		sess, err := s.getOrResolveSession(ctx, id, stream)
		if err != nil {
			return
		}
		if _, err := sess.GetOrDownloadNZBWithContext(ctx, s.sessionManager); err != nil {
			logger.Trace("Prefetch NZB failed (next fallback)", "slot", id, "err", err)
		}
	}(nextSlotID, stream)
}

// deriveNextSlotID returns the next non-failed slot path after currentID by consulting the cached play list.
// If the stream uses the AIOStreams profile and has a failover order, it advances through that order; otherwise it increments the index.
func (s *Server) deriveNextSlotID(ctx context.Context, currentID string, stream *auth.Stream) (string, error) {
	streamId, contentType, id, currentIndex, ok := parseStreamSlotID(currentID)
	if !ok {
		return "", nil
	}
	key := StreamSlotKey{StreamID: streamId, ContentType: contentType, ID: id}
	isAIOStreams := streamUsesAIOStreamsProfile(stream)
	list, err := s.buildPlaylist(ctx, key, isAIOStreams, stream)
	if err != nil || list == nil {
		return "", err
	}
	list = s.applyExposedPlaylistOrder(list, key, stream)
	if list == nil {
		return "", nil
	}
	return s.deriveNextSlotIDFromPlaylist(currentID, key, currentIndex, list, stream), nil
}

func (s *Server) deriveNextSlotIDFromPlaylist(currentID string, key StreamSlotKey, currentIndex int, list *playlistResult, stream *auth.Stream) string {
	n := len(list.Candidates)
	useSlotPaths := len(list.SlotPaths) == n
	startIndex := currentIndex + 1
	if useSlotPaths {
		foundCurrent := false
		for i, slotPath := range list.SlotPaths {
			if slotPath == currentID {
				startIndex = i + 1
				foundCurrent = true
				break
			}
		}
		if !foundCurrent {
			startIndex = s.nextSlotPositionFromFailoverOrder(currentID, key, list, stream)
		}
		if startIndex < 0 {
			startIndex = 0
			for i, slotPath := range list.SlotPaths {
				_, _, _, slotIndex, ok := parseStreamSlotID(slotPath)
				if !ok {
					continue
				}
				if slotIndex <= currentIndex {
					startIndex = i + 1
					continue
				}
				break
			}
		}
		if startIndex > n {
			return ""
		}
	}

	// Sequential fallback: increment index, skip slots already marked as failed.
	for i := startIndex; i < n; i++ {
		slotPath := key.SlotPath(i)
		if useSlotPaths {
			slotPath = list.SlotPaths[i]
		}
		if !s.sessionManager.GetSlotFailedDuringPlayback(slotPath) {
			return slotPath
		}
	}
	return ""
}

// nextSlotPositionFromFailoverOrder finds where failover continues when the
// current slot has already been purged from the play list. An AIOStreams list
// follows the order the client posted, not slot index order, so the slot that
// comes next is the one after currentID in that order — comparing indexes
// would skip every lower-numbered slot ranked behind the failed one. Returns
// the list position to resume from, len(list.SlotPaths) when nothing follows,
// or -1 when the order does not place currentID.
func (s *Server) nextSlotPositionFromFailoverOrder(currentID string, key StreamSlotKey, list *playlistResult, stream *auth.Stream) int {
	if !streamUsesAIOStreamsProfile(stream) {
		return -1
	}
	order := s.sessionManager.GetStreamFailoverOrder(streamToken(stream), key.CacheKey())
	for j, entry := range order {
		if entry != currentID {
			continue
		}
		positions := make(map[string]int, len(list.SlotPaths))
		for i, slotPath := range list.SlotPaths {
			positions[slotPath] = i
		}
		for _, next := range order[j+1:] {
			if i, ok := positions[next]; ok {
				return i
			}
		}
		return len(list.SlotPaths)
	}
	return -1
}

// switchToNextFallback derives the next fallback slot from the cached play list and returns its session.
// Returns (nil, "", nil) when there is no next slot, or (nil, "", err) on a resolve error.
func (s *Server) switchToNextFallback(ctx context.Context, sess *session.Session, stream *auth.Stream) (*session.Session, string, error) {
	currentID := sess.ID
	streamID, contentType, id, currentIndex, ok := parseStreamSlotID(currentID)
	if !ok {
		return nil, "", nil
	}
	key := StreamSlotKey{StreamID: streamID, ContentType: contentType, ID: id}
	isAIOStreams := streamUsesAIOStreamsProfile(stream)
	list, err := s.buildPlaylist(ctx, key, isAIOStreams, stream)
	if err != nil || list == nil {
		return nil, "", err
	}
	list = s.applyExposedPlaylistOrder(list, key, stream)
	if list == nil {
		return nil, "", nil
	}
	for {
		nextID := s.deriveNextSlotIDFromPlaylist(currentID, key, currentIndex, list, stream)
		if nextID == "" {
			return nil, "", nil
		}
		nextSess, err := s.sessionManager.GetSession(nextID)
		if err != nil {
			_, _, _, nextIndex, nextOK := parseStreamSlotID(nextID)
			if !nextOK {
				return nil, "", nil
			}
			nextSess, err = s.resolveStreamSlotFromPlaylist(key, nextIndex, list, stream)
		}
		if err == nil {
			return nextSess, nextID, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, "", err
		}
		logger.Info("Skipping unresolved fallback slot", "from", currentID, "to", nextID, "err", err)
		s.sessionManager.SetSlotFailedDuringPlayback(nextID)
		currentID = nextID
		_, _, _, currentIndex, ok = parseStreamSlotID(currentID)
		if !ok {
			return nil, "", nil
		}
	}
}

func (s *Server) getOrResolveSession(ctx context.Context, sessionID string, stream *auth.Stream) (*session.Session, error) {
	sess, err := s.sessionManager.GetSession(sessionID)
	if err == nil {
		return sess, nil
	}
	if streamId, contentType, id, index, ok := parseStreamSlotID(sessionID); ok {
		key := StreamSlotKey{StreamID: streamId, ContentType: contentType, ID: id}
		sess, err = s.resolveStreamSlot(ctx, key, index, stream)
		if err != nil {
			return nil, err
		}
		return sess, nil
	}
	return nil, err
}

// purgeFailedRelease retires a release after a failed attempt. durable says
// whether the failure actually proved the release broken: only then does the
// verdict outlive the attempt as a library bad status and a multi-day ban. An
// inconclusive failure still fails the slot and drops the release from the
// in-memory playlist so failover moves on, but leaves nothing behind — the
// release is offered again on the next search.
func (s *Server) purgeFailedRelease(sess *session.Session, reason string, durable bool, copyOnly bool) {
	rt := s.runtime()
	if s == nil || sess == nil {
		return
	}
	detailsURL := strings.TrimSpace(sess.ReleaseURL())
	releaseTitle := ""
	if rel := sess.Release(); rel != nil {
		releaseTitle = strings.TrimSpace(rel.Title)
	}

	if !durable {
		logger.Info("Release attempt failed inconclusively; no persistent bad verdict recorded",
			"url", detailsURL, "title", releaseTitle, "reason", reason)
	}

	// 1. Mark bad in the library (kept stored so the Library UI can show and
	// filter bad releases; excluded from playback candidates by the store).
	if durable && s.attemptRecorder != nil {
		if libStore := s.attemptRecorder.LibraryStore(); libStore != nil {
			if detailsURL != "" {
				libStore.MarkStatusByDetailsURL(detailsURL, persistence.LibraryStatusBad, reason)
				logger.Info("Marked release bad in library", "url", detailsURL, "title", releaseTitle, "reason", reason)
			}
			// Title marking condemns every copy of the release at once, so it
			// waits until the release itself has been given up on. One copy's
			// missing articles say nothing about another indexer's NZB.
			if releaseTitle != "" && !copyOnly {
				libStore.MarkStatusByTitle(releaseTitle, persistence.LibraryStatusBad, reason)
			}
			s.libraryRowsWentBad(reason)
		}
		// 1b. Persist the verdict so the release stays filtered across restarts —
		// in-memory cache purges alone let the indexer re-offer the same broken
		// release after every restart.
		if badStore := s.attemptRecorder.BadReleaseStore(); badStore != nil && detailsURL != "" {
			ttl := config.DefaultBadReleaseTTLHours * time.Hour
			if rt.config != nil {
				ttl = rt.config.EffectiveBadReleaseTTL()
			}
			if ttl > 0 {
				badStore.MarkBad(detailsURL, releaseTitle, reason, ttl)
				logger.Info("Recorded persistent bad-release verdict", "url", detailsURL, "title", releaseTitle, "ttl", ttl)
			}
		}
	}

	// A copy-scoped verdict stops here: the persistent record keeps this NZB
	// out of future searches, while the slot stays playable through the copy
	// the cursor has already moved to. Removing the candidate or marking the
	// slot failed would throw away the copies that have not been tried.
	if copyOnly {
		logger.Info("Retired one copy of a release; slot continues with the next copy",
			"url", detailsURL, "title", releaseTitle, "slot", sess.ID, "reason", reason)
		return
	}

	// 2. Invalidate in-memory caches (playlistCache and rawSearchCache)
	if streamID, contentType, id, _, ok := parseStreamSlotID(sess.ID); ok && detailsURL != "" {
		s.markCachedReleaseUnavailable(StreamSlotKey{
			StreamID:    streamID,
			ContentType: contentType,
			ID:          id,
		}, detailsURL, sess.ID)
	}

	// Also filter out bad release from all active playlist & rawSearch entries in memory
	if detailsURL != "" {
		s.playlistCache.Range(func(key, value interface{}) bool {
			if ent, _ := value.(*playlistCacheEntry); ent != nil && ent.result != nil {
				nextResult := clonePlaylistResult(ent.result)
				if markPlaylistResultUnavailable(nextResult, StreamSlotKey{}, detailsURL, sess.ID) {
					if len(nextResult.Candidates) == 0 {
						s.playlistCache.Delete(key)
					} else {
						s.playlistCache.Store(key, &playlistCacheEntry{result: nextResult, until: ent.until})
					}
				}
			}
			return true
		})
		s.rawSearchCache.Range(func(key, value interface{}) bool {
			if ent, _ := value.(*rawSearchCacheEntry); ent != nil && ent.raw != nil {
				nextRaw := cloneRawSearchResult(ent.raw)
				if markRawSearchResultUnavailable(nextRaw, detailsURL) {
					if len(nextRaw.IndexerReleases) == 0 {
						s.rawSearchCache.Delete(key)
					} else {
						s.rawSearchCache.Store(key, &rawSearchCacheEntry{raw: nextRaw, until: ent.until})
					}
				}
			}
			return true
		})
	}

	// 3. Mark slot failed in session manager so failover redirects immediately —
	// unless a replacement now holds it: a report can outlive the session it is
	// about (the AvailNZB call above), and must not fail a healthy successor.
	s.sessionManager.FailSlotUnlessReplaced(sess)
}

func (s *Server) applyReportedBadReleaseToCaches(sess *session.Session, outcome availnzb.ReportOutcome, durable, copyOnly bool) {
	if s == nil || sess == nil {
		return
	}
	s.purgeFailedRelease(sess, outcome.Reason, durable, copyOnly)
}

// reportBadReleaseOutcome runs the shared bad-release ritual: derive the
// default outcome, report to AvailNZB when permitted, then apply the verdict
// to the playlist/raw caches. requireReportGate preserves the serve-path rule
// that only definitive failures reach AvailNZB; the preload sweep
// path gates on preloadConfirmsBadRelease before calling and passes false.
//
// copyOnly says the failure retires one NZB rather than the release behind it,
// which is what a slot that still has an untried same-release copy needs: the
// report and the persistent verdict are keyed by details URL and stay
// accurate, while the candidate and the slot survive.
func (s *Server) reportBadReleaseOutcome(sess *session.Session, streamErr error, requireReportGate, copyOnly bool) availnzb.ReportOutcome {
	rt := s.runtime()
	availOutcome := availOutcomeForFailure(streamErr)
	// A failure to look settles nothing, whatever gate the caller passed: no report, no
	// durable verdict, and no slot or candidate-cache mutation.
	if isTemporaryFailure(streamErr) {
		return availOutcome
	}
	// Whatever gate the caller passes, an attempt that proved nothing about the
	// release is never reported to a shared availability database.
	//
	// The same holds for a scan that was only a fast probe: it did not look hard
	// enough to say a release is bad, so whichever gate the caller passed (the
	// preload sweep passes none), it is not reported either.
	canReport := rt.availReporter != nil && isReportableEvidence(streamErr) &&
		(!requireReportGate || s.shouldReportBadReleaseToAvailNZB(streamErr))
	if canReport && sess.OnceDone(onceSuccessRecorded) {
		// The session already reported good; a failure arriving after that is
		// late (a duplicate's startup, a stale read) and must not send a bad
		// report behind it. Callers that claim the failure first make this
		// final: once their claim is in, no success can follow.
		canReport = false
		availOutcome = availnzb.SkippedOutcome("This session was already reported good to AvailNZB.")
	} else if canReport {
		if shouldReportBadReleaseAllProviders(streamErr) {
			availOutcome = rt.availReporter.ReportBadAllProviders(sess, streamErr.Error())
		} else {
			availOutcome = rt.availReporter.ReportBad(sess, streamErr.Error())
		}
	}
	s.applyReportedBadReleaseToCaches(sess, availOutcome, conclusiveBadRelease(streamErr), copyOnly)
	return availOutcome
}

// conclusiveBadRelease reports whether a failure proves the release itself is
// broken, as opposed to the attempt having been cut short. Only a conclusive
// failure earns a durable verdict; the cases carved out here are all ones the
// code already describes as temporary elsewhere, yet each of them used to
// leave the release banned for the full bad-release TTL.
func conclusiveBadRelease(streamErr error) bool {
	if streamErr == nil || isTemporaryFailure(streamErr) {
		return false
	}
	switch {
	case errors.Is(streamErr, ErrPlaybackStartupTimeout),
		errors.Is(streamErr, context.DeadlineExceeded),
		errors.Is(streamErr, context.Canceled),
		errors.Is(streamErr, unpack.ErrArchiveFastProbe),
		// Our episode matcher failed to line the target up with a file in the
		// archive. That is a verdict about the match, not about the release —
		// obfuscated inner filenames and multi-episode packs both land here
		// while holding the episode we asked for.
		errors.Is(streamErr, unpack.ErrEpisodeTargetNotFound),
		// A provider outage, an unverified 430 or any other retrieval that did
		// not prove the article gone: this attempt failed, the release was not
		// shown to be bad.
		isInconclusiveRetrievalErr(streamErr),
		isIndexerLimitErr(streamErr):
		return false
	}
	return true
}

// preloadConfirmsBadRelease decides whether a preload failure is a
// confident bad-release signal worth poisoning the slot and reporting to AvailNZB.
//
// It extends the serve-time classifier with cause-aware detection: the forced-decode
// probe surfaces the underlying stream error, so a missing (430) or corrupt article
// discovered *past* the STAT-sampled header — exactly what the deep probe is for —
// counts as confirmed bad. Inconclusive failures (timeout, cancellation, or a merely
// undecodable-on-client codec) do NOT match, so a transient blip never poisons a good
// release.
func (s *Server) preloadConfirmsBadRelease(streamErr error) bool {
	if streamErr == nil || isTemporaryFailure(streamErr) {
		return false
	}
	// A fast probe is not a verdict, even when what it wraps is one: the typed
	// causes it now keeps (a missing article, a decoder failure) are evidence
	// about the article that was read, not about whether the scan looked hard
	// enough to condemn the release. Checked here, before anything local is
	// retired, and again where a report would leave the process.
	if errors.Is(streamErr, unpack.ErrArchiveFastProbe) {
		return false
	}
	return s.shouldReportBadReleaseToAvailNZB(streamErr) || isSegmentUnavailableErr(streamErr) || isDataCorruptErr(streamErr)
}

func (s *Server) shouldReportBadReleaseToAvailNZB(streamErr error) bool {
	if isTemporaryFailure(streamErr) || isStructuralFailure(streamErr) {
		return false
	}
	// Fast mode skips some deeper diagnostics (e.g. exhaustive archive checks).
	// Only report bad availability when failure is still clearly definitive.
	return isDefinitiveUnavailableStartupErr(streamErr) || isDataCorruptErr(streamErr)
}

func shouldReportBadReleaseAllProviders(streamErr error) bool {
	if streamErr == nil || isTemporaryFailure(streamErr) {
		return false
	}
	// This means failures exceeded the tolerated missing-segment threshold,
	// so we report using all active providers for better AvailNZB signal quality.
	// Which providers a report names, if one is sent at all: whether it is sent is
	// decided by isReportableEvidence in reportBadReleaseOutcome.
	return errors.Is(streamErr, unpack.ErrTooManyZeroFills) || isDefinitiveUnavailableStartupErr(streamErr)
}

func isDefinitiveUnavailableStartupErr(streamErr error) bool {
	if streamErr == nil {
		return false
	}
	// This specific startup probe error means the first segment is missing (430)
	// across selected providers, which is a reliable bad-release signal.
	return errors.Is(streamErr, ErrFirstSegmentUnavailable)
}

func normalizeAttemptReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "eof":
		return "No playable media stream could be opened from this release (EOF)."
	case strings.Contains(lower, "playback ended too early to classify this release"):
		return trimmed
	default:
		return trimmed
	}
}

func availOutcomeForFailure(err error) availnzb.ReportOutcome {
	if err == nil {
		return availnzb.ReportOutcome{}
	}
	switch {
	// AvailNZB tracks article availability, and a compressed release's articles
	// are all present — it is simply packed in a form we can never stream. The
	// local bad-release verdict is durable; the shared database is left alone.
	case errors.Is(err, unpack.ErrCompressedArchive):
		return availnzb.SkippedOutcome("Not reported to AvailNZB because the release is compressed rather than unavailable; its articles are fine, it just cannot be streamed.")
	case errors.Is(err, unpack.ErrArchiveFastProbe):
		return availnzb.SkippedOutcome("Not reported to AvailNZB because fast mode used heuristic archive probing.")
	case isIndexerLimitErr(err):
		return availnzb.SkippedOutcome("Not reported to AvailNZB because the failure was caused by an indexer or provider limit.")
	// Ahead of every evidence case: an unverified 430, or a deadline that ran out
	// beside a missing article or a decoder complaint, proves nothing.
	case isTemporaryFailure(err):
		return availnzb.SkippedOutcome("Not reported to AvailNZB because retrieval was inconclusive (it did not finish, timed out or was cancelled): the articles may still be available, so this attempt says nothing about the release.")
	// The cases below are also the reason the library and the bad-release log
	// show, so they say what was found rather than only why AvailNZB was not
	// told: the release is unplayable here, and the local verdict stands. Each
	// says what actually established it, and only that:
	//
	//   - BODY evidence: the loader's typed verdict, which rests on the pool's
	//     attestation, is the one thing that may claim every provider was asked.
	//     A 430 in the error text claims nothing.
	//   - the startup STAT check: its own sentinel, and it says STAT, not an NZB.
	//   - the NZB itself: an article it never carried, which no provider is
	//     asked about.
	//   - a decoder: the article arrived and its bytes are damaged, which is not
	//     the article being missing.
	// Structural: no provider was asked, so none of these may be described as
	// articles missing from providers.
	case errors.Is(err, ErrNZBStructurallyIncomplete):
		// What the NZB lacks differs, and the stored reason says which: a volume's header
		// article is one gap, the hole budgets are another.
		if errors.Is(err, unpack.ErrSegmentNotInNZB) {
			return availnzb.SkippedOutcome("This NZB has no article for the header of an archive volume, so the release cannot be opened. No provider was asked, so this is not reported to AvailNZB.")
		}
		return availnzb.SkippedOutcome("This NZB is structurally incomplete: too many articles, or too long a run of them, are missing from the NZB itself. No provider was asked, so this is not reported to AvailNZB.")
	case errors.Is(err, unpack.ErrTooManyZeroFills):
		return availnzb.SkippedOutcome("The release has more missing articles than playback tolerates. This is a local limit on holes, not evidence from a provider, and it is not reported to AvailNZB.")
	case errors.Is(err, unpack.ErrSegmentMissing):
		return availnzb.SkippedOutcome("Articles are missing on every provider you use (430 No Such Article). Not reported to AvailNZB because providers on other backbones may still carry them.")
	case errors.Is(err, ErrFirstSegmentUnavailable):
		return availnzb.SkippedOutcome("The startup availability check found part of the release unavailable. Not reported to AvailNZB because providers on other backbones may still carry it.")
	case errors.Is(err, unpack.ErrSegmentNotInNZB):
		return availnzb.SkippedOutcome("This NZB has no article for part of the release. Not reported to AvailNZB because another NZB of the same release may be complete.")
	case isDataCorruptErr(err):
		return availnzb.SkippedOutcome("The decoder found the article data damaged: this is corruption, not a missing article. It was not reported to AvailNZB from here.")
	default:
		return availnzb.ReportOutcome{}
	}
}

func (s *Server) recordAttemptParamsForOutcome(sess *session.Session, success bool) persistence.RecordAttemptParams {
	contentType := sess.ContentType
	if contentType == "" {
		contentType = "movie"
		if sess.ContentIDs != nil && (sess.ContentIDs.Season > 0 || sess.ContentIDs.Episode > 0) {
			contentType = "series"
		}
	}
	contentID := sess.ContentID
	if contentID == "" && sess.ContentIDs != nil {
		if sess.ContentIDs.ImdbID != "" {
			contentID = sess.ContentIDs.ImdbID
		} else if sess.ContentIDs.TvdbID != "" {
			contentID = fmt.Sprintf("tvdb:%s:%d:%d", sess.ContentIDs.TvdbID, sess.ContentIDs.Season, sess.ContentIDs.Episode)
		}
	}
	return persistence.RecordAttemptParams{
		StreamName:   sess.StreamName,
		ProviderName: providerNameFromHosts(providerHostsForOutcome(sess, success)),
		ContentType:  contentType,
		ContentID:    contentID,
		ContentTitle: sess.ContentTitle,
		IndexerName:  sess.ReleaseIndexer(),
		ReleaseTitle: sess.ReportReleaseName(),
		ReleaseURL:   sess.ReleaseURL(),
		ReleaseSize:  sess.ReportSize(),
		ServedFile:   sess.SelectedPlaybackFile(),
		MatchType:    matchTypeForSession(sess, contentType),
		SlotPath:     sess.ID,
	}
}

func matchTypeForSession(sess *session.Session, contentType string) string {
	if sess == nil || contentType != "series" {
		return ""
	}
	releaseTitle := strings.TrimSpace(sess.ReportReleaseName())
	if releaseTitle == "" {
		return ""
	}
	targetSeason, targetEpisode, ok := sessionTargetFromAttemptContext(sess)
	if !ok {
		return ""
	}
	parsed := searchparser.ParseReleaseTitle(releaseTitle)
	if parsed == nil {
		return ""
	}
	if targetEpisode > 0 {
		// The air date counts as it did in search validation: a daily show's
		// release named only by that date is the exact episode. The absolute
		// number is left out, so anime classifies as before.
		target := searchparser.EpisodeTarget{Season: targetSeason, Episode: targetEpisode}
		if sess.ContentIDs != nil {
			target.AirDate = sess.ContentIDs.AirDate
		}
		switch parsed.TargetMatchRank(target) {
		case 4:
			return "exact_episode"
		case 3:
			return "multi_episode"
		case 2:
			return "season_pack"
		case 1:
			return "complete_pack"
		default:
			return ""
		}
	}
	switch {
	case parsed.IsShowPack():
		return "complete_pack"
	case parsed.IsSeasonPack(targetSeason):
		return "season_pack"
	case parsed.HasSeason(targetSeason):
		return "season_match"
	default:
		return ""
	}
}

func allowLargestDirectFallbackForSession(sess *session.Session) bool {
	if sess == nil {
		return false
	}
	switch strings.TrimSpace(sess.ContentType) {
	case "movie":
		return true
	case "series":
		return matchTypeForSession(sess, "series") == "exact_episode"
	default:
		return false
	}
}

// sessionTargetFromAttemptContext is the season and episode the session was
// opened for, and whether it named a season at all. Season 0 is Stremio's
// Specials season, so it is a season here.
func sessionTargetFromAttemptContext(sess *session.Session) (season, episode int, ok bool) {
	if sess == nil {
		return 0, 0, false
	}
	if sess.ContentIDs != nil && !sess.ContentIDs.Seasonless {
		return sess.ContentIDs.Season, sess.ContentIDs.Episode, true
	}
	contentID := strings.TrimSpace(sess.ContentID)
	if contentID == "" {
		return 0, 0, false
	}
	parts := strings.Split(contentID, ":")
	if len(parts) < 3 {
		return 0, 0, false
	}
	season, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-2]))
	if err != nil || season < 0 {
		return 0, 0, false
	}
	episode, err = strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil || episode < 0 {
		return season, 0, true
	}
	return season, episode, true
}

func providerNameFromHosts(hosts []string) string {
	if len(hosts) == 0 {
		return ""
	}
	return strings.Join(hosts, ", ")
}

func providerHostsForOutcome(sess *session.Session, success bool) []string {
	if sess == nil {
		return nil
	}
	if success {
		return sess.ServedProviderHosts()
	}
	hosts := sess.UsedProviderHosts()
	if len(hosts) > 0 {
		return hosts
	}
	return sess.AttemptedProviderHosts()
}

// recordPreloadAttempt inserts a preload row when we are about to try playing a slot (result not yet known).
func (s *Server) recordPreloadAttempt(sess *session.Session) {
	if s.attemptRecorder == nil || sess == nil {
		return
	}
	s.attemptRow(sess)
	s.notifyAttemptRecorded()
}

// attemptRow returns the id of sess's own History row, inserting it as pending
// the first time. Every History write about sess goes to this row only.
//
// A session can end without a verdict — a cancelled start nobody resumed, an
// eviction, a stale startup whose slot moved on — and nothing else would then
// settle its row, so it is settled when the session closes, as a short play
// (no verdict on the release), keeping any reason already on the row. A
// session with a verdict claimed is left to the verdict's writer, which may
// still be reporting to AvailNZB; a verdict already on the row stands.
// Best effort: a close at process exit may not get its write in.
//
// The row is named by id and database generation together, so after a
// database switch no write about it can select an unrelated row.
func (s *Server) attemptRow(sess *session.Session) (id, gen int64) {
	return sess.AttemptRow(func() (int64, int64) {
		ref := s.attemptRecorder.RecordPreloadAttempt(s.recordAttemptParamsForOutcome(sess, false))
		if ref.ID > 0 {
			context.AfterFunc(sess.Context(), func() {
				if !sess.OnceDone(onceSuccessRecorded) && !sess.OnceDone(onceFailureRecorded) {
					s.attemptRecorder.ResolvePendingAttempt(persistence.RecordAttemptParams{ID: ref.ID, Gen: ref.Gen, FailureReason: attemptEndedUnclassified})
				}
				s.notifyAttemptRecorded()
			})
		}
		return ref.ID, ref.Gen
	})
}

// attemptEndedUnclassified reads as a short play in History (see
// pendingAttemptResolutionReason), not as a failure of the release.
const attemptEndedUnclassified = "Playback probe ended before the good threshold was reached. The session closed before a verdict."

// recordAttempt writes one NZB attempt to the persistence layer when attemptRecorder is set (or updates existing preload row).
// notifyAttemptRecorded pokes the dashboard after an attempt row changes.
func (s *Server) notifyAttemptRecorded() {
	if s.onAttemptRecorded != nil {
		s.onAttemptRecorded()
	}
}

func (s *Server) recordAttempt(sess *session.Session, success bool, failureReason string, availOutcome availnzb.ReportOutcome) {
	// Scored ahead of the recorder check: the grab counters feed the live stats
	// endpoint, which answers with or without a persistence layer behind it.
	s.scoreGrabOutcome(sess, success)
	if s.attemptRecorder == nil || sess == nil {
		return
	}
	s.clearPendingAttemptResolution(sess)
	p := s.recordAttemptParamsForOutcome(sess, success)
	p.ID, p.Gen = s.attemptRow(sess)
	p.Success = success
	p.FailureReason = normalizeAttemptReason(failureReason)
	p.AvailStatus = availOutcome.Status
	p.AvailReason = availOutcome.Reason
	s.attemptRecorder.RecordAttempt(p)
	s.notifyAttemptRecorded()
}

// scoreGrabOutcome credits or debits the indexer that supplied this session's
// NZB, on the two verdicts that are conclusive about the grab: playback proven
// good, or a failure before any playable candidate existed. The pending
// resolution path deliberately does not come through here — a viewer who quits
// after ten seconds says nothing about the NZB, and per the fail-open rule only
// definitive evidence may count against a source.
//
// Library-sourced plays are skipped: those NZB bytes came off disk, so no grab
// happened and the indexer named on the release is a "StreamNZB Library - x"
// label rather than a configured indexer.
func (s *Server) scoreGrabOutcome(sess *session.Session, success bool) {
	if s == nil || sess == nil {
		return
	}
	rel := sess.Release()
	if rel == nil || rel.IsLibraryResult() {
		return
	}
	if !sess.Once(onceGrabScored) {
		return
	}
	s.addGrabIndexerOutcome(rel.Indexer, success, rel.UniqueHit)
}

func (s *Server) recordFailureAttempt(sess *session.Session, streamErr error, availOutcome availnzb.ReportOutcome) {
	s.recordAttempt(sess, false, errorString(streamErr), availOutcome)
}

func (s *Server) recordPendingAttempt(sess *session.Session, reason string, availOutcome availnzb.ReportOutcome) {
	if s.attemptRecorder == nil || sess == nil {
		return
	}
	p := s.recordAttemptParamsForOutcome(sess, true)
	p.ID, p.Gen = s.attemptRow(sess)
	p.FailureReason = normalizeAttemptReason(reason)
	p.AvailStatus = availOutcome.Status
	p.AvailReason = availOutcome.Reason
	s.attemptRecorder.UpdatePendingAttempt(p)
	s.notifyAttemptRecorded()
	s.schedulePendingAttemptResolution(sess, reason, availOutcome)
}

const pendingAttemptResolutionDelay = 3 * time.Second

func pendingAttemptResolutionReason(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return "Playback probe ended before the good threshold was reached."
	}
	return "Playback probe ended before the good threshold was reached. " + trimmed
}

func (s *Server) clearPendingAttemptResolution(sess *session.Session) {
	sess.CancelDeferred()
}

func (s *Server) schedulePendingAttemptResolution(sess *session.Session, reason string, availOutcome availnzb.ReportOutcome) {
	if s == nil || s.attemptRecorder == nil || sess == nil || sess.ID == "" {
		return
	}
	sessionID := sess.ID
	token := sess.BeginDeferred()
	finalReason := pendingAttemptResolutionReason(reason)
	go func() {
		ticker := time.NewTicker(pendingAttemptResolutionDelay)
		defer ticker.Stop()

		for {
			<-ticker.C
			// A newer resolution, or an explicit clear, supersedes this one.
			if !sess.DeferredIsCurrent(token) {
				return
			}
			if !sess.IsActivelyServing() {
				break
			}
		}

		sess.CancelDeferred()

		p := s.recordAttemptParamsForOutcome(sess, false)
		p.ID, p.Gen = sess.AttemptRow(nil)
		p.Success = false
		p.FailureReason = normalizeAttemptReason(finalReason)
		p.AvailStatus = availOutcome.Status
		p.AvailReason = availOutcome.Reason
		s.attemptRecorder.ResolvePendingAttempt(p)
		if s.onAttemptRecorded != nil {
			s.onAttemptRecorded()
		}
		logger.Debug("Resolved stale pending attempt", "session", sessionID, "reason", finalReason)
	}()
}

func (s *Server) logBelowGoodThresholdOnce(sess *session.Session, sessionID string, serveDuration time.Duration, minBytes int64, minDuration time.Duration, reason string) {
	if s == nil {
		return
	}
	// Gated on the session when there is one. Without a session there is
	// nothing to gate against, and this is only a diagnostic.
	if sess != nil && !sess.Once(onceThresholdLogged) {
		return
	}
	bytesRead := int64(0)
	if sess != nil {
		bytesRead = sess.BytesRead()
	}
	logger.Debug("Skipping success bookkeeping below good threshold",
		"session", sessionID,
		"bytes_read", bytesRead,
		"serve_duration", serveDuration,
		"min_bytes", minBytes,
		"min_duration", minDuration,
		"reason", reason,
	)
}

// commitGoodAttemptIfQualified records a successful attempt once the play has
// run long enough and far enough to count. It reports whether the session has
// committed, including when an earlier call already did it. rs marks a serve
// to a client that reports its own playback, nil for any other.
func (s *Server) commitGoodAttemptIfQualified(stream *auth.Stream, sess *session.Session, sessionID string, serveStartedAt time.Time, rs *reportingServe) bool {
	rt := s.runtime()
	if sess == nil {
		return false
	}
	committed := sess.OnceDone(onceSuccessRecorded)
	// A committed session may still owe this serve its scrobble start: a
	// reporting client's commit sends no transport start, and each reporting
	// serve settles its own once it qualifies.
	if committed && (sess.OnceDone(onceTransportStarted) || (rs != nil && rs.startDecided.Load())) {
		return true
	}
	// Measured over the whole session, not just this serve, so the logs and
	// the recorded reason agree with the threshold check.
	serveDuration := availnzb.PlayedDuration(sess, time.Since(serveStartedAt))
	minBytes := availnzb.DefaultMinBytesToReportGood
	minDuration := availnzb.DefaultMinDurationToReportGood
	if rt.availReporter != nil {
		minBytes = rt.availReporter.MinBytesToReportGood
		minDuration = rt.availReporter.MinDurationToReportGood
	}
	if !availnzb.QualifiesGood(sess, serveDuration, minBytes, minDuration) {
		return committed
	}
	if committed {
		s.scrobbleStart(stream, sess, rs)
		return true
	}
	// Claimed before anything is reported, and only while no failure is
	// recorded on the session: a sibling serve that qualifies after the copy
	// was condemned must not report it good. failServedCopy claims the other
	// way round, so the two verdicts exclude each other.
	if !sess.OnceUnless(onceSuccessRecorded, onceFailureRecorded) {
		if sess.OnceDone(onceSuccessRecorded) {
			// Another serve committed first; this one still settles its start.
			s.scrobbleStart(stream, sess, rs)
		}
		return true
	}
	availOutcome := availnzb.ReportOutcome{}
	if rt.availReporter != nil {
		availOutcome = rt.availReporter.ReportGood(sess, serveDuration)
	}
	s.recordAttempt(sess, true, "", availOutcome)
	sess.ResetOnce(onceThresholdLogged)
	// Playback is proven real at this point — the moment to tell the
	// watch-tracking targets the title is being watched (once per session; the
	// stop with final progress comes from the serve teardown).
	s.scrobbleStart(stream, sess, rs)
	// Populate the library from a real successful play, not just preload
	// pre-probe, so the cache reflects actual usage even when pre-probing is
	// limited or disabled. Skip sessions already sourced from the library.
	rel := sess.Release()
	if rel != nil && !rel.IsLibraryResult() {
		go s.saveSessionToLibrary(sess, sess.Blueprint(), sess.SelectedPlaybackFile(), 0, persistence.LibraryStatusGood)
	}
	// Flip any matching stored library rows to good. This covers sessions the
	// save above cannot: direct play carries no Release (title only, in
	// ContentTitle — set from the library item when played via its Play button),
	// and library-sourced sessions are deliberately not re-saved.
	if s.attemptRecorder != nil {
		if libStore := s.attemptRecorder.LibraryStore(); libStore != nil {
			const reason = "sustained playback reached good threshold"
			if rel != nil && rel.DetailsURL != "" {
				libStore.MarkStatusByDetailsURL(rel.DetailsURL, persistence.LibraryStatusGood, reason)
			}
			title := sess.ReportReleaseName()
			if title == "" {
				title = strings.TrimSpace(sess.ContentTitle)
			}
			if title != "" {
				libStore.MarkStatusByTitle(title, persistence.LibraryStatusGood, reason)
			}
		}
	}
	// A sustained good play overrides any stale persistent bad verdict (e.g. one
	// recorded after this playlist was cached, or a prior false positive).
	if s.attemptRecorder != nil && rel != nil && rel.DetailsURL != "" {
		if badStore := s.attemptRecorder.BadReleaseStore(); badStore != nil {
			badStore.Forget(rel.DetailsURL)
		}
	}
	logger.Info("Playback attempt reached good threshold",
		"session", sessionID,
		"bytes_read", sess.BytesRead(),
		"serve_duration", serveDuration,
		"min_bytes", minBytes,
		"min_duration", minDuration,
	)
	return true
}

func (s *Server) preloadSessionSync(ctx context.Context, sess *session.Session) (bool, error) {
	return s.playback.Preload(ctx, sess)
}

// preloadCacheKeyFromSlot derives the StreamSlotKey cache key from a slot path,
// so the preload cancel registry is keyed identically whether we register from a
// StreamSlotKey or cancel from a play request's session id.
func preloadCacheKeyFromSlot(slotPath string) string {
	sid, ct, id, _, ok := parseStreamSlotID(slotPath)
	if !ok {
		return ""
	}
	return StreamSlotKey{StreamID: sid, ContentType: ct, ID: id}.CacheKey()
}

// preloadCancelEntry boxes a cancel func so it can live in a sync.Map: func
// values are not comparable, so storing them bare would panic sync.Map's
// CompareAndDelete. A pointer to this struct is compared by identity instead.
type preloadCancelEntry struct {
	cancel context.CancelFunc
}

// registerPreloadCancel records the cancel func for an in-flight preload
// sweep under cacheKey, cancelling any older sweep for the same content.
// The returned cleanup removes the registration (only if still ours).
func (s *Server) registerPreloadCancel(cacheKey string, cancel context.CancelFunc) func() {
	if cacheKey == "" {
		return func() {}
	}
	entry := &preloadCancelEntry{cancel: cancel}
	if prev, loaded := s.preloadCancels.Swap(cacheKey, entry); loaded {
		if pe, ok := prev.(*preloadCancelEntry); ok && pe != nil && pe.cancel != nil {
			pe.cancel()
		}
	}
	return func() { s.preloadCancels.CompareAndDelete(cacheKey, entry) }
}

// cancelPreloadForContentSlot cancels any in-flight preload sweep
// for the content addressed by slotPath. Called when real playback starts so the
// preload sweep stops competing for NNTP connections with interactive startup.
func (s *Server) cancelPreloadForContentSlot(slotPath string) {
	cacheKey := preloadCacheKeyFromSlot(slotPath)
	if cacheKey == "" {
		return
	}
	if v, ok := s.preloadCancels.LoadAndDelete(cacheKey); ok {
		if pe, ok := v.(*preloadCancelEntry); ok && pe != nil && pe.cancel != nil {
			logger.Debug("Cancelling preload; real playback started", "key", cacheKey)
			pe.cancel()
		}
	}
}

// preloadSlots warms up to maxAttempts slots in order, stopping at the first
// one that probes clean. Failures that definitively prove a bad release are
// reported; anything inconclusive just moves to the next slot. Runs in the
// background under a 3-minute budget, cancellable via cacheKey when real
// playback starts.
//
// list is the play list the slots came from, when the caller has it; a slot
// with no live session is materialized from it (or from a lazily bootstrapped
// list) exactly the way a play request would. Sessions stopped being created
// eagerly per candidate when the /stream path was slimmed down, and this loop
// kept asking GetSession only — every slot silently skipped, so preloading has
// been a no-op since.
func (s *Server) preloadSlots(cacheKey string, slotPaths []string, list *playlistResult, maxAttempts int, stream *auth.Stream) {
	if maxAttempts <= 0 || len(slotPaths) == 0 {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		defer s.registerPreloadCancel(cacheKey, cancel)()

		attempts := 0
		for _, slotPath := range slotPaths {
			if attempts >= maxAttempts {
				return
			}
			if ctx.Err() != nil {
				return
			}
			sess, err := s.sessionManager.GetSession(slotPath)
			if err != nil {
				sess, err = s.resolvePreloadSession(ctx, slotPath, &list, stream)
			}
			if err != nil {
				logger.Debug("Preload: slot could not be resolved to a session", "slot", slotPath, "err", err)
				continue
			}
			// A library entry with a good verdict IS what the sweep walks the
			// list to find: a verified candidate whose startup is a cache
			// replay. Reaching one means everything above it has been dealt
			// with and the pick is covered — preloading anything below it
			// would spend indexer API downloads on releases behind a
			// known-good one. (Skipping-and-continuing here is what used to
			// burn the whole budget below a library #1.)
			//
			// A pending entry — stored but never validated — falls through and
			// is preloaded like any other candidate. It is the cheapest one on
			// the list: its NZB comes from the database, not an indexer API
			// hit, and a successful preload promotes it to good.
			if rel := sess.Release(); rel != nil && rel.IsLibraryResult() && libraryReleaseValidated(rel) {
				logger.Info("Preload stopping at validated library candidate",
					"attempt", attempts, "slot", sess.ID, "title", sess.ReportReleaseName())
				return
			}
			attempts++
			ok, probeErr := s.preloadSessionSync(ctx, sess)
			if ok {
				logger.Info("Preload found ready stream candidate",
					"attempt", attempts, "max_attempts", maxAttempts, "slot", sess.ID, "title", sess.ReportReleaseName())
				return
			}
			logger.Debug("Preload candidate failed, trying next failover candidate",
				"attempt", attempts, "max_attempts", maxAttempts, "slot", sess.ID, "err", probeErr)
			if s.preloadConfirmsBadRelease(probeErr) {
				s.retirePreloadedCopy(sess, probeErr, stream)
			}
		}
	}()
}

// retirePreloadedCopy applies a preload probe's confirmed bad-release verdict.
// Moving the slot on to another copy of the same release keeps the verdict on
// the NZB that failed. The real play then starts on a copy the probe never
// condemned — which needs the condemned copy's session out of the slot: left in
// place, the play request finds it by id and starts on the bad NZB again.
func (s *Server) retirePreloadedCopy(sess *session.Session, probeErr error, stream *auth.Stream) {
	switch s.sessionManager.RetireSlotCopy(sess, stream.EffectiveVariantAttempts(), true, func() {
		s.reportBadReleaseOutcome(sess, probeErr, false, true)
	}) {
	case session.SlotCopyRetired, session.SlotCopyAlreadyRetired:
		// Recorded, by this call or by the report that retired the copy first.
	case session.SlotCopyLast:
		s.reportBadReleaseOutcome(sess, probeErr, false, false)
	case session.SlotCopyBusy:
		// A play is starting on or serving the session. The slot is left to
		// the play — closing the session would end that request with no
		// response — but the verdict on this NZB still counts. Busy is only
		// reported while another copy remains, so copy-scoped is right here.
		s.reportBadReleaseOutcome(sess, probeErr, false, true)
	case session.SlotCopyGone:
		// The session left the slot some other way and has been closed, which
		// drops the release a verdict would be recorded against.
		logger.Debug("Preload verdict on a session that left its slot; nothing to record", "slot", sess.ID, "err", probeErr)
	}
}

// libraryReleaseValidated reports whether rel is a library-sourced release
// stored with a good verdict — validated when stored (or on a played-through
// stream), as opposed to pending, which only means the mapping work was saved.
func libraryReleaseValidated(rel *release.Release) bool {
	if rel == nil || !rel.IsLibraryResult() {
		return false
	}
	item, ok := rel.SourceIndexer.(*persistence.LibraryItem)
	return ok && item != nil && item.Status == persistence.LibraryStatusGood
}

// resolvePreloadSession materializes the deferred session for slotPath from the
// play list, bootstrapping the (cached) list once when the caller did not have
// one — the /failover-order entry point only has slot ids.
func (s *Server) resolvePreloadSession(ctx context.Context, slotPath string, listRef **playlistResult, stream *auth.Stream) (*session.Session, error) {
	sid, contentType, id, index, ok := parseStreamSlotID(slotPath)
	if !ok {
		return nil, fmt.Errorf("invalid slot path %q", slotPath)
	}
	key := StreamSlotKey{StreamID: sid, ContentType: contentType, ID: id}
	if key.StreamID == "" {
		key.StreamID = defaultStreamID
	}
	if *listRef == nil {
		list, err := s.bootstrapPlaylistForPlay(ctx, key, stream)
		if err != nil {
			return nil, err
		}
		*listRef = list
	}
	return s.resolveStreamSlotFromPlaylist(key, index, *listRef, stream)
}

func (s *Server) preloadTopPlaylistCandidates(key StreamSlotKey, list *playlistResult, stream *auth.Stream) {
	rt := s.runtime()
	if streamUsesAIOStreamsProfile(stream) {
		logger.Debug("Skipping preload in /stream for AIOStreams profile; waiting for /failover-order", "stream", key.StreamID)
		return
	}
	if list == nil || len(list.Candidates) == 0 {
		return
	}

	slotPaths := make([]string, len(list.Candidates))
	useSlotPaths := len(list.SlotPaths) == len(list.Candidates)
	for i := range list.Candidates {
		if useSlotPaths {
			slotPaths[i] = list.SlotPaths[i]
			continue
		}
		slotPaths[i] = key.SlotPath(i)
	}

	s.preloadSlots(key.CacheKey(), slotPaths, list, stream.EffectivePreloadAttempts(rt.config), stream)
}

func (s *Server) preloadTopFailoverOrder(order []string, stream *auth.Stream) {
	rt := s.runtime()
	if len(order) == 0 {
		return
	}
	s.preloadSlots(preloadCacheKeyFromSlot(order[0]), order, nil, stream.EffectivePreloadAttempts(rt.config), stream)
}

// sessionUnpackFiles adapts a session's loader files to the archive layer's
// interface, which is how a blueprint reaches the files it was built from.
func sessionUnpackFiles(sess *session.Session) []unpack.UnpackableFile {
	files := sess.Files()
	unpackFiles := make([]unpack.UnpackableFile, len(files))
	for i := range files {
		unpackFiles[i] = files[i]
	}
	return unpackFiles
}

// saveSessionToLibrary upserts the session's NZB + blueprint into the library.
// status follows the lifecycle: LibraryStatusPending as soon as the NZB and
// blueprint are known (so nothing is lost if validation/playback is interrupted),
// then LibraryStatusGood once validated or played through — a pending re-save
// never downgrades an existing good/bad verdict (enforced in StoreItem).
func (s *Server) saveSessionToLibrary(sess *session.Session, bp unpack.Blueprint, mediaFileName string, mediaFileSize int64, status string) {
	rt := s.runtime()
	rel := sess.Release()
	if s == nil || s.attemptRecorder == nil || sess == nil || rel == nil {
		return
	}
	// Auto-save is the setting for plays; a release handed in to be stored
	// (the download-client API) is saved regardless, that being the point.
	if rt.config != nil && !rt.config.EffectiveLibraryAutoSave() && !isIngestSession(sess) {
		return
	}
	libStore := s.attemptRecorder.LibraryStore()
	if libStore == nil {
		return
	}

	bpJSON := ""
	if data, ok := unpack.SerializeBlueprint(bp, sessionUnpackFiles(sess)); ok {
		// Reusable serialized form (plaintext STORE-mode RAR, or a direct file
		// and its segment map) — rehydrated on replay.
		bpJSON = string(data)
	} else if bp != nil {
		// Non-reusable blueprint type: keep a raw marshal so the HasBlueprint flag
		// still reflects presence, but it won't be rehydrated.
		if data, err := json.Marshal(bp); err == nil {
			bpJSON = string(data)
		}
	}

	capsJSON := ""
	if caps := sess.MediaCapabilities(); caps != nil {
		if data, err := json.Marshal(caps); err == nil {
			capsJSON = string(data)
		}
	}

	contentType := "movie"
	contentID := ""
	season := 0
	episode := 0
	airDate := ""
	var imdbID, tmdbID, tvdbID, kitsuID string

	if sess.ContentIDs != nil {
		imdbID = sess.ContentIDs.ImdbID
		tmdbID = sess.ContentIDs.TmdbID
		tvdbID = sess.ContentIDs.TvdbID
		kitsuID = sess.ContentIDs.KitsuID
		contentID = libraryContentID(imdbID, tmdbID, tvdbID, kitsuID)
		season = sess.ContentIDs.Season
		episode = sess.ContentIDs.Episode
		// A series row has an episode, or is a season-less or air-dated
		// one (a daily show whose date TVDB could not place). Only a play
		// with none of those is a film.
		airDate = strings.TrimSpace(sess.ContentIDs.AirDate)
		if season > 0 || episode > 0 || sess.ContentIDs.Seasonless || airDate != "" {
			contentType = "series"
		}
	}
	// An ingest no provider could place is keyed by title; it hands that key
	// in as the session's content id and finds the stored row by it. For a
	// play, the session's content id is the request id, not a library key.
	if contentID == "" && isIngestSession(sess) {
		contentID = strings.TrimSpace(sess.ContentID)
	}

	item := &persistence.LibraryItem{
		ContentType:   contentType,
		ContentID:     contentID,
		ImdbID:        imdbID,
		TmdbID:        tmdbID,
		TvdbID:        tvdbID,
		KitsuID:       kitsuID,
		Season:        season,
		Episode:       episode,
		AirDate:       airDate,
		ReleaseTitle:  rel.Title,
		DetailsURL:    rel.DetailsURL,
		IndexerName:   rel.Indexer,
		SizeBytes:     rel.Size,
		NZBData:       sess.NZBBytes,
		BlueprintJSON: bpJSON,
		MediaFileName: mediaFileName,
		MediaFileSize: mediaFileSize,
		MediaCapsJSON: capsJSON,
		Status:        status,
		Poster:        rel.Poster,
		UsenetDate:    rel.UsenetDate,
	}
	if caps := sess.MediaCapabilities(); caps != nil {
		item.VideoCodec = caps.VideoCodec
		item.Height = caps.Height
		item.BitDepth = caps.BitDepth
		item.HDR = caps.HDR
		item.DolbyVision = caps.DolbyVision
		item.AudioCodec = caps.AudioCodec
	}

	if err := libStore.StoreItem(item); err != nil {
		logger.Warn("Failed to save session to library", "title", rel.Title, "err", err)
	} else {
		logger.Debug("Saved session to library", "title", rel.Title, "type", contentType, "id", contentID, "status", status)
		if rt.config != nil {
			_ = libStore.EnforceQuota(rt.config.EffectiveLibraryMaxItems(), rt.config.EffectiveLibraryMaxSizeMB())
		}
	}
}

// mediaTypeKnown reports whether a name alone decides the content type, so that
// nothing needs to be read to learn it.
func mediaTypeKnown(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return mediaContentType(name) != "" || mime.TypeByExtension(ext) != ""
}

// sniffMediaType is the content-derived type http.ServeContent used to find for a
// name it could not place: the type of the first 512 bytes. It is one bounded
// positional read from offset 0, a cache hit when the response starts there and a
// single article otherwise. It answers "" when the type cannot be trusted: the
// read failed (a failed read says nothing about the content), or any of the bytes
// it looked at are zeros the loader made up.
func sniffMediaType(stream io.ReadSeeker) (string, error) {
	const sniffLen = 512
	if _, err := stream.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	var buf [sniffLen]byte
	n, err := io.ReadFull(stream, buf[:])
	if _, seekErr := stream.Seek(0, io.SeekStart); err == nil || err == io.EOF || err == io.ErrUnexpectedEOF {
		err = seekErr // a short stream is a short sniff, not a failure
	}
	if err != nil || n == 0 {
		return "", err
	}
	if r, ok := stream.(interface{ ZeroFilledRanges() []ebml.Range }); ok {
		for _, h := range r.ZeroFilledRanges() {
			if h.Start < int64(n) && h.End > 0 {
				return "", nil
			}
		}
	}
	return http.DetectContentType(buf[:n]), nil
}
