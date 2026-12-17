package stremio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/search/query"
	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/metadata/cinemeta"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/tmdb"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/services/metadata/tvmaze"
)

// Meta responses are long-lived on the client: content metadata drifts slowly,
// and the persistent response cache absorbs re-requests anyway.
const (
	metaCacheMaxAge     = 12 * 60 * 60     // 12h
	metaStaleRevalidate = 7 * 24 * 60 * 60 // 7d
	metaRequestTimeout  = 20 * time.Second
)

// tmdbImageBase is the TMDB image CDN; sizes follow the admin search endpoint
// precedent (w92 thumbnails there) scaled up for full meta views.
const (
	tmdbPosterURL = "https://image.tmdb.org/t/p/w500"
	// Backdrops render full-bleed as hero/details backgrounds, upscaled past
	// 1280px on TVs and wide windows — original is the only TMDB size above
	// w1280, and anything less arrives visibly soft.
	tmdbBackdropURL = "https://image.tmdb.org/t/p/original"
	tmdbStillURL    = "https://image.tmdb.org/t/p/w300"
	tmdbProfileURL  = "https://image.tmdb.org/t/p/w276_and_h350_face"
	tmdbLogoURL     = "https://image.tmdb.org/t/p/w500"
)

// tvdbArtworkURL is TheTVDB's artwork CDN, which its listing and search rows
// sometimes reference by path alone.
const tvdbArtworkURL = "https://artworks.thetvdb.com"

// handleMeta serves /meta/{type}/{id}.json. For a stream with no metadata
// profile bound the resource does not exist — 404, matching a manifest that
// never declared it.
func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	stream, _ := auth.StreamFromContext(r)
	profile := s.metadataProfileFor(stream)
	if profile == nil {
		http.NotFound(w, r)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/meta/")
	path = strings.TrimSuffix(path, ".json")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		http.NotFound(w, r)
		return
	}
	contentType, id := parts[0], parts[1]

	ctx, cancel := context.WithTimeout(r.Context(), metaRequestTimeout)
	defer cancel()

	meta, err := s.buildMeta(ctx, profile, contentType, id)
	if err != nil {
		logger.Debug("Meta build failed", "type", contentType, "id", id, "err", err)
		http.NotFound(w, r)
		return
	}
	writeJSONCached(w, MetaResponse{
		Meta:            meta,
		CacheMaxAge:     metaCacheMaxAge,
		StaleRevalidate: metaStaleRevalidate,
	}, metaCacheMaxAge, metaStaleRevalidate)
}

func (s *Server) buildMeta(ctx context.Context, profile *config.MetadataProfileConfig, contentType, id string) (*MetaObject, error) {
	rid, err := s.resolveMetaID(ctx, contentType, id)
	if err != nil {
		return nil, err
	}
	_, epoch := s.runtimeEpoch() // an anime page's certification is of this source
	var meta *MetaObject
	switch {
	case rid.kitsuID != "":
		meta, err = s.buildAnimeMeta(ctx, profile, contentType, rid)
		// Anime never resolves an IMDb id on its own; the anime-lists mapping
		// provides the series-level one — exactly the granularity overlay
		// services key on, so it feeds the poster overlay and nothing else.
		rid.imdbID = s.animeSeriesIMDbID(rid.kitsuID)
	case contentType == "movie":
		meta, err = s.buildMovieMeta(ctx, profile, rid)
	default:
		meta, err = s.buildSeriesMeta(ctx, profile, contentType, rid)
	}
	if err != nil {
		return nil, err
	}
	// After the builders: they fill rid.imdbID best-effort from the source's
	// external ids even when the request carried another id form.
	if overlay := s.overlayPosterFor(ctx, profile, rid.imdbID); overlay != "" {
		meta.Poster = overlay
	}
	// An anime page is handed off only to a request still waiting for it, and
	// under a cap only while the source it was decided under is current: a
	// source change or a request ending while it was built (an empty answer
	// of a provider read included) leaves it unserved.
	if rid.kitsuID != "" {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, capped := capForProfile(profile); capped {
			if err := s.certs.check(epoch); err != nil {
				return nil, err
			}
		}
	}
	return meta, nil
}

// resolvedMetaID is the outcome of the lightweight id resolution the meta
// resource needs — deliberately not buildSearchParamsBase, whose translation
// and alternative-title fan-out only pays off for search queries.
type resolvedMetaID struct {
	canonicalID string // the id videos hang off: "tt..." | "tmdb:N" | "kitsu:N"
	tmdbID      int
	imdbID      string
	tvdbID      string
	kitsuID     string
}

func (s *Server) resolveMetaID(ctx context.Context, contentType, rawID string) (*resolvedMetaID, error) {
	rt := s.runtime()
	id := strings.TrimSpace(rawID)
	// Which segment means what is decided in one place for the whole addon.
	// The policy on top of it is this endpoint's own and deliberately differs
	// from the search path's: a client is waiting for a document here, so an id
	// that resolves to nothing is an error rather than an empty result.
	parsed := query.ParseContentID(id)
	rid := &resolvedMetaID{}

	switch {
	case parsed.KitsuID != "":
		rid.kitsuID = parsed.KitsuID
		rid.canonicalID = "kitsu:" + parsed.KitsuID
		return rid, nil

	case parsed.TVDBID != "":
		// TVDB is the series meta source, so the id is usable as-is; TMDB
		// resolution is best-effort for the movie path and the tt fallback.
		rid.tvdbID = parsed.TVDBID
		rid.canonicalID = "tvdb:" + parsed.TVDBID
		if find, err := rt.tmdbClient.Find(rid.tvdbID, "tvdb_id"); err == nil {
			if res, ok := pickFindResult(find, contentType); ok {
				rid.tmdbID = res.ID
				rid.canonicalID = fmt.Sprintf("tmdb:%d", res.ID)
			}
		}
		return rid, nil

	case parsed.IMDbID != "":
		// TMDB resolution is best-effort: series can still be served from
		// TVDB via the imdb id alone.
		rid.imdbID = parsed.IMDbID
		rid.canonicalID = parsed.IMDbID
		if find, err := rt.tmdbClient.Find(parsed.IMDbID, "imdb_id"); err == nil {
			if res, ok := pickFindResult(find, contentType); ok {
				rid.tmdbID = res.ID
			}
		}
		return rid, nil

	case parsed.TMDBID != "":
		// Covers both "tmdb:N" and a bare number, which the stream handler also
		// treats as a TMDB id. The parser is total and says nothing about
		// whether the number is usable, so the range check stays here.
		n, err := strconv.Atoi(parsed.TMDBID)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid tmdb id %q", id)
		}
		rid.tmdbID = n
		rid.canonicalID = "tmdb:" + parsed.TMDBID
		return rid, nil
	}

	// A recognised prefix carrying nothing usable is named as such; anything
	// else was never an id this addon speaks.
	for prefix, label := range map[string]string{"kitsu:": "kitsu", "tmdb:": "tmdb", "tvdb:": "tvdb"} {
		if strings.HasPrefix(id, prefix) {
			return nil, fmt.Errorf("invalid %s id %q", label, id)
		}
	}
	return nil, fmt.Errorf("unrecognized meta id %q", id)
}

// pickFindResult chooses the TMDB find result matching the requested type,
// falling back to the other list — clients sometimes ask for a movie under
// "series" and vice versa.
func pickFindResult(find *tmdb.FindResponse, contentType string) (tmdb.Result, bool) {
	primary, secondary := find.TVResults, find.MovieResults
	if contentType == "movie" {
		primary, secondary = find.MovieResults, find.TVResults
	}
	if len(primary) > 0 {
		return primary[0], true
	}
	if len(secondary) > 0 {
		return secondary[0], true
	}
	return tmdb.Result{}, false
}

// metahubLogoURL serves title logos keyed by imdb id — the same CDN Cinemeta
// points clients at, so coverage matches what users are used to.
const metahubLogoURL = "https://images.metahub.space/logo/medium/%s/img"

// metaLogoLang is the ISO 639-1 code TMDB logo picks prefer, from the
// profile's display language ("" for the English default).
func metaLogoLang(profile *config.MetadataProfileConfig) string {
	base, _, _ := strings.Cut(profile.EffectiveLanguage(), "-")
	return base
}

// buildMetaFromSources walks a profile's source order: the first source that
// can serve the title wins, and each later one is tried only because the ones
// before it could not (no resolvable id, provider down, no record). The error
// returned is the last source's, so a total failure reports why the final
// attempt failed rather than why the first did.
//
// A certification block is never a reason to try the next source. It is the
// profile's own rating limit answering, not a source failing, and retrying
// would hand the same title to a provider with no rating data at all.
func buildMetaFromSources(sources []string, what string, logAttrs []any, build func(source string) (*MetaObject, error)) (*MetaObject, error) {
	var lastErr error
	for i, source := range sources {
		meta, err := build(source)
		if err == nil {
			return meta, nil
		}
		if errors.Is(err, errCertificationBlocked) {
			return nil, err
		}
		lastErr = err
		if i < len(sources)-1 {
			logger.Debug("Meta source could not serve; trying the next one",
				append(append([]any{}, logAttrs...), "what", what, "source", source, "next", sources[i+1], "err", err)...)
		}
	}
	return nil, lastErr
}

// buildMovieMeta serves movie metadata from the profile's source order. A
// profile that never picks any behaves exactly as before Cinemeta support
// existed: TMDB only, no fallback.
func (s *Server) buildMovieMeta(ctx context.Context, profile *config.MetadataProfileConfig, rid *resolvedMetaID) (*MetaObject, error) {
	return buildMetaFromSources(profile.EffectiveMovieMetaSources(), "movie",
		[]any{"tmdb_id", rid.tmdbID, "imdb_id", rid.imdbID},
		func(source string) (*MetaObject, error) {
			if source == "cinemeta" {
				return s.buildMovieMetaFromCinemeta(ctx, profile, rid)
			}
			return s.buildMovieMetaFromTMDB(ctx, profile, rid)
		})
}

func (s *Server) buildMovieMetaFromTMDB(ctx context.Context, profile *config.MetadataProfileConfig, rid *resolvedMetaID) (*MetaObject, error) {
	rt := s.runtime()
	if rid.tmdbID <= 0 {
		return nil, fmt.Errorf("no TMDB id resolved")
	}
	details, err := rt.tmdbClient.GetMovieDetailsFull(rid.tmdbID, profile.EffectiveLanguage())
	if err != nil {
		return nil, err
	}
	certAge, certKnown := certification.Resolve(tmdbMovieCertEntries(details.ReleaseDates))
	if err := certGateMeta(profile, certAge, certKnown); err != nil {
		return nil, err
	}
	if rid.imdbID == "" && details.IMDbID != "" {
		rid.imdbID = details.IMDbID
		rid.canonicalID = details.IMDbID
	}
	meta := &MetaObject{
		ID:          rid.canonicalID,
		Type:        "movie",
		Name:        details.Title,
		Description: details.Overview,
		Genres:      genreNames(details.Genres),
		GenreIDs:    genreIDs(details.Genres),
	}
	if details.PosterPath != "" {
		meta.Poster = tmdbPosterURL + details.PosterPath
	}
	if details.BackdropPath != "" {
		meta.Background = tmdbBackdropURL + details.BackdropPath
	}
	if logo := details.Images.BestLogo(metaLogoLang(profile)); logo != "" {
		meta.Logo = tmdbLogoURL + logo
	} else if rid.imdbID != "" {
		meta.Logo = fmt.Sprintf(metahubLogoURL, rid.imdbID)
	}
	if len(details.ReleaseDate) >= 4 {
		meta.ReleaseInfo = details.ReleaseDate[:4]
		meta.Released = details.ReleaseDate + "T00:00:00.000Z"
	}
	if details.VoteAverage > 0 {
		meta.IMDBRating = fmt.Sprintf("%.1f", details.VoteAverage)
	}
	if details.Runtime > 0 {
		meta.Runtime = fmt.Sprintf("%d min", details.Runtime)
	}
	applyTMDBCredits(meta, details.Credits)
	meta.Trailers = tmdbTrailers(details.Videos)
	return meta, nil
}

const metaCastLimit = 10

// applyTMDBCredits fills cast/director/writer from an appended credits payload.
func applyTMDBCredits(meta *MetaObject, credits *tmdb.Credits) {
	if credits == nil {
		return
	}
	for _, member := range credits.Cast {
		if member.Name == "" {
			continue
		}
		meta.Cast = append(meta.Cast, member.Name)
		photo := ""
		if member.ProfilePath != "" {
			photo = tmdbProfileURL + member.ProfilePath
		}
		appendCastMember(meta, MetaCastMember{Name: member.Name, Character: member.Character, Photo: photo, TMDBID: int(member.ID)})
		if len(meta.Cast) >= metaCastLimit {
			break
		}
	}
	type crewKey struct {
		job, name string
		id        int
	}
	seen := make(map[crewKey]bool)
	for _, member := range credits.Crew {
		key := crewKey{member.Job, member.Name, int(member.ID)}
		if member.Name == "" || seen[key] {
			continue
		}
		seen[key] = true
		switch member.Job {
		case "Director":
			meta.Director = append(meta.Director, member.Name)
			meta.DirectorIDs = append(meta.DirectorIDs, int(member.ID))
		case "Writer", "Screenplay", "Story":
			meta.Writer = append(meta.Writer, member.Name)
			meta.WriterIDs = append(meta.WriterIDs, int(member.ID))
		}
	}
}

// appendCastMember adds one app_extras cast entry, allocating on first use.
func appendCastMember(meta *MetaObject, member MetaCastMember) {
	if meta.AppExtras == nil {
		meta.AppExtras = &MetaAppExtras{}
	}
	meta.AppExtras.Cast = append(meta.AppExtras.Cast, member)
}

// tmdbTrailers extracts YouTube trailers from an appended videos payload,
// official uploads first.
func tmdbTrailers(videos *tmdb.Videos) []MetaTrailer {
	if videos == nil {
		return nil
	}
	var official, rest []MetaTrailer
	for _, video := range videos.Results {
		if video.Site != "YouTube" || video.Type != "Trailer" || video.Key == "" {
			continue
		}
		trailer := MetaTrailer{Source: video.Key, Type: "Trailer"}
		if video.Official {
			official = append(official, trailer)
		} else {
			rest = append(rest, trailer)
		}
	}
	trailers := append(official, rest...)
	if len(trailers) > 3 {
		trailers = trailers[:3]
	}
	return trailers
}

// currentConfig snapshots the config pointer under the lock; Reload swaps it.
func (s *Server) currentConfig() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.config
}

// buildSeriesMeta serves series metadata from the profile's source order —
// a fallback episode list beats none. Cinemeta only ever appears here when a
// profile explicitly lists it. Air dates are TVMaze's on the TVDB/TMDB paths.
func (s *Server) buildSeriesMeta(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	return buildMetaFromSources(profile.EffectiveSeriesMetaSources(), "series",
		[]any{"tvdb_id", rid.tvdbID, "imdb_id", rid.imdbID, "tmdb_id", rid.tmdbID},
		func(source string) (*MetaObject, error) {
			switch source {
			case "tmdb":
				return s.buildSeriesMetaFromTMDB(ctx, profile, contentType, rid)
			case "cinemeta":
				return s.buildSeriesMetaFromCinemeta(ctx, profile, contentType, rid)
			default:
				return s.buildSeriesMetaFromTVDB(ctx, profile, contentType, rid)
			}
		})
}

// resolveTVDBIDForMeta fills rid.tvdbID from whichever id the request carried.
func (s *Server) resolveTVDBIDForMeta(rid *resolvedMetaID) string {
	rt := s.runtime()
	if rid.tvdbID != "" {
		return rid.tvdbID
	}
	if rid.imdbID != "" && rt.tvdbClient != nil {
		if id, err := rt.tvdbClient.ResolveTVDBID(rid.imdbID); err == nil && id != "" {
			rid.tvdbID = id
			return id
		}
	}
	if rid.tmdbID > 0 {
		if ext, err := rt.tmdbClient.GetExternalIDs(rid.tmdbID, "tv"); err == nil && ext.TVDBID > 0 {
			rid.tvdbID = strconv.Itoa(ext.TVDBID)
			return rid.tvdbID
		}
	}
	return ""
}

// resolveIMDbIDForMeta fills rid.imdbID from whichever id the request
// carried, resolving through TMDB's external ids when only a TMDB id is
// known. Cinemeta keys everything by IMDb id and has no other identity
// scheme, so this is the one lookup its meta path needs before it can serve.
// mediaType is TMDB's own vocabulary ("movie" or "tv").
func (s *Server) resolveIMDbIDForMeta(rid *resolvedMetaID, mediaType string) string {
	if rid.imdbID != "" {
		return rid.imdbID
	}
	rt := s.runtime()
	if rid.tmdbID > 0 && rt.tmdbClient != nil {
		if ext, err := rt.tmdbClient.GetExternalIDs(rid.tmdbID, mediaType); err == nil && ext.IMDbID != "" {
			return ext.IMDbID
		}
	}
	return ""
}

// buildMovieMetaFromCinemeta serves movie meta from the public Cinemeta
// addon API (opt-in by listing it in movie_sources). Cinemeta only
// resolves by IMDb id, so a request that arrived as a bare TMDB id needs one
// more lookup first.
func (s *Server) buildMovieMetaFromCinemeta(ctx context.Context, profile *config.MetadataProfileConfig, rid *resolvedMetaID) (*MetaObject, error) {
	if s.cinemetaClient == nil {
		return nil, fmt.Errorf("cinemeta client unavailable")
	}
	// Cinemeta carries no certification data; a capped profile requires an
	// explicit "allow unrated" to admit it, same fail-closed rule as any
	// other title with an unknown rating. The verdict never depends on
	// Cinemeta's response, so a capped profile without allow_unrated is
	// rejected before spending a network request on a title it will never
	// serve.
	if err := certGateMeta(profile, 0, false); err != nil {
		return nil, err
	}
	imdbID := s.resolveIMDbIDForMeta(rid, "movie")
	if imdbID == "" {
		return nil, fmt.Errorf("no IMDb id resolved for Cinemeta")
	}
	cm, err := s.cinemetaClient.GetMeta(ctx, "movie", imdbID)
	if err != nil {
		return nil, err
	}
	if rid.imdbID == "" {
		rid.imdbID = imdbID
		rid.canonicalID = imdbID
	}
	return cinemetaToMetaObject(cm, rid, "movie"), nil
}

// buildSeriesMetaFromCinemeta mirrors buildMovieMetaFromCinemeta for series.
func (s *Server) buildSeriesMetaFromCinemeta(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	if s.cinemetaClient == nil {
		return nil, fmt.Errorf("cinemeta client unavailable")
	}
	if err := certGateMeta(profile, 0, false); err != nil {
		return nil, err
	}
	imdbID := s.resolveIMDbIDForMeta(rid, "tv")
	if imdbID == "" {
		return nil, fmt.Errorf("no IMDb id resolved for Cinemeta")
	}
	cm, err := s.cinemetaClient.GetMeta(ctx, "series", imdbID)
	if err != nil {
		return nil, err
	}
	if rid.imdbID == "" {
		rid.imdbID = imdbID
		rid.canonicalID = imdbID
	}
	return cinemetaToMetaObject(cm, rid, seriesMetaType(contentType)), nil
}

// cinemetaToMetaObject maps a Cinemeta meta object onto our own MetaObject.
// Cinemeta's shape already follows the Stremio addon spec our own MetaObject
// is modeled on, so most fields carry straight across. Video ids are always
// rebuilt from rid.canonicalID rather than trusted from Cinemeta's own
// payload — clients match a stream request back to the video id the meta
// resource handed them, so it must be anchored to the id the request
// actually resolved to, exactly like the TVDB and TMDB series paths.
func cinemetaToMetaObject(cm *cinemeta.Meta, rid *resolvedMetaID, metaType string) *MetaObject {
	meta := &MetaObject{
		ID:          rid.canonicalID,
		Type:        metaType,
		Name:        cm.Name,
		Description: cm.Description,
		Poster:      cm.Poster,
		Background:  cm.Background,
		Logo:        cm.Logo,
		ReleaseInfo: cm.ReleaseInfo,
		Released:    cm.Released,
		IMDBRating:  cm.IMDBRating,
		Runtime:     cm.Runtime,
		Genres:      cm.Genres,
		Cast:        cm.Cast,
		Director:    cm.Director,
		Writer:      cm.Writer,
	}
	// Cinemeta's cast has names only — no character or photo, unlike TMDB's
	// credits payload — but app_extras.cast still needs an entry per name so
	// clients that read cast avatars from there see the same list.
	for _, name := range cm.Cast {
		if name == "" {
			continue
		}
		appendCastMember(meta, MetaCastMember{Name: name})
	}
	for _, t := range cm.Trailers {
		if t.Source == "" {
			continue
		}
		meta.Trailers = append(meta.Trailers, MetaTrailer{Source: t.Source, Type: t.Type})
		if len(meta.Trailers) >= 3 {
			break
		}
	}
	for _, v := range cm.Videos {
		if v.Season < 0 || v.Episode < 1 {
			continue
		}
		meta.Videos = append(meta.Videos, MetaVideo{
			ID:        fmt.Sprintf("%s:%d:%d", rid.canonicalID, v.Season, v.Episode),
			Title:     v.Title,
			Season:    v.Season,
			Episode:   v.Episode,
			Released:  v.Released,
			Overview:  v.Overview,
			Thumbnail: v.Thumbnail,
		})
	}
	specialsLast(meta.Videos)
	return meta
}

func (s *Server) buildSeriesMetaFromTVDB(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	return s.buildSeriesMetaFromTVDBWithVideos(ctx, profile, contentType, rid, true)
}

// buildSeriesMetaFromTVDBWithVideos fetches the common TVDB record and, for
// ordinary series, its episode list. Anime keeps Kitsu episode identities, so
// its TVDB metadata path deliberately skips TVDB/TVMaze episode work.
func (s *Server) buildSeriesMetaFromTVDBWithVideos(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID, includeVideos bool) (*MetaObject, error) {
	rt := s.runtime()
	tvdbID := s.resolveTVDBIDForMeta(rid)
	if tvdbID == "" {
		return nil, fmt.Errorf("no TVDB id resolved")
	}
	lang3 := tvdb.LanguageToISO3(profile.EffectiveLanguage())
	ext, err := rt.tvdbClient.GetSeriesExtendedTranslated(tvdbID, lang3)
	if err != nil {
		return nil, err
	}
	certAge, certKnown := certification.Resolve(tvdbCertEntries(ext.ContentRatings))
	if err := certGateMeta(profile, certAge, certKnown); err != nil {
		return nil, err
	}
	meta := &MetaObject{
		ID:          rid.canonicalID,
		Type:        seriesMetaType(contentType),
		Name:        ext.Name,
		Description: ext.Overview,
		Poster:      ext.Image,
		Background:  ext.Background(),
	}
	for _, member := range ext.CastMembers(metaCastLimit) {
		meta.Cast = append(meta.Cast, member.Name)
		appendCastMember(meta, MetaCastMember{Name: member.Name, Character: member.Character, Photo: member.Photo})
	}
	for _, g := range ext.Genres {
		if g.Name != "" {
			meta.Genres = append(meta.Genres, g.Name)
		}
	}
	firstYear := ext.Year
	if len(firstYear) < 4 && len(ext.FirstAired) >= 4 {
		firstYear = ext.FirstAired[:4]
	}
	lastYear := ""
	if len(ext.LastAired) >= 4 {
		lastYear = ext.LastAired[:4]
	}
	meta.ReleaseInfo = seriesReleaseInfo(firstYear, lastYear, ext.Status.Name)
	if len(ext.FirstAired) >= 10 {
		meta.Released = ext.FirstAired + "T00:00:00.000Z"
	}
	if ext.AverageRuntime > 0 {
		meta.Runtime = fmt.Sprintf("%d min", ext.AverageRuntime)
	}
	// TVDB's "score" is a popularity rank, not a 0-10 rating, so the rating
	// comes from TMDB when the id is known; a TVDB-only series stays unrated
	// rather than carrying a number on the wrong scale. The same details name
	// the TMDB genres the Jellyfin genre filter matches on.
	if rid.tmdbID > 0 && rt.tmdbClient != nil {
		if details, _, err := rt.tmdbClient.GetTVDetailsWithSeasons(rid.tmdbID, nil, profile.EffectiveLanguage()); err != nil {
			logger.Debug("TMDB rating lookup for TVDB series failed", "tmdb_id", rid.tmdbID, "err", err)
		} else {
			if details.VoteAverage > 0 {
				meta.IMDBRating = fmt.Sprintf("%.1f", details.VoteAverage)
			}
			meta.GenreIDs = genreIDs(details.Genres)
		}
	}
	// The canonical id stays as requested; the fallback logo CDN needs imdb.
	if rid.imdbID == "" {
		rid.imdbID = ext.IMDbID()
	}
	if logo := ext.ClearLogo(); logo != "" {
		meta.Logo = logo
	} else if rid.imdbID != "" {
		meta.Logo = fmt.Sprintf(metahubLogoURL, rid.imdbID)
	}
	for _, trailer := range ext.Trailers {
		if ytID := youtubeIDFromURL(trailer.URL); ytID != "" {
			meta.Trailers = append(meta.Trailers, MetaTrailer{Source: ytID, Type: "Trailer"})
			if len(meta.Trailers) >= 3 {
				break
			}
		}
	}
	if !includeVideos {
		return meta, nil
	}

	episodes, err := rt.tvdbClient.GetSeriesEpisodesTranslated(tvdbID, lang3)
	if err != nil {
		logger.Debug("TVDB episodes fetch failed; serving series meta without videos", "tvdb_id", tvdbID, "err", err)
	}
	overlay := s.tvmazeEpisodeOverlay(ctx, profile, rid.imdbID, tvdbID)
	for _, ep := range episodes {
		// Season 0 is specials: listed, ordered after the numbered seasons.
		if ep.SeasonNumber < 0 || ep.Number < 1 {
			continue
		}
		video := MetaVideo{
			ID:        fmt.Sprintf("%s:%d:%d", rid.canonicalID, ep.SeasonNumber, ep.Number),
			Title:     ep.Name,
			Season:    ep.SeasonNumber,
			Episode:   ep.Number,
			Overview:  ep.Overview,
			Thumbnail: ep.Image,
			Runtime:   ep.Runtime,
		}
		if ep.Aired != "" {
			video.Released = ep.Aired + "T00:00:00.000Z"
		}
		applyTVMazeOverlay(&video, overlay)
		meta.Videos = append(meta.Videos, video)
	}
	specialsLast(meta.Videos)
	return meta, nil
}

// specialsLast keeps the provider's episode order but moves season 0 to the
// end, so a client walking the list sees the numbered seasons first.
func specialsLast(videos []MetaVideo) {
	sort.SliceStable(videos, func(i, j int) bool {
		return videos[i].Season != 0 && videos[j].Season == 0
	})
}

func (s *Server) buildSeriesMetaFromTMDB(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	rt := s.runtime()
	if rid.tmdbID <= 0 {
		return nil, fmt.Errorf("no TMDB id resolved")
	}
	details, _, err := rt.tmdbClient.GetTVDetailsWithSeasons(rid.tmdbID, nil, profile.EffectiveLanguage())
	if err != nil {
		return nil, err
	}
	certAge, certKnown := certification.Resolve(tmdbTVCertEntries(details.ContentRatings))
	if err := certGateMeta(profile, certAge, certKnown); err != nil {
		return nil, err
	}
	if details.ExternalIDs != nil {
		if rid.imdbID == "" && details.ExternalIDs.IMDbID != "" {
			rid.imdbID = details.ExternalIDs.IMDbID
			rid.canonicalID = details.ExternalIDs.IMDbID
		}
		if rid.tvdbID == "" && details.ExternalIDs.TVDBID > 0 {
			rid.tvdbID = strconv.Itoa(details.ExternalIDs.TVDBID)
		}
	}

	var seasonNumbers []int
	hasSpecials := false
	for _, si := range details.Seasons {
		switch {
		case si.SeasonNumber >= 1:
			seasonNumbers = append(seasonNumbers, si.SeasonNumber)
		case si.SeasonNumber == 0:
			hasSpecials = true
		}
	}
	// Season 0 is specials: fetched with the rest, listed after them.
	if hasSpecials {
		seasonNumbers = append(seasonNumbers, 0)
	}
	_, seasons, err := rt.tmdbClient.GetTVDetailsWithSeasons(rid.tmdbID, seasonNumbers, profile.EffectiveLanguage())
	if err != nil {
		return nil, err
	}

	meta := &MetaObject{
		ID:          rid.canonicalID,
		Type:        seriesMetaType(contentType),
		Name:        details.Name,
		Description: details.Overview,
		Genres:      genreNames(details.Genres),
		GenreIDs:    genreIDs(details.Genres),
	}
	if details.PosterPath != "" {
		meta.Poster = tmdbPosterURL + details.PosterPath
	}
	if details.BackdropPath != "" {
		meta.Background = tmdbBackdropURL + details.BackdropPath
	}
	if logo := details.Images.BestLogo(metaLogoLang(profile)); logo != "" {
		meta.Logo = tmdbLogoURL + logo
	} else if rid.imdbID != "" {
		meta.Logo = fmt.Sprintf(metahubLogoURL, rid.imdbID)
	}
	firstYear, lastYear := "", ""
	if len(details.FirstAirDate) >= 4 {
		firstYear = details.FirstAirDate[:4]
		meta.Released = details.FirstAirDate + "T00:00:00.000Z"
	}
	if len(details.LastAirDate) >= 4 {
		lastYear = details.LastAirDate[:4]
	}
	meta.ReleaseInfo = seriesReleaseInfo(firstYear, lastYear, details.Status)
	if details.VoteAverage > 0 {
		meta.IMDBRating = fmt.Sprintf("%.1f", details.VoteAverage)
	}
	if len(details.EpisodeRunTime) > 0 && details.EpisodeRunTime[0] > 0 {
		meta.Runtime = fmt.Sprintf("%d min", details.EpisodeRunTime[0])
	}
	applyTMDBCredits(meta, details.Credits)
	meta.Trailers = tmdbTrailers(details.Videos)

	overlay := s.tvmazeEpisodeOverlay(ctx, profile, rid.imdbID, rid.tvdbID)
	for _, n := range seasonNumbers {
		sd := seasons[n]
		if sd == nil {
			continue
		}
		for _, ep := range sd.Episodes {
			video := MetaVideo{
				ID:       fmt.Sprintf("%s:%d:%d", rid.canonicalID, n, ep.EpisodeNumber),
				Title:    ep.Name,
				Season:   n,
				Episode:  ep.EpisodeNumber,
				Overview: ep.Overview,
				Runtime:  ep.Runtime,
			}
			if ep.AirDate != "" {
				video.Released = ep.AirDate + "T00:00:00.000Z"
			}
			if ep.StillPath != "" {
				video.Thumbnail = tmdbStillURL + ep.StillPath
			}
			applyTVMazeOverlay(&video, overlay)
			meta.Videos = append(meta.Videos, video)
		}
	}
	return meta, nil
}

// seriesReleaseInfo renders the year range clients show under a series title:
// "2011-2019" for a finished run, "2011-" for a continuing one, the bare year
// when the end is unknown or the same year.
func seriesReleaseInfo(firstYear, lastYear, status string) string {
	if firstYear == "" {
		return ""
	}
	switch strings.ToLower(status) {
	case "ended", "canceled", "cancelled":
		if lastYear != "" && lastYear != firstYear {
			return firstYear + "-" + lastYear
		}
		return firstYear
	case "continuing", "returning series", "in production":
		return firstYear + "-"
	}
	return firstYear
}

// youtubeIDFromURL extracts a YouTube video id from watch?v= and youtu.be
// forms; anything else yields "".
func youtubeIDFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch strings.TrimPrefix(u.Hostname(), "www.") {
	case "youtube.com", "m.youtube.com":
		return u.Query().Get("v")
	case "youtu.be":
		return strings.Trim(u.Path, "/")
	}
	return ""
}

// seriesMetaType echoes the client's requested type for series-like content so
// the meta object matches the catalog row it was opened from.
func seriesMetaType(contentType string) string {
	switch contentType {
	case "series", "anime", "tv", "documentary", "other":
		return contentType
	}
	return "series"
}

// applyAnimeArtwork upgrades a Kitsu-built meta with TVDB/TMDB artwork via the
// anime-lists mapping. Kitsu cover images are low-resolution banner crops (and
// often missing), while the mapped series carries proper 1920x1080 fanart and
// a title logo; Kitsu's poster is kept — it is the better of the two. With a
// display language configured, a real translated overview from the mapped
// record also replaces Kitsu's synopsis, which only exists in English; the
// Kitsu title stays — anime audiences expect the romaji/canonical name.
// Purely best-effort: no mapping or a failed fetch leaves the Kitsu meta as-is.
func (s *Server) applyAnimeArtwork(meta *MetaObject, profile *config.MetadataProfileConfig, kitsuID string) {
	rt := s.runtime()
	if s.animeLists == nil {
		return
	}
	mapping, ok := s.animeLists.LookupKitsu(kitsuID)
	if !ok {
		return
	}
	switch {
	case mapping.TVDBID != "":
		ext, err := rt.tvdbClient.GetSeriesExtended(mapping.TVDBID)
		if err != nil {
			logger.Debug("Anime TVDB artwork fetch failed", "kitsu_id", kitsuID, "tvdb_id", mapping.TVDBID, "err", err)
			return
		}
		if bg := ext.Background(); bg != "" {
			meta.Background = bg
		}
		if logo := ext.ClearLogo(); logo != "" {
			meta.Logo = logo
		}
		if meta.Poster == "" {
			meta.Poster = ext.Image
		}
		// Kitsu's synopsis is already English; only a non-English display
		// language asks TVDB for a translated overview to replace it.
		if lang := profile.EffectiveLanguage(); lang != "" {
			if _, overview := rt.tvdbClient.SeriesTranslation(mapping.TVDBID, tvdb.LanguageToISO3(lang)); overview != "" {
				meta.Description = overview
			}
		}
	case mapping.TMDBID != "" && strings.EqualFold(mapping.Type, "movie"):
		tmdbID, err := strconv.Atoi(mapping.TMDBID)
		if err != nil || tmdbID <= 0 {
			return
		}
		details, err := rt.tmdbClient.GetMovieDetailsFull(tmdbID, profile.EffectiveLanguage())
		if err != nil {
			logger.Debug("Anime TMDB artwork fetch failed", "kitsu_id", kitsuID, "tmdb_id", mapping.TMDBID, "err", err)
			return
		}
		if details.BackdropPath != "" {
			meta.Background = tmdbBackdropURL + details.BackdropPath
		}
		if logo := details.Images.BestLogo(metaLogoLang(profile)); logo != "" {
			meta.Logo = tmdbLogoURL + logo
		}
		if meta.Poster == "" && details.PosterPath != "" {
			meta.Poster = tmdbPosterURL + details.PosterPath
		}
		// With a language set, TMDB's overview arrives translated (empty when
		// it has no translation, so this keeps Kitsu's text in that case).
		if profile.EffectiveLanguage() != "" && details.Overview != "" {
			meta.Description = details.Overview
		}
	}
}

func (s *Server) buildAnimeMeta(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	// Under a cap the page is decided as its filmography listing and its
	// playback are (animeCertEvidence), before any source builds it: a provider
	// failure or no serving source fails the page, a rating blocks it. The
	// sources' own gates below then only ever agree or block more.
	if cap, capped := capForProfile(profile); capped {
		evidence, err := s.animeCertEvidence(ctx, profile.EffectiveAnimeMetaSources(), rid.kitsuID)
		if err != nil {
			return nil, fmt.Errorf("anime certification could not be read: %w", err)
		}
		switch outcome := evidence.decide(cap); outcome {
		case certAllowed:
		case certUnavailable:
			return nil, fmt.Errorf("no configured anime source can serve kitsu:%s", rid.kitsuID)
		default:
			return nil, fmt.Errorf("%w: kitsu:%s is %s under cap %d", errCertificationBlocked, rid.kitsuID, outcome, cap.MaxAge)
		}
	}
	meta, err := buildMetaFromSources(profile.EffectiveAnimeMetaSources(), "anime",
		[]any{"kitsu_id", rid.kitsuID},
		func(source string) (*MetaObject, error) {
			switch source {
			case "tvdb":
				return s.buildAnimeMetaFromTVDB(ctx, profile, contentType, rid)
			default:
				return s.buildAnimeMetaFromKitsu(ctx, profile, contentType, rid)
			}
		})
	if err != nil {
		return nil, err
	}
	// Artwork is applied once, to whichever source ended up serving: the
	// anime-lists crosswalk upgrades the background and logo independently of
	// where the rest of the record came from.
	s.applyAnimeArtwork(meta, profile, rid.kitsuID)
	return meta, nil
}

// buildAnimeMetaFromTVDB uses the anime-lists crosswalk to fetch a complete
// TVDB record while retaining Kitsu as the public/playback identity. TVDB's
// season rows cannot safely replace entry-local Kitsu episode ids, so videos
// are rebuilt from Kitsu after the selected provider supplies show metadata.
func (s *Server) buildAnimeMetaFromTVDB(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	if s.animeLists == nil {
		return nil, fmt.Errorf("anime id mapping unavailable")
	}
	mapping, ok := s.animeLists.LookupKitsu(rid.kitsuID)
	if !ok || mapping.TVDBID == "" {
		return nil, fmt.Errorf("no TVDB id mapped for kitsu:%s", rid.kitsuID)
	}
	tvdbRID := *rid
	tvdbRID.tvdbID = mapping.TVDBID
	if tvdbRID.imdbID == "" {
		tvdbRID.imdbID = mapping.IMDbID
	}
	meta, err := s.buildSeriesMetaFromTVDBWithVideos(ctx, profile, contentType, &tvdbRID, false)
	if err != nil {
		return nil, err
	}
	meta.ID = rid.canonicalID
	meta.Type = seriesMetaType(contentType)
	// The request's own contentType can say "anime" for a mapped anime movie
	// (the mapping's Type is the authority on that, independent of TVDBID) —
	// appending an episode list would be wrong for a movie either way.
	if contentType != "movie" && !strings.EqualFold(mapping.Type, "movie") {
		s.appendKitsuAnimeVideos(ctx, meta, rid.kitsuID)
	}
	return meta, nil
}

func (s *Server) buildAnimeMetaFromKitsu(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, rid *resolvedMetaID) (*MetaObject, error) {
	animeMeta, err := s.kitsuClient.GetAnimeMeta(ctx, rid.kitsuID)
	if err != nil {
		return nil, err
	}
	certAge, certKnown := certification.NormalizeKitsu(animeMeta.AgeRating, animeMeta.Nsfw)
	if err := certGateMeta(profile, certAge, certKnown); err != nil {
		return nil, err
	}
	name := kitsu.DisplayTitle(profile.EffectiveLanguage(), animeMeta.EnglishTitle, animeMeta.CanonicalTitle)
	meta := &MetaObject{
		ID:          rid.canonicalID,
		Type:        seriesMetaType(contentType),
		Name:        name,
		Poster:      animeMeta.PosterImage,
		Background:  animeMeta.CoverImage,
		Description: animeMeta.Synopsis,
	}
	if len(animeMeta.StartDate) >= 4 {
		meta.ReleaseInfo = animeMeta.StartDate[:4]
	}
	// Kitsu rates on a 0-100 scale; Stremio expects 0-10.
	if rating, err := strconv.ParseFloat(animeMeta.AverageRating, 64); err == nil && rating > 0 {
		meta.IMDBRating = fmt.Sprintf("%.1f", rating/10)
	}
	// Movies get no episode list; everything else does. Kitsu numbering is
	// entry-relative, which is exactly what kitsu:<id>:<ep> stream ids carry.
	if contentType != "movie" && !strings.EqualFold(animeMeta.ShowType, "movie") {
		s.appendKitsuAnimeVideosWithTitles(ctx, meta, profile, rid.kitsuID)
	}
	return meta, nil
}

// appendKitsuAnimeVideosWithTitles is the Kitsu-sourced video builder: it
// prefers each episode's English title via kitsu.DisplayTitle, matching the
// series-name preference above.
func (s *Server) appendKitsuAnimeVideosWithTitles(ctx context.Context, meta *MetaObject, profile *config.MetadataProfileConfig, kitsuID string) {
	episodes, err := s.kitsuClient.GetAnimeEpisodes(ctx, kitsuID)
	if err != nil {
		logger.Debug("Kitsu episodes fetch failed; serving meta without videos",
			"kitsu_id", kitsuID, "err", err)
		return
	}
	for _, ep := range episodes {
		if ep.Number <= 0 {
			continue
		}
		title := kitsu.DisplayTitle(profile.EffectiveLanguage(), ep.EnglishTitle, ep.CanonicalTitle)
		if title == "" {
			title = fmt.Sprintf("Episode %d", ep.Number)
		}
		video := MetaVideo{
			ID:        fmt.Sprintf("kitsu:%s:%d", kitsuID, ep.Number),
			Title:     title,
			Season:    1,
			Episode:   ep.Number,
			Overview:  ep.Synopsis,
			Thumbnail: ep.Thumbnail,
		}
		if ep.Airdate != "" {
			video.Released = ep.Airdate + "T00:00:00.000Z"
		}
		meta.Videos = append(meta.Videos, video)
	}
}

// appendKitsuAnimeVideos is the TVDB-path video builder: it keeps Kitsu
// episode identities (kitsu:<id>:<ep>) but has no per-profile language
// preference to apply, since the show itself came from TVDB.
func (s *Server) appendKitsuAnimeVideos(ctx context.Context, meta *MetaObject, kitsuID string) {
	episodes, err := s.kitsuClient.GetAnimeEpisodes(ctx, kitsuID)
	if err != nil {
		logger.Debug("Kitsu episodes fetch failed; serving meta without videos", "kitsu_id", kitsuID, "err", err)
		return
	}
	for _, ep := range episodes {
		if ep.Number <= 0 {
			continue
		}
		title := ep.CanonicalTitle
		if title == "" {
			title = fmt.Sprintf("Episode %d", ep.Number)
		}
		video := MetaVideo{ID: fmt.Sprintf("kitsu:%s:%d", kitsuID, ep.Number), Title: title, Season: 1, Episode: ep.Number, Overview: ep.Synopsis, Thumbnail: ep.Thumbnail}
		if ep.Airdate != "" {
			video.Released = ep.Airdate + "T00:00:00.000Z"
		}
		meta.Videos = append(meta.Videos, video)
	}
}

// applyTVMazeOverlay makes TVMaze the air-date authority: its airstamp carries
// the actual air time and timezone and always wins over a source's date-only
// air date; thumbnail and summary only fill gaps the source left.
//
// Only an episode with a non-empty airtime has a real instant behind its
// airstamp. Where TVMaze holds no air time it stamps noon UTC, and passing
// that through as a released timestamp made clients render an air time nobody
// stated — and, east of UTC+12, the wrong day. Those episodes get the same
// midnight-UTC date form every other date-only source is expressed in.
func applyTVMazeOverlay(video *MetaVideo, overlay map[[2]int]tvmaze.Episode) {
	tvm, ok := overlay[[2]int{video.Season, video.Episode}]
	if !ok {
		return
	}
	switch {
	case tvm.Airtime != "" && tvm.Airstamp != "":
		video.Released = tvm.Airstamp
	case tvm.Airdate != "":
		video.Released = tvm.Airdate + "T00:00:00.000Z"
	}
	if video.Thumbnail == "" && tvm.Image.Medium != "" {
		video.Thumbnail = tvm.Image.Medium
	}
	if video.Overview == "" && tvm.Summary != "" {
		video.Overview = stripHTMLTags(tvm.Summary)
	}
}

// tvmazeEpisodeOverlay resolves a show on TVMaze and indexes its episodes by
// (season, episode). Best-effort: any failure returns nil and the source's
// air dates stand. Returns nil when the profile disables TVMaze air dates —
// a nil profile keeps the default-on behavior, which is what the search-path
// unaired gate wants for streams with no metadata profile bound.
// tvmazeEpisodeOverlay is the display-side overlay: it fills the air dates a
// meta response shows, so the profile's TVMaze toggle governs it.
func (s *Server) tvmazeEpisodeOverlay(ctx context.Context, profile *config.MetadataProfileConfig, imdbID, tvdbID string) map[[2]int]tvmaze.Episode {
	if !profile.EffectiveTVMazeAirDates() {
		return nil
	}
	return s.tvmazeEpisodes(ctx, imdbID, tvdbID)
}

// tvmazeEpisodes fetches a show's episodes with no profile in the way. The
// air-date gate uses this rather than the overlay above: the gate decides
// whether indexers are asked at all, which is not a metadata profile's call —
// a stream with no profile bound is gated the same as one with a profile that
// happens to display TVDB's air dates.
func (s *Server) tvmazeEpisodes(ctx context.Context, imdbID, tvdbID string) map[[2]int]tvmaze.Episode {
	if s.tvmazeClient == nil {
		return nil
	}
	var show *tvmaze.Show
	var err error
	if imdbID != "" {
		show, err = s.tvmazeClient.LookupByIMDB(ctx, imdbID)
	}
	if show == nil && tvdbID != "" {
		show, err = s.tvmazeClient.LookupByTVDB(ctx, tvdbID)
	}
	if show == nil || show.ID <= 0 {
		if err != nil {
			logger.Debug("TVMaze lookup failed; using TMDB air dates", "imdb_id", imdbID, "tvdb_id", tvdbID, "err", err)
		}
		return nil
	}
	full, err := s.tvmazeClient.GetShowWithEpisodes(ctx, show.ID)
	if err != nil {
		logger.Debug("TVMaze episodes fetch failed; using TMDB air dates", "tvmaze_id", show.ID, "err", err)
		return nil
	}
	overlay := make(map[[2]int]tvmaze.Episode, len(full.Embedded.Episodes))
	for _, ep := range full.Embedded.Episodes {
		if ep.Season > 0 && ep.Number > 0 {
			overlay[[2]int{ep.Season, ep.Number}] = ep
		}
	}
	return overlay
}

func genreNames(genres []tmdb.Genre) []string {
	var names []string
	for _, g := range genres {
		if g.Name != "" {
			names = append(names, g.Name)
		}
	}
	return names
}

func genreIDs(genres []tmdb.Genre) []int {
	var ids []int
	for _, g := range genres {
		ids = append(ids, g.ID)
	}
	return ids
}

var htmlTagPattern = regexp.MustCompile(`<[^>]*>`)

// stripHTMLTags flattens TVMaze's HTML summaries to plain text.
func stripHTMLTags(s string) string {
	return strings.TrimSpace(htmlTagPattern.ReplaceAllString(s, ""))
}
