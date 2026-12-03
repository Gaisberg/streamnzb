package stremio

import (
	"strconv"
	"strings"
	"time"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/services/metadata/tmdb"
)

// GenreOptions names the genres a catalog offers as its genre extra — the
// picker clients show on their discover page. An empty result declares no
// genre extra for that catalog.
type GenreOptions func(def CatalogDef) []string

// tmdbTopRatedMinVotes keeps a genre-filtered Top Rated row from being led by
// titles with a handful of perfect votes; TMDB's own top_rated listing applies
// a similar floor that discover does not.
const tmdbTopRatedMinVotes = 200

// kitsuGenres are the Kitsu categories offered on anime rows, by display name
// and category slug. Kitsu ignores an unknown slug rather than rejecting it, so
// every slug here has been checked to actually filter.
var kitsuGenres = []struct{ Name, Slug string }{
	{"Action", "action"},
	{"Adventure", "adventure"},
	{"Comedy", "comedy"},
	{"Drama", "drama"},
	{"Fantasy", "fantasy"},
	{"Historical", "historical"},
	{"Horror", "horror"},
	{"Isekai", "isekai"},
	{"Magic", "magic"},
	{"Martial Arts", "martial-arts"},
	{"Mecha", "mecha"},
	{"Military", "military"},
	{"Music", "music"},
	{"Mystery", "mystery"},
	{"Parody", "parody"},
	{"Psychological", "psychological"},
	{"Romance", "romance"},
	{"School Life", "school-life"},
	{"Science Fiction", "science-fiction"},
	{"Slice of Life", "slice-of-life"},
	{"Sports", "sports"},
	{"Supernatural", "supernatural"},
	{"Thriller", "thriller"},
}

func kitsuGenreSlug(name string) (string, bool) {
	for _, g := range kitsuGenres {
		if strings.EqualFold(g.Name, name) {
			return g.Slug, true
		}
	}
	return "", false
}

// manifestGenreBudget bounds how long a manifest render waits for TMDB's
// genre lists. The manifest is fetched on every client launch and otherwise
// needs no network at all, so a slow or unreachable TMDB must cost it at most
// this, not the client's full request timeout per list. A var so tests can
// shorten it.
var manifestGenreBudget = 2 * time.Second

// catalogGenreOptions resolves genre options for one manifest render. TMDB
// rows offer TMDB's genre list in the profile's display language, which is
// also the language a request's genre is matched back in; anime rows offer
// Kitsu's categories. A list that cannot be fetched in time leaves the rows
// without a genre picker rather than failing or stalling the manifest.
func (s *Server) catalogGenreOptions(profile *config.MetadataProfileConfig) GenreOptions {
	if profile == nil {
		return nil
	}
	lang := profile.EffectiveLanguage()
	var tmdbNames map[string][]string
	return func(def CatalogDef) []string {
		switch def.Provider {
		case "tmdb":
			if tmdbNames == nil {
				tmdbNames = s.tmdbGenreNames(lang, manifestGenreBudget)
			}
			return tmdbNames[tmdbMediaType(def.Type)]
		case "kitsu":
			if s.kitsuClient == nil {
				return nil
			}
			names := make([]string, len(kitsuGenres))
			for i, g := range kitsuGenres {
				names[i] = g.Name
			}
			return names
		}
		return nil
	}
}

// tmdbGenreNames fetches the movie and tv genre names in parallel and returns
// whatever arrived within budget. A fetch that outlives the budget is left to
// finish on its own — bounded by the TMDB client's timeout — and still fills
// the cache, so the next manifest render gets the list.
func (s *Server) tmdbGenreNames(lang string, budget time.Duration) map[string][]string {
	type result struct {
		mediaType string
		names     []string
	}
	mediaTypes := []string{"movie", "tv"}
	results := make(chan result, len(mediaTypes)) // buffered: a late sender never blocks
	for _, mediaType := range mediaTypes {
		go func() {
			genres, err := s.tmdbGenres(mediaType, lang)
			if err != nil {
				logger.Debug("TMDB genre list unavailable; catalogs offer no genre filter", "type", mediaType, "err", err)
			}
			var names []string
			for _, g := range genres {
				names = append(names, g.Name)
			}
			results <- result{mediaType, names}
		}()
	}
	out := make(map[string][]string, len(mediaTypes))
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for range mediaTypes {
		select {
		case r := <-results:
			out[r.mediaType] = r.names
		case <-timer.C:
			logger.Debug("TMDB genre lists slow; manifest served without them", "budget", budget)
			return out
		}
	}
	return out
}

// tmdbGenres is TMDB's named genre list for mediaType in lang. A server
// without TMDB has none.
func (s *Server) tmdbGenres(mediaType, lang string) ([]tmdb.Genre, error) {
	rt := s.runtime()
	if rt.tmdbClient == nil {
		return nil, nil
	}
	list, err := rt.tmdbClient.GenreList(mediaType, lang)
	if err != nil {
		return nil, err
	}
	out := make([]tmdb.Genre, 0, len(list))
	for _, g := range list {
		if g.Name != "" {
			out = append(out, g)
		}
	}
	return out, nil
}

// tmdbGenreID maps a genre extra back to its TMDB id, matching the names the
// manifest declared in the same language. 0 means no such genre.
func (s *Server) tmdbGenreID(mediaType, name, lang string) (int, error) {
	genres, err := s.tmdbGenres(mediaType, lang)
	if err != nil {
		return 0, err
	}
	for _, g := range genres {
		if strings.EqualFold(g.Name, name) {
			return g.ID, nil
		}
	}
	return 0, nil
}

// joinGenreIDs ANDs a requested genre onto a row's own discover genres, so a
// genre picked on Family Movies stays inside Family.
func joinGenreIDs(base string, id int) string {
	if base == "" {
		return strconv.Itoa(id)
	}
	return base + "," + strconv.Itoa(id)
}

func tmdbMediaType(contentType string) string {
	if contentType == "movie" {
		return "movie"
	}
	return "tv"
}
