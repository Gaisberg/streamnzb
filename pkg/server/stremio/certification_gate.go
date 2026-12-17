package stremio

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/search/query"
	"streamnzb/pkg/services/metadata/animelists"
	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/tmdb"
	"streamnzb/pkg/services/metadata/tvdb"
)

// errCertificationBlocked marks content a profile's certification cap turned
// away; handleMeta 404s on it like any other build failure — the resource
// does not exist for that stream.
var errCertificationBlocked = errors.New("blocked by certification cap")

// capForProfile resolves the profile's parental cap. ok is false when the
// profile is nil or uncapped — the common case, which must cost nothing.
// Unknown certifications fail closed unless the profile allows unrated: the
// deliberate opposite of the fail-open doctrine release limits follow,
// because this is a parental control.
func capForProfile(p *config.MetadataProfileConfig) (certification.Cap, bool) {
	if p == nil || strings.TrimSpace(p.MaxCertification) == "" {
		return certification.Cap{}, false
	}
	return certification.CapForID(p.MaxCertification, p.EffectiveAllowUnrated())
}

// tmdbMovieCertEntries flattens an appended/standalone release-dates payload.
func tmdbMovieCertEntries(rd *tmdb.ReleaseDatesResponse) []certification.Entry {
	var entries []certification.Entry
	for _, pair := range rd.Certifications() {
		entries = append(entries, certification.Entry{Country: pair[0], Label: pair[1]})
	}
	return entries
}

// tmdbTVCertEntries flattens an appended/standalone content-ratings payload.
func tmdbTVCertEntries(cr *tmdb.ContentRatingsResponse) []certification.Entry {
	var entries []certification.Entry
	for _, pair := range cr.Certifications() {
		entries = append(entries, certification.Entry{Country: pair[0], Label: pair[1]})
	}
	return entries
}

// tvdbCertEntries converts TVDB contentRatings (3-letter country names).
func tvdbCertEntries(ratings []tvdb.ContentRating) []certification.Entry {
	var entries []certification.Entry
	for _, r := range ratings {
		entries = append(entries, certification.Entry{Country: r.Country, Label: r.Name})
	}
	return entries
}

// tmdbCertAge resolves one TMDB title's certification through the small
// cached lookup endpoints. mediaType is "movie" or "tv".
func (s *Server) tmdbCertAge(mediaType string, tmdbID int) (age int, known bool) {
	rt := s.runtime()
	if rt.tmdbClient == nil || tmdbID <= 0 {
		return 0, false
	}
	if mediaType == "movie" {
		rd, err := rt.tmdbClient.GetMovieReleaseDates(tmdbID)
		if err != nil {
			return 0, false
		}
		return certification.Resolve(tmdbMovieCertEntries(rd))
	}
	cr, err := rt.tmdbClient.GetTVContentRatings(tmdbID)
	if err != nil {
		return 0, false
	}
	return certification.Resolve(tmdbTVCertEntries(cr))
}

// previewCertAge resolves a catalog preview's certification from its id, via
// whichever cached client the id scheme addresses. Used only by the local
// catalogs — the provider catalogs filter from data they already fetched.
func (s *Server) previewCertAge(ctx context.Context, preview MetaPreview, contentType string, trustTMDBID bool) (age int, known bool) {
	rt := s.runtime()
	if kitsuID, ok := strings.CutPrefix(preview.ID, "kitsu:"); ok {
		if s.kitsuClient == nil {
			return 0, false
		}
		animeMeta, err := s.kitsuClient.GetAnimeMeta(ctx, kitsuID)
		if err != nil {
			return 0, false
		}
		return certification.NormalizeKitsu(animeMeta.AgeRating, animeMeta.Nsfw)
	}
	if tvdbID, ok := strings.CutPrefix(preview.ID, "tvdb:"); ok {
		if rt.tvdbClient == nil {
			return 0, false
		}
		ext, err := rt.tvdbClient.GetSeriesExtended(tvdbID)
		if err != nil {
			return 0, false
		}
		return certification.Resolve(tvdbCertEntries(ext.ContentRatings))
	}
	mediaType := "tv"
	if contentType == "movie" {
		mediaType = "movie"
	}
	tmdbID := 0
	if trustTMDBID {
		tmdbID = preview.tmdbID // MDBList read it off the same card as the IMDb id: no Find needed
	}
	if raw, ok := strings.CutPrefix(preview.ID, "tmdb:"); ok {
		tmdbID, _ = strconv.Atoi(raw)
	} else if strings.HasPrefix(preview.ID, "tt") && tmdbID <= 0 && rt.tmdbClient != nil {
		if find, err := rt.tmdbClient.Find(preview.ID, "imdb_id"); err == nil {
			if res, ok := pickFindResult(find, contentType); ok {
				tmdbID = res.ID
			}
		}
	}
	return s.tmdbCertAge(mediaType, tmdbID)
}

// filterPreviewsByCertification drops previews the cap disallows, resolving
// each row's certification concurrently (bounded like the external-id
// fan-out; every lookup lands in the response cache). Used by the local
// catalogs, whose rows carry mixed id schemes.
func (s *Server) filterPreviewsByCertification(ctx context.Context, cap certification.Cap, previews []MetaPreview, contentType string) []MetaPreview {
	return s.filterPreviewsByCertificationWith(ctx, cap, previews, contentType, false)
}

// filterPreviewsByCertificationWith is filterPreviewsByCertification, optionally
// trusting the TMDB id a row already carries (MDBList). Other sources that set
// it, such as TVDB search, keep resolving through their own ids.
func (s *Server) filterPreviewsByCertificationWith(ctx context.Context, cap certification.Cap, previews []MetaPreview, contentType string, trustTMDBID bool) []MetaPreview {
	if len(previews) == 0 {
		return previews
	}
	allowed := make([]bool, len(previews))
	sem := make(chan struct{}, externalIDConcurrency)
	var wg sync.WaitGroup
	for i := range previews {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			allowed[i] = cap.Allows(s.previewCertAge(ctx, previews[i], contentType, trustTMDBID))
		}(i)
	}
	wg.Wait()
	filtered := previews[:0]
	for i, preview := range previews {
		if allowed[i] {
			filtered = append(filtered, preview)
		}
	}
	return filtered
}

// catalogCertCeilingAge resolves the effective certification ceiling for one
// catalog under one profile: the tighter of the catalog's built-in ceiling
// (what keeps "Family Movies" family-safe on an uncapped profile) and the
// profile's cap. -1 means no ceiling.
func catalogCertCeilingAge(def CatalogDef, profile *config.MetadataProfileConfig) int {
	ceiling := -1
	if def.CertCeiling != "" {
		if c, ok := certification.CapForID(def.CertCeiling, false); ok {
			ceiling = c.MaxAge
		}
	}
	if cap, capped := capForProfile(profile); capped && (ceiling < 0 || cap.MaxAge < ceiling) {
		ceiling = cap.MaxAge
	}
	return ceiling
}

// filterTMDBResults drops listing rows the cap disallows, resolving each
// row's certification through the small cached lookups (bounded fan-out).
// Runs before the external-id resolution so blocked rows never pay for it.
func (s *Server) filterTMDBResults(mediaType string, results []tmdb.SearchMultiResult, cap certification.Cap) []tmdb.SearchMultiResult {
	if len(results) == 0 {
		return results
	}
	allowed := make([]bool, len(results))
	sem := make(chan struct{}, externalIDConcurrency)
	var wg sync.WaitGroup
	for i, res := range results {
		wg.Add(1)
		sem <- struct{}{}
		go func(i, tmdbID int) {
			defer wg.Done()
			defer func() { <-sem }()
			allowed[i] = cap.Allows(s.tmdbCertAge(mediaType, tmdbID))
		}(i, res.ID)
	}
	wg.Wait()
	filtered := results[:0]
	for i, res := range results {
		if allowed[i] {
			filtered = append(filtered, res)
		}
	}
	return filtered
}

// certStampFor names everything a capped stream's certification decision
// depends on: the source epoch (the TMDB and TVDB accounts and endpoints, see
// certAuthority), the cap, whether it allows unrated titles, and the anime
// sources in their order. Two decisions with the same stamp are the same
// decision; any change to one of these, a stricter cap with the same
// providers included, is another stamp. "" for an uncapped stream.
func certStampFor(epoch uint64, profile *config.MetadataProfileConfig) string {
	cap, capped := capForProfile(profile)
	if !capped {
		return ""
	}
	return fmt.Sprintf("%d/%d/%t/%s", epoch, cap.MaxAge, cap.AllowUnrated, strings.Join(profile.EffectiveAnimeMetaSources(), ","))
}

// certGateMeta applies the cap to a built meta page: blocked content errors
// out of buildMeta and 404s, matching a catalog that never listed it.
func certGateMeta(profile *config.MetadataProfileConfig, age int, known bool) error {
	cap, capped := capForProfile(profile)
	if !capped || cap.Allows(age, known) {
		return nil
	}
	return fmt.Errorf("%w: age %d (known=%v) over cap %d", errCertificationBlocked, age, known, cap.MaxAge)
}

// resolveSearchCertification is the evidence the playback gate (/stream, and
// /play, which builds through the same search) decides on. An anime has the
// same verified evidence as its page and its filmography listing
// (animeEvidence); err is a source that could not be read, which blocks.
// Other content keeps the cached TMDB/TVDB lookups it has always used, as one
// served rating (unknown when there is none).
func (s *Server) resolveSearchCertification(ctx context.Context, profile *config.MetadataProfileConfig, contentType string, params *query.SearchParams) (certEvidence, error) {
	rt := s.runtime()
	if params == nil {
		return certEvidence{served: true, ratings: []certRating{{}}}, nil
	}
	md := params.Metadata
	kitsuID := strings.TrimSpace(params.Req.KitsuID)
	if kitsuID == "" && md != nil && md.KitsuDetails != nil {
		kitsuID = strings.TrimSpace(md.KitsuDetails.ID)
	}
	if kitsuID != "" || md != nil && md.KitsuDetails != nil { // an anime without its id serves from no source
		return s.animeCertEvidence(ctx, profile.EffectiveAnimeMetaSources(), kitsuID)
	}
	one := func(age int, known bool) (certEvidence, error) {
		return certEvidence{served: true, ratings: []certRating{{age, known}}}, nil
	}
	mediaType := "tv"
	if query.MovieLike(params.Metadata, contentType) {
		mediaType = "movie"
	}
	if tmdbID, err := strconv.Atoi(strings.TrimSpace(params.Req.TMDBID)); err == nil && tmdbID > 0 {
		return one(s.tmdbCertAge(mediaType, tmdbID))
	}
	if mediaType == "tv" && strings.TrimSpace(params.Req.TVDBID) != "" && rt.tvdbClient != nil {
		if ext, err := rt.tvdbClient.GetSeriesExtended(strings.TrimSpace(params.Req.TVDBID)); err == nil {
			return one(certification.Resolve(tvdbCertEntries(ext.ContentRatings)))
		}
	}
	return one(0, false)
}

// certOutcome is what a title's ratings mean for one cap.
type certOutcome int

const (
	certAllowed     certOutcome = iota
	certRestricted              // a rating is over the cap
	certUnrated                 // no rating, and the cap does not allow unrated
	certUnavailable             // no source the profile names can serve the title
)

func (o certOutcome) String() string {
	return [...]string{"allowed", "restricted", "unrated", "unavailable"}[o]
}

// certRating is one rating a decision rests on: an age, or none (known false).
type certRating struct {
	age   int
	known bool
}

// certEvidence is what a title's sources say about its audience, read for a
// decision; a provider failure is the error beside it, never evidence.
// served is false when no source the profile names can serve the title.
type certEvidence struct {
	served  bool
	ratings []certRating
	// unresolved is TMDB evidence that could not be resolved to the
	// title (animeMappedEvidence): it restricts, as an unknown rating would.
	unresolved bool
}

// decide is the one rule every path applies to the evidence: unavailable
// without a serving source, restricted when any rating is over the cap,
// unrated when one has no rating and the cap does not allow that, allowed
// otherwise.
func (e certEvidence) decide(cap certification.Cap) certOutcome {
	if !e.served {
		return certUnavailable
	}
	if e.unresolved {
		return certRestricted
	}
	unrated := false
	for _, r := range e.ratings {
		if r.known && !cap.Allows(r.age, true) {
			return certRestricted
		}
		unrated = unrated || !r.known && !cap.Allows(0, false)
	}
	if unrated {
		return certUnrated
	}
	return certAllowed
}

// summary is the rating a decision reports (playback records it): the
// strictest known one, or none.
func (e certEvidence) summary() (age int, known bool) {
	for _, r := range e.ratings {
		if r.known && (!known || r.age > age) {
			age, known = r.age, true
		}
	}
	return age, known
}

// animeEvidence is the verified evidence for an anime (Kitsu entry kitsuID,
// TVDB series tvdbID when the anime lists map one), the same for its listing
// in a filmography, its title page, /stream and /play. The profile's anime
// sources are tried in their order, as the page tries them, and the first
// that can serve the title supplies it; a source that definitively cannot
// (Kitsu or TVDB answering 404, TVDB without a key or a mapped series) passes
// to the next, and none left is unavailable. Kitsu's rating is read strictly
// (GetAnimeRating): null is unrated, and a label outside its enum is an
// answer no cap allows. TVDB's is read strictly too (GetSeriesRating), no
// ratings being unrated. When TVDB supplies the title and the profile also names Kitsu,
// Kitsu's restriction still holds: a Kitsu rating that is known is evidence
// too (Kitsu's null restricts nothing; a Kitsu 404 leaves TVDB alone). A
// profile that names TVDB alone is not made to depend on Kitsu. A failed or damaged read
// is an error: it is not "unrated", and it is not passed to the next source.
// At most one Kitsu and one TVDB read.
func (s *Server) animeEvidence(ctx context.Context, sources []string, tv *tvdb.Client, kitsuID, tvdbID string) (certEvidence, error) {
	var kitsuRead, kitsuFound bool
	var kitsuRating certRating
	readKitsu := func() (bool, error) {
		if kitsuRead || s.kitsuClient == nil || kitsuID == "" {
			return kitsuFound, nil
		}
		kitsuRead = true
		s.stage("rating")
		r, err := s.kitsuClient.GetAnimeRating(ctx, kitsuID)
		if errors.Is(err, kitsu.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		age, known := certification.NormalizeKitsu(r.AgeRating, r.Nsfw)
		if !known && !r.Unrated {
			age, known = math.MaxInt32, true // a label that cannot be placed is over every cap
		}
		kitsuFound, kitsuRating = true, certRating{age, known}
		return true, nil
	}
	for _, source := range sources {
		switch source {
		case "kitsu":
			found, err := readKitsu()
			if err != nil {
				return certEvidence{}, err
			}
			if found {
				return certEvidence{served: true, ratings: []certRating{kitsuRating}}, nil
			}
		case "tvdb":
			if !tv.Configured() || tvdbID == "" {
				continue
			}
			ratings, found, err := tv.GetSeriesRating(ctx, tvdbID)
			if err != nil {
				return certEvidence{}, err
			}
			if !found {
				continue
			}
			age, known := certification.Resolve(tvdbCertEntries(ratings))
			out := certEvidence{served: true, ratings: []certRating{{age, known}}}
			if !slices.Contains(sources, "kitsu") {
				return out, nil
			}
			kitsuHas, err := readKitsu()
			if err != nil {
				return certEvidence{}, err
			}
			if kitsuHas && kitsuRating.known {
				out.ratings = append(out.ratings, kitsuRating)
			}
			return out, nil
		}
	}
	return certEvidence{}, nil
}

// animeCertEvidence is the evidence an anime addressed by its Kitsu id is
// decided on by its page, /stream and /play: animeMappedEvidence for its
// entry in the anime lists, every read of the source epoch of one runtime
// snapshot, the cached ones kept under that epoch's scope.
func (s *Server) animeCertEvidence(ctx context.Context, sources []string, kitsuID string) (certEvidence, error) {
	rt, epoch := s.runtimeEpoch()
	ctx = metacache.WithScope(ctx, s.certs.scope(epoch))
	mapping, _ := s.animeLists.LookupKitsu(kitsuID)
	return s.animeMappedEvidence(ctx, epoch, rt, sources, kitsuID, mapping, nil)
}

// tmdbRecord is one TMDB title: its kind ("movie" or "tv") and id.
type tmdbRecord struct {
	media string
	id    int
}

// animeTMDBRecordLimit is the most TMDB records one IMDb id may stand for and
// still be told apart: a film and a series. More cannot be resolved, and fail
// closed.
const animeTMDBRecordLimit = 2

// animeMappedEvidence is the one decision for an anime entry m of the anime
// lists (nil when it has none), on every path: its serving source's evidence
// (animeEvidence) and TMDB's, which is the rating of every TMDB record known
// to carry the entry's IMDb id, a film and a series alike, none chosen over
// another, each counting as TMDB's ratings do everywhere: over the cap
// restricts, none is unrated. The records known are those TMDB's find returns
// (FindIMDbVerifiedCtx) and the one the anime lists name (they keep its id,
// not whether it is a film or a series): its film and its series, each one
// find does not return checked, are records when their external ids carry
// the IMDb id (the filmography credit's are already read).
// TMDB having no record adds nothing. What cannot be resolved restricts
// without further reads: a record the lists name that carries another IMDb
// id or none, more records than animeTMDBRecordLimit, for a filmography
// (credit not nil) records that do not include the credit, and a decision
// needing more TMDB reads than it may make: a filmography makes one beyond
// the credit's own (filmographyLookups). A failed read is an error.
func (s *Server) animeMappedEvidence(ctx context.Context, epoch uint64, rt serverRuntime, sources []string, kitsuID string, m *animelists.Mapping, credit *tmdbRecord) (certEvidence, error) {
	var tvdbID, imdbID string
	if m != nil {
		tvdbID, imdbID = m.TVDBID, m.IMDbID
	}
	ev, err := s.animeEvidence(ctx, sources, rt.tvdbClient, kitsuID, tvdbID)
	if err != nil || !ev.served || rt.tmdbClient == nil || imdbID == "" {
		return ev, err
	}
	found, err := rt.tmdbClient.FindIMDbVerifiedCtx(ctx, imdbID)
	if err != nil {
		return certEvidence{}, err
	}
	var records []tmdbRecord
	for _, r := range found.MovieResults {
		records = append(records, tmdbRecord{"movie", r.ID})
	}
	for _, r := range found.TVResults {
		records = append(records, tmdbRecord{"tv", r.ID})
	}
	reads := 2 * animeTMDBRecordLimit // two checks and two ratings at most
	if credit != nil {
		reads = 1
	}
	spend := func() bool { reads--; return reads >= 0 }
	unresolved := func() (certEvidence, error) {
		ev.unresolved = true
		return ev, nil
	}
	listed, _ := strconv.Atoi(m.TMDBID)
	if listed > 0 {
		verified := slices.ContainsFunc(records, func(r tmdbRecord) bool { return r.id == listed })
		for _, media := range []string{"movie", "tv"} {
			r := tmdbRecord{media, listed}
			if slices.Contains(records, r) {
				continue
			}
			if credit != nil && r == *credit {
				records, verified = append(records, r), true
				continue
			}
			if !spend() {
				return unresolved()
			}
			ext, err := rt.tmdbClient.GetExternalIDsVerifiedCtx(ctx, listed, media)
			if errors.Is(err, tmdb.ErrNotFound) {
				continue
			}
			if err != nil {
				return certEvidence{}, err
			}
			if ext.IMDbID == imdbID {
				records, verified = append(records, r), true
			}
		}
		if !verified { // the lists and TMDB disagree about the title
			return unresolved()
		}
	}
	if len(records) > animeTMDBRecordLimit || credit != nil && !slices.Contains(records, *credit) {
		return unresolved()
	}
	for _, r := range records {
		if (credit == nil || r != *credit) && !spend() {
			return unresolved()
		}
		age, known, err := s.certs.lookup(ctx, epoch, rt.tmdbClient, r.media, r.id)
		if err != nil {
			return certEvidence{}, err
		}
		ev.ratings = append(ev.ratings, certRating{age, known})
	}
	return ev, nil
}
