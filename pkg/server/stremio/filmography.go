package stremio

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tmdb"
)

// filmographyLookups is the budget of one request. A person's eligible credits
// are their movies and series the caller asked for, each title once, named and
// not adult (a request for series alone counts movies too: an anime film is
// served as a series). The first filmographyLookups of them by popularity are
// the candidates (for series alone, series credits first claim the budget and
// movies take the slots left), the only credits whose identity the request tries to
// establish. A candidate costs at most two TMDB reads, its certification (only
// under a cap) and then its external ids, two local anime-list queries, and,
// when it maps to one Kitsu entry under a cap, the evidence its page is decided
// on (animeMappedEvidence): one Kitsu and one TVDB read at most, TMDB's find
// by IMDb id, and one more TMDB read at most: the rating of a second record,
// or a check of the record the anime lists name (a decision needing more is
// not listed). So a request makes at most one credits read plus
// 6*filmographyLookups provider reads (361; 301 when no TMDB read follows
// the find), 60 fewer when the profile names one anime source, 61 without a cap,
// and returns
// at most filmographyLookups rows: the candidates that resolve. Credits past
// the budget are never listed.
const filmographyLookups = 60

// errFilmographyProvider wraps the failure that ended a filmography request.
var errFilmographyProvider = errors.New("stremio: TMDB failed while resolving a filmography")

// Filmography lists a TMDB person's movie and series credits as catalog rows,
// most popular first, for the requested content types. A row carries the id
// the catalogs serve the title under, so it opens as the same item: the Kitsu
// id, as an anime series, when the anime lists map its IMDb id to exactly one
// entry (see filmographyAnime), otherwise its IMDb id. The types are those
// rows are served as, so an anime film is a series. ErrPersonNotFound for an
// unknown person, ErrMetadataDisabled where the stream has no metadata.
//
// A candidate is listed only on definitive answers. It is left out, and the
// request goes on, when TMDB answers that it has no such record (a 404), no
// IMDb id (never replaced by a tmdb: id), or a certification the stream's cap
// does not allow, which includes no certification at all unless the profile
// allows unrated. It is never left out for a failure: a timeout, an HTTP error
// or an answer that does not decode, from the credits, a certification or an
// external-ids read, ends the request with an error, as does the request's
// own cancellation or deadline, so a successful answer is never thinned by a
// transient fault and a title the cap could not be checked for is never
// listed. Nothing is retried within the request, and the first failure stops
// every candidate not yet started. Reads that already succeeded stay in the
// TMDB response cache, so asking again costs only what is missing.
//
// A successful answer is the same every time while TMDB's cached answers are:
// the set is a function of them alone, and paging is the caller's slice of it.
// When a cached entry expires and TMDB answers differently (a popularity that
// moved, a credit added) the set can shift between two pages' requests; the
// server holds no state that would keep it still. Membership in a given
// catalog is not checked: the server has no index of one.
func (s *Server) Filmography(ctx context.Context, stream *auth.Stream, personID int, movies, series bool) ([]MetaPreview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// One snapshot of the runtime serves the whole request. A reload that
	// swaps the TMDB client, or drops it, meanwhile changes nothing here: the
	// credits, every certification and every identity read come from the
	// client and configuration the request began with, so a title is never
	// judged by one runtime and listed by another.
	//
	// The snapshot is taken with the TMDB source epoch it belongs to, which
	// is then checked at every step that matters (retired below). The epoch
	// is never exchanged for a newer one: a source that left and came back
	// is a different epoch with the same digest.
	rt, epoch := s.runtimeEpoch()
	// What its cached reads find and leave behind is of its epoch alone.
	ctx = metacache.WithScope(ctx, s.certs.scope(epoch))
	profile := metadataProfileIn(rt.config, stream)
	if profile == nil {
		return nil, ErrMetadataDisabled
	}
	if rt.tmdbClient == nil || personID < 1 {
		return nil, ErrPersonNotFound
	}
	if h, ok := ctx.Value(handoffKey{}).(*FilmographyHandoff); ok {
		h.bind(s, epoch)
	}
	// retired is the request's error when its epoch is no longer current,
	// shaped as any provider failure: a request that began under a source
	// that has since changed lists nothing, whatever it has learned.
	retired := func() error { return s.certs.check(epoch) }
	ctx, cancel := context.WithTimeout(ctx, catalogRequestTimeout)
	defer cancel()
	credits, err := rt.tmdbClient.GetPersonCredits(ctx, personID, profile.EffectiveLanguage())
	if errors.Is(err, tmdb.ErrNotFound) {
		// "No such person" is an answer of the source the request began
		// under, and only while it is the current one, and the request is
		// still wanted: a 404 that arrives after the source was retired, or
		// after the request ended, says nothing about the person.
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if rerr := retired(); rerr != nil {
			return nil, fmt.Errorf("%w: %w", errFilmographyProvider, rerr)
		}
		return nil, ErrPersonNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := retired(); err != nil {
		return nil, fmt.Errorf("%w: %w", errFilmographyProvider, err)
	}
	candidates := filmographyCandidates(credits, movies, series)
	cap, capped := capForProfile(profile)
	animeSources := profile.EffectiveAnimeMetaSources()

	// work ends on the first failure as well as on the request: nothing after
	// either starts, and what is in flight is cancelled.
	work, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var failOnce sync.Once
	var failure error
	fail := func(err error) {
		failOnce.Do(func() {
			failure = err
			stop(err)
		})
	}

	rows := make([]MetaPreview, len(candidates))
	slots := make(chan struct{}, externalIDConcurrency)
	var workers sync.WaitGroup
admit:
	for i, credit := range candidates {
		select {
		case slots <- struct{}{}:
		case <-work.Done():
			break admit
		}
		if work.Err() != nil { // select chooses at random when both are ready
			<-slots
			break
		}
		workers.Go(func() {
			defer func() { <-slots }()
			mediaType, contentType := "movie", "movie"
			if credit.MediaType == "tv" {
				mediaType, contentType = "tv", "series"
			}
			// A read that fails after the work ended is the end's doing, not
			// a failure; the request's own error is reported below.
			readFailed := func(err error) {
				if work.Err() == nil && !errors.Is(err, tmdb.ErrNotFound) {
					fail(err)
				}
			}
			// The cap first, as the catalogs do, so a blocked credit pays for
			// no identity lookup. Only a rating TMDB answered "none" for is
			// unrated; one it could not be asked for blocks, whatever the
			// profile allows.
			if capped {
				age, known, err := s.certs.lookup(work, epoch, rt.tmdbClient, mediaType, credit.ID)
				if err != nil {
					readFailed(err)
					return
				}
				s.stage("certified")
				// The cap is applied to an answer of the current epoch only.
				if err := retired(); err != nil {
					readFailed(err)
					return
				}
				if !cap.Allows(age, known) {
					return
				}
			}
			if work.Err() != nil {
				return
			}
			if err := retired(); err != nil { // before the identity lookup
				readFailed(err)
				return
			}
			ext, err := rt.tmdbClient.GetExternalIDsVerifiedCtx(work, credit.ID, mediaType)
			if err != nil {
				readFailed(err)
				return
			}
			s.stage("identified")
			if err := retired(); err != nil { // after it
				readFailed(err)
				return
			}
			if ext.IMDbID == "" { // TMDB's answer that it has none
				return
			}
			row, _ := tmdbPreview(contentType, ext.IMDbID, credit)
			s.stage("mapping")
			row, listed, err := s.filmographyAnime(work, epoch, rt, row, tmdbRecord{mediaType, credit.ID}, cap, capped, animeSources)
			if err != nil {
				readFailed(err)
				return
			}
			if err := retired(); err != nil { // a TVDB rating is of the epoch too
				readFailed(err)
				return
			}
			// The rows are of the types asked for as they are served: an anime
			// film is a series, so a movie credit can be a series row.
			if listed && (row.Type == "movie" && movies || row.Type != "movie" && series) {
				rows[i] = row
			}
		})
	}
	workers.Wait()
	// The request ending is never a partial success, and neither is a failure.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if failure != nil {
		return nil, fmt.Errorf("%w: %w", errFilmographyProvider, failure)
	}

	out := make([]MetaPreview, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		// Two TMDB records can share one IMDb id; one item is listed once.
		if key := row.Type + ":" + row.ID; row.ID != "" && !seen[key] {
			seen[key] = true
			out = append(out, row)
		}
	}
	s.stage("complete")
	// The last look, as the rows leave: they are returned only if the epoch
	// they were judged in is still the current one at this instant.
	if err := retired(); err != nil {
		return nil, fmt.Errorf("%w: %w", errFilmographyProvider, err)
	}
	return out, nil
}

// filmographyAnime is a credit's row under the identity the anime catalogs
// serve the title with, when the anime lists map its IMDb id (row.ID) to
// exactly one Kitsu entry: the Kitsu id, as an anime series (anime films
// included, as the catalogs serve them), with no TMDB genres. Under a cap the
// rating of the page that id opens must allow it too: animeMappedEvidence, the
// decision the page, /stream and /play share (TMDB's evidence is every record
// carrying the IMDb id, and a credit not among them is unresolved), following the profile's anime
// sources (sources) in their order; a title no source can serve is not
// listed. Kitsu's rating is read strictly (GetAnimeRating) and judged
// as the anime catalogs and pages do (NormalizeKitsu): only its null rating is
// unrated and reaches the profile's allow-unrated choice, a label outside its
// enum, an answer that cannot be placed, blocks, and a 404 is Kitsu unable to
// serve the page. listed is false for a title several entries share (none is
// chosen) and for one its rating blocks. No entry keeps the IMDb row: the
// lists are incomplete, so that is not proof the title is not anime.
// Anything that leaves the answer unknown is an error: lists not imported
// yet, a database, Kitsu or TVDB failure, an answer that is incomplete,
// damaged or for another record.
func (s *Server) filmographyAnime(ctx context.Context, epoch uint64, rt serverRuntime, row MetaPreview, credit tmdbRecord, cap certification.Cap, capped bool, sources []string) (_ MetaPreview, listed bool, err error) {
	mapping, matches, err := s.animeLists.LookupIMDb(ctx, row.ID)
	if err != nil || matches != 1 {
		return row, err == nil && matches == 0, err
	}
	id := strconv.Itoa(mapping.KitsuID)
	if capped {
		evidence, err := s.animeMappedEvidence(ctx, epoch, rt, sources, id, mapping, &credit)
		if err != nil || evidence.decide(cap) != certAllowed {
			return row, false, err
		}
	}
	row.Type, row.ID, row.GenreIDs = "anime", "kitsu:"+id, nil
	return row, true, nil
}

// runtimeEpoch is the runtime snapshot together with the epoch of its TMDB
// source, taken under one hold of the lock Reload replaces both under, so the
// pair is one moment: the client of the snapshot is the source of the epoch.
// The TVDB client (anime ratings) comes from the same moment.
func (s *Server) runtimeEpoch() (serverRuntime, uint64) {
	if s == nil {
		return serverRuntime{}, 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rt := serverRuntime{config: s.config, tmdbClient: s.tmdbClient, tvdbClient: s.tvdbClient}
	return rt, s.certs.epochFor(s.tmdbClient, s.tvdbClient)
}

// stage runs the test hook, if any, at a named point of a filmography.
func (s *Server) stage(name string) {
	if s.filmographyStage != nil {
		s.filmographyStage(name)
	}
}

// handoffKey carries a FilmographyHandoff in a context.
type handoffKey struct{}

// FilmographyHandoff lets the caller of Filmography ask, once it has built its
// answer from the rows and just before it commits it, whether the rows are
// still ones the server stands behind. Filmography checks its own epoch as the
// rows leave it; Check repeats that check at the caller's last moment.
//
// The guarantee is exactly this: Check returns nil only if, at the instant it
// ran, the TMDB source epoch the rows were judged in was current and the
// server was running. A response already being written when the source changes
// has been committed and cannot be revoked; no check can close the gap between
// the last look and the first byte, only make it as short as the caller can.
type FilmographyHandoff struct {
	mu    sync.Mutex
	srv   *Server
	epoch uint64
}

// WithFilmographyHandoff returns a context for Filmography and the handoff it
// binds. A handoff no Filmography bound (an error, an unknown person) checks
// nil: there are no rows to commit.
func WithFilmographyHandoff(ctx context.Context) (context.Context, *FilmographyHandoff) {
	h := &FilmographyHandoff{}
	return context.WithValue(ctx, handoffKey{}, h), h
}

func (h *FilmographyHandoff) bind(s *Server, epoch uint64) {
	h.mu.Lock()
	h.srv, h.epoch = s, epoch
	h.mu.Unlock()
}

// Check is nil while the rows' epoch is current; otherwise the error that the
// request fails with.
func (h *FilmographyHandoff) Check() error {
	h.mu.Lock()
	srv, epoch := h.srv, h.epoch
	h.mu.Unlock()
	if srv == nil {
		return nil
	}
	if err := srv.certs.check(epoch); err != nil {
		return fmt.Errorf("%w: %w", errFilmographyProvider, err)
	}
	return nil
}

// filmographyCandidates is the credits worth looking up: movies and series the
// caller asked for, each title once whether the person is cast or crew on it,
// nameless or adult records dropped, most popular first (ties by type then id,
// so the order never depends on the payload's), at most filmographyLookups.
// A request for series alone keeps every series credit that fits first and
// fills what is left with movies.
func filmographyCandidates(credits *tmdb.PersonCredits, movies, series bool) []tmdb.SearchMultiResult {
	var out []tmdb.SearchMultiResult
	seen := make(map[string]bool)
	for _, group := range [][]tmdb.SearchMultiResult{credits.Cast, credits.Crew} {
		for _, credit := range group {
			// A movie credit can be served as a series (an anime film), so a
			// request for series alone still looks at movies.
			wanted := (credit.MediaType == "movie" && (movies || series)) || (credit.MediaType == "tv" && series)
			key := credit.MediaType + ":" + strconv.Itoa(credit.ID)
			if !wanted || credit.ID < 1 || credit.Adult || (credit.Title == "" && credit.Name == "") || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, credit)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Popularity != b.Popularity {
			return a.Popularity > b.Popularity
		}
		if a.MediaType != b.MediaType {
			return a.MediaType < b.MediaType
		}
		return a.ID < b.ID
	})
	if series && !movies {
		// Series alone: series credits have the first claim on the budget and
		// movies (which only list when they are anime films) the slots left,
		// so popular films cannot crowd out every series. The kept ones stay
		// in the order above.
		tv := 0
		for _, credit := range out {
			if credit.MediaType == "tv" {
				tv++
			}
		}
		tvSlots := min(tv, filmographyLookups)
		movieSlots := filmographyLookups - tvSlots
		kept := out[:0]
		for _, credit := range out {
			if credit.MediaType == "tv" && tvSlots > 0 {
				tvSlots--
				kept = append(kept, credit)
			} else if credit.MediaType != "tv" && movieSlots > 0 {
				movieSlots--
				kept = append(kept, credit)
			}
		}
		out = kept
	}
	if len(out) > filmographyLookups {
		out = out[:filmographyLookups]
	}
	return out
}
