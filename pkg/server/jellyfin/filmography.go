package jellyfin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"streamnzb/pkg/server/stremio"
)

// filmographyTimeout is the one deadline of a filmography request: the
// credits and identity reads, and the provider-backed genre names of the rows.
const filmographyTimeout = 20 * time.Second

// filmographyParams are the only listing parameters, lower-cased, a person's
// filmography answers; any other with a non-blank value, in any occurrence,
// makes the request unsupported and it is answered empty, as an unknown genre
// is. The list is closed on purpose: the Jellyfin API has dozens of selectors
// (IsMovie, MinWidth, AudioLanguages, ...) and a client that sends one means
// the answer to be narrowed by it, which a filmography cannot do. A parameter
// is here when the filmography implements it, or when it cannot change which
// titles are listed:
//
//   - implemented: PersonIds, IncludeItemTypes, StartIndex, Limit;
//   - sign-in and shaping only: api_key, apikey, UserId, Fields,
//     EnableUserData, EnableImages, EnableImageTypes, ImageTypeLimit,
//     EnableTotalRecordCount, Recursive (a person's credits are always
//     listed across libraries);
//   - ordering: SortBy and SortOrder, which the whole bounded set does not
//     depend on. Swiftfin's library view sends SortBy=Name, and its "random
//     item" probe SortBy=Random with Limit=1.
//
// The request shape is Swiftfin's (ItemLibrary.makeBaseItemParameters); no
// other client's traffic has been captured.
var filmographyParams = map[string]bool{
	"personids": true, "includeitemtypes": true, "startindex": true, "limit": true,
	"api_key": true, "apikey": true, "userid": true, "fields": true, "enableuserdata": true,
	"enableimages": true, "enableimagetypes": true, "imagetypelimit": true,
	"enabletotalrecordcount": true, "recursive": true, "sortby": true, "sortorder": true,
}

// filmographyOnlyValue are parameters that are harmless with one value, which
// the credits already satisfy (they hold no virtual or missing item and are
// not collapsed into collections), and select something with any other.
var filmographyOnlyValue = map[string]string{
	"ismissing": "false", "excludelocationtypes": "virtual", "collapseboxsetitems": "false",
}

// handleFilmography answers a listing that names a person or a studio. One
// TMDB person id alone is that person's filmography, the movies and series
// credited to them that the stream may see, each under the id the catalogs
// serve the title with, so a title opened from here is the item opened from a
// library. Everything else matches nothing, as an unknown genre does: a
// studio, a name, a legacy name-hashed or malformed id, several people (whether
// they are meant as any or all of them is not something to guess at), a person
// together with a parameter outside filmographyParams,
// or a raw query that did not parse, since a dropped pair may have been a
// selector. Every occurrence of a parameter counts, not the first. The answer
// is the person's whole bounded set, paged here.
//
// The whole request runs under one deadline, rows' genre names included: it
// ending, or a provider failure, is an error, never a partial list a client
// would keep as the person's filmography.
func (s *Server) handleFilmography(w http.ResponseWriter, rq *request) {
	result := emptyResult()
	start, limit, agreed := rq.filmographyPaging()
	result.StartIndex = start
	if !agreed || rq.malformed || rq.namesOtherIdentity || rq.hasUnsupportedParam() {
		writeJSON(w, http.StatusOK, result)
		return
	}
	include := rq.listAll("includeItemTypes")
	movies, series := wantsType(include, "movie"), wantsType(include, "series")
	personID, ok := rq.onePerson()
	if !ok || (!movies && !series) {
		writeJSON(w, http.StatusOK, result)
		return
	}

	ctx, cancel := context.WithTimeout(rq.Context(), filmographyTimeout)
	defer cancel()
	rq.Request = rq.Request.WithContext(ctx)
	callCtx, handoff := stremio.WithFilmographyHandoff(ctx)
	rows, err := s.opts.Catalog.Filmography(callCtx, rq.stream, personID, movies, series)
	switch {
	case errors.Is(err, stremio.ErrPersonNotFound), errors.Is(err, stremio.ErrMetadataDisabled):
		// An empty page: an answer, like a list, so it is committed only
		// through the same last look below.
		rows, err = nil, nil
	case err != nil:
		// Not an empty page: a client would keep that as the person's filmography.
		s.writeItemError(w, rq, "filmography", err)
		return
	}
	rq.verifiedGenres = true // the rows are named from verified lists
	items := make([]*baseItem, 0, len(rows))
	for _, row := range rows {
		if item, ok := s.previewItem(rq, row, ""); ok {
			items = append(items, item)
		}
		if rq.genreErr != nil {
			break // the rest would be asked the same, and the answer is an error
		}
	}
	// Rendering reads the genre names from the provider. A genre list that
	// failed, or a deadline that passed meanwhile, left rows without names,
	// which is not the answer: an error, as for the credits themselves.
	if err := errors.Join(rq.genreErr, ctx.Err()); err != nil {
		s.writeItemError(w, rq, "filmography", err)
		return
	}
	// The one last look before any answer that the provider had a say in is
	// committed, a list or an empty page alike (an unknown person, a stream
	// without metadata): an answer judged under a TMDB source that has since
	// been retired is not sent. A response already being written cannot be
	// taken back, so this is the whole guarantee: the source was current when
	// this ran. An unsupported request, answered above before any backend was
	// asked, has nothing to check.
	if err := handoff.Check(); err != nil {
		s.writeItemError(w, rq, "filmography", err)
		return
	}
	writeJSON(w, http.StatusOK, page(items, start, limit, false))
}

// filmographyPaging reads StartIndex and Limit for a filmography. Every
// non-blank occurrence, in any casing, must say the same number (1, 01 and
// " 1 " do), because the parser keeps one value per name and which of two
// differing ones it kept would depend on map order; otherwise agreed is false
// and the request is answered empty, from the start of the list. A value that
// is not a number is the default, as it is for any listing, and two different
// ones disagree. The page itself is bounded as any listing's is.
func (rq *request) filmographyPaging() (start, limit int, agreed bool) {
	start, limit = 0, defaultLimit
	startRaw, startOK := rq.pagingValue("startindex")
	limitRaw, limitOK := rq.pagingValue("limit")
	if !startOK || !limitOK {
		return 0, defaultLimit, false
	}
	if n, err := strconv.Atoi(startRaw); err == nil {
		start = max(n, 0)
	}
	if n, err := strconv.Atoi(limitRaw); err == nil {
		limit = n
	}
	return start, clampLimit(limit), true
}

// pagingValue is the value every non-blank occurrence of the parameter name
// (lower-case) agrees on, numbers compared as numbers, or agreed=false when two
// differ. No occurrence is "" with agreed.
func (rq *request) pagingValue(name string) (value string, agreed bool) {
	for key, values := range rq.values {
		if asciiLower(strings.TrimSpace(key)) != name {
			continue
		}
		for _, v := range values {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if n, err := strconv.Atoi(v); err == nil {
				v = strconv.Itoa(n)
			}
			if value != "" && v != value {
				return "", false
			}
			value = v
		}
	}
	return value, true
}

// onePerson is the TMDB person the request's PersonIds name: one id, however
// often or in whichever spelling it is repeated, and nothing else. One pass
// over the values, each entry decoded once, stopping at the first that is not
// that person, so the work is linear in the query and a hostile one costs
// no more than reading it.
func (rq *request) onePerson() (int, bool) {
	return personFrom(rq.values, decodeItemID)
}

// personFrom is onePerson over values, with the decoder a test may count.
func personFrom(all url.Values, decode func(string) (itemID, error)) (int, bool) {
	var found uint64
	for key, values := range all {
		if classifyIdentityKey(key) != personIDsKey {
			continue
		}
		for _, value := range values {
			for value != "" {
				var entry string
				entry, value, _ = strings.Cut(value, ",")
				if entry = strings.TrimSpace(entry); entry == "" {
					continue
				}
				if len(entry) > 36 { // longer than any spelling of a GUID
					return 0, false
				}
				id, err := decode(entry)
				if err != nil || id.Kind != kindPerson || (found != 0 && found != id.Number) {
					return 0, false
				}
				found = id.Number
			}
		}
	}
	return int(found), found != 0
}

// hasUnsupportedParam reports whether any occurrence, in any casing, of a
// parameter outside filmographyParams holds more than whitespace (or, for a
// filmographyOnlyValue one, anything but its harmless value). One pass over
// the keys, stopping at the first.
func (rq *request) hasUnsupportedParam() bool {
	for key, values := range rq.values {
		key = asciiLower(strings.TrimSpace(key))
		if filmographyParams[key] {
			continue
		}
		harmless, restricted := filmographyOnlyValue[key]
		for _, value := range values {
			if value = strings.TrimSpace(value); value != "" && !(restricted && strings.EqualFold(value, harmless)) {
				return true
			}
		}
	}
	return false
}

// listAll is listParam over every occurrence and casing of the parameter, so
// a blank first value cannot hide a later one.
func (rq *request) listAll(name string) []string {
	var out []string
	for key, values := range rq.values {
		if asciiLower(strings.TrimSpace(key)) != asciiLower(name) {
			continue
		}
		for _, value := range values {
			for _, item := range strings.Split(value, ",") {
				if item = strings.ToLower(strings.TrimSpace(item)); item != "" {
					out = append(out, item)
				}
			}
		}
	}
	return out
}
