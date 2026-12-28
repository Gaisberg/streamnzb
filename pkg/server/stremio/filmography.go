package stremio

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/services/metadata/tmdb"
)

// filmographyCandidates bounds one filmography: at most this many credits are
// identified (one external-ids read each) and rated.
const filmographyCandidates = 60

// Filmography lists a TMDB person's movie and series credits as catalog rows,
// most popular first. Each row carries the id a catalog serves the title with,
// so it opens as the same item: the IMDb id, a Kitsu id for an anime series
// the anime lists place (as TVDB anime search does), or tmdb:N when TMDB knows
// no IMDb id. A credit whose ids cannot be read is left out rather than given
// a tmdb: id a catalog may serve under IMDb. Rows pass the profile's
// certification cap and catalog filters as catalog rows do.
//
// Only candidates [start, start+limit) are identified and filtered; total
// counts every candidate. A row keeps its candidate's position, so a lookup
// that fails shortens its own page instead of moving later rows onto earlier
// pages, as catalog buckets do. limit 0 reads the credits alone.
func (s *Server) Filmography(ctx context.Context, stream *auth.Stream, personID int, movies, series bool, start, limit int) (rows []MetaPreview, total int, err error) {
	profile := s.metadataProfileFor(stream)
	if profile == nil {
		return nil, 0, ErrMetadataDisabled
	}
	rt := s.runtime()
	if rt.tmdbClient == nil {
		return nil, 0, ErrPersonNotFound
	}
	if !movies && !series {
		return nil, 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, catalogRequestTimeout)
	defer cancel()
	credits, err := rt.tmdbClient.GetPersonCombinedCredits(personID, profile.EffectiveLanguage())
	if errors.Is(err, tmdb.ErrNotFound) {
		return nil, 0, ErrPersonNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	candidates := filmographyCandidatesOf(credits, movies, series)
	total = len(candidates)
	start = max(start, 0)
	if limit <= 0 || start >= total {
		return nil, total, nil
	}
	candidates = candidates[start:min(start+limit, total)]

	rows = make([]MetaPreview, len(candidates))
	ok := make([]bool, len(candidates))
	sem := make(chan struct{}, externalIDConcurrency)
	var wg sync.WaitGroup
launch:
	for i, credit := range candidates {
		// A lookup already sent cannot be cancelled (the TMDB client takes no
		// ctx), but none waits for a slot past the deadline. select picks at
		// random when a slot frees as the deadline passes, so the slot is
		// given back if the deadline won.
		select {
		case sem <- struct{}{}:
			if ctx.Err() != nil {
				<-sem
				break launch
			}
		case <-ctx.Done():
			break launch
		}
		wg.Add(1)
		go func(i int, credit tmdb.PersonCredit) {
			defer wg.Done()
			defer func() { <-sem }()
			rows[i], ok[i] = s.filmographyRow(rt.tmdbClient, credit)
		}(i, credit)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}

	// Within this page only: two credits naming one catalog item on
	// different pages both stay.
	seen := map[string]bool{}
	previews := make([]MetaPreview, 0, len(rows))
	for i, row := range rows {
		if key := row.Type + "/" + row.ID; ok[i] && !seen[key] {
			seen[key] = true
			previews = append(previews, row)
		}
	}
	if cap, capped := capForProfile(profile); capped {
		// Rated per content type, as each type's catalogs rate it; the TMDB
		// id is the credit's own, so no Find is needed.
		allowed := map[string]bool{}
		for _, contentType := range []string{"movie", "series"} {
			var group []MetaPreview
			for _, p := range previews {
				if (p.Type == "movie") == (contentType == "movie") {
					group = append(group, p)
				}
			}
			for _, p := range s.filterPreviewsByCertificationWith(ctx, cap, group, contentType, true) {
				allowed[p.Type+"/"+p.ID] = true
			}
		}
		previews = slices.DeleteFunc(previews, func(p MetaPreview) bool { return !allowed[p.Type+"/"+p.ID] })
	}
	if len(previews) > 0 {
		s.fillPreviewAirDates(ctx, profile, previews)
		previews = filterUnreleasedPreviews(previews, profile.EffectiveUnreleasedWindowDays(), time.Now())
	}
	if len(previews) > 0 && profile.EffectiveHideIncompleteMetadata() {
		previews = filterIncompletePreviews(previews)
	}
	// Last, as in serveCatalog: an item shows the same poster here as in the
	// catalogs, and the image registry keeps one poster per item.
	s.applyPosterOverlays(ctx, profile, previews)
	return previews, total, nil
}

// filmographyCandidatesOf merges cast and crew credits of the asked media
// types, once per title, most popular first, capped at filmographyCandidates.
func filmographyCandidatesOf(credits *tmdb.PersonCredits, movies, series bool) []tmdb.PersonCredit {
	seen := map[string]bool{}
	var out []tmdb.PersonCredit
	for _, list := range [][]tmdb.PersonCredit{credits.Cast, credits.Crew} {
		for _, c := range list {
			wanted := (c.MediaType == "movie" && movies) || (c.MediaType == "tv" && series)
			key := c.MediaType + "/" + strconv.Itoa(c.ID)
			if !wanted || c.Adult || c.ID <= 0 || (c.Title == "" && c.Name == "") || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Popularity > out[j].Popularity })
	if len(out) > filmographyCandidates {
		out = out[:filmographyCandidates]
	}
	return out
}

// filmographyRow identifies one credit. false is a credit whose external ids
// could not be read: its catalog identity is unknown.
func (s *Server) filmographyRow(client *tmdb.Client, credit tmdb.PersonCredit) (MetaPreview, bool) {
	ext, err := client.GetExternalIDs(credit.ID, credit.MediaType)
	if err != nil {
		return MetaPreview{}, false
	}
	if credit.MediaType == "tv" && ext.TVDBID > 0 && s.kitsuClient != nil {
		if mapping, ok := s.animeLists.LookupTVDB(strconv.Itoa(ext.TVDBID)); ok && mapping.KitsuID > 0 {
			return tmdbResultPreview(credit.SearchMultiResult, fmt.Sprintf("kitsu:%d", mapping.KitsuID), "anime")
		}
	}
	contentType := "series"
	if credit.MediaType == "movie" {
		contentType = "movie"
	}
	id := fmt.Sprintf("tmdb:%d", credit.ID)
	if strings.HasPrefix(ext.IMDbID, "tt") {
		id = ext.IMDbID
	}
	preview, ok := tmdbResultPreview(credit.SearchMultiResult, id, contentType)
	preview.tmdbID = credit.ID
	return preview, ok
}
