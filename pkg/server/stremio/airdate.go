package stremio

import (
	"slices"
	"strconv"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/services/metadata/tmdb"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/session"
)

// confirmAbsoluteEpisode returns the request's absolute episode number once
// TVDB's record for the episode (found by tvdbEpisode) has had its say, or 0
// when TVDB contradicts it.
//
// A derived absolute number sums TMDB's season counts, but the season and
// episode it is added to come from TVDB's order — Cinemeta and the
// anime-lists mapping both number seasons as TVDB does — and the two split
// seasons differently (One Piece is S1 of 8 episodes on TVDB, 61 on TMDB).
// TVDB's own absolute number is no substitute: it can count specials filed
// under season 0 that releases do not (Mushoku Tensei's S01E17 is absolute 18
// there, "- 17" in release names). So TVDB only vetoes: when it numbers the
// same episode differently, which source is right is unknown, and an unknown
// number accepts no wrong episode. Season 1 maps to its own episode numbers
// whatever either source says, a number resolved up front (a Kitsu entry
// spanning the series) is not derived, and when TVDB has no number or no
// record the derived number stands as before.
//
// On a disagreement, the derived number also stands when it equals TVDB's
// with the season-0 specials TVDB counts before the episode taken out
// (Mushoku Tensei's S02E01: 26 less two counted specials is TMDB's 24); see
// specialsCountedBefore. Either reading is kept, never TVDB's in place of the
// derived one: One Piece's numbered special 590 is counted by TVDB, TMDB and
// release names alike, so the raw match is the right one there. This is a
// conservative reconciliation of two metadata sources, not a statement about
// how every anime's releases are numbered. episodes is TVDB's episode list,
// asked for only on a disagreement; nil, or an error, keeps the veto.
func confirmAbsoluteEpisode(ids *session.AvailReportMeta, ep tvdb.Episode, found bool, episodes func() ([]tvdb.Episode, error)) int {
	if ids == nil {
		return 0
	}
	if !found || ids.AbsoluteEpisode <= 0 || ids.Seasonless || ids.Season <= 1 ||
		ep.AbsoluteNumber <= 0 || ep.AbsoluteNumber == ids.AbsoluteEpisode {
		return ids.AbsoluteEpisode
	}
	if episodes != nil {
		all, err := episodes()
		if err != nil {
			logger.Debug("TVDB episode list failed; absolute episode unknown", "tvdb_id", ids.TvdbID, "err", err)
		} else if counted, ok := specialsCountedBefore(all, ep); ok && ep.AbsoluteNumber-counted == ids.AbsoluteEpisode {
			return ids.AbsoluteEpisode
		}
	}
	logger.Debug("TVDB numbers the episode differently; absolute episode unknown",
		"tvdb_id", ids.TvdbID, "season", ids.Season, "episode", ids.Episode,
		"derived_absolute", ids.AbsoluteEpisode, "tvdb_absolute", ep.AbsoluteNumber)
	return 0
}

// specialsCountedBefore counts the season-0 episodes TVDB places in its
// absolute order ahead of ep (an absolute number above 0 and below ep's);
// specials without one are not in the order and shift nothing. ok is false
// when the list cannot establish the count: it lacks ep itself with the same
// absolute number (a truncated or different list), or two entries up to ep
// share an absolute number, so which one comes first is unknown.
func specialsCountedBefore(episodes []tvdb.Episode, ep tvdb.Episode) (counted int, ok bool) {
	seen := make(map[int]bool)
	for _, e := range episodes {
		if e.AbsoluteNumber <= 0 || e.AbsoluteNumber > ep.AbsoluteNumber {
			continue
		}
		if seen[e.AbsoluteNumber] {
			return 0, false
		}
		seen[e.AbsoluteNumber] = true
		if e.SeasonNumber == ep.SeasonNumber && e.Number == ep.Number && e.AbsoluteNumber == ep.AbsoluteNumber {
			ok = true
		} else if e.SeasonNumber == 0 {
			counted++
		}
	}
	return counted, ok
}

// settleEpisodeNumbering resolves the air date and confirms the absolute
// number from one TVDB lookup, before the library and the search read them,
// so search and playback share one number. The id cannot say whose numbering
// the season and episode follow — this addon's own tmdb: episode ids carry
// TVDB's numbering when TVDB is the meta source — so TVDB is asked whatever
// the id, and a disagreement leaves the number unknown rather than wrong.
func (s *Server) settleEpisodeNumbering(contentType string, ids *session.AvailReportMeta) {
	if ids == nil {
		return
	}
	switch contentType {
	case "series", "anime", "tv":
	default:
		return
	}
	ep, found, tvdbErr := s.tvdbEpisode(ids)
	ids.AirDate = s.episodeAirDateFrom(ids, ep, found, tvdbErr)
	ids.AbsoluteEpisode = confirmAbsoluteEpisode(ids, ep, found, func() ([]tvdb.Episode, error) {
		return s.runtime().tvdbClient.GetSeriesEpisodes(ids.TvdbID)
	})
}

// tvdbEpisode is TVDB's record for the request's season and episode, looked
// up once per request for both the air date and the absolute number: TVDB
// errors are not cached, so a second lookup would wait out a second timeout
// while TVDB is down. found is false when there is nothing to look up, no
// client or no key, an error, or no such episode; err is set only for the
// error, which the air date has to tell apart from TVDB having nothing to say.
func (s *Server) tvdbEpisode(ids *session.AvailReportMeta) (ep tvdb.Episode, found bool, err error) {
	if s == nil || ids == nil || ids.TvdbID == "" || ids.Season <= 0 || ids.Episode <= 0 {
		return tvdb.Episode{}, false, nil
	}
	rt := s.runtime()
	if !rt.tvdbClient.Configured() {
		return tvdb.Episode{}, false, nil
	}
	ep, ok, err := rt.tvdbClient.GetSeriesEpisode(ids.TvdbID, ids.Season, ids.Episode)
	if err != nil {
		logger.Debug("TVDB episode lookup failed", "tvdb_id", ids.TvdbID, "season", ids.Season, "episode", ids.Episode, "err", err)
		return tvdb.Episode{}, false, err
	}
	return ep, ok, nil
}

// episodeAirDateFrom is the air date a daily show's date-named releases are
// matched against — and an air-date attempt asks indexers by — as YYYY-MM-DD,
// or "" when it is not known, given TVDB's record for the episode and the
// error its lookup failed with (see settleEpisodeNumbering).
//
// It is TMDB's date for the request's season and episode, with TVDB holding a
// veto. No single source can be trusted with the request's numbering: TVMaze
// numbers WWE Raw's seasons differently (its S33E43 aired a year after
// Stremio's), and Stremio's own numbering follows TVDB for some daily shows
// and TMDB for others (Gutfeld!'s S4E246 is a different night on each). A date
// from the wrong episode accepts another night's release, so when TVDB dates
// the same numbers another night there is no date. TVDB that has nothing to
// say — not configured, no TVDB id, holding no such episode or no date for it
// — vetoes nothing, and TMDB's date stands on its own. TVDB that failed might
// have vetoed: there is no date, as when it vetoes, and TMDB is not asked.
//
// When TMDB holds no episode under those numbers because it plainly numbers
// the season another way (Jimmy Kimmel Live's S24E2524 against TMDB's
// S24E1-157), TVDB's date stands instead. Anything else TMDB cannot settle — a
// failed request, an undated episode, an episode or season it does not list
// yet, a series it cannot be shown to be the requested one — leaves no date,
// and date-named releases are dropped as before. Unlike the unaired gate,
// which only decides whether to search, TVMaze never enters.
func (s *Server) episodeAirDateFrom(ids *session.AvailReportMeta, ep tvdb.Episode, found bool, tvdbErr error) string {
	if tvdbErr != nil {
		logger.Debug("No air date settled; TVDB could not be asked for its veto, so date-named releases will not match and air-date attempts will not run",
			"tvdb_id", ids.TvdbID, "tmdb_id", ids.TmdbID, "season", ids.Season, "episode", ids.Episode, "err", tvdbErr)
		return ""
	}
	tvdbDate := ""
	if found {
		if _, err := time.Parse(airDateLayout, ep.Aired); err == nil {
			tvdbDate = ep.Aired
		}
	}
	tmdbDate, verdict := s.tmdbEpisodeAirDate(ids, tvdbDate)
	switch {
	case verdict == tmdbDated && (tvdbDate == "" || tvdbDate == tmdbDate):
		return tmdbDate
	case verdict == tmdbNumbersOtherwise && tvdbDate != "":
		return tvdbDate
	case verdict == tmdbDated:
		verdict = tmdbDisagrees
	}
	logger.Debug("No air date settled; date-named releases will not match and air-date attempts will not run",
		"tvdb_id", ids.TvdbID, "tmdb_id", ids.TmdbID, "season", ids.Season, "episode", ids.Episode,
		"tvdb_air_date", tvdbDate, "tmdb_air_date", tmdbDate, "verdict", verdict)
	return ""
}

// TMDB's answer for one season and episode. tmdbDated carries TMDB's date;
// tmdbNumbersOtherwise lets TVDB's date stand; the rest are nothing TMDB could
// vouch for, which are logged apart but end the same way. tmdbDisagrees is
// not TMDB's own answer but episodeAirDateFrom's reading of a TVDB veto.
const (
	tmdbDated            = "dated"
	tmdbNumbersOtherwise = "numbers_otherwise"
	tmdbSeasonUnlisted   = "season_unlisted"
	tmdbEpisodeUnlisted  = "episode_unlisted"
	tmdbDisagrees        = "disagrees"
	tmdbEpisodeUndated   = "episode_undated"
	tmdbUnavailable      = "unavailable"
	tmdbSeriesUnknown    = "series_unknown"
	tmdbIdentityMismatch = "identity_unverified"
	tmdbRequestFailed    = "request_failed"
)

// nightlySeasonEpisodes is more episodes than a nightly show airs in a year.
// A request that far past TMDB's last episode of the season is not TMDB
// lagging behind but TMDB numbering the season another way.
const nightlySeasonEpisodes = 366

// tmdbRefreshWindow is how recently TVDB must date the episode for a season
// or episode TMDB does not list to be worth asking TMDB about again: TMDB's
// answers are cached for a day, so only a recent episode can be one the
// cache predates. Older episodes TMDB does not list are settled from the
// cache, so a show TMDB numbers differently pays the uncached request only
// in the week after each episode airs.
const tmdbRefreshWindow = 7 * 24 * time.Hour

// tmdbNewestSlack is how far past TMDB's newest episode an episode TMDB does
// not list may lie and still be one the cache predates, when TVDB has no date
// to tell how recent it is: a week of a nightly show. The first episodes of
// the season after TMDB's newest count the same way.
const tmdbNewestSlack = 7

// tmdbEpisodeAirDate asks TMDB for the date of the episode under the request's
// season and episode numbers. tvdbDate is TVDB's date for the same numbers, ""
// when TVDB had none; it only decides whether a missing episode is worth asking
// TMDB about again past its cache. Without it, a missing episode just past
// TMDB's newest is: an episode airing tonight, which a cache filled this
// morning cannot list. The caller compares the dates exactly:
// nightly episodes are a day apart, so a one-day allowance would wave through
// the neighbouring episode.
func (s *Server) tmdbEpisodeAirDate(ids *session.AvailReportMeta, tvdbDate string) (date, verdict string) {
	rt := s.runtime()
	if rt.tmdbClient == nil {
		return "", tmdbUnavailable
	}
	if ids.Season <= 0 || ids.Episode <= 0 {
		return "", tmdbEpisodeUnlisted
	}
	tmdbID, err := strconv.Atoi(ids.TmdbID)
	if err != nil || tmdbID <= 0 {
		return "", tmdbSeriesUnknown
	}
	ext, err := rt.tmdbClient.GetExternalIDs(tmdbID, "tv")
	if err != nil {
		return "", tmdbRequestFailed
	}
	if !tmdbNamesSameSeries(ext, ids) {
		return "", tmdbIdentityMismatch
	}
	date, verdict, newest := tmdbEpisodeVerdict(rt.tmdbClient.GetTVDetails, rt.tmdbClient.GetTVSeasonDetails, tmdbID, ids)
	if verdict != tmdbSeasonUnlisted && verdict != tmdbEpisodeUnlisted {
		return date, verdict
	}
	if tvdbDate != "" {
		if aired, _ := time.Parse(airDateLayout, tvdbDate); time.Since(aired) > tmdbRefreshWindow {
			return date, verdict
		}
	} else if !newest {
		return date, verdict
	}
	// The cached series or season may predate the episode: TVDB dates it this
	// week, or it lies just past TMDB's newest — the very night a stale cache
	// would hide. Only what lacked it is asked again.
	getDetails := rt.tmdbClient.GetTVDetails
	if verdict == tmdbSeasonUnlisted {
		getDetails = rt.tmdbClient.RefreshTVDetails
	}
	date, verdict, _ = tmdbEpisodeVerdict(getDetails, rt.tmdbClient.RefreshTVSeasonDetails, tmdbID, ids)
	return date, verdict
}

// tmdbEpisodeVerdict is tmdbEpisodeAirDate's reading of one series details
// and season answer, however they were fetched. newest reports, for an
// unlisted season or episode, whether it lies just past TMDB's newest (see
// tmdbNewestSlack).
func tmdbEpisodeVerdict(
	getDetails func(int) (*tmdb.TVDetails, error),
	getSeason func(int, int) (*tmdb.TVSeasonDetails, error),
	tmdbID int, ids *session.AvailReportMeta,
) (date, verdict string, newest bool) {
	// The season list tells a season TMDB does not have from a request that
	// failed, which the season request's own error cannot.
	details, err := getDetails(tmdbID)
	if err != nil {
		return "", tmdbRequestFailed, false
	}
	if !slices.ContainsFunc(details.Seasons, func(season tmdb.TVSeasonInfo) bool { return season.SeasonNumber == ids.Season }) {
		lastSeason := 0
		for _, season := range details.Seasons {
			lastSeason = max(lastSeason, season.SeasonNumber)
		}
		return "", tmdbSeasonUnlisted, ids.Season == lastSeason+1 && ids.Episode <= tmdbNewestSlack
	}
	season, err := getSeason(tmdbID, ids.Season)
	if err != nil {
		return "", tmdbRequestFailed, false
	}
	last := 0
	for _, ep := range season.Episodes {
		last = max(last, ep.EpisodeNumber)
		if ep.EpisodeNumber != ids.Episode {
			continue
		}
		if _, err := time.Parse(airDateLayout, ep.AirDate); err != nil {
			return "", tmdbEpisodeUndated, false
		}
		return ep.AirDate, tmdbDated, false
	}
	if ids.Episode > last+nightlySeasonEpisodes {
		return "", tmdbNumbersOtherwise, false
	}
	return "", tmdbEpisodeUnlisted, ids.Episode > last && ids.Episode <= last+tmdbNewestSlack
}

// tmdbNamesSameSeries reports whether TMDB's series is the requested one: TMDB
// maps it to the request's TVDB id, or — when either side has no TVDB id — to
// the same IMDb id the request carries.
func tmdbNamesSameSeries(ext *tmdb.ExternalIDsResponse, ids *session.AvailReportMeta) bool {
	if ext == nil {
		return false
	}
	if ext.TVDBID > 0 && ids.TvdbID != "" {
		return strconv.Itoa(ext.TVDBID) == ids.TvdbID
	}
	return ext.IMDbID != "" && ext.IMDbID == ids.ImdbID
}
