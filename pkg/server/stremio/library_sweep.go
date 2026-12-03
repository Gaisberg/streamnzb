package stremio

import (
	"context"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/session"
)

// libraryVerifier is the one thing the sweep needs from the session manager:
// whether a cached NZB's articles still exist. Tests substitute a fake.
type libraryVerifier interface {
	VerifyLibraryNZB(ctx context.Context, nzb []byte, meta *session.AvailReportMeta) (bool, error)
}

const (
	librarySweepStartupDelay = 10 * time.Minute
	librarySweepInterval     = 1 * time.Hour
	librarySweepBatch        = 50
	librarySweepVerifyTimout = 20 * time.Second
)

// startLibraryFreshnessSweeper launches a background loop that re-STATs cached
// releases older than the configured TTL and prunes the ones whose articles have
// expired, so the library stops offering dead releases. Disabled when the TTL is
// non-positive. Runs a bounded batch per tick so a large backlog drains gradually.
func (s *Server) startLibraryFreshnessSweeper() {
	rt := s.runtime()
	if s == nil || rt.config == nil {
		return
	}
	ttl := rt.config.EffectiveLibraryVerifyTTL()
	if ttl <= 0 {
		logger.Debug("Library freshness sweep disabled")
		return
	}
	var verifier libraryVerifier // stays nil, not a typed-nil, without a session manager
	if s.sessionManager != nil {
		verifier = s.sessionManager
	}
	go func() {
		timer := time.NewTimer(librarySweepStartupDelay)
		defer timer.Stop()
		for {
			// Stops with the server. Without this the sweep keeps querying the
			// library after shutdown has begun, and can still be mid-query when
			// the database is closed underneath it.
			select {
			case <-s.stopCh:
				return
			case <-timer.C:
			}
			s.sweepStaleLibraryItems(ttl, verifier)
			timer.Reset(librarySweepInterval)
		}
	}()
}

// stopped reports whether Shutdown has begun.
func (s *Server) stopped() bool {
	select {
	case <-s.stopCh:
		return true
	default:
		return false
	}
}

func (s *Server) sweepStaleLibraryItems(ttl time.Duration, verifier libraryVerifier) {
	if s.attemptRecorder == nil || verifier == nil {
		return
	}
	libStore := s.attemptRecorder.LibraryStore()
	if libStore == nil {
		return
	}

	before := time.Now().Add(-ttl)
	items, err := libStore.StaleItems(before, librarySweepBatch)
	if err != nil {
		logger.Debug("Library freshness sweep query failed", "err", err)
		return
	}
	if len(items) == 0 {
		return
	}
	logger.Debug("Library freshness sweep verifying stale items", "count", len(items))

	verified, expired := 0, 0
	for _, item := range items {
		// Each item can cost a provider round trip, so stop between them rather
		// than draining the batch while the database is being closed.
		if s.stopped() {
			break // not return: rows already marked bad still need libraryRowsWentBad below
		}
		if len(item.NZBData) == 0 {
			// Nothing to STAT against; bump the timestamp so it isn't rechecked forever.
			s.applySweepVerdict(libStore.MarkVerifiedIfSnapshot(item, time.Now()))
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), librarySweepVerifyTimout)
		exists, verr := verifier.VerifyLibraryNZB(ctx, item.NZBData, libraryItemReportMeta(item))
		cancel()
		if verr != nil {
			// Transient (timeout / no providers) — leave it for the next sweep.
			logger.Trace("Library freshness sweep verify inconclusive", "id", item.ID, "err", verr)
			continue
		}
		if exists {
			if s.applySweepVerdict(libStore.MarkVerifiedIfSnapshot(item, time.Now())) {
				verified++
			}
			continue
		}
		// Keep the row but mark it bad: visible/filterable in the Library UI and
		// excluded from playback candidates.
		if !s.applySweepVerdict(libStore.MarkBadIfSnapshot(item, "articles no longer available (freshness sweep)")) {
			continue
		}
		expired++
		logger.Info("Library freshness sweep marked release bad (articles expired)", "id", item.ID, "title", item.ReleaseTitle)
	}
	if verified > 0 || expired > 0 {
		logger.Info("Library freshness sweep completed", "checked", len(items), "verified", verified, "marked_bad", expired)
	}
	if expired > 0 {
		s.libraryRowsWentBad("articles no longer available")
	}
}

// applySweepVerdict reports whether a conditional writeback landed. A stale
// result (row replaced or no longer eligible) is dropped quietly; the row is
// re-examined on a later sweep if it is still stale. An error after shutdown
// began is expected (the database is being closed) and stays at Debug.
func (s *Server) applySweepVerdict(applied bool, err error) bool {
	if err != nil {
		if s.stopped() {
			logger.Debug("Library freshness sweep writeback failed during shutdown", "err", err)
		} else {
			logger.Warn("Library freshness sweep writeback failed", "err", err)
		}
	}
	return applied
}
