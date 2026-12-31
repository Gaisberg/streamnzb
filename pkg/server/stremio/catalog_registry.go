package stremio

import (
	"strings"
	"time"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
)

// CatalogDef is one catalog the addon can serve. The registry is the single
// source of truth for which catalogs exist: the manifest, the catalog handler,
// and the frontend Metadata page (via /api/metadata/catalogs) all derive from
// it, so config toggles referencing unknown ids are simply ignored.
type CatalogDef struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	Provider       string `json:"provider"` // "tmdb" | "tvdb" | "kitsu" | "simkl" | "local"
	SupportsSearch bool   `json:"supports_search"`
	SupportsSkip   bool   `json:"supports_skip"`
	// SupportsGenre declares the genre extra, which clients render as the
	// genre picker on their discover page (see catalog_genres.go).
	SupportsGenre  bool `json:"-"`
	DefaultEnabled bool `json:"default_enabled"`
	// Kind selects the provider listing endpoint (trending, popular,
	// top_rated, discover, ...). Dispatch detail, not part of the API payload.
	Kind string `json:"-"`
	// DiscoverGenres is the TMDB with_genres filter for Kind "discover"
	// catalogs (comma-separated genre ids).
	DiscoverGenres string `json:"-"`
	// CertCeiling caps the catalog at an age certification by default, as an
	// id from certification.Options — what makes "Family Movies" family-safe
	// even on an uncapped profile. A capped profile tightens it further
	// (effective ceiling = min of the two); "" means no built-in ceiling.
	CertCeiling string `json:"-"`
	// External coordinates are deliberately not serialised into manifests or
	// Jellyfin views. They are dispatch data for a selected public catalog row.
	ExternalManifestURL string `json:"-"`
	ExternalRemoteType  string `json:"-"`
	ExternalRemoteID    string `json:"-"`
	ExternalKind        string `json:"-"`
	SourceLabel         string `json:"source_label,omitempty"`
	// Grouped marks a catalog reached through a collection instead of a row of
	// its own (see collections.go). Set per profile, never in the registry.
	Grouped bool `json:"-"`
	// InCollection marks a catalog any collection holds, Grouped or kept on the
	// home screen as well. Set per profile like Grouped.
	InCollection bool `json:"-"`
}

// catalogRegistry lists every browse catalog the addon can serve, in default
// display order. IDs are stable config keys — renaming one orphans user
// toggles.
//
// None of these declare search: search rides the hidden searchCatalogs below,
// so a profile's search coverage never depends on which browse rows it picks.
//
// Defaults stay suppressed to one flagship trending row per media type, so a
// fresh install gets a clean board rather than every row at once; the rest
// are opt-in from the Metadata page.
var catalogRegistry = []CatalogDef{
	{ID: "tmdb.trending.movie", Type: "movie", Name: "Trending Movies", Provider: "tmdb", Kind: "trending", SupportsSkip: true, DefaultEnabled: true, SupportsGenre: true},
	{ID: "tmdb.trending.series", Type: "series", Name: "Trending Series", Provider: "tmdb", Kind: "trending", SupportsSkip: true, DefaultEnabled: true, SupportsGenre: true},
	{ID: "tmdb.popular.movie", Type: "movie", Name: "Popular Movies", Provider: "tmdb", Kind: "popular", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.popular.series", Type: "series", Name: "Popular Series", Provider: "tmdb", Kind: "popular", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.top_rated.movie", Type: "movie", Name: "Top Rated Movies", Provider: "tmdb", Kind: "top_rated", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.top_rated.series", Type: "series", Name: "Top Rated Series", Provider: "tmdb", Kind: "top_rated", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.now_playing.movie", Type: "movie", Name: "Now Playing in Theaters", Provider: "tmdb", Kind: "now_playing", SupportsSkip: true},
	{ID: "tmdb.upcoming.movie", Type: "movie", Name: "Upcoming Movies", Provider: "tmdb", Kind: "upcoming", SupportsSkip: true},
	{ID: "tmdb.on_the_air.series", Type: "series", Name: "Currently Airing Series", Provider: "tmdb", Kind: "on_the_air", SupportsSkip: true},
	// Discover-backed rows are filtered server-side (genre + certification),
	// so they stay dense under a rating cap instead of thinning out the way
	// post-filtered general rows do. TMDB genre ids: 10751 family, 16
	// animation, 10762 kids TV.
	{ID: "tmdb.family.movie", Type: "movie", Name: "Family Movies", Provider: "tmdb", Kind: "discover", DiscoverGenres: "10751", CertCeiling: "7", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.animated.movie", Type: "movie", Name: "Animated Movies", Provider: "tmdb", Kind: "discover", DiscoverGenres: "16", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.family.series", Type: "series", Name: "Family Series", Provider: "tmdb", Kind: "discover", DiscoverGenres: "10751", SupportsSkip: true, SupportsGenre: true},
	{ID: "tmdb.kids.series", Type: "series", Name: "Kids TV", Provider: "tmdb", Kind: "discover", DiscoverGenres: "10762", SupportsSkip: true, SupportsGenre: true},
	{ID: "tvdb.popular.series", Type: "series", Name: "Popular on TVDB", Provider: "tvdb", Kind: "popular", SupportsSkip: true},
	{ID: "tvdb.new.series", Type: "series", Name: "New on TVDB", Provider: "tvdb", Kind: "new", SupportsSkip: true},
	{ID: "kitsu.trending.anime", Type: "anime", Name: "Trending Anime", Provider: "kitsu", Kind: "trending", DefaultEnabled: true, SupportsGenre: true},
	{ID: "kitsu.top_rated.anime", Type: "anime", Name: "Top Rated Anime", Provider: "kitsu", Kind: "top_rated", SupportsSkip: true, SupportsGenre: true},
	{ID: "kitsu.popular.anime", Type: "anime", Name: "Most Popular Anime", Provider: "kitsu", Kind: "popular", SupportsSkip: true, SupportsGenre: true},
	// Kitsu filters age ratings server-side (filter[ageRating]), so this row
	// stays dense under a cap; the ceiling tightens from G,PG to G when the
	// profile caps below 7.
	{ID: "kitsu.kids.anime", Type: "anime", Name: "Kids Anime", Provider: "kitsu", Kind: "kids", CertCeiling: "7", SupportsSkip: true, SupportsGenre: true},
	// Simkl watchlists mirror the linked account's lists 1:1 — one row per
	// Simkl status per media type (movies have no watching/hold on Simkl).
	// They only surface for selection once an account is linked (the API
	// handler filters them), but stay registered so saved toggles survive a
	// disconnect/reconnect.
	{ID: "simkl.watching.series", Type: "series", Name: "Simkl Watching", Provider: "simkl", Kind: "watching", SupportsSkip: true},
	{ID: "simkl.plantowatch.series", Type: "series", Name: "Simkl Plan to Watch", Provider: "simkl", Kind: "plantowatch", SupportsSkip: true},
	{ID: "simkl.hold.series", Type: "series", Name: "Simkl On Hold", Provider: "simkl", Kind: "hold", SupportsSkip: true},
	{ID: "simkl.completed.series", Type: "series", Name: "Simkl Completed", Provider: "simkl", Kind: "completed", SupportsSkip: true},
	{ID: "simkl.dropped.series", Type: "series", Name: "Simkl Dropped", Provider: "simkl", Kind: "dropped", SupportsSkip: true},
	{ID: "simkl.plantowatch.movie", Type: "movie", Name: "Simkl Plan to Watch", Provider: "simkl", Kind: "plantowatch", SupportsSkip: true},
	{ID: "simkl.completed.movie", Type: "movie", Name: "Simkl Completed", Provider: "simkl", Kind: "completed", SupportsSkip: true},
	{ID: "simkl.dropped.movie", Type: "movie", Name: "Simkl Dropped", Provider: "simkl", Kind: "dropped", SupportsSkip: true},
	{ID: "simkl.watching.anime", Type: "anime", Name: "Simkl Watching", Provider: "simkl", Kind: "watching", SupportsSkip: true},
	{ID: "simkl.plantowatch.anime", Type: "anime", Name: "Simkl Plan to Watch", Provider: "simkl", Kind: "plantowatch", SupportsSkip: true},
	{ID: "simkl.hold.anime", Type: "anime", Name: "Simkl On Hold", Provider: "simkl", Kind: "hold", SupportsSkip: true},
	{ID: "simkl.completed.anime", Type: "anime", Name: "Simkl Completed", Provider: "simkl", Kind: "completed", SupportsSkip: true},
	{ID: "simkl.dropped.anime", Type: "anime", Name: "Simkl Dropped", Provider: "simkl", Kind: "dropped", SupportsSkip: true},
	{ID: "streamnzb.continue-watching.movie", Type: "movie", Name: "Continue Watching", Provider: "local", Kind: "continue-watching", SupportsSkip: true},
	{ID: "streamnzb.continue-watching.series", Type: "series", Name: "Continue Watching", Provider: "local", Kind: "continue-watching", SupportsSkip: true},
	{ID: "streamnzb.because-you-watched.movie", Type: "movie", Name: "Because You Watched", Provider: "local", Kind: "because-you-watched", SupportsSkip: true},
	{ID: "streamnzb.because-you-watched.series", Type: "series", Name: "Because You Watched", Provider: "local", Kind: "because-you-watched", SupportsSkip: true},
}

// searchCatalogs is the fallback set of hidden per-type search carriers: the
// ones a request with no profile behind it resolves to. The Stremio protocol
// has no standalone search resource — search rides catalogs — so these
// declare their search extra as REQUIRED, which tells clients to use them for
// search but never render them as board rows. Kept out of catalogRegistry so
// they never appear in the Metadata page, profile toggles, or cross-catalog
// dedup.
//
// Which source actually carries a type's search is the profile's business,
// not this list's: see searchCatalogDefs.
var searchCatalogs = []CatalogDef{
	searchCarrier("movie", defaultMovieSearchProvider),
	searchCarrier("series", defaultSeriesSearchProvider),
	searchCarrier("anime", defaultAnimeSearchProvider),
}

// The provider each type falls back to when no profile is bound. They match
// the head of each media type's default priority list.
const (
	defaultMovieSearchProvider  = "tmdb"
	defaultSeriesSearchProvider = "tvdb"
	defaultAnimeSearchProvider  = "kitsu"
)

// searchCarrier builds one type's hidden carrier. The id encodes the source,
// so a profile that reorders its sources addresses a different carrier and
// clients re-resolve it from the manifest rather than replaying a cached
// row from the previous source.
func searchCarrier(contentType, provider string) CatalogDef {
	name := "Search Series"
	switch contentType {
	case "movie":
		name = "Search Movies"
	case "anime":
		name = "Search Anime"
	}
	return CatalogDef{ID: provider + ".search." + contentType, Type: contentType, Name: name, Provider: provider, Kind: "search", SupportsSearch: true}
}

// searchCatalogDefs gives every media type exactly one discovery source:
// whichever source the profile lists first for that type. The rest of the
// order is not a second result set — a lower-ranked source is consulted only
// when the leading one cannot return a viable match for a query (see
// searchCatalog).
//
// This is what makes the Sources priority list mean the same thing in search
// as it already means on title pages: rank TVDB above TMDB for series and a
// series search is answered from TVDB, including the records TMDB has never
// populated.
func searchCatalogDefs(profile *config.MetadataProfileConfig) []CatalogDef {
	if profile == nil {
		defs := make([]CatalogDef, len(searchCatalogs))
		copy(defs, searchCatalogs)
		return defs
	}
	return []CatalogDef{
		searchCarrier("movie", profile.EffectiveMovieMetaSources()[0]),
		searchCarrier("series", profile.EffectiveSeriesMetaSources()[0]),
		searchCarrier("anime", profile.EffectiveAnimeMetaSources()[0]),
	}
}

// searchSources is a type's sources in priority order: the carrier's own
// provider first, then the fallbacks a failed or empty search moves on to.
func searchSources(profile *config.MetadataProfileConfig, contentType string) []string {
	switch contentType {
	case "movie":
		return profile.EffectiveMovieMetaSources()
	case "anime":
		return profile.EffectiveAnimeMetaSources()
	default:
		return profile.EffectiveSeriesMetaSources()
	}
}

// AllSearchCatalogs is every carrier any profile can resolve to. Callers that
// decode a catalog id before the requesting profile is known (the Jellyfin
// view ids) need the whole set; a request is still only served by the carrier
// the profile actually selects.
func AllSearchCatalogs() []CatalogDef {
	var defs []CatalogDef
	for _, contentType := range []string{"movie", "series", "anime"} {
		for _, provider := range config.MetaSourceOptions(contentType) {
			defs = append(defs, searchCarrier(contentType, provider))
		}
	}
	return defs
}

func searchCatalogDefByID(profile *config.MetadataProfileConfig, id string) (CatalogDef, bool) {
	for _, def := range searchCatalogDefs(profile) {
		if def.ID == id {
			return def, true
		}
	}
	return CatalogDef{}, false
}

// CatalogRegistry returns the browse-catalog registry for the frontend/API
// layer. The hidden search carriers are deliberately absent — they are not
// user-configurable.
func CatalogRegistry() []CatalogDef {
	out := make([]CatalogDef, len(catalogRegistry))
	copy(out, catalogRegistry)
	return out
}

// unavailableCatalogProviders lists the catalog providers that currently
// cannot serve at all. Only Simkl qualifies today: its rows are personal, so
// with no account linked anywhere they would render as permanently empty board
// rows.
//
// The question is asked of the server rather than of one stream because it
// gates what the admin may put in a metadata profile, and a profile is shared
// by however many streams bind it. One linked stream is therefore enough to
// make the rows worth offering; a stream that has linked nothing serves them
// empty, which is the same thing an unwatched watchlist does.
func (s *Server) unavailableCatalogProviders() []string {
	if !s.runtime().simklClients.AnyLinked() {
		return []string{"simkl"}
	}
	return nil
}

func catalogDefByID(id string) (CatalogDef, bool) {
	for _, def := range catalogRegistry {
		if def.ID == id {
			return def, true
		}
	}
	return CatalogDef{}, false
}

// enabledCatalogDefs resolves a profile's toggles against the registry:
// profile order wins and unknown ids are dropped. A nil toggle list means
// "never configured" and gets the registry defaults, so a fresh profile works
// without visiting the catalog list; an explicitly saved empty list means
// none — a meta-only profile is legitimate. A nil profile (stream with no
// binding, or kill-switch down) has no catalogs at all.
func enabledCatalogDefs(profile *config.MetadataProfileConfig) []CatalogDef {
	if profile == nil {
		return nil
	}
	toggles := profile.Catalogs
	external := externalCatalogDefs(profile)
	if toggles == nil {
		var defs []CatalogDef
		for _, def := range catalogRegistry {
			if def.DefaultEnabled {
				defs = append(defs, def)
			}
		}
		return markGrouped(profile, append(defs, external...))
	}
	allDefs := append(CatalogRegistry(), external...)
	var defs []CatalogDef
	seen := make(map[string]bool, len(toggles))
	for _, t := range toggles {
		if !t.Enabled || seen[t.ID] {
			continue
		}
		found := false
		for _, def := range allDefs {
			if def.ID == t.ID {
				seen[t.ID] = true
				// def is a copy, so the registry is never written to.
				if name := strings.TrimSpace(t.Name); name != "" && def.Provider != "external" {
					def.Name = name
				}
				defs = append(defs, def)
				found = true
				break
			}
		}
		if !found {
			// A saved toggle the registry no longer knows (removed catalog,
			// or one from a build this binary is not) is skipped silently
			// by design; say so once so the missing library is explainable.
			if logger.Throttle("unknown-catalog-toggle:"+t.ID, 24*time.Hour) {
				logger.Warn("Metadata profile references an unknown catalog id; ignored",
					"profile", profile.Name, "catalog", t.ID)
			}
		}
	}
	return markGrouped(profile, defs)
}

// externalCatalogDefs turns the explicit, selected rows on a profile into
// ordinary catalog definitions. A source never imports a manifest wholesale:
// search-only rows are rejected when saved and the remote coordinates are
// retained only for the catalog fetcher.
func externalCatalogDefs(profile *config.MetadataProfileConfig) []CatalogDef {
	if profile == nil {
		return nil
	}
	defs := make([]CatalogDef, 0, len(profile.ExternalCatalogs))
	seen := make(map[string]bool, len(profile.ExternalCatalogs))
	for _, source := range profile.ExternalCatalogs {
		id := strings.TrimSpace(source.ID)
		name := strings.TrimSpace(source.Name)
		remoteType := strings.TrimSpace(source.RemoteType)
		remoteID := strings.TrimSpace(source.RemoteID)
		manifestURL := strings.TrimSpace(source.ManifestURL)
		contentType := strings.ToLower(remoteType)
		if contentType == "tv" {
			contentType = "series"
		}
		if id == "" || name == "" || manifestURL == "" || remoteID == "" || seen[id] || (contentType != "movie" && contentType != "series" && contentType != "anime") {
			continue
		}
		seen[id] = true
		supportsSkip := source.Kind != "manifest" || source.SupportsSkip == nil || *source.SupportsSkip
		defs = append(defs, CatalogDef{ID: id, Type: contentType, Name: name, Provider: "external", SupportsSkip: supportsSkip, Kind: "manifest", ExternalManifestURL: manifestURL, ExternalRemoteType: remoteType, ExternalRemoteID: remoteID, ExternalKind: source.Kind, SourceLabel: externalSourceLabel(source)})
	}
	return defs
}

func externalSourceLabel(source config.ExternalCatalogConfig) string {
	if label := strings.TrimSpace(source.SourceLabel); label != "" {
		return label
	}
	switch source.Kind {
	case "tmdb_list":
		return "TMDB"
	case "mdblist":
		return "MDBList"
	case "letterboxd":
		return "Letterboxd"
	default:
		return "Stremio catalog"
	}
}

// enabledCatalogs renders the profile's manifest entries: the enabled browse
// catalogs (with their genre and skip extras), plus the hidden search carriers — their
// required search extra keeps them off the client's board while making every
// content type searchable regardless of which browse rows the profile picked.
// dropProviders suppresses providers that currently cannot serve (a Simkl row
// with no account linked would render as a permanently empty board row); the
// toggles themselves stay saved for when the provider comes back. genres
// names the genre options a catalog offers; nil declares no genre extras.
func enabledCatalogs(profile *config.MetadataProfileConfig, genres GenreOptions, dropProviders ...string) []Catalog {
	if profile == nil {
		return nil
	}
	dropped := make(map[string]bool, len(dropProviders))
	for _, provider := range dropProviders {
		dropped[provider] = true
	}
	defs := enabledCatalogDefs(profile)
	searchDefs := searchCatalogDefs(profile)
	catalogs := make([]Catalog, 0, len(defs)+len(searchDefs))
	for _, def := range defs {
		if dropped[def.Provider] {
			continue
		}
		cat := Catalog{Type: def.Type, ID: def.ID, Name: def.Name}
		var options []string
		if def.SupportsGenre && genres != nil {
			options = genres(def)
		}
		if def.Grouped {
			hideFromHome(&cat, options)
		} else if len(options) > 0 {
			cat.Extra = append(cat.Extra, CatalogExtra{Name: "genre", Options: options})
		}
		if def.SupportsSkip {
			cat.Extra = append(cat.Extra, CatalogExtra{Name: "skip"})
		}
		catalogs = append(catalogs, cat)
	}
	for _, def := range searchDefs {
		catalogs = append(catalogs, Catalog{
			Type:  def.Type,
			ID:    def.ID,
			Name:  def.Name,
			Extra: []CatalogExtra{{Name: "search", IsRequired: true}},
		})
	}
	return catalogs
}
