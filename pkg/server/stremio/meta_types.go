package stremio

// MetaVideo is one entry in a meta object's videos array — an episode for
// series-like content. ID is the exact id a client sends back on the stream
// request, so it must match what the stream handler parses: "<id>:<s>:<e>" for
// tt/tmdb series, "kitsu:<id>:<ep>" (season-less) for anime.
type MetaVideo struct {
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`
	Season    int    `json:"season"`
	Episode   int    `json:"episode"`
	Released  string `json:"released,omitempty"` // ISO 8601
	Overview  string `json:"overview,omitempty"`
	Thumbnail string `json:"thumbnail,omitempty"`
	// Runtime is the episode's own length ("62 min", like MetaObject.Runtime)
	// when the provider has one; empty means unknown and callers fall back to
	// the series average. Stremio defines it as a string, and strictly typed
	// clients reject the whole meta over a number.
	Runtime string `json:"runtime,omitempty"`
}

// MetaObject is a Stremio meta resource object. Cast, Director, Writer,
// Released and Trailers are what clients render on the details panel — a meta
// without them looks bare next to Cinemeta's.
type MetaObject struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Poster      string         `json:"poster,omitempty"`
	Background  string         `json:"background,omitempty"`
	Logo        string         `json:"logo,omitempty"`
	Description string         `json:"description,omitempty"`
	ReleaseInfo string         `json:"releaseInfo,omitempty"`
	Released    string         `json:"released,omitempty"` // ISO 8601
	IMDBRating  string         `json:"imdbRating,omitempty"`
	Runtime     string         `json:"runtime,omitempty"`
	Genres      []string       `json:"genres,omitempty"`
	Cast        []string       `json:"cast,omitempty"`
	Director    []string       `json:"director,omitempty"`
	Writer      []string       `json:"writer,omitempty"`
	Trailers    []MetaTrailer  `json:"trailers,omitempty"`
	Videos      []MetaVideo    `json:"videos,omitempty"`
	AppExtras   *MetaAppExtras `json:"app_extras,omitempty"`
	// DirectorIDs and WriterIDs are the TMDB person ids of Director and Writer,
	// index for index, set only where the TMDB credits wrote the names (else
	// empty). Stremio clients never see them.
	DirectorIDs []int `json:"-"`
	WriterIDs   []int `json:"-"`
	// GenreIDs are the title's TMDB genres, as MetaPreview.GenreIDs names a
	// row's, whichever source wrote Genres: a TVDB or Cinemeta name need not
	// be TMDB's, nor in the stream's language. Set wherever the build already
	// read TMDB details, else empty. Stremio clients never see it.
	GenreIDs []int `json:"-"`
}

// MetaAppExtras is the app_extras extension object popularized by the TMDB
// addon. The spec's cast field carries names only; clients that render cast
// avatars read them from app_extras.cast and fall back to initials without it.
type MetaAppExtras struct {
	Cast []MetaCastMember `json:"cast,omitempty"`
}

// MetaCastMember is one credited actor with an optional headshot URL.
type MetaCastMember struct {
	Name      string `json:"name"`
	Character string `json:"character,omitempty"`
	Photo     string `json:"photo,omitempty"`
	// TMDBID is the person's TMDB id, 0 when the source has none. Not part of
	// the Stremio payload.
	TMDBID int `json:"-"`
}

// MetaTrailer is one trailer entry; Source is a YouTube video id.
type MetaTrailer struct {
	Source string `json:"source"`
	Type   string `json:"type"`
}

// MetaResponse is the /meta/{type}/{id}.json envelope. CacheMaxAge and
// StaleRevalidate are Stremio's client-side caching hints, in seconds.
type MetaResponse struct {
	Meta            *MetaObject `json:"meta"`
	CacheMaxAge     int         `json:"cacheMaxAge,omitempty"`
	StaleRevalidate int         `json:"staleRevalidate,omitempty"`
}

// MetaPreview is a catalog row entry. Background matters beyond the details
// page: clients build featured-hero banners straight from catalog rows, and
// without it they upscale the portrait poster into a blurry crop.
type MetaPreview struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	Poster      string `json:"poster,omitempty"`
	Background  string `json:"background,omitempty"`
	Description string `json:"description,omitempty"`
	// ReleaseInfo and IMDBRating are the row's year and rating; catalog
	// grids show both, and a row without them shows a blank badge.
	ReleaseInfo string `json:"releaseInfo,omitempty"`
	IMDBRating  string `json:"imdbRating,omitempty"`
	// GenreIDs are the TMDB genres of a TMDB row, named by Genres. Other
	// sources leave it empty. The Jellyfin layer filters libraries by genre
	// with it; Stremio clients never see it.
	GenreIDs []int `json:"-"`

	// tmdbID is the TMDB id a source volunteered alongside its own, kept for
	// the gap-filling step: a row identified only as tvdb:N has no other way
	// back to TMDB's rating and artwork.
	tmdbID int

	// unreleased is a source's explicit statement that the title has not come
	// out yet, which is not the same as publishing no date: one is a fact
	// about the title, the other is a gap in the record.
	unreleased bool

	// released is the full release or first-air date a provider handed over
	// ("2026-01-07", or a bare year), kept out of the payload because it
	// exists only for the profile's unreleased-content window. Empty means
	// the provider published none, which never hides a row.
	released string
}

// CatalogResponse is the /catalog/{type}/{id}.json envelope.
type CatalogResponse struct {
	Metas       []MetaPreview `json:"metas"`
	CacheMaxAge int           `json:"cacheMaxAge,omitempty"`
}
