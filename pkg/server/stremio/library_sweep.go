package stremio

import (
	"context"
	"errors"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/session"
)

// libraryVerifier is the one thing the sweep needs from the playback service:
// whether a cached NZB's articles still exist. Tests substitute a fake.
type libraryVerifier interface {
	VerifyLibraryNZB(ctx context.Context, nzb []byte, meta *session.AvailReportMeta, everyArticle bool) (bool, error)
}

const (
	librarySweepStartupDelay = 10 * time.Minute
	librarySweepInterval     = 1 * time.Hour
	librarySweepBatch        = 50
	librarySweepVerifyTimout = 60 * time.Second
	// A check that may remove a release asks about every article.
	librarySweepConfirmTimeout = 10 * time.Minute
	// librarySweepFollowUp is the pause before a pack's other files are
	// checked, once one of them was found missing.
	librarySweepFollowUp = 30 * time.Second
)

// startLibraryFreshnessSweeper launches a background loop that re-STATs cached
// releases older than the configured TTL and retires the ones whose articles are
// gone, so the library stops offering dead releases. Disabled when the TTL is
// non-positive. Runs a bounded batch per tick so a large backlog drains gradually,
// and ahead of its hour when a failed read asks for it (recheckLibrary).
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
	var verifier libraryVerifier // stays nil, not a typed-nil, without playback
	if s.playback != nil {
		verifier = s.playback
	}
	s.libraryRecheck = make(chan struct{}, 1)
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
			case <-s.libraryRecheck:
			}
			next := librarySweepInterval
			if s.sweepStaleLibraryItems(ttl, verifier) {
				next = librarySweepFollowUp
			}
			timer.Reset(next)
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

// recheckLibrary makes the sweep run now rather than at its next hour. It does
// nothing when the sweep is disabled.
func (s *Server) recheckLibrary() {
	select {
	case s.libraryRecheck <- struct{}{}:
	default:
	}
}

// sweepStaleLibraryItems checks one batch of the items that are due. An item
// found missing for the first time is only marked: a file on the export may
// belong to a Radarr or Sonarr library, and one answer can be a provider's
// fault. A later check of every article, MissingConfirmDelay on, is what retires
// it, unless so much of the library is missing that a fault is likelier than
// takedowns. Reports whether the batch made other files due.
func (s *Server) sweepStaleLibraryItems(ttl time.Duration, verifier libraryVerifier) (more bool) {
	if s.attemptRecorder == nil || verifier == nil {
		return false
	}
	libStore := s.attemptRecorder.LibraryStore()
	if libStore == nil {
		return false
	}

	before := time.Now().Add(-ttl)
	items, err := libStore.StaleItems(before, librarySweepBatch)
	if err != nil {
		logger.Debug("Library freshness sweep query failed", "err", err)
		return false
	}
	if len(items) == 0 {
		return false
	}
	logger.Debug("Library freshness sweep verifying stale items", "count", len(items))

	verified, missing, expired, held := 0, 0, 0, 0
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
		confirming := !item.MissingSince.IsZero()
		timeout := librarySweepVerifyTimout
		if confirming {
			timeout = librarySweepConfirmTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		exists, verr := verifier.VerifyLibraryNZB(ctx, item.NZBData, libraryItemReportMeta(item), confirming)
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
		if !confirming {
			if s.applySweepVerdict(libStore.MarkMissingIfSnapshot(item, time.Now())) {
				missing++
				logger.Info("Library freshness sweep found articles missing; the release is checked again before it is removed", "id", item.ID, "title", item.ReleaseTitle, "confirm_in", persistence.MissingConfirmDelay)
			}
			continue
		}
		if s.libraryRemovalHeld(libStore) {
			// Wait again rather than ask every hour: the provider that is
			// failing should not be put under more load for it.
			if s.applySweepVerdict(libStore.MarkMissingIfSnapshot(item, time.Now())) {
				held++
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
	if verified > 0 || missing > 0 || expired > 0 || held > 0 {
		logger.Info("Library freshness sweep completed", "checked", len(items), "verified", verified, "missing", missing, "marked_bad", expired, "held", held)
	}
	if expired > 0 {
		s.libraryRowsWentBad("articles no longer available")
	}
	return missing > 0 && s.recheckSiblings(libStore)
}

// libraryRemovalHeld reports whether too much of the library is missing at once
// for any of it to be removed. A count that cannot be read holds too.
func (s *Server) libraryRemovalHeld(libStore *persistence.LibraryStore) bool {
	held, missing, total, err := libStore.TooManyMissing()
	if err != nil {
		logger.Warn("Library freshness sweep could not count the missing releases; removing none", "err", err)
		return true
	}
	if held {
		logger.Warn("Much of the library is missing from the providers at once; no release is removed. Check the providers", "missing", missing, "releases", total)
	}
	return held
}

// recheckSiblings makes the other files of the packs marked missing due now,
// and reports whether there are any.
func (s *Server) recheckSiblings(libStore *persistence.LibraryStore) bool {
	n, err := libStore.RecheckSiblings()
	if err != nil {
		logger.Warn("Could not make a pack's other files due for a check", "err", err)
	}
	return n > 0
}

// articlesGone reports a playback failure that says the release's articles are
// not on any provider, as opposed to corrupt data or a cut-short attempt.
func articlesGone(err error) bool {
	return conclusiveBadRelease(err) &&
		(isSegmentUnavailableErr(err) || errors.Is(err, unpack.ErrTooManyZeroFills) || errors.Is(err, ErrFirstSegmentUnavailable))
}

// noteLibraryReadFailure marks a library row whose file could not be read
// because its articles are gone, and has the rest of its pack checked now.
func (s *Server) noteLibraryReadFailure(id, title string, err error) {
	if s.libraryRecheck == nil || !articlesGone(err) || s.attemptRecorder == nil {
		return // without a sweep nothing would ever confirm or clear the mark
	}
	libStore := s.attemptRecorder.LibraryStore()
	marked, markErr := libStore.MarkMissing(id)
	if markErr != nil {
		logger.Warn("Could not mark a library release missing", "id", id, "err", markErr)
	}
	if !marked {
		return
	}
	logger.Info("A library file could not be read, its articles are missing; the release is checked again before it is removed", "id", id, "title", title, "confirm_in", persistence.MissingConfirmDelay, "err", err)
	if s.recheckSiblings(libStore) {
		s.recheckLibrary()
	}
}

// noteExportedPlayFailure is noteLibraryReadFailure for a play that failed: the
// exported rows of the release are marked, so that the bad verdict the play
// goes on to record passes them over. title is empty when only the one NZB
// behind detailsURL failed.
func (s *Server) noteExportedPlayFailure(detailsURL, title string, err error) {
	if s.libraryRecheck == nil || !articlesGone(err) || s.attemptRecorder == nil {
		return
	}
	libStore := s.attemptRecorder.LibraryStore()
	marked, markErr := libStore.MarkExportedMissing(detailsURL, title)
	if markErr != nil {
		logger.Warn("Could not mark a library release missing", "url", detailsURL, "err", markErr)
	}
	if marked == 0 {
		return
	}
	logger.Info("An exported release failed to play, its articles are missing; it is checked again before it is removed", "url", detailsURL, "title", title, "files", marked, "confirm_in", persistence.MissingConfirmDelay)
	if s.recheckSiblings(libStore) {
		s.recheckLibrary()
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
