package stremio

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/metrics"
	"streamnzb/pkg/services/availnzb"
	"streamnzb/pkg/session"
)

// servePlaybackStream writes an already-resolved stream to the client and
// records what the attempt turned out to be.
//
// By the time this runs the slot is settled: resolvePlaybackSlot redirected
// rather than hand over a session other than the one the client asked for. That
// is why nothing here reconsiders which release to serve — the only failover
// left is the mid-stream kind, which marks the slot and lets the player's
// reconnect pick it up.
func (s *Server) servePlaybackStream(w http.ResponseWriter, r *http.Request, streamConfig *auth.Stream, resolved *resolvedPlayback, playStart time.Time) {
	sess := resolved.session
	sessionID := resolved.sessionID
	stream := resolved.stream

	requestedRange := r.Header.Get("Range")
	userAgent := r.Header.Get("User-Agent")

	var closeReason atomic.Value
	var closeStreamOnce sync.Once
	closeStream := func(reason string) {
		closeStreamOnce.Do(func() {
			closeReason.Store(reason)
			if stream != nil {
				logger.Debug("play handler closing stream", "session", sessionID, "reason", reason)
				stream.Close()
				// stream is deliberately left set, not nilled: it is read
				// again below to build the StreamMonitor, from this same
				// closeStreamOnce-guarded callback, which can run
				// concurrently with that read (this codebase notes
				// elsewhere that "Stremio often cancels the initial probe
				// request... immediately before sending a follow-up range
				// request" — i.e. concurrent cancellation here is routine,
				// not an edge case). Nilling it raced that read: an
				// interface value is two words, and reading one while
				// another goroutine writes it is undefined behavior with no
				// guaranteed outcome — in the field it surfaced as
				// StreamMonitor.Seek panicking on a nil interface the
				// instant net/http.ServeContent called it, killing the
				// connection outright. Handing the monitor the same
				// already-closed stream instead is exactly what
				// primeRangeStart(resolved.stream, ...) below already does
				// with the equivalent struct field, and StreamMonitor's own
				// nil guard remains as a backstop for any other way a nil
				// stream could reach it.
			}
		})
	}
	go func(done <-chan struct{}) {
		<-done
		closeStream("playback canceled")
	}(resolved.ctx.Done())

	clientIP := httpx.ClientIP(r)
	// A client that reports its own playback is scrobbled from those reports.
	var rs *reportingServe
	if opts := playServeOptionsFromContext(r.Context()); opts.ClientReportsPlayback {
		rs = &reportingServe{device: opts.ClientDevice, deviceFromURL: opts.ClientDeviceFromURL, address: clientIP, began: playStart}
	}
	s.sessionManager.MarkPlaybackValidated(sess)
	s.sessionManager.StartPlayback(sess, clientIP)
	// Playing now: the play itself holds the session from here on.
	resolved.startup.Release()
	// A shutdown drain waits for the stop this serve may decide as it ends.
	s.scrobbleSends.Add(1)
	defer s.scrobbleSends.Done()
	// Registered before the EndPlayback defer so it runs after it (LIFO) —
	// the stop must see the decremented play count and the folded progress.
	defer s.scrobbleStopIfIdle(streamConfig, sess, rs)
	var endPlaybackOnce sync.Once
	endPlayback := func() { s.sessionManager.EndPlayback(sess, clientIP) }
	defer endPlaybackOnce.Do(endPlayback)
	// When the client cancels (e.g. stop in Stremio) the request context is
	// cancelled; end playback so downloading stops and the session can be evicted.
	go func() {
		<-r.Context().Done()
		endPlaybackOnce.Do(endPlayback)
	}()

	// serveFailureRecorded is set when onReadError records a failure for the
	// session being served. The success defer checks it so it never overwrites a
	// Failure with an OK (the "flip-flop" bug).
	serveFailureRecorded := false
	// Every caller reports about this serve's own session; the id argument is
	// part of StreamMonitor's callback signature.
	onReadError := func(_ string, readErr error) {
		if s.failServedCopyForRequest(r, streamConfig, sess, readErr) {
			serveFailureRecorded = true
		}
	}

	effectiveRange := r.Header.Get("Range")
	if !s.primeRangeOrFailover(w, r, streamConfig, resolved, effectiveRange, onReadError, closeStream) {
		return
	}
	// Past the ranges refused above, before any media goes out: a report
	// while it streams is about this serve. A HEAD streams none.
	if rs != nil && r.Method != http.MethodHead && streamConfig.ScrobbleEnabled() {
		s.clientPlayback.noteServed(streamConfig, sess)
		s.clientPlayback.register(streamConfig, sess.ContentID, rs)
	}

	monitoredStream := &StreamMonitor{
		ReadSeekCloser: stream,
		session:        sess,
		sessionID:      sessionID,
		clientIP:       clientIP,
		manager:        s.sessionManager,
		onReadError:    onReadError,
		lastUpdate:     time.Now(),
	}

	bufW := newMediaResponseWriter(w, resolved.name)
	var ttffOnce sync.Once
	bufW.onFirstWrite = func() {
		ttffOnce.Do(func() {
			s.recordTTFF(sess, sessionID, resolved.mode, playStart)
			// The client is playing; now is the time to spend connections on
			// the release it would fail over to, not before.
			if sess.Once(onceFallbackPrefetched) {
				s.prefetchNextFallbackAfterStart(sessionID, streamConfig)
			}
		})
	}

	serveStartedAt := time.Now()
	monitoredStream.onProgress = func() {
		s.commitGoodAttemptIfQualified(streamConfig, sess, sessionID, serveStartedAt, rs)
	}
	monitoredStream.onServeWindow = serveWindowLogger(sessionID, monitoredStream, bufW, serveStartedAt)

	logger.Debug("play handler serving stream", "session", sessionID, "name", resolved.name, "size", resolved.size)
	logger.Debug("Serving media",
		"session", sessionID,
		"name", resolved.name,
		"size", resolved.size,
		"method", r.Method,
		"requested_range", requestedRange,
		"effective_range", effectiveRange,
		"user_agent", userAgent,
		"client_ip", clientIP,
		"stream_mode", resolved.mode,
	)

	sess.BeginServeProviderTracking()
	defer func() {
		sess.EndServeProviderTracking()
		closeStream("handler exit")
		bufW.Flush()

		responseStats := bufW.Snapshot()
		streamStats := monitoredStream.Snapshot()
		closeReasonText := ""
		if v := closeReason.Load(); v != nil {
			closeReasonText = v.(string)
		}
		probeLikeServe, probeLikeServeReason := classifyProbeLikeServe(r, resolved.size, effectiveRange, responseStats, streamStats, closeReasonText)
		if rs != nil {
			// A refused range writes an error body but reads no media.
			rs.media = !probeLikeServe && streamStats.BytesRead > 0
		}
		if !probeLikeServe {
			// Watched-progress signal for scrobbling: how far into the file
			// this serve proves playback reached. Probe-like serves are
			// excluded — a player sampling the tail for the moov atom would
			// otherwise read as "watched to the end" — and what is left is
			// bounded by the time the serve was open, because a buffering
			// client transfers bytes far faster than it plays them.
			rangeStart, _ := parseRangeStart(effectiveRange)
			sess.NoteServedWindow(session.ServeWindow{
				StartOffset: rangeStart,
				MaxOffset:   streamStats.MaxPos,
				TotalSize:   resolved.size,
				Elapsed:     time.Since(serveStartedAt),
			})
		}

		logger.Debug("Finished serving media",
			"session", sessionID,
			"method", r.Method,
			"requested_range", requestedRange,
			"effective_range", effectiveRange,
			"user_agent", userAgent,
			"response_status", responseStats.StatusCode,
			"response_wrote_header", responseStats.WroteHeader,
			"response_content_range", responseStats.ContentRange,
			"response_content_length", responseStats.ContentLength,
			"response_content_type", responseStats.ContentType,
			"response_accept_ranges", responseStats.AcceptRanges,
			"response_bytes", responseStats.BytesWritten,
			"response_writes", responseStats.WriteCalls,
			"response_flushes", responseStats.FlushCalls,
			"response_flush_error", responseStats.FlushError,
			"stream_bytes", streamStats.BytesRead,
			"stream_reads", streamStats.ReadCalls,
			"stream_eof", streamStats.SawEOF,
			"stream_error", streamStats.LastReadError,
			"stream_read_blocked", streamStats.ReadBlocked.Round(time.Millisecond),
			"response_write_blocked", responseStats.WriteBlocked.Round(time.Millisecond),
			"request_context_err", errorString(r.Context().Err()),
			"serve_context_err", errorString(resolved.ctx.Err()),
			"stream_mode", resolved.mode,
			"probe_like", probeLikeServe,
			"probe_reason", probeLikeServeReason,
			"serve_failure_recorded", serveFailureRecorded,
			"close_reason", closeReasonText,
			"duration", time.Since(serveStartedAt),
		)
	}()

	defer func() {
		s.finishServeBookkeeping(r, streamConfig, resolved, bufW, monitoredStream, effectiveRange, serveStartedAt, &serveFailureRecorded, rs)
	}()

	http.ServeContent(bufW, r, resolved.name, time.Time{}, monitoredStream)
}

// failServedCopyForRequest settles a read error on behalf of request r, unless r
// has been cancelled: a read that fails after the client has gone (its stream
// closed under it, or an answer that arrived late) is not the copy's failure, and
// nothing is retired, recorded, debited or reported on that request's account.
func (s *Server) failServedCopyForRequest(r *http.Request, streamConfig *auth.Stream, served *session.Session, readErr error) bool {
	if r.Context().Err() != nil {
		return false
	}
	return s.failServedCopy(streamConfig, served, readErr)
}

// failServedCopy acts on a read error from the stream being served and reports
// whether it recorded a failure.
//
// It triggers slot failover for any permanent mid-stream error:
//   - a missing article the loader could not treat as a fillable hole (the
//     file's first segment, or a hole past MaxZeroFills)
//   - yEnc decode failure (data corruption)
//   - ErrTooManyZeroFills (the file accumulated more holes than allowed)
//
// All of them mean the slot is unrecoverable; isolated missing articles do not
// reach here, because the loader zero-fills those and playback continues.
// SetSlotFailedDuringPlayback marks the slot so resolvePlaybackSlot sends the
// player to the next one on reconnect, without the user having to switch
// manually in Stremio.
//
// The verdict is about served — the session this stream belongs to — and
// nothing else. A read still in flight on a copy the slot has already left
// (another request retired it, and the player may be on the next copy) is
// stale: it is ignored rather than allowed to fail the slot or to blame the
// copy that replaced it.
func (s *Server) failServedCopy(streamConfig *auth.Stream, served *session.Session, readErr error) bool {
	if !isFatalStreamErr(readErr) {
		return false
	}
	// The failure is claimed before the copy can leave the slot, and so before
	// any AvailNZB call: from here no sibling serve can claim success on it.
	// Whichever outcome follows, a won claim is recorded — on this session's
	// own row, so never on a replacement's.
	claimed := served.OnceUnless(onceFailureRecorded, onceSuccessRecorded)
	report := func(nextCopy bool) {
		served.ResetPlaybackStream()
		availOutcome := s.reportBadReleaseOutcome(served, readErr, true, nextCopy)
		if claimed {
			s.recordFailureAttempt(served, readErr, availOutcome)
		}
	}
	recordUnreported := func() {
		if claimed {
			s.recordFailureAttempt(served, readErr, availnzb.ReportOutcome{})
		}
	}
	// Mid-stream the slot can still have an untried copy of the same
	// release. Moving the cursor on instead of marking the slot failed
	// keeps the player on the release it was playing: the session goes, so
	// the reconnect rebuilds this slot against the next NZB rather than
	// being redirected to a different release.
	attempts := 1
	if streamFailoverEnabled(streamConfig) {
		attempts = streamConfig.EffectiveVariantAttempts()
	}
	switch s.sessionManager.RetireSlotCopy(served, attempts, false, func() { report(true) }) {
	case session.SlotCopyRetired:
		logger.Info("Mid-stream failure; the slot moves to another copy of the same release",
			"slot", served.ID, "err", readErr)
		return true
	case session.SlotCopyAlreadyRetired:
		// Another request on this session already recorded the failure and
		// moved the slot on. This serve failed too, which keeps its
		// bookkeeping from counting the condemned copy as good.
		logger.Debug("Read error from a copy the slot has already left", "slot", served.ID, "err", readErr)
		// The retiring request's report may not have claimed yet; this claim
		// then took its place.
		recordUnreported()
		return true
	case session.SlotCopyGone:
		// The session left the slot without a copy verdict (evicted, or the
		// slot was failed): keep the player from coming back to it — unless a
		// replacement now holds the slot, which this stale read says nothing
		// about. The serve itself still failed, so its bookkeeping must not
		// count it good.
		if !s.sessionManager.FailSlotUnlessReplaced(served) {
			logger.Debug("Read error from a session the slot has replaced", "slot", served.ID, "err", readErr)
		}
		recordUnreported()
		return true
	}
	// SlotCopyLast left the session in the slot, but m.mu is released by now: a
	// replacement built since must not be failed by this stale read.
	if !s.sessionManager.FailSlotUnlessReplaced(served) {
		logger.Debug("Read error on the last copy after the slot was replaced", "slot", served.ID, "err", readErr)
	}
	report(false)
	return true
}

// primeRangeOrFailover proves the requested range can actually be delivered
// before any of it is promised, and reports whether serving may continue.
//
// Everything after this belongs to ServeContent, which commits the status line
// and Content-Length before its first read — so a failure past that point can
// only truncate a response the client already believes. HEAD carries no body, so
// there is nothing to promise and nothing to prove.
func (s *Server) primeRangeOrFailover(
	w http.ResponseWriter,
	r *http.Request,
	streamConfig *auth.Stream,
	resolved *resolvedPlayback,
	effectiveRange string,
	onReadError func(string, error),
	closeStream func(string),
) bool {
	rt := s.runtime()
	if r.Method == http.MethodHead {
		// Nothing to prove for a HEAD, but a client that has left gets no headers.
		if r.Context().Err() != nil {
			closeStream("client gone before headers")
			return false
		}
		return true
	}

	// What http.ServeContent will do with this request: the request carries the
	// range this serve effectively uses, and the header is the one the real
	// response will have, content type included. Both the past-EOF accounting and
	// the first-byte prime read it from the standard library's own answer.
	primeReq := r.Clone(r.Context())
	if strings.TrimSpace(effectiveRange) != "" {
		primeReq.Header.Set("Range", effectiveRange)
	} else {
		primeReq.Header.Del("Range")
	}
	hdr := w.Header().Clone()
	if hdr == nil {
		hdr = http.Header{}
	}
	setMediaHeaders(hdr, resolved.name)
	served := probeServedRange(primeReq, hdr, resolved.size)

	if s.failSlotOnRepeatedPastEOFRanges(w, r, streamConfig, resolved, effectiveRange, served, closeStream) {
		return false
	}

	primeErr := primeServedStart(resolved.stream, served, resolved.size)
	// A request that has been cancelled initiates nothing: whatever the read said,
	// no retirement, History row, verdict, debit or report starts on its account,
	// and nothing is written to a connection that has gone. (A conclusion that
	// belongs to another, live request is reached by that request's own reads.)
	if r.Context().Err() != nil {
		closeStream("client gone before headers")
		return false
	}
	if isFatalStreamErr(primeErr) {
		logger.Warn("Refusing to advertise a range this release cannot deliver",
			"session", resolved.sessionID, "range", effectiveRange, "size", resolved.size, "err", primeErr)
		onReadError(resolved.sessionID, primeErr)
		closeStream("range unavailable")
		// The client may have left while the failure was recorded and the stream closed;
		// the failure stands, but a connection that has gone is written nothing.
		if r.Context().Err() != nil {
			return false
		}
		// A copy this read (or another request) retired leaves the slot on
		// the next copy of the same release: answered below, keeping the
		// client on its release. Otherwise the slot itself failed.
		if !resolved.session.CopyRetired() {
			if streamFailoverEnabled(streamConfig) {
				s.redirectToNextSlotOrFail(w, r, resolved.sessionID, streamConfig,
					"Redirecting to next fallback (requested range unavailable)")
			} else {
				failPlayback(w, r, resolved.session, rt.baseURL, streamConfig.IsErrorVideoMuted(rt.config), primeErr)
			}
			return false
		}
	}
	// Nothing is written yet. A client that left gets nothing more. A copy
	// retired meanwhile closed this stream under the read: serving it would
	// promise a response it cannot deliver. The client, still connected, is
	// sent back to the slot when the slot holds or can rebuild the next copy,
	// and otherwise walked on as for an undeliverable range. No verdict here
	// beyond a fatal read's own: the retiring request recorded its.
	if r.Context().Err() != nil {
		closeStream("client gone before headers")
		return false
	}
	if resolved.session.CopyRetired() {
		closeStream("copy retired before headers")
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		_, rebuilt := s.sessionAfterSlotMoved(r.Context(), resolved.sessionID, streamConfig)
		if r.Context().Err() != nil {
			return false // the client left during the rebuild
		}
		if rebuilt {
			logger.Info("Copy retired before the response started; sending the client back to the slot", "slot", resolved.sessionID)
			w.Header().Set("Location", s.slotLocation(r, streamConfig, resolved.sessionID))
			w.WriteHeader(http.StatusTemporaryRedirect)
		} else if streamFailoverEnabled(streamConfig) {
			s.redirectToNextSlotOrFail(w, r, resolved.sessionID, streamConfig,
				"Redirecting to next fallback (copy retired and the slot cannot be rebuilt)")
		} else {
			failPlayback(w, r, resolved.session, rt.baseURL, streamConfig.IsErrorVideoMuted(rt.config), nil)
		}
		return false
	}
	// The first byte could not be retrieved and nothing proves it cannot be:
	// serving would promise a Content-Length the read cannot keep, and padding it
	// would hand the player bytes nobody retrieved. Nothing is written yet, so
	// the answer is a retryable 503. No copy is retired, no slot failed, nothing
	// recorded or reported: the next request starts at this copy again.
	if isRetryablePrimeErr(primeErr) {
		logger.Info("Requested range could not be retrieved; answering retryably without a verdict",
			"session", resolved.sessionID, "range", effectiveRange, "err", primeErr)
		closeStream("range retrieval inconclusive")
		if r.Context().Err() != nil {
			return false
		}
		answerRetryable(w)
		return false
	}
	if primeErr != nil {
		// Timeouts, cancellations and other inconclusive failures are not a
		// verdict about the release; serve and let the read surface a real one.
		logger.Debug("Range prime read inconclusive, serving anyway",
			"session", resolved.sessionID, "range", effectiveRange, "err", primeErr)
	}

	// A body is about to be sent for a name that does not say what it is: give it the
	// content-derived type http.ServeContent would have found, now, while nothing is
	// committed. A rejected range, a HEAD and a name with a type read nothing here.
	if served.reads && !mediaTypeKnown(resolved.name) && w.Header().Get("Content-Type") == "" && resolved.stream != nil {
		sniffed, sniffErr := sniffMediaType(resolved.stream)
		// A client that left during the read gets nothing, not even a retry answer.
		if r.Context().Err() != nil {
			closeStream("client gone during content type read")
			return false
		}
		if isRetryablePrimeErr(sniffErr) {
			logger.Info("Content type could not be retrieved; answering retryably without a verdict",
				"session", resolved.sessionID, "err", sniffErr)
			closeStream("content type retrieval inconclusive")
			if r.Context().Err() != nil {
				return false
			}
			answerRetryable(w)
			return false
		}
		if sniffed != "" {
			w.Header().Set("Content-Type", sniffed)
		}
	}
	return true
}

// maxPastEOFRangesBeforeFailover is how many GET requests may start at or
// beyond the served size before the pattern reads as a player looping rather
// than a one-off quirk. A stale cached size after a failover can produce a
// stray request or two; a player stuck on a size mismatch produces them every
// few hundred milliseconds, forever.
const maxPastEOFRangesBeforeFailover = 3

// failSlotOnRepeatedPastEOFRanges turns repeated ranges past the served size
// into a failover, reporting whether it answered the request.
//
// A virtual file smaller than what its own container header declares — a
// wrongly estimated segment map, or any truncation the pre-flights missed —
// sends the player to a tail offset this slot cannot have. ServeContent
// answers that from the size alone with a 416: the stream is never read, so
// onReadError cannot fire, primeRangeStart deliberately has no verdict for a
// past-EOF start, and every serve ends below the good threshold, which is
// neither success nor failure. Nothing marks the slot, the player retries the
// same URL, and the loop runs until the user gives up.
//
// Three strikes on a session that has never committed a good play is taken as
// that loop: the slot is marked failed so resolvePlaybackSlot and the
// next-release cursor step over it, and this request is redirected the way an
// undeliverable range already is. A committed slot is never failed here — it
// is delivering real bytes, so a stray stale-metadata request must not kill
// it. No release verdict is recorded either: the articles may all exist and
// merely be mapped wrong, so AvailNZB and History stay out of it.
func (s *Server) failSlotOnRepeatedPastEOFRanges(
	w http.ResponseWriter,
	r *http.Request,
	streamConfig *auth.Stream,
	resolved *resolvedPlayback,
	effectiveRange string,
	served servedRange,
	closeStream func(string),
) bool {
	if resolved.size <= 0 {
		return false
	}
	// A strike is a Range ServeContent actually refuses as unsatisfiable. A Range
	// it ignores (an If-Range that does not match answers the whole file) is no
	// player looping past the end, whatever offset it names.
	// ServeContent sets Content-Range ("bytes */size") only for a well-formed range
	// that misses the content; every other 416 (a wrong unit such as "Bytes=", a
	// malformed number) is a bare refusal and no player looping past the end.
	if !served.unsatisfiable() || served.contentRange != fmt.Sprintf("bytes */%d", resolved.size) {
		return false
	}
	// parseRangeStart rejects inverted bounds: ServeContent calls "9000-10" a
	// range past the end (it checks the start first), but it is malformed, and
	// a client sending it is not a player looping past the end.
	start, ok := parseRangeStart(effectiveRange)
	if !ok || start < resolved.size {
		return false
	}
	sess := resolved.session
	if sess.OnceDone(onceSuccessRecorded) {
		return false
	}
	// A request that has been cancelled counts no strike and fails nothing: the
	// strikes live requests recorded stand, and nothing is written to a
	// connection that has gone.
	if r.Context().Err() != nil {
		closeStream("client gone before headers")
		return true
	}
	count := sess.CountEvent(countPastEOFRanges)
	if count < maxPastEOFRangesBeforeFailover {
		logger.Debug("Range starts past the served size",
			"session", resolved.sessionID, "range", effectiveRange, "size", resolved.size, "count", count)
		return false
	}
	logger.Warn("Player keeps requesting ranges past the served size; failing the slot over",
		"session", resolved.sessionID, "range", effectiveRange, "size", resolved.size, "count", count)
	// A stale verdict from a session the slot has replaced leaves the
	// replacement alone; this request still ends.
	s.sessionManager.FailSlotUnlessReplaced(sess)
	closeStream("range past served size")
	if streamFailoverEnabled(streamConfig) {
		s.redirectToNextSlotOrFail(w, r, resolved.sessionID, streamConfig,
			"Redirecting to next fallback (player loops past served size)")
	} else {
		rt := s.runtime()
		failPlayback(w, r, sess, rt.baseURL, streamConfig.IsErrorVideoMuted(rt.config),
			fmt.Errorf("release serves %d bytes but the player keeps asking for offset %d", resolved.size, start))
	}
	return true
}

// recordTTFF records time-to-first-frame once the first byte reaches the client.
//
// ProviderName is the Usenet provider that served those bytes, resolved the same
// way as everywhere else. It used to hold the *indexer* instead, because the
// variable feeding it was declared and never assigned, so the fallback was the
// only branch that ever ran — which put an indexer name in a field sitting next
// to NNTPConnectDuration, pointing anyone reading a slow start-up at the wrong
// subsystem. Empty when nothing has served yet, which is the honest answer.
func (s *Server) recordTTFF(sess *session.Session, sessionID, streamMode string, playStart time.Time) {
	name := providerNameFromHosts(providerHostsForOutcome(sess, true))
	ttff := time.Since(playStart)
	metrics.Default().RecordPlaybackTTFF(metrics.PlaybackTTFFSample{
		Timestamp:    time.Now(),
		SessionID:    sessionID,
		ProviderName: name,
		TTFF:         ttff,
		IsCacheHit:   streamMode != "",
	})
	if s.attemptRecorder != nil && sess != nil {
		p := s.recordAttemptParamsForOutcome(sess, true)
		p.ID, p.Gen = s.attemptRow(sess)
		p.TTFFMS = ttff.Milliseconds()
		s.attemptRecorder.UpdatePendingAttempt(p)
	}
	logger.Debug("TTFF recorded", "session", sessionID, "ttff_ms", ttff.Milliseconds(), "provider", name)
}

// serveWindowLogger returns the per-window telemetry callback: it splits each
// ~10s window into time blocked reading (usenet side) versus writing (client
// side), so a buffering report can be attributed to the right leg of the
// pipeline. It is called only from the serving goroutine, so plain closure state
// is safe.
func serveWindowLogger(sessionID string, monitored *StreamMonitor, bufW *bufferedResponseWriter, start time.Time) func() {
	windowStart := start
	var windowBytes int64
	var windowReadBlocked, windowWriteBlocked time.Duration

	return func() {
		now := time.Now()
		streamStats := monitored.Snapshot()
		writeBlocked := time.Duration(bufW.writeBlocked.Load())
		logger.Debug("Serve window",
			"session", sessionID,
			"window", now.Sub(windowStart).Round(time.Millisecond),
			"bytes", streamStats.BytesRead-windowBytes,
			"read_blocked", (streamStats.ReadBlocked - windowReadBlocked).Round(time.Millisecond),
			"write_blocked", (writeBlocked - windowWriteBlocked).Round(time.Millisecond),
			"served_total", streamStats.BytesRead,
		)
		windowStart = now
		windowBytes = streamStats.BytesRead
		windowReadBlocked = streamStats.ReadBlocked
		windowWriteBlocked = writeBlocked
	}
}

// finishServeBookkeeping decides what the finished attempt was and records it.
//
// Reporting good only happens here, after serving, because the bytes-read
// threshold cannot be met before then. It runs at most once per session — several
// HTTP requests (a seek, a range retry) serve the same stream, and each would
// otherwise write its own "OK" row. If onReadError already recorded a failure,
// nothing here may flip it back to OK.
func (s *Server) finishServeBookkeeping(
	r *http.Request,
	streamConfig *auth.Stream,
	resolved *resolvedPlayback,
	bufW *bufferedResponseWriter,
	monitored *StreamMonitor,
	effectiveRange string,
	serveStartedAt time.Time,
	serveFailureRecorded *bool,
	rs *reportingServe,
) {
	rt := s.runtime()
	if *serveFailureRecorded {
		return
	}
	sess := resolved.session
	sessionID := resolved.sessionID

	probeLike, probeReason := classifyProbeLikeServe(
		r,
		resolved.size,
		effectiveRange,
		bufW.Snapshot(),
		monitored.Snapshot(),
		errorString(r.Context().Err()),
	)
	if probeLike {
		logger.Debug("Skipping success bookkeeping for probe-like play request",
			"session", sessionID,
			"effective_range", effectiveRange,
			"stream_mode", resolved.mode,
			"reason", probeReason,
		)
		return
	}

	if s.commitGoodAttemptIfQualified(streamConfig, sess, sessionID, serveStartedAt, rs) {
		return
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
		reason := fmt.Sprintf(
			"Playback ended too early to classify this release as good. Threshold not reached (%d/%d bytes, %ds/%ds).",
			sess.BytesRead(),
			minBytes,
			int(serveDuration/time.Second),
			int(minDuration/time.Second),
		)
		s.logBelowGoodThresholdOnce(sess, sessionID, serveDuration, minBytes, minDuration, reason)
		s.recordPendingAttempt(sess, reason, availnzb.SkippedOutcome("Playback ended before the good threshold was reached."))
		return
	}
	// Safety fallback: this path should normally already have returned via
	// commitGoodAttemptIfQualified above.
	s.commitGoodAttemptIfQualified(streamConfig, sess, sessionID, serveStartedAt, rs)
}

// isRetryablePrimeErr reports a first-byte failure that is no verdict: the
// loader tagged the retrieval inconclusive, or a provider/startup deadline ran
// out while the client is still connected (the caller has already returned for a
// client that left).
func isRetryablePrimeErr(err error) bool { return isTemporaryFailure(err) }

// answerRetryable is the answer for a request nothing could serve for a reason
// that proves nothing about the release: try again.
func answerRetryable(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Retry-After", "1")
	http.Error(w, "playback temporarily unavailable", http.StatusServiceUnavailable)
}
