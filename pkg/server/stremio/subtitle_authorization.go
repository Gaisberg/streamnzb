package stremio

import (
	"context"
	"strconv"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/search/query"
	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/subtitles"
)

// subtitlesAllowed decides whether the stream may be given subtitles for the
// title the request names, which is a parental-control question and nothing more.
//
// It follows the profile's own source order and stops at the first source that
// positively identifies the title as the requested kind of title (Cinemeta, for a
// profile that does not allow unrated titles, settles the verdict without a
// lookup, as the meta resource does, and no later source is tried); that source's
// certification, or its absence, is then judged by the profile's cap exactly as
// the meta resource judges it. It reads only the small rating lookups: no
// episodes, seasons, translations or artwork. A title no source identifies is
// denied whatever the profile says about unrated content: "unrated" is a verdict
// on a title that was found, not a way past one that was not.
//
// The metadata clients take no context, so a started lookup runs to its own
// timeout; ctx is checked before every stage and after every such lookup, and
// nothing new starts once it is done. The caller holds an admission slot until
// this returns, so abandoned lookups stay counted against the bound.
func (s *Server) subtitlesAllowed(ctx context.Context, rt serverRuntime, stream *auth.Stream, req subtitles.Request) bool {
	// The stream's name and binding are read together under the stream manager's
	// lock (an admin may be renaming or rebinding it) and only that snapshot is
	// used from here on; no lock is held for the lookups below. A record the
	// manager no longer holds is denied, except the admin token's own stream,
	// which was never a record. The switch that turns metadata off does not lift
	// the cap: a capped binding stays capped, and one that cannot be resolved gets
	// nothing.
	bound := stream
	if rt.streamManager != nil {
		if username, profileName, stored := rt.streamManager.StreamBinding(stream); stored {
			bound = &auth.Stream{Username: username, MetadataProfileName: profileName}
		} else if stream.Token == "" || stream.Token != rt.config.AdminToken {
			logger.Debug("Subtitle request denied: the stream is no longer configured")
			return false
		}
	}
	profile, unresolved := boundProfileIn(rt.config, bound)
	if unresolved {
		logger.Debug("Subtitle request denied: the stream's metadata profile does not exist")
		return false
	}
	if _, capped := capForProfile(profile); !capped {
		return true
	}

	id := query.ParseContentID(req.ID)
	var sources []string
	var rate func(source string) (age int, known, found bool)
	switch {
	case id.KitsuID != "":
		sources = profile.EffectiveAnimeMetaSources()
		rate = func(source string) (int, bool, bool) { return s.animeRating(ctx, rt, source, id.KitsuID) }
	case req.Type == "movie":
		sources = profile.EffectiveMovieMetaSources()
		rate = func(source string) (int, bool, bool) { return s.movieRating(ctx, rt, profile, source, id) }
	default:
		sources = profile.EffectiveSeriesMetaSources()
		rate = func(source string) (int, bool, bool) { return s.seriesRating(ctx, rt, profile, source, id) }
	}
	for _, source := range sources {
		if ctx.Err() != nil {
			return false
		}
		age, known, found := rate(source)
		if ctx.Err() != nil {
			return false
		}
		if found {
			err := certGateMeta(profile, age, known)
			if err != nil {
				logger.Debug("Subtitle request denied", "type", req.Type, "reason", err)
			}
			return err == nil
		}
	}
	logger.Debug("Subtitle request denied: the title was not identified", "type", req.Type)
	return false
}

// movieRating is one movie source's rating for the title; found means the source
// positively identified it as a movie.
func (s *Server) movieRating(ctx context.Context, rt serverRuntime, profile *config.MetadataProfileConfig, source string, id query.ContentID) (age int, known, found bool) {
	if source == "cinemeta" {
		return s.cinemetaRating(ctx, rt, profile, "movie", id)
	}
	tmdbID := tmdbTitleID(ctx, rt, id, true)
	if tmdbID <= 0 || ctx.Err() != nil {
		return 0, false, false
	}
	rd, err := rt.tmdbClient.GetMovieReleaseDates(tmdbID)
	if err != nil || rd.ID != tmdbID {
		return 0, false, false
	}
	age, known = certification.Resolve(tmdbMovieCertEntries(rd))
	return age, known, true
}

func (s *Server) seriesRating(ctx context.Context, rt serverRuntime, profile *config.MetadataProfileConfig, source string, id query.ContentID) (age int, known, found bool) {
	switch source {
	case "cinemeta":
		return s.cinemetaRating(ctx, rt, profile, "tv", id)
	case "tmdb":
		tmdbID := tmdbTitleID(ctx, rt, id, false)
		if tmdbID <= 0 || ctx.Err() != nil {
			return 0, false, false
		}
		cr, err := rt.tmdbClient.GetTVContentRatings(tmdbID)
		if err != nil || cr.ID != tmdbID {
			return 0, false, false
		}
		age, known = certification.Resolve(tmdbTVCertEntries(cr))
		return age, known, true
	}
	// TVDB: its own id is enough, and an IMDb id is mapped by TVDB itself. Only
	// when that finds nothing does TMDB identify the TVDB series, by the typed
	// external ids the meta resource uses (resolveTVDBIDForMeta): the title's TMDB
	// id as a series, then its tvdb_id. A TVDB title is judged by TVDB's rating
	// either way, never by TMDB's.
	tvdbID := id.TVDBID
	if tvdbID == "" && id.IMDbID != "" && rt.tvdbClient != nil && ctx.Err() == nil {
		tvdbID, _ = rt.tvdbClient.ResolveTVDBID(id.IMDbID)
	}
	if tvdbID == "" && ctx.Err() == nil {
		if n := tmdbTitleID(ctx, rt, id, false); n > 0 && ctx.Err() == nil {
			if ext, err := rt.tmdbClient.GetExternalIDs(n, "tv"); err == nil && ext.ID == n && ext.TVDBID > 0 {
				tvdbID = strconv.Itoa(ext.TVDBID)
			}
		}
	}
	return tvdbRating(ctx, rt, tvdbID)
}

// animeRating follows the profile's anime sources for a Kitsu id: Kitsu's own
// rating, or the TVDB series the anime-lists mapping names.
func (s *Server) animeRating(ctx context.Context, rt serverRuntime, source, kitsuID string) (age int, known, found bool) {
	if source == "tvdb" {
		if mapping, ok := s.animeLists.LookupKitsu(kitsuID); ok {
			return tvdbRating(ctx, rt, mapping.TVDBID)
		}
		return 0, false, false
	}
	if s.kitsuClient == nil || ctx.Err() != nil {
		return 0, false, false
	}
	meta, err := s.kitsuClient.GetAnimeMeta(ctx, kitsuID)
	if err != nil || meta.ID != kitsuID {
		return 0, false, false
	}
	age, known = certification.NormalizeKitsu(meta.AgeRating, meta.Nsfw)
	return age, known, true
}

// cinemetaRating: Cinemeta carries no ratings, so for a capped profile only the
// unrated policy can admit a title it serves, as in the meta resource. The
// verdict never depends on its answer, so a profile that does not allow unrated
// is settled without a request; otherwise Cinemeta must return that very title:
// the IMDb id it names is the one asked for, and any media type it names is the
// one asked for. A named response is not identification by itself.
func (s *Server) cinemetaRating(ctx context.Context, rt serverRuntime, profile *config.MetadataProfileConfig, kind string, id query.ContentID) (age int, known, found bool) {
	if certGateMeta(profile, 0, false) != nil {
		return 0, false, true
	}
	imdbID := id.IMDbID
	n, _ := strconv.Atoi(id.TMDBID)
	if imdbID == "" && n == 0 && kind == "tv" && ctx.Err() == nil {
		n = tmdbTitleID(ctx, rt, id, false) // a TVDB id: TMDB's typed TV result for it
	}
	if imdbID == "" && n > 0 && rt.tmdbClient != nil && ctx.Err() == nil {
		if ext, err := rt.tmdbClient.GetExternalIDs(n, kind); err == nil && ext.ID == n {
			imdbID = ext.IMDbID
		}
	}
	if imdbID == "" || s.cinemetaClient == nil || ctx.Err() != nil {
		return 0, false, false
	}
	cinemetaType := "series"
	if kind == "movie" {
		cinemetaType = "movie"
	}
	meta, err := s.cinemetaClient.GetMeta(ctx, cinemetaType, imdbID)
	return 0, false, err == nil && meta.IMDbID == imdbID && (meta.Type == "" || meta.Type == cinemetaType)
}

// tvdbRating reads one TVDB series' rating from its cached extended record.
func tvdbRating(ctx context.Context, rt serverRuntime, tvdbID string) (age int, known, found bool) {
	if tvdbID == "" || rt.tvdbClient == nil || ctx.Err() != nil {
		return 0, false, false
	}
	ext, err := rt.tvdbClient.GetSeriesExtended(tvdbID)
	if err != nil || strconv.Itoa(ext.ID) != tvdbID {
		return 0, false, false
	}
	age, known = certification.Resolve(tvdbCertEntries(ext.ContentRatings))
	return age, known, true
}

// tmdbTitleID is the TMDB id of the title as the requested kind of title: the id
// itself for tmdb:N, else what TMDB's find lists under that kind only. A title
// TMDB knows only as the other kind has no id here, so it is never authorized
// as the wrong one. 0 when there is none.
func tmdbTitleID(ctx context.Context, rt serverRuntime, id query.ContentID, movie bool) int {
	if rt.tmdbClient == nil {
		return 0
	}
	if n, err := strconv.Atoi(id.TMDBID); err == nil {
		return n
	}
	externalID, source := id.IMDbID, "imdb_id"
	if movie && externalID == "" || ctx.Err() != nil {
		return 0
	}
	if externalID == "" {
		externalID, source = id.TVDBID, "tvdb_id"
	}
	if externalID == "" {
		return 0
	}
	find, err := rt.tmdbClient.Find(externalID, source)
	if err != nil {
		return 0
	}
	results := find.TVResults
	if movie {
		results = find.MovieResults
	}
	if len(results) == 0 {
		return 0
	}
	return results[0].ID
}
