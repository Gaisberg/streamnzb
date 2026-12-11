package stremio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"streamnzb/pkg/media/unpack"
	"strings"
	"sync"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/media/par2"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/release"
	"streamnzb/pkg/search/parser"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// IngestRequest is a release handed to StreamNZB to be stored in the library
// without anyone playing it — what the download-client API receives from
// Radarr or Sonarr.
type IngestRequest struct {
	// Name is the release name, as the client calls the job.
	Name string
	// NZBData is the NZB document.
	NZBData []byte
	// ContentType is "movie", "series", or "" to read it off the name.
	ContentType string
	// Source labels where the release came from, shown as the library row's
	// indexer ("Sonarr", "Radarr", or the client's category).
	Source string
	// ClientAddr names the client for the dashboard.
	ClientAddr string
	// Progress, when set, is told how much of the release is validated: done
	// is file sets completed, counting a set under way by the fraction of
	// its articles the census has answered for, out of total sets. Called
	// from several goroutines, never after IngestLibraryRelease returns.
	Progress func(done float64, total int)
	// ReuseValidatedSince, when set, takes a row of this release that was
	// validated good at or after it as already done instead of validating
	// it again: a job retried after an inconclusive attempt resumes where
	// the last one stopped.
	ReuseValidatedSince time.Time
}

// ingestSetConnections is the connections one file set's validation is
// assumed to keep busy: a STAT sweep plus the probe's reads. The stream's
// connection budget divided by it is how many sets validate at once.
const ingestSetConnections = 4

// maxIngestParallel bounds how many sets validate at once however wide the
// stream's budget is; a probe is also a process.
const maxIngestParallel = 6

// ErrIngestRejected reports a release the validation refused: articles
// missing, no playable media, or a file ffprobe could not decode. The
// library keeps nothing of it.
var ErrIngestRejected = errors.New("release rejected")

// ErrIngestInconclusive reports a validation that reached no verdict: a
// census a provider kept erroring on, a probe that ran out of time, volume
// headers that could not be read, a job that ran out of time. Nothing was
// found wrong with the release, so the client is to wait for another
// attempt rather than be told the release is unusable. Rows validated before
// it happened are returned with it.
var ErrIngestInconclusive = errors.New("release could not be verified")

// ingestFailureInconclusive reports whether a validation failure is no
// verdict on the release. A failure to look (isTemporaryFailure) outranks
// anything joined to it; otherwise definitive evidence on the chain (an article
// missing on every provider, corrupt data, a compressed archive) decides it.
func ingestFailureInconclusive(err error) bool {
	if err == nil {
		return false
	}
	// A failure to look outranks any parser or budget verdict joined to it: what a
	// dependent step concluded rests on bytes that were not read. Only independent
	// definitive evidence (isTemporaryFailure excludes the startup STAT verdict and
	// structural rejection) escapes it.
	if isTemporaryFailure(err) {
		return true
	}
	if errors.Is(err, playback.ErrFirstSegmentUnavailable) ||
		errors.Is(err, unpack.ErrTooManyZeroFills) ||
		errors.Is(err, unpack.ErrCompressedArchive) ||
		isSegmentUnavailableErr(err) || isDataCorruptErr(err) {
		return false
	}
	return errors.Is(err, playback.ErrArticlesUnverified) ||
		errors.Is(err, playback.ErrStatInconclusive) ||
		errors.Is(err, unpack.ErrArchiveFastProbe) ||
		errors.Is(err, unpack.ErrArchiveListingIncomplete) ||
		errors.Is(err, unpack.ErrNestedSetIncomplete) ||
		errors.Is(err, context.DeadlineExceeded)
}

// ingestFailure wraps a validation failure in the sentinel the client is
// told by: ErrIngestInconclusive for no verdict, ErrIngestRejected for one.
func ingestFailure(err error) error {
	if ingestFailureInconclusive(err) {
		return fmt.Errorf("%w: %w", ErrIngestInconclusive, err)
	}
	return fmt.Errorf("%w: %w", ErrIngestRejected, err)
}

const ingestSessionPrefix = "ingest/"

// isIngestSession reports a session created by IngestLibraryRelease. The
// library save path reads it to store the result regardless of the
// auto-save setting, which is about plays.
func isIngestSession(sess *session.Session) bool {
	return sess != nil && strings.HasPrefix(sess.ID, ingestSessionPrefix)
}

// IngestLibraryRelease validates a release the way preloading does — NZB
// parse, archive mapping, an article check of the selected file and a strict
// decode probe — and stores it in the library as good rows, charged to the
// stream's providers. It returns the stored rows, which carry each media
// file's name and exact size and are what the NFS export publishes.
//
// One row per content set in the NZB — each lone media file, each
// multi-volume archive — addressed by file, not by what its name parses to.
// A movie is one set; a season pack is one per episode, double episodes and
// oddly named files included, because nothing here needs to understand the
// names: the client that organises the files does. Each set is validated on
// its own, so a pack with one bad file still yields the rest; only when no
// set at all could be stored does the call fail, with ErrIngestRejected.
// Season and episode numbers are still read off each file's name where they
// parse, as metadata for the row so Stremio can find it.
//
// The release is identified by its name: the parsed title and year are
// looked up on TMDB (falling back to the name alone), so the rows land under
// the ids the catalogs use.
func (s *Server) IngestLibraryRelease(ctx context.Context, stream *auth.Stream, req IngestRequest) ([]*persistence.LibraryItem, error) {
	if s == nil || s.sessionManager == nil || s.playback == nil {
		return nil, fmt.Errorf("playback is not available")
	}
	if s.attemptRecorder == nil || s.attemptRecorder.LibraryStore() == nil {
		return nil, fmt.Errorf("library is not available")
	}
	name := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(req.Name), ".nzb"))
	if name == "" {
		return nil, fmt.Errorf("release has no name")
	}
	if len(req.NZBData) == 0 {
		return nil, fmt.Errorf("empty NZB")
	}
	if len(req.NZBData) > MaxDirectPlayNZBSize {
		return nil, fmt.Errorf("NZB exceeds the %d MiB limit", MaxDirectPlayNZBSize>>20)
	}
	parsedNZB, err := nzb.ParseWithContext(ctx, bytes.NewReader(req.NZBData))
	if err != nil {
		return nil, fmt.Errorf("%w: parse NZB: %v", ErrIngestRejected, err)
	}

	if release.IsFullDiscRelease(name) {
		// A BDMV or ISO cannot be served as one file; the *arr needs a
		// remux or an encode, and a clear refusal makes it pick one.
		return nil, fmt.Errorf("%w: full-disc release (BDMV/ISO) cannot be imported as a file; a remux or encode is needed", ErrIngestRejected)
	}
	parsed := parser.ParseReleaseTitle(name)
	contentType, season, episode := ingestContentType(req.ContentType, parsed)
	airDate := releaseAirDate(name)
	if airDate != "" && !strings.EqualFold(strings.TrimSpace(req.ContentType), "movie") {
		// A daily show is released under its air date, not a season and
		// episode; the parser sees no numbering and would call it a film.
		contentType = "series"
	}
	title, year := name, 0
	if parsed != nil && parsed.Result != nil && strings.TrimSpace(parsed.Title) != "" {
		title, year = strings.TrimSpace(parsed.Title), parsed.Year
	}
	if airDate != "" && parsed != nil {
		// The parser leaves the date's year on the title as the release
		// year; a daily show's title has none.
		title = strings.TrimSpace(strings.TrimSuffix(title, strconv.Itoa(year)))
		year = 0
	}
	imdbID, tmdbID, tvdbID := s.resolveReleaseIdentity(title, year, contentType == "movie")
	if airDate != "" && season == 0 && episode == 0 {
		// TVDB knows which episode aired that day; the row then matches the
		// episode Stremio asks for, and the *arr's import agrees with it.
		if se, ep, ok := s.episodeByAirDate(tvdbID, airDate); ok {
			season, episode = se, ep
		}
	}
	contentID := libraryContentID(imdbID, tmdbID, tvdbID, "")
	if contentID == "" {
		// No provider could place it; keyed by title so the row still has
		// an identity the export and the library page can group on.
		contentID = "title:" + release.NormalizeTitleForDedup(title)
	}

	sets := parsedNZB.ContentSets()
	if len(sets) == 0 {
		return nil, fmt.Errorf("%w: no content files in NZB", ErrIngestRejected)
	}

	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "Download client"
	}
	rel := &release.Release{Title: name, Size: parsedNZB.TotalSize(), Indexer: source}
	sum := sha256.Sum256(req.NZBData)
	baseID := ingestSessionPrefix + streamID(stream) + "/" + hex.EncodeToString(sum[:12])

	parallel := ingestParallelism(s.segmentFetcherForStream(stream), len(sets))
	logger.Info("Library ingest starting", "stream", streamID(stream), "title", name, "type", contentType, "content_id", contentID, "source", source, "sets", len(sets), "parallel", parallel)
	if req.Progress != nil {
		req.Progress(0, len(sets))
	}

	// A pack's sets validate side by side, bounded by the stream's
	// connection budget: each is its own deferred session drawing on the one
	// lease, so the cap holds however many run. Results keep NZB order.
	results := make([][]*persistence.LibraryItem, len(sets))
	errs := make([]error, len(sets))
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		fraction = make([]float64, len(sets))
		lastPct  = -1
		sem      = make(chan struct{}, parallel)
	)
	// report sums every set's fraction and tells the client when the whole
	// number of percent changed, so a census moves the bar without a call
	// per article.
	report := func(i int, f float64, force bool) {
		if req.Progress == nil {
			return
		}
		mu.Lock()
		if f > fraction[i] {
			fraction[i] = f
		}
		sum := 0.0
		for _, v := range fraction {
			sum += v
		}
		pct := int(sum * 100 / float64(len(sets)))
		changed := pct != lastPct
		if changed {
			lastPct = pct
		}
		mu.Unlock()
		if changed || force {
			req.Progress(sum, len(sets))
		}
	}
	for i, set := range sets {
		if ctx.Err() != nil {
			break
		}
		lead := set[0]
		setSeason, setEpisode := episodeMetaForSet(contentType, season, episode, lead, len(sets) > 1)
		meta := &session.AvailReportMeta{ImdbID: imdbID, TmdbID: tmdbID, TvdbID: tvdbID, Season: setSeason, Episode: setEpisode, AirDate: airDate, File: lead.Filename}
		if contentType == "series" && setSeason == 0 && setEpisode == 0 {
			meta.Seasonless = true
		}
		// One release name per row: a pack's rows share the job name but
		// each names its file, so their library ids stay distinct and the
		// Library page says which file a row is.
		rowTitle := name
		sessionID := baseID
		if len(sets) > 1 {
			rowTitle = fmt.Sprintf("%s [%s]", name, lead.Filename)
			sessionID += fmt.Sprintf("/%d", i)
		}
		setRel := *rel
		setRel.Title = rowTitle
		sem <- struct{}{}
		wg.Add(1)
		go func(i int, setRel release.Release, meta *session.AvailReportMeta, sessionID, rowTitle, file string) {
			defer wg.Done()
			defer func() { <-sem }()
			item, entries, err := s.ingestOne(ctx, stream, sessionID, parsedNZB, req.NZBData, &setRel, meta, contentType, contentID, title, rowTitle,
				func(f float64) { report(i, f, false) }, len(sets) == 1 && contentType == "series", req.ReuseValidatedSince)
			if err != nil && ctx.Err() == nil {
				logger.Warn("Library ingest could not store a file set", "title", name, "file", file, "err", err)
			}
			if item != nil {
				results[i] = append(results[i], item)
				siblings, siblingErr := s.ingestArchiveSiblings(ctx, stream, sessionID, parsedNZB, req.NZBData, &setRel, meta, item.MediaFileName, entries, contentType, contentID, title, name, req.ReuseValidatedSince)
				results[i] = append(results[i], siblings...)
				if err == nil {
					err = siblingErr
				}
			}
			errs[i] = err
			// A set counts as done whichever way it went: the job's work on
			// it is over, and a rejected set must not hold the bar back.
			report(i, 1, true)
		}(i, setRel, meta, sessionID, rowTitle, lead.Filename)
	}
	wg.Wait()

	var stored []*persistence.LibraryItem
	var firstErr, inconclusive error
	for i := range sets {
		if errors.Is(errs[i], ErrIngestInconclusive) && inconclusive == nil {
			// Even a set that stored rows: an incomplete listing or an
			// unverified episode means the release is not all there yet.
			inconclusive = errs[i]
		}
		if len(results[i]) > 0 {
			stored = append(stored, results[i]...)
		} else if errs[i] != nil && firstErr == nil {
			firstErr = errs[i]
		}
	}
	if ctx.Err() != nil {
		// Out of time or cancelled: what was validated stays stored, and a
		// retry picks up the rest.
		if inconclusive == nil {
			inconclusive = fmt.Errorf("%w: %w", ErrIngestInconclusive, ctx.Err())
		}
		return stored, inconclusive
	}
	if inconclusive != nil {
		logger.Info("Library ingest could not verify the whole release; a retry will finish it", "title", name, "stored", len(stored), "sets", len(sets), "err", inconclusive)
		return s.finishIngestRows(ctx, stream, parsedNZB, stored, contentType, season), inconclusive
	}
	if len(stored) == 0 {
		if firstErr == nil {
			firstErr = errors.New("nothing to store")
		}
		if errors.Is(firstErr, ErrIngestRejected) {
			return nil, firstErr
		}
		return nil, fmt.Errorf("%w: %v", ErrIngestRejected, firstErr)
	}
	if firstErr != nil {
		logger.Warn("Library ingest stored a partial release", "title", name, "stored", len(stored), "sets", len(sets))
	}
	return s.finishIngestRows(ctx, stream, parsedNZB, stored, contentType, season), nil
}

// finishIngestRows names and numbers the stored rows from their media files.
func (s *Server) finishIngestRows(ctx context.Context, stream *auth.Stream, parsedNZB *nzb.NZB, stored []*persistence.LibraryItem, contentType string, season int) []*persistence.LibraryItem {
	if len(stored) == 0 {
		return stored
	}
	stored = s.restoreFileNames(ctx, stream, parsedNZB, stored, contentType, season)
	return s.numberFromFileNames(stored, contentType, season)
}

// numberFromFileNames gives a series row with no episode number the one its
// media file name carries. A set's metadata comes from the set's lead file,
// which for an archive is a volume name that says nothing; the video inside
// it does, and Stremio finds library hits by these numbers.
func (s *Server) numberFromFileNames(stored []*persistence.LibraryItem, contentType string, packSeason int) []*persistence.LibraryItem {
	if contentType != "series" {
		return stored
	}
	libStore := s.attemptRecorder.LibraryStore()
	for i, item := range stored {
		if item == nil || item.Episode != 0 || item.MediaFileName == "" || looksObfuscated(item.MediaFileName) {
			continue
		}
		parsed := parser.ParseReleaseTitle(path.Base(strings.ReplaceAll(item.MediaFileName, "\\", "/")))
		if parsed == nil || len(parsed.Episodes) != 1 {
			continue
		}
		season, episode := packSeason, parsed.Episodes[0]
		if len(parsed.Seasons) == 1 {
			season = parsed.Seasons[0]
		}
		if season == item.Season && episode == item.Episode {
			continue
		}
		full, err := libStore.GetItem(item.ID)
		if err != nil || full == nil {
			continue
		}
		oldID := full.ID
		full.Season, full.Episode = season, episode
		full.ID = ""
		if err := libStore.StoreItem(full); err != nil {
			logger.Debug("Library ingest could not renumber a row", "id", oldID, "err", err)
			continue
		}
		if full.ID != oldID {
			// Re-key, not delete: a file already exported keeps its alias.
			if err := libStore.RekeyItem(oldID, full.ID); err != nil {
				logger.Warn("Library ingest could not retire the old row", "id", oldID, "err", err)
			}
		}
		logger.Info("Library ingest numbered a row from its file name", "file", item.MediaFileName, "season", season, "episode", episode)
		stored[i] = full
	}
	return stored
}

// ingestParallelism is how many of a release's sets validate at once: the
// stream's fetch budget shared out at ingestSetConnections per set, at least
// one, at most maxIngestParallel, and never more than there are sets.
func ingestParallelism(fetcher loader.SegmentFetcher, sets int) int {
	n := 1
	if p, ok := fetcher.(*pool.Pool); ok && p != nil {
		n = p.FetchConcurrency() / ingestSetConnections
	}
	if n > maxIngestParallel {
		n = maxIngestParallel
	}
	if n > sets {
		n = sets
	}
	if n < 1 {
		n = 1
	}
	return n
}

// episodeMetaForSet is the season and episode recorded on a set's row. They
// are metadata — nothing is selected by them — but Stremio finds library hits
// by them, so a wrong number would offer the wrong file for an episode:
//
//   - a single-set job takes what the release name says, else the file name;
//   - in a pack, each file's own name decides, when it is a real name with
//     exactly one season and episode; the pack's episode (if its name even
//     has one — "REPACK2" parses as one) is never applied to a file;
//   - an obfuscated name says nothing: the pack's season and no episode.
func episodeMetaForSet(contentType string, packSeason, packEpisode int, lead *nzb.FileInfo, multi bool) (season, episode int) {
	if contentType != "series" {
		return 0, 0
	}
	fromFile := func() (int, int, bool) {
		if lead == nil || lead.ParsedInfo == nil || lead.IsObfuscated || looksObfuscated(lead.Filename) {
			return 0, 0, false
		}
		if eps := lead.ParsedInfo.Episodes; len(eps) == 1 {
			s := packSeason
			if seasons := lead.ParsedInfo.Seasons; len(seasons) == 1 {
				s = seasons[0]
			}
			return s, eps[0], true
		}
		return 0, 0, false
	}
	if !multi {
		if packEpisode > 0 {
			return packSeason, packEpisode
		}
		if s, e, ok := fromFile(); ok {
			return s, e
		}
		return packSeason, 0
	}
	if s, e, ok := fromFile(); ok {
		return s, e
	}
	return packSeason, 0
}

// looksObfuscated reports a file name that is a hash or a random token
// rather than a release name: one run of letters and digits, no separators,
// with digits among the letters.
func looksObfuscated(name string) bool {
	// The first dot-separated component: "hash.part001.rar" is a hash.
	stem, _, _ := strings.Cut(path.Base(name), ".")
	if len(stem) < 12 || strings.ContainsAny(stem, " -_[]()") {
		return false
	}
	digits, letters := 0, 0
	for _, r := range stem {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			letters++
		default:
			return false
		}
	}
	return digits >= 3 && letters >= 3
}

// maxPar2Index bounds the index read: a few hundred bytes per file.
const maxPar2Index = 8 << 20

// restoreFileNames gives obfuscated files their real names so an *arr can
// tell which file is which. First the way SABnzbd does: the release's PAR2
// index, fetched through the stream's providers like any other article set,
// its file descriptions matched to rows by exact size. Where the index names
// are hashes as well — a post obfuscated before it was par'd — the file's own
// container title tag is the fallback, when it names an episode. A matched
// row is re-stored under the real name with the season and episode that name
// carries. Anything that cannot be matched is left as it was.
func (s *Server) restoreFileNames(ctx context.Context, stream *auth.Stream, parsedNZB *nzb.NZB, stored []*persistence.LibraryItem, contentType string, packSeason int) []*persistence.LibraryItem {
	needs := false
	for _, item := range stored {
		if item != nil && looksObfuscated(item.MediaFileName) {
			needs = true
			break
		}
	}
	if !needs || parsedNZB == nil {
		return stored
	}
	byLength := s.par2Names(ctx, stream, parsedNZB)
	if len(byLength) > 0 {
		obfuscated, total := 0, 0
		for _, names := range byLength {
			for _, n := range names {
				total++
				if looksObfuscated(n) {
					obfuscated++
				}
			}
		}
		logger.Debug("Library ingest read the PAR2 index", "files", total, "obfuscated_names", obfuscated)
	}
	libStore := s.attemptRecorder.LibraryStore()
	renamed := 0
	for i, item := range stored {
		if item == nil || !looksObfuscated(item.MediaFileName) || item.MediaFileSize <= 0 {
			continue
		}
		full, err := libStore.GetItem(item.ID)
		if err != nil || full == nil {
			continue
		}
		realName, source := "", ""
		if names := byLength[uint64(item.MediaFileSize)]; len(names) == 1 && !looksObfuscated(names[0]) {
			realName, source = path.Base(strings.ReplaceAll(names[0], "\\", "/")), "par2"
		} else if title := containerTitle(full.MediaCapsJSON); title != "" {
			realName, source = title+mediaFileExt(item.MediaFileName), "container title"
		}
		if realName == "" {
			continue
		}
		season, episode := full.Season, full.Episode
		if contentType == "series" {
			if parsed := parser.ParseReleaseTitle(realName); parsed != nil && len(parsed.Episodes) == 1 {
				episode = parsed.Episodes[0]
				if len(parsed.Seasons) == 1 {
					season = parsed.Seasons[0]
				} else {
					season = packSeason
				}
			}
		}
		oldID := full.ID
		full.MediaFileName = realName
		full.ReleaseTitle = strings.Replace(full.ReleaseTitle, "["+item.MediaFileName+"]", "["+realName+"]", 1)
		full.Season, full.Episode = season, episode
		full.ID = ""
		if err := libStore.StoreItem(full); err != nil {
			logger.Debug("Library ingest could not re-store a renamed row", "id", oldID, "err", err)
			continue
		}
		if full.ID != oldID {
			// Re-key, not delete: a file already exported keeps its alias.
			if err := libStore.RekeyItem(oldID, full.ID); err != nil {
				logger.Warn("Library ingest could not retire the old row", "id", oldID, "err", err)
			}
		}
		logger.Info("Library ingest restored file name", "source", source, "was", item.MediaFileName, "now", realName, "season", season, "episode", episode)
		stored[i] = full
		renamed++
	}
	if renamed == 0 {
		logger.Info("Library ingest could not restore obfuscated file names; the client will need a manual import", "files", len(stored))
	}
	return stored
}

// containerTitle is the probed container title when it names an episode or a
// film well enough to be a file name: a real name, not a hash, that parses to
// a title. Returned sanitised for a file name, without extension.
func containerTitle(mediaCapsJSON string) string {
	if mediaCapsJSON == "" {
		return ""
	}
	var caps struct {
		Title string `json:"Title"`
	}
	if err := json.Unmarshal([]byte(mediaCapsJSON), &caps); err != nil {
		return ""
	}
	title := strings.TrimSpace(caps.Title)
	if title == "" || looksObfuscated(title) {
		return ""
	}
	parsed := parser.ParseReleaseTitle(title)
	if parsed == nil || strings.TrimSpace(parsed.Title) == "" {
		return ""
	}
	// Keep the tag as the file name, cleaned: a title such as
	// "House.of.the.Dragon.S03E01.1080p.WEB" is exactly what an *arr wants.
	var b strings.Builder
	for _, r := range title {
		switch {
		case r < 0x20 || strings.ContainsRune(`/\:*?"<>|`, r):
			b.WriteRune('.')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), ". ")
}

func mediaFileExt(name string) string {
	if ext := strings.ToLower(path.Ext(name)); ext != "" && len(ext) <= 8 {
		return ext
	}
	return ".mkv"
}

// par2Names fetches the release's PAR2 index and returns its file names by
// length. Nil when the release has no index or it could not be read.
func (s *Server) par2Names(ctx context.Context, stream *auth.Stream, parsedNZB *nzb.NZB) map[uint64][]string {
	var index *nzb.FileInfo
	for _, info := range parsedNZB.GetFileInfo() {
		if info == nil || info.Extension != ".par2" {
			continue
		}
		lower := strings.ToLower(info.Filename)
		if strings.Contains(lower, ".vol") {
			continue
		}
		if index == nil || info.Size < index.Size {
			index = info
		}
	}
	if index == nil || index.Size <= 0 || index.Size > maxPar2Index {
		return nil
	}
	fetcher := s.segmentFetcherForStream(stream)
	if fetcher == nil {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Bound to readCtx: cancelling it on return is what releases the file.
	f := loader.NewFile(readCtx, index.File, loader.NewSegmentSizeEstimator(), fetcher)
	data, err := io.ReadAll(io.NewSectionReader(f, 0, f.Size()))
	if err != nil && len(data) == 0 {
		logger.Debug("Library ingest could not read the PAR2 index", "file", index.Filename, "err", err)
		return nil
	}
	descs, err := par2.ParseIndex(data)
	if err != nil {
		logger.Debug("Library ingest could not parse the PAR2 index", "file", index.Filename, "err", err)
		return nil
	}
	return par2.NamesByLength(descs)
}

// bytesNZBSource is the indexer an ingest session names as its NZB source.
// The bytes are already in hand, so DownloadNZB simply returns them; it
// exists because a deferred session insists on somewhere to download from.
type bytesNZBSource struct {
	data []byte
	name string
}

func (b *bytesNZBSource) Search(context.Context, indexer.SearchRequest) (*indexer.SearchResponse, error) {
	return &indexer.SearchResponse{}, nil
}
func (b *bytesNZBSource) DownloadNZB(context.Context, string) ([]byte, error) { return b.data, nil }
func (b *bytesNZBSource) Ping(context.Context) error                          { return nil }
func (b *bytesNZBSource) Name() string                                        { return b.name }
func (b *bytesNZBSource) GetUsage() indexer.Usage                             { return indexer.Usage{} }

// ingestArchiveSiblings stores a row for every other video inside an archive
// that holds several — a season pack packed as one RAR set — so the download
// client's folder shows every episode rather than the one the selector
// picked. Each row pins its entry by name. Only for a job with one content
// set: in a pack of sets the pin would fall back to set selection.
//
// A video that could not be verified (ErrIngestInconclusive) is skipped and
// the first such error returned, so the job is retried for it; one found bad
// is skipped for good, as a bad set of a pack is.
func (s *Server) ingestArchiveSiblings(ctx context.Context, stream *auth.Stream, sessionID string, parsedNZB *nzb.NZB, nzbData []byte, rel *release.Release, meta *session.AvailReportMeta, mainFile string, entries []string, contentType, contentID, title, name string, reuseSince time.Time) ([]*persistence.LibraryItem, error) {
	// Only a series pack has siblings worth a row each. A film's archive
	// holding several videos is a disc structure or extras, neither of
	// which the *arr wants as separate downloads.
	if contentType != "series" || len(entries) < 2 || isDiscEntry(mainFile) {
		return nil, nil
	}
	var videos []string
	for _, e := range entries {
		if !isDiscEntry(e) {
			videos = append(videos, e)
		}
	}
	entries = videos
	if len(entries) < 2 {
		return nil, nil
	}
	logger.Info("Library ingest found several videos in one archive; storing each", "title", name, "videos", len(entries))
	mainBase := path.Base(strings.ReplaceAll(mainFile, "\\", "/"))
	var out []*persistence.LibraryItem
	var inconclusive error
	for i, entry := range entries {
		base := path.Base(strings.ReplaceAll(entry, "\\", "/"))
		if base == mainBase || ctx.Err() != nil {
			continue
		}
		sibling := *meta
		sibling.File = base
		if contentType == "series" {
			sibling.Season, sibling.Episode = meta.Season, 0
			if parsed := parser.ParseReleaseTitle(base); parsed != nil && len(parsed.Episodes) == 1 {
				sibling.Episode = parsed.Episodes[0]
				if len(parsed.Seasons) == 1 {
					sibling.Season = parsed.Seasons[0]
				}
			}
			sibling.Seasonless = sibling.Season == 0 && sibling.Episode == 0
		}
		rowRel := *rel
		rowRel.Title = fmt.Sprintf("%s [%s]", name, base)
		item, _, err := s.ingestOne(ctx, stream, fmt.Sprintf("%s/e%d", sessionID, i), parsedNZB, nzbData, &rowRel, &sibling, contentType, contentID, title, rowRel.Title, nil, false, reuseSince)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("Library ingest could not store a video inside the archive", "title", name, "entry", base, "err", err)
			}
			if errors.Is(err, ErrIngestInconclusive) && inconclusive == nil {
				inconclusive = err
			}
			continue
		}
		out = append(out, item)
	}
	return out, inconclusive
}

// isDiscEntry reports an archive entry that belongs to a disc structure
// (Blu-ray BDMV, DVD VIDEO_TS) rather than being a video file of its own.
func isDiscEntry(name string) bool {
	n := strings.ToLower(strings.ReplaceAll(name, "\\", "/"))
	if strings.Contains(n, "bdmv/") || strings.Contains(n, "video_ts/") || strings.Contains(n, "/certificate/") {
		return true
	}
	switch path.Ext(n) {
	case ".m2ts", ".vob", ".ifo", ".bup", ".mpls", ".clpi", ".bdmv":
		return true
	}
	return false
}

// ingestOne validates and stores one file set (or the whole of a movie) and
// returns its row. With enumerate set and the set a RAR archive, it also
// lists every media entry the archive holds, read from all volumes' headers
// while the session's files are still open.
//
// A row of this file validated good at or after reuseSince is returned as it
// is, without validating again (a retried job resumes). A failure comes back
// as ErrIngestInconclusive or ErrIngestRejected, except one caused by ctx
// ending, which comes back bare for the caller to read ctx by. A listing that
// could not read every volume returns the row and the names it found with
// ErrIngestInconclusive, since the archive may hold more.
func (s *Server) ingestOne(ctx context.Context, stream *auth.Stream, sessionID string, parsedNZB *nzb.NZB, nzbData []byte, rel *release.Release, meta *session.AvailReportMeta, contentType, contentID, title, name string, progress func(fraction float64), enumerate bool, reuseSince time.Time) (*persistence.LibraryItem, []string, error) {
	item := s.reusableIngestRow(reuseSince, contentType, contentID, meta.Season, meta.Episode, meta.AirDate, name)
	if item != nil {
		logger.Info("Library ingest reusing a file validated by an earlier attempt", "title", name, "id", item.ID)
		if progress != nil {
			progress(1)
		}
		if !enumerate {
			return item, nil, nil
		}
	}
	// A deferred session, not one built from the parsed NZB: a session that
	// already holds its NZB counts as warm and preloading returns at once,
	// validating nothing. The bytes are handed over for the lazy load to
	// find, as a library replay does, so preloading runs in full.
	sess, _, err := s.sessionManager.CreateDeferredSessionWithFetcherOutcome(sessionID, "ingest:"+sessionID, rel, &bytesNZBSource{data: nzbData, name: rel.Indexer}, meta,
		contentType, contentID, title, streamID(stream), s.segmentFetcherForStream(stream), s.providerHostsForStream(stream))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrIngestRejected, err)
	}
	sess.NZBBytes = nzbData
	_ = parsedNZB
	// The session exists only to be validated; whatever happens it goes
	// when this returns, loader files and all.
	defer s.sessionManager.DeleteSession(sessionID)

	if item == nil {
		hold := s.sessionManager.BeginSessionStartup(sess)
		// Download-client validation: every article of the file is asked
		// for, and the probe stops at the header. "Completed" has to mean
		// whole.
		ok, err := s.playback.Preload(playback.WithIngestValidation(ctx, progress), sess)
		hold.Release()
		if err != nil || !ok {
			if err == nil {
				err = errors.New("validation did not complete")
			}
			// The preload stores the row as pending before it validates; a
			// rejected or abandoned ingest must not leave it behind.
			s.discardPendingIngestRow(contentType, contentID, meta.Season, meta.Episode, meta.AirDate, name)
			if ctx.Err() != nil {
				return nil, nil, err
			}
			return nil, nil, ingestFailure(err)
		}
		item, err = s.ingestedLibraryItem(contentType, contentID, meta.Season, meta.Episode, meta.AirDate, name)
		if err != nil {
			s.discardPendingIngestRow(contentType, contentID, meta.Season, meta.Episode, meta.AirDate, name)
			return nil, nil, err
		}
		logger.Info("Library ingest stored release", "title", name, "id", item.ID, "file", item.MediaFileName, "size", item.MediaFileSize)
	} else if _, err := sess.GetOrDownloadNZBWithContext(ctx, s.sessionManager); err != nil {
		// The listing needs the session's files; without them the archive's
		// other videos are unknown, which is no verdict on them.
		if ctx.Err() != nil {
			return item, nil, err
		}
		return item, nil, fmt.Errorf("%w: list the archive: %w", ErrIngestInconclusive, err)
	}
	if !enumerate {
		return item, nil, nil
	}
	files := sess.Files()
	unpackFiles := make([]unpack.UnpackableFile, len(files))
	for i := range files {
		unpackFiles[i] = files[i]
	}
	password := ""
	if n := sess.NZB(); n != nil {
		password = n.Password()
	}
	// Only a RAR set has a listing; any other set yields none.
	names, err := unpack.EnumerateArchiveMedia(ctx, unpackFiles, password)
	switch {
	case err == nil:
		return item, names, nil
	case ctx.Err() != nil:
		return item, names, err
	case errors.Is(err, unpack.ErrArchiveListingIncomplete):
		logger.Warn("Library ingest could not read every volume of the archive; its other videos may be missing", "title", name, "found", len(names), "err", err)
		return item, names, fmt.Errorf("%w: %w", ErrIngestInconclusive, err)
	default:
		logger.Debug("Library ingest could not enumerate the archive's media", "title", name, "err", err)
		return item, nil, nil
	}
}

// reusableIngestRow returns the good row of this file validated at or after
// since, or nil. Zero since never reuses.
func (s *Server) reusableIngestRow(since time.Time, contentType, contentID string, season, episode int, airDate, name string) *persistence.LibraryItem {
	if since.IsZero() {
		return nil
	}
	items, err := s.attemptRecorder.LibraryStore().GetCandidates(contentType, contentID, season, episode, airDate)
	if err != nil {
		return nil
	}
	// Verification times are stored to the second.
	since = since.Truncate(time.Second)
	for _, item := range items {
		if item != nil && item.Status == persistence.LibraryStatusGood &&
			strings.EqualFold(strings.TrimSpace(item.ReleaseTitle), name) &&
			!item.LastVerifiedAt.Before(since) {
			return item
		}
	}
	return nil
}

// ingestedLibraryItem finds the row the preload just stored.
func (s *Server) ingestedLibraryItem(contentType, contentID string, season, episode int, airDate, name string) (*persistence.LibraryItem, error) {
	libStore := s.attemptRecorder.LibraryStore()
	items, err := libStore.GetCandidates(contentType, contentID, season, episode, airDate)
	if err != nil {
		return nil, fmt.Errorf("read stored release: %w", err)
	}
	for _, item := range items {
		if item != nil && strings.EqualFold(strings.TrimSpace(item.ReleaseTitle), name) {
			if item.Status != persistence.LibraryStatusGood {
				return nil, fmt.Errorf("%w: stored with status %s", ErrIngestRejected, item.Status)
			}
			return item, nil
		}
	}
	return nil, fmt.Errorf("validated release was not stored (library auto-save may be off and the save failed)")
}

// discardPendingIngestRow deletes the row an ingest stored as pending and
// never validated. A row with a verdict is kept, so a release already good in
// the library survives a failed re-ingest of the same name.
func (s *Server) discardPendingIngestRow(contentType, contentID string, season, episode int, airDate, name string) {
	libStore := s.attemptRecorder.LibraryStore()
	items, err := libStore.GetCandidates(contentType, contentID, season, episode, airDate)
	if err != nil {
		logger.Warn("Library ingest could not read the rejected release's row", "title", name, "err", err)
		return
	}
	for _, item := range items {
		if item == nil || item.Status != persistence.LibraryStatusPending ||
			!strings.EqualFold(strings.TrimSpace(item.ReleaseTitle), name) {
			continue
		}
		if err := libStore.DeleteItemChecked(item.ID, false); err != nil {
			logger.Warn("Library ingest could not remove the rejected release's pending row", "title", name, "id", item.ID, "err", err)
		}
	}
}

// airDateRe matches a release named by its air date: Show.2026.11.26.Guest,
// with dots, dashes, underscores or spaces between the parts.
var airDateRe = regexp.MustCompile(`(?:^|[. _-])((?:19|20)\d{2})[. _-](0[1-9]|1[0-2])[. _-](0[1-9]|[12]\d|3[01])(?:[. _-]|$)`)

// releaseAirDate is the air date a release is named by, YYYY-MM-DD, or ""
// when it carries none.
func releaseAirDate(name string) string {
	m := airDateRe.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return m[1] + "-" + m[2] + "-" + m[3]
}

// episodeByAirDate asks TVDB which episode of the series aired on date.
// False when TVDB is not configured, the series is unknown, or no episode
// aired that day (a special, say, or a date TVDB has not filed yet).
func (s *Server) episodeByAirDate(tvdbID, date string) (season, episode int, ok bool) {
	if s == nil || tvdbID == "" || date == "" {
		return 0, 0, false
	}
	rt := s.runtime()
	if rt.tvdbClient == nil {
		return 0, 0, false
	}
	episodes, err := rt.tvdbClient.GetSeriesEpisodes(tvdbID)
	if err != nil {
		logger.Debug("Library ingest could not list episodes for an air date", "tvdb_id", tvdbID, "date", date, "err", err)
		return 0, 0, false
	}
	for _, ep := range episodes {
		if ep.Aired == date && ep.SeasonNumber > 0 && ep.Number > 0 {
			return ep.SeasonNumber, ep.Number, true
		}
	}
	return 0, 0, false
}

// requestAirDate is the air date a request carries, "" when none.
func requestAirDate(ids *session.AvailReportMeta) string {
	if ids == nil {
		return ""
	}
	return strings.TrimSpace(ids.AirDate)
}

// ingestContentType decides movie or series, and the episode a series
// release is, from the client's category when it said and the name when it
// did not. A multi-episode or season pack keeps episode at zero (and the
// season, when the pack names one).
func ingestContentType(requested string, parsed *parser.ParsedRelease) (contentType string, season, episode int) {
	if parsed != nil {
		switch {
		case len(parsed.Seasons) == 1 && len(parsed.Episodes) == 1:
			season, episode = parsed.Seasons[0], parsed.Episodes[0]
		case parsed.Season > 0 && parsed.Episode > 0:
			season, episode = parsed.Season, parsed.Episode
		case len(parsed.Seasons) == 1:
			// A season pack: the season is known, the episodes come from
			// the files.
			season = parsed.Seasons[0]
		}
	}
	episodic := parsed != nil && (len(parsed.Seasons) > 0 || len(parsed.Episodes) > 0)
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "movie":
		return "movie", 0, 0
	case "series":
		return "series", season, episode
	}
	if episodic {
		return "series", season, episode
	}
	return "movie", 0, 0
}

// resolveReleaseIdentity names the title a release is of: a TMDB search on
// the parsed title, matched on year when one was parsed, then the external
// ids of the match. Everything empty when TMDB is unavailable or has no
// answer; the row is then keyed by title.
func (s *Server) resolveReleaseIdentity(title string, year int, movieLike bool) (imdbID, tmdbID, tvdbID string) {
	rt := s.runtime()
	if rt.tmdbClient == nil || strings.TrimSpace(title) == "" {
		return "", "", ""
	}
	mediaType := "tv"
	if movieLike {
		mediaType = "movie"
	}
	listing, err := rt.tmdbClient.SearchByType(mediaType, title, 1, "")
	if err != nil || listing == nil || len(listing.Results) == 0 {
		return "", "", ""
	}
	pick := -1
	for i, res := range listing.Results {
		if year <= 0 {
			pick = i
			break
		}
		date := res.ReleaseDate
		if !movieLike {
			date = res.FirstAirDate
		}
		if y := yearOfDate(date); y != 0 && (y == year || y == year-1 || y == year+1) {
			pick = i
			break
		}
	}
	if pick < 0 {
		// Nothing matched the year; a series' first-air year often differs
		// from the one in a release name, so take the top hit over nothing.
		if !movieLike {
			pick = 0
		} else {
			return "", "", ""
		}
	}
	id := listing.Results[pick].ID
	tmdbID = strconv.Itoa(id)
	if ext, err := rt.tmdbClient.GetExternalIDs(id, mediaType); err == nil && ext != nil {
		imdbID = strings.TrimSpace(ext.IMDbID)
		if ext.TVDBID > 0 {
			tvdbID = strconv.Itoa(ext.TVDBID)
		}
	}
	return imdbID, tmdbID, tvdbID
}
