package persistence

import (
	"fmt"
)

// Schema DDL is written once with canonical type tokens (see dialect.go) and
// rendered per backend. Anything integral is {INT}, which is 64-bit on both
// backends — several columns (tried_at holds UnixMilli) would overflow a
// 32-bit Postgres INTEGER.
//
// Booleans are stored as integers and converted with boolToInt rather than
// mapped to a native BOOLEAN, so one set of queries and scans serves both
// backends.
const (
	kvSchema = `CREATE TABLE IF NOT EXISTS kv (
		key {TEXT} PRIMARY KEY,
		value {BLOB} NOT NULL,
		updated_at {INT}
	);`

	// anime_mappings is a cache of an external list (Fribb's anime-lists), not
	// user state: it is replaced wholesale on refresh and can be rebuilt by
	// re-downloading. It lives here anyway so everything StreamNZB persists
	// stays in one place rather than beside the database as its own file.
	//
	// has_season distinguishes "no season published" — the entry spans the
	// whole series and numbers episodes absolutely — from season 0, which means
	// specials.
	animeMappingsSchema = `CREATE TABLE IF NOT EXISTS anime_mappings (
		kitsu_id {INT} PRIMARY KEY,
		imdb_id {TEXT},
		tvdb_id {TEXT},
		tmdb_id {TEXT},
		has_season {INT} NOT NULL DEFAULT 0,
		season {INT} NOT NULL DEFAULT 0,
		episode_offset {INT} NOT NULL DEFAULT 0,
		entry_type {TEXT},
		anilist_id {INT} NOT NULL DEFAULT 0
	);`

	nzbAttemptsSchema = `CREATE TABLE IF NOT EXISTS nzb_attempts (
		id {ID},
		tried_at {INT} NOT NULL,
		stream_name {TEXT},
		provider_name {TEXT},
		content_type {TEXT} NOT NULL,
		content_id {TEXT} NOT NULL,
		content_title {TEXT},
		indexer_name {TEXT},
		release_title {TEXT} NOT NULL,
		release_url {TEXT},
		release_size {INT},
		served_file {TEXT},
		match_type {TEXT},
		success {INT} NOT NULL,
		failure_reason {TEXT},
		avail_status {TEXT},
		avail_reason {TEXT},
		slot_path {TEXT},
		preload {INT} NOT NULL DEFAULT 0,
		ttff_ms {INT} NOT NULL DEFAULT 0
	);`

	nzbAttemptsIndexTried    = `CREATE INDEX IF NOT EXISTS idx_nzb_attempts_tried_at ON nzb_attempts(tried_at DESC);`
	nzbAttemptsIndexContent  = `CREATE INDEX IF NOT EXISTS idx_nzb_attempts_content ON nzb_attempts(content_type, content_id);`
	nzbAttemptsIndexStream   = `CREATE INDEX IF NOT EXISTS idx_nzb_attempts_stream_name ON nzb_attempts(stream_name);`
	nzbAttemptsIndexProvider = `CREATE INDEX IF NOT EXISTS idx_nzb_attempts_provider_name ON nzb_attempts(provider_name);`
	nzbAttemptsIndexIndexer  = `CREATE INDEX IF NOT EXISTS idx_nzb_attempts_indexer_name ON nzb_attempts(indexer_name);`

	providerMetricsSchema = `CREATE TABLE IF NOT EXISTS provider_metrics (
		id {ID},
		collected_at {INT} NOT NULL,
		provider_name {TEXT} NOT NULL,
		host {TEXT},
		active_conns {INT} NOT NULL DEFAULT 0,
		idle_conns {INT} NOT NULL DEFAULT 0,
		max_conns {INT} NOT NULL DEFAULT 0,
		current_speed_mbps {REAL} NOT NULL DEFAULT 0,
		downloaded_mb {REAL} NOT NULL DEFAULT 0,
		usage_percent {REAL} NOT NULL DEFAULT 0,
		article_available_count {INT} NOT NULL DEFAULT 0,
		article_missing_count {INT} NOT NULL DEFAULT 0
	);`
	providerMetricsIndexTime = `CREATE INDEX IF NOT EXISTS idx_provider_metrics_collected_at ON provider_metrics(collected_at DESC);`
	providerMetricsIndexName = `CREATE INDEX IF NOT EXISTS idx_provider_metrics_name_time ON provider_metrics(provider_name, collected_at DESC);`

	indexerMetricsSchema = `CREATE TABLE IF NOT EXISTS indexer_metrics (
		id {ID},
		collected_at {INT} NOT NULL,
		indexer_name {TEXT} NOT NULL,
		api_hits_used {INT} NOT NULL DEFAULT 0,
		api_hits_limit {INT} NOT NULL DEFAULT 0,
		downloads_used {INT} NOT NULL DEFAULT 0,
		downloads_limit {INT} NOT NULL DEFAULT 0,
		searches_count {INT} NOT NULL DEFAULT 0,
		unique_hits_count {INT} NOT NULL DEFAULT 0,
		grab_success_count {INT} NOT NULL DEFAULT 0,
		grab_failure_count {INT} NOT NULL DEFAULT 0,
		unique_success_count {INT} NOT NULL DEFAULT 0,
		avg_response_ms {REAL} NOT NULL DEFAULT 0.0,
		avg_grab_ms {REAL} NOT NULL DEFAULT 0.0,
		avail_available_count {INT} NOT NULL DEFAULT 0,
		avail_discarded_count {INT} NOT NULL DEFAULT 0
	);`
	indexerMetricsIndexTime = `CREATE INDEX IF NOT EXISTS idx_indexer_metrics_collected_at ON indexer_metrics(collected_at DESC);`
	indexerMetricsIndexName = `CREATE INDEX IF NOT EXISTS idx_indexer_metrics_name_time ON indexer_metrics(indexer_name, collected_at DESC);`

	performanceMetricsSchema = `CREATE TABLE IF NOT EXISTS performance_metrics (
		id {ID},
		collected_at {INT} NOT NULL,
		metric_type {TEXT} NOT NULL,
		sample_count {INT} NOT NULL DEFAULT 0,
		min_ms {REAL} NOT NULL DEFAULT 0.0,
		max_ms {REAL} NOT NULL DEFAULT 0.0,
		avg_ms {REAL} NOT NULL DEFAULT 0.0,
		p50_ms {REAL} NOT NULL DEFAULT 0.0,
		p95_ms {REAL} NOT NULL DEFAULT 0.0,
		p99_ms {REAL} NOT NULL DEFAULT 0.0
	);`
	performanceMetricsIndexTime = `CREATE INDEX IF NOT EXISTS idx_performance_metrics_collected_at ON performance_metrics(collected_at DESC);`
	performanceMetricsIndexType = `CREATE INDEX IF NOT EXISTS idx_performance_metrics_type_time ON performance_metrics(metric_type, collected_at DESC);`

	// "timestamp" is quoted because Postgres treats the bare word as a type-name
	// keyword; the quoted form is an ordinary identifier on both backends.
	streamApiSamplesSchema = `CREATE TABLE IF NOT EXISTS stream_api_samples (
		id {ID},
		"timestamp" {INT} NOT NULL,
		content_type {TEXT},
		content_id {TEXT},
		total_duration_ms {INT} NOT NULL DEFAULT 0,
		metadata_duration_ms {INT} NOT NULL DEFAULT 0,
		search_duration_ms {INT} NOT NULL DEFAULT 0,
		ranking_duration_ms {INT} NOT NULL DEFAULT 0,
		avail_nzb_duration_ms {INT} NOT NULL DEFAULT 0,
		candidate_count {INT} NOT NULL DEFAULT 0,
		result_count {INT} NOT NULL DEFAULT 0
	);`
	streamApiSamplesIndexTime = `CREATE INDEX IF NOT EXISTS idx_stream_api_samples_timestamp ON stream_api_samples("timestamp" DESC);`

	playbackTtffSamplesSchema = `CREATE TABLE IF NOT EXISTS playback_ttff_samples (
		id {ID},
		"timestamp" {INT} NOT NULL,
		session_id {TEXT},
		provider_name {TEXT},
		ttff_ms {INT} NOT NULL DEFAULT 0,
		session_resolution_ms {INT} NOT NULL DEFAULT 0,
		nzb_fetch_duration_ms {INT} NOT NULL DEFAULT 0,
		nntp_connect_duration_ms {INT} NOT NULL DEFAULT 0,
		probe_duration_ms {INT} NOT NULL DEFAULT 0,
		first_byte_duration_ms {INT} NOT NULL DEFAULT 0,
		is_cache_hit {INT} NOT NULL DEFAULT 0
	);`
	playbackTtffSamplesIndexTime = `CREATE INDEX IF NOT EXISTS idx_playback_ttff_samples_timestamp ON playback_ttff_samples("timestamp" DESC);`

	libraryNZBsSchema = `CREATE TABLE IF NOT EXISTS library_nzbs (
		id {TEXT} PRIMARY KEY,
		content_type {TEXT} NOT NULL,
		content_id {TEXT} NOT NULL,
		season {INT} NOT NULL DEFAULT 0,
		episode {INT} NOT NULL DEFAULT 0,
		release_title {TEXT} NOT NULL,
		details_url {TEXT},
		indexer_name {TEXT},
		size_bytes {INT} NOT NULL DEFAULT 0,
		nzb_data {BLOB} NOT NULL,
		created_at {INT} NOT NULL,
		last_accessed_at {INT} NOT NULL,
		pinned {INT} NOT NULL DEFAULT 0
	);`
	libraryNZBsIndexContent  = `CREATE INDEX IF NOT EXISTS idx_library_nzbs_content ON library_nzbs(content_type, content_id, season, episode);`
	libraryNZBsIndexAccessed = `CREATE INDEX IF NOT EXISTS idx_library_nzbs_accessed ON library_nzbs(last_accessed_at DESC);`

	libraryBlueprintsSchema = `CREATE TABLE IF NOT EXISTS library_blueprints (
		nzb_id {TEXT} PRIMARY KEY,
		blueprint_json {TEXT} NOT NULL,
		media_file_name {TEXT} NOT NULL,
		media_file_size {INT} NOT NULL DEFAULT 0,
		created_at {INT} NOT NULL
	);`

	// export_nodes is the writable half of the NFS export: a tree of names a
	// client chose, whose files alias library rows by id.
	// ids are assigned by the store, not the database, so the tree (which
	// references itself by id) survives a backend migration intact.
	exportNodesSchema = `CREATE TABLE IF NOT EXISTS export_nodes (
		id {INT} PRIMARY KEY,
		parent_id {INT} NOT NULL DEFAULT 0,
		name {TEXT} NOT NULL,
		kind {TEXT} NOT NULL,
		item_id {TEXT},
		data {BLOB},
		created_at {INT} NOT NULL,
		modified_at {INT} NOT NULL
	);`
	exportNodesIndexParentName = `CREATE UNIQUE INDEX IF NOT EXISTS idx_export_nodes_parent_name ON export_nodes(parent_id, name);`
	exportNodesIndexItem       = `CREATE INDEX IF NOT EXISTS idx_export_nodes_item ON export_nodes(item_id);`

	badReleasesSchema = `CREATE TABLE IF NOT EXISTS bad_releases (
		details_url {TEXT} PRIMARY KEY,
		release_title {TEXT},
		reason {TEXT},
		reported_at {INT} NOT NULL,
		expires_at {INT} NOT NULL
	);`
	badReleasesIndexExpires = `CREATE INDEX IF NOT EXISTS idx_bad_releases_expires ON bad_releases(expires_at);`

	// One row per uncached playlist build: the search funnel for that request
	// (per-indexer timings, validation drops, dedup, profile rejections) as a
	// JSON payload. The queryable columns exist only to find the row for a
	// history entry; everything the UI renders lives in the payload.
	searchDiagnosticsSchema = `CREATE TABLE IF NOT EXISTS search_diagnostics (
		id {ID},
		created_at {INT} NOT NULL,
		stream_name {TEXT},
		content_type {TEXT} NOT NULL,
		content_id {TEXT} NOT NULL,
		content_title {TEXT},
		payload {TEXT} NOT NULL
	);`
	searchDiagnosticsIndexCreated = `CREATE INDEX IF NOT EXISTS idx_search_diagnostics_created ON search_diagnostics(created_at DESC);`
	searchDiagnosticsIndexContent = `CREATE INDEX IF NOT EXISTS idx_search_diagnostics_content ON search_diagnostics(content_type, content_id);`

	// metadata_cache is a rebuildable cache of metadata API responses (TMDB,
	// Kitsu, TVMaze, ...), keyed by provider and request path. Like
	// anime_mappings it is excluded from backend-switch imports: losing it only
	// costs re-fetches.
	metadataCacheSchema = `CREATE TABLE IF NOT EXISTS metadata_cache (
		source {TEXT} NOT NULL,
		cache_key {TEXT} NOT NULL,
		body {BLOB} NOT NULL,
		fetched_at {INT} NOT NULL,
		expires_at {INT} NOT NULL,
		PRIMARY KEY (source, cache_key)
	);`
	metadataCacheIndexExpires = `CREATE INDEX IF NOT EXISTS idx_metadata_cache_expires ON metadata_cache(expires_at);`
	metadataCacheIndexFetched = `CREATE INDEX IF NOT EXISTS idx_metadata_cache_fetched ON metadata_cache(fetched_at);`

	// jellyfin_playstate is per-stream playback progress reported by Jellyfin
	// clients (position, played flag, play count), plus the favourite flag
	// added in addedColumns. It is user state, so unlike
	// metadata_cache it is carried across backend switches. item_id is the
	// Jellyfin item id; content_type/content_id are the Stremio-side keys so
	// resume rows can be re-rendered without decoding the item id.
	jellyfinPlaystateSchema = `CREATE TABLE IF NOT EXISTS jellyfin_playstate (
		stream_name {TEXT} NOT NULL,
		item_id {TEXT} NOT NULL,
		content_type {TEXT} NOT NULL,
		content_id {TEXT} NOT NULL,
		position_ticks {INT} NOT NULL DEFAULT 0,
		runtime_ticks {INT} NOT NULL DEFAULT 0,
		played {INT} NOT NULL DEFAULT 0,
		play_count {INT} NOT NULL DEFAULT 0,
		last_played_at {INT} NOT NULL DEFAULT 0,
		PRIMARY KEY (stream_name, item_id)
	);`
	jellyfinPlaystateIndexPlayed = `CREATE INDEX IF NOT EXISTS idx_jellyfin_playstate_played ON jellyfin_playstate(stream_name, last_played_at DESC);`

	// jellyfin_user_config is the part of a stream's Jellyfin user
	// configuration a client may change and read back: its audio and subtitle
	// language preferences, subtitle mode and default-audio-track flag. A
	// stream without a row is served DefaultJellyfinUserConfig, which the
	// column defaults repeat. User state, carried across backend switches like
	// the play state.
	jellyfinUserConfigSchema = `CREATE TABLE IF NOT EXISTS jellyfin_user_config (
		stream_name {TEXT} PRIMARY KEY,
		audio_language_preference {TEXT} NOT NULL DEFAULT '',
		subtitle_language_preference {TEXT} NOT NULL DEFAULT '',
		subtitle_mode {TEXT} NOT NULL DEFAULT 'Default',
		play_default_audio_track {INT} NOT NULL DEFAULT 1,
		updated_at {INT} NOT NULL DEFAULT 0
	);`
)

// addedColumn is one idempotent ALTER TABLE ADD COLUMN migration. Existing
// databases get the column; new ones already have it from the CREATE TABLE.
type addedColumn struct {
	table  string
	column string
	decl   string
}

// addedColumns are applied in order on every startup. Order does not matter —
// each is independent and idempotent — so new columns just get appended.
var addedColumns = []addedColumn{
	// Scratch-file content for the NFS export: small files a client wrote
	// itself (an *arr's write test, .nfo and subtitle sidecars).
	{"export_nodes", "data", "{BLOB}"},
	{"library_blueprints", "media_caps_json", "{TEXT}"},
	// Per-scheme content ids, so a cached release is findable regardless of
	// which id scheme (imdb/tmdb/tvdb/kitsu) a later request carries. Rows
	// written before this keep only content_id.
	{"library_nzbs", "imdb_id", "{TEXT}"},
	{"library_nzbs", "tmdb_id", "{TEXT}"},
	{"library_nzbs", "tvdb_id", "{TEXT}"},
	{"library_nzbs", "kitsu_id", "{TEXT}"},
	// Release status lifecycle. Rows written before this only ever existed
	// after successful validation, so they default to 'good'; new rows are
	// written 'pending' as soon as the NZB and blueprint are known.
	{"library_nzbs", "status", "{TEXT} NOT NULL DEFAULT 'good'"},
	{"library_nzbs", "status_reason", "{TEXT}"},
	// Freshness timestamp for the background re-verification sweep. Legacy
	// rows get 0, which reads as never verified -> stale.
	{"library_nzbs", "last_verified_at", "{INT} NOT NULL DEFAULT 0"},
	// When the release's articles were first found missing, 0 while they are
	// not. The row stays good until a later check confirms it.
	{"library_nzbs", "missing_since", "{INT} NOT NULL DEFAULT 0"},
	// ffprobe capability fields promoted to indexed columns so the Library UI
	// and ranking can filter/sort without parsing media_caps_json. NOT used to
	// gate or reorder by client — codec compatibility is the client decoder's
	// job.
	{"library_blueprints", "video_codec", "{TEXT}"},
	{"library_blueprints", "height", "{INT}"},
	{"library_blueprints", "bit_depth", "{INT}"},
	{"library_blueprints", "hdr", "{TEXT}"},
	{"library_blueprints", "dolby_vision", "{INT}"},
	{"library_blueprints", "audio_codec", "{TEXT}"},
	{"provider_metrics", "article_available_count", "{INT} NOT NULL DEFAULT 0"},
	{"provider_metrics", "article_missing_count", "{INT} NOT NULL DEFAULT 0"},
	{"indexer_metrics", "unique_hits_count", "{INT} NOT NULL DEFAULT 0"},
	// Per-indexer grab outcomes and NZB download latency. Rows written before
	// this carry 0, which reads as "no samples" rather than a 0% success rate.
	{"indexer_metrics", "grab_success_count", "{INT} NOT NULL DEFAULT 0"},
	{"indexer_metrics", "grab_failure_count", "{INT} NOT NULL DEFAULT 0"},
	{"indexer_metrics", "unique_success_count", "{INT} NOT NULL DEFAULT 0"},
	{"indexer_metrics", "avg_grab_ms", "{REAL} NOT NULL DEFAULT 0.0"},
	// The newznab poster and usenet date of the release, kept so a library
	// replay can still be reported to AvailNZB with something to fingerprint.
	// Rows written before this have neither; a later save fills them in.
	{"library_nzbs", "poster", "{TEXT}"},
	{"library_nzbs", "usenet_date", "{TEXT}"},
	// AirDate of the episode a row holds, YYYY-MM-DD, for releases named
	// by date (daily shows). Empty for everything else. A row with a date
	// and no episode number is offered only to a request for that date.
	{"library_nzbs", "air_date", "{TEXT}"},
	// Random identity of the row's current content, regenerated by every
	// StoreItem write, so the freshness sweep writes back only to the row it
	// verified. Rows written before this keep '' until their next save.
	{"library_nzbs", "row_token", "{TEXT} NOT NULL DEFAULT ''"},
	{"nzb_attempts", "preload", "{INT} NOT NULL DEFAULT 0"},
	{"nzb_attempts", "served_file", "{TEXT}"},
	{"nzb_attempts", "match_type", "{TEXT}"},
	{"nzb_attempts", "indexer_name", "{TEXT}"},
	{"nzb_attempts", "stream_name", "{TEXT}"},
	{"nzb_attempts", "provider_name", "{TEXT}"},
	{"nzb_attempts", "avail_status", "{TEXT}"},
	{"nzb_attempts", "avail_reason", "{TEXT}"},
	{"nzb_attempts", "ttff_ms", "{INT} NOT NULL DEFAULT 0"},
	// AniList id for the entry, keying external anime services (SeaDex). 0
	// means the source published none.
	{"anime_mappings", "anilist_id", "{INT} NOT NULL DEFAULT 0"},
	// MyAnimeList id for the entry, resolving MAL-keyed sources (Simkl anime
	// watchlists) back to the Kitsu entry the anime pipeline runs on. 0 means
	// the source published none.
	{"anime_mappings", "mal_id", "{INT} NOT NULL DEFAULT 0"},
	// Jellyfin favourites, kept on the play-state row so they follow the
	// stream through rename, delete and backend switches. Rows written
	// before this are not favourites.
	{"jellyfin_playstate", "is_favorite", "{INT} NOT NULL DEFAULT 0"},
	// Jellyfin likes (1) and dislikes (0) on the same row; NULL is unrated, which
	// is what every row written before this reads as.
	{"jellyfin_playstate", "likes", "{INT}"},
}

// migratedIndexes are created after the column migrations, since several index
// columns only exist once addedColumns has run.
var migratedIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_library_nzbs_imdb ON library_nzbs(imdb_id)`,
	`CREATE INDEX IF NOT EXISTS idx_library_nzbs_tmdb ON library_nzbs(tmdb_id)`,
	`CREATE INDEX IF NOT EXISTS idx_library_nzbs_tvdb ON library_nzbs(tvdb_id)`,
	`CREATE INDEX IF NOT EXISTS idx_library_nzbs_kitsu ON library_nzbs(kitsu_id)`,
	`CREATE INDEX IF NOT EXISTS idx_library_nzbs_status ON library_nzbs(status)`,
	`CREATE INDEX IF NOT EXISTS idx_library_nzbs_verified ON library_nzbs(last_verified_at)`,
	`CREATE INDEX IF NOT EXISTS idx_anime_mappings_mal ON anime_mappings(mal_id)`,
}

// libraryListingIndex covers every library_nzbs column the listing reads, so
// a listing never touches the table row beyond its first page. It is for
// SQLite alone: there a row is one record with nzb_data in the middle of it,
// and reading any column stored after that blob — status, created_at, the
// ids — walks the blob's overflow pages, megabytes per row, a full table
// read per listing. Postgres keeps large values out of line and the index
// would only risk its row-size limit on a long title or URL.
const libraryListingIndex = `CREATE INDEX IF NOT EXISTS idx_library_nzbs_listing ON library_nzbs(
	status, pinned, last_accessed_at, id, content_type, content_id, season, episode,
	release_title, details_url, indexer_name, size_bytes, created_at, last_verified_at,
	status_reason, imdb_id, tmdb_id, tvdb_id, kitsu_id)`

// addColumn applies one ALTER TABLE ADD COLUMN, tolerating the column already
// existing.
func addColumn(c *connRef, col addedColumn) error {
	d := c.dialect()
	stmt := d.AddColumnSQL(col.table, col.column, d.ExpandDDL(col.decl))
	if _, err := c.Exec(stmt); err != nil && !d.IsDuplicateColumn(err) {
		return fmt.Errorf("migrate %s.%s: %w", col.table, col.column, err)
	}
	return nil
}

func initSchema(c *connRef) error {
	d := c.dialect()
	for _, stmt := range []string{
		kvSchema,
		nzbAttemptsSchema,
		nzbAttemptsIndexTried,
		nzbAttemptsIndexContent,
		providerMetricsSchema,
		providerMetricsIndexTime,
		providerMetricsIndexName,
		indexerMetricsSchema,
		indexerMetricsIndexTime,
		indexerMetricsIndexName,
		performanceMetricsSchema,
		performanceMetricsIndexTime,
		performanceMetricsIndexType,
		streamApiSamplesSchema,
		streamApiSamplesIndexTime,
		playbackTtffSamplesSchema,
		playbackTtffSamplesIndexTime,
		libraryNZBsSchema,
		libraryNZBsIndexContent,
		libraryNZBsIndexAccessed,
		libraryBlueprintsSchema,
		exportNodesSchema,
		exportNodesIndexParentName,
		exportNodesIndexItem,
		badReleasesSchema,
		badReleasesIndexExpires,
		searchDiagnosticsSchema,
		searchDiagnosticsIndexCreated,
		searchDiagnosticsIndexContent,
		animeMappingsSchema,
		metadataCacheSchema,
		metadataCacheIndexExpires,
		metadataCacheIndexFetched,
		jellyfinPlaystateSchema,
		jellyfinPlaystateIndexPlayed,
		jellyfinUserConfigSchema,
	} {
		if _, err := c.Exec(d.ExpandDDL(stmt)); err != nil {
			return fmt.Errorf("schema: %w", err)
		}
	}
	for _, col := range addedColumns {
		if err := addColumn(c, col); err != nil {
			return err
		}
	}
	for _, stmt := range migratedIndexes {
		if _, err := c.Exec(stmt); err != nil {
			return fmt.Errorf("schema index: %w", err)
		}
	}
	if d.Name() == BackendSQLite {
		if _, err := c.Exec(libraryListingIndex); err != nil {
			return fmt.Errorf("create library listing index: %w", err)
		}
	}
	for _, stmt := range []string{nzbAttemptsIndexStream, nzbAttemptsIndexProvider, nzbAttemptsIndexIndexer} {
		if _, err := c.Exec(stmt); err != nil {
			return fmt.Errorf("schema: %w", err)
		}
	}
	return nil
}

func tableExists(c *connRef, table string) (bool, error) {
	query, args := c.dialect().TableExistsQuery(table)
	rows, err := c.Query(query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if rows.Next() {
		return true, rows.Err()
	}
	return false, rows.Err()
}

func tableColumns(c *connRef, table string) (map[string]struct{}, error) {
	query, args := c.dialect().TableColumnsQuery(table)
	rows, err := c.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		cols[name] = struct{}{}
	}
	return cols, rows.Err()
}
