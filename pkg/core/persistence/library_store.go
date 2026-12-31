package persistence

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Library release status lifecycle: items are stored 'pending' as soon as the
// NZB and blueprint are known, then marked 'good' (validated / sustained play)
// or 'bad' (definitive article hole / corruption) once a verdict exists.
const (
	LibraryStatusPending = "pending"
	LibraryStatusGood    = "good"
	LibraryStatusBad     = "bad"
)

type LibraryItem struct {
	ID          string `json:"id"`
	ContentType string `json:"content_type"`
	ContentID   string `json:"content_id"`
	// Per-scheme content ids, stored so the item is reachable by any of them.
	ImdbID  string `json:"imdb_id,omitempty"`
	TmdbID  string `json:"tmdb_id,omitempty"`
	TvdbID  string `json:"tvdb_id,omitempty"`
	KitsuID string `json:"kitsu_id,omitempty"`

	Season       int    `json:"season"`
	Episode      int    `json:"episode"`
	ReleaseTitle string `json:"release_title"`
	DetailsURL   string `json:"details_url"`
	IndexerName  string `json:"indexer_name"`
	SizeBytes    int64  `json:"size_bytes"`
	NZBData      []byte `json:"-"`
	// NZBSizeBytes is the stored (compressed) NZB payload size. Listing queries
	// populate it via length(nzb_data) WITHOUT loading the blob, so "has NZB"
	// checks work on listings where NZBData is intentionally not fetched.
	NZBSizeBytes   int64     `json:"nzb_size_bytes,omitempty"`
	BlueprintJSON  string    `json:"blueprint_json,omitempty"`
	MediaFileName  string    `json:"media_file_name,omitempty"`
	MediaFileSize  int64     `json:"media_file_size,omitempty"`
	MediaCapsJSON  string    `json:"media_caps_json,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	LastAccessedAt time.Time `json:"last_accessed_at"`
	LastVerifiedAt time.Time `json:"last_verified_at"`
	Pinned         bool      `json:"pinned"`
	Status         string    `json:"status"`
	StatusReason   string    `json:"status_reason,omitempty"`
	// MissingSince is when the release's articles were first found missing,
	// zero while they are not. Set by GetItem, StaleItems and the candidate
	// lookups, not by listings.
	MissingSince time.Time `json:"-"`

	// Poster and UsenetDate are the newznab attributes of the release as the
	// indexer reported them. They are stored so a replay served from the
	// library still has the pair AvailNZB fingerprints from — a library item
	// usually wins the variant merge, and without these a re-watch would
	// report with nothing to match against a Warden list.
	Poster     string `json:"poster,omitempty"`
	UsenetDate string `json:"usenet_date,omitempty"`
	// AirDate is the episode's air date (YYYY-MM-DD) for a release named by
	// it, "" otherwise. See the schema note on library_nzbs.air_date.
	AirDate string `json:"air_date,omitempty"`

	// Indexed capability fields (informational / filtering / ranking only).
	VideoCodec  string `json:"video_codec,omitempty"`
	Height      int    `json:"height,omitempty"`
	BitDepth    int    `json:"bit_depth,omitempty"`
	HDR         string `json:"hdr,omitempty"`
	DolbyVision bool   `json:"dolby_vision,omitempty"`
	AudioCodec  string `json:"audio_codec,omitempty"`

	// Exported is set by listings: a file on the NFS export (a download
	// client's folder or an *arr's) aliases this row. Never stored.
	Exported bool `json:"exported,omitempty"`

	// StaleItems snapshot identity for conditional sweep writeback: the
	// database generation the row was read in, its row_token as read, and its
	// stored last_verified_at exactly as read (not clamped like LastVerifiedAt).
	snapshotGen      int64
	snapshotToken    string
	snapshotVerified int64
	snapshotMissing  int64
}

// MissingConfirmDelay is how long after a release's articles were first found
// missing the check that may remove it runs. Long enough for a provider fault
// to pass, short enough that a dead file does not linger.
const MissingConfirmDelay = 6 * time.Hour

type LibraryStats struct {
	TotalItems      int64 `json:"total_items"`
	TotalNZBBytes   int64 `json:"total_nzb_bytes"`
	TotalMediaBytes int64 `json:"total_media_bytes"`
	TotalSizeBytes  int64 `json:"total_size_bytes"`
	PinnedItems     int64 `json:"pinned_items"`
	GoodItems       int64 `json:"good_items"`
	PendingItems    int64 `json:"pending_items"`
	BadItems        int64 `json:"bad_items"`
	ExportedItems   int64 `json:"exported_items"`
	// QuotaItems and QuotaNZBBytes are what the quota measures: the rows it
	// may evict, so neither pinned nor exported ones.
	QuotaItems    int64 `json:"quota_items"`
	QuotaNZBBytes int64 `json:"quota_nzb_bytes"`
	// MissingReleases counts releases (NZBs, not files) found missing and
	// awaiting confirmation, out of Releases not marked bad.
	MissingReleases int64 `json:"missing_releases"`
	Releases        int64 `json:"releases"`
}

// RemovalHeld reports whether so many releases went missing together that a
// provider fault is likelier than takedowns, in which case none is removed.
func (st LibraryStats) RemovalHeld() bool { return tooManyMissing(st.MissingReleases, st.Releases) }

// tooManyMissing is five releases or more making up over a fifth of the
// library. Fewer than five can be one bad night of takedowns in a small one.
func tooManyMissing(missing, total int64) bool { return missing >= 5 && missing*5 > total }

// ErrLibraryItemExported refuses an unforced delete of a row a file on the
// NFS export still aliases: the *arr imported that file, and deleting the row
// makes it vanish from the *arr's library.
var ErrLibraryItemExported = errors.New("library item is exported over NFS")

type LibraryStore struct {
	db  *connRef // shared read handle
	wdb *connRef // write handle
	mu  sync.RWMutex
	mgr *StateManager // database generation and guarded writes (dbGen, execIfGen)

	// quotaHolds counts the imports in progress (HoldQuota); heldQuota is the
	// last enforcement they put off. Both are guarded by mu.
	quotaHolds int
	heldQuota  *quotaLimits
}

type quotaLimits struct{ maxItems, maxSizeMB int }

func NewLibraryStore(mgr *StateManager, db, wdb *connRef) *LibraryStore {
	return &LibraryStore{db: db, wdb: wdb, mgr: mgr}
}

// newRowToken returns a fresh random identity for a row's content.
func newRowToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func compressNZB(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func DecompressNZB(compressed []byte) ([]byte, error) {
	if len(compressed) == 0 {
		return nil, nil
	}
	gr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	return io.ReadAll(gr)
}

func buildLibraryItemID(contentType, contentID string, season, episode int, releaseTitle string) string {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	contentID = strings.ToLower(strings.TrimSpace(contentID))
	releaseTitle = strings.TrimSpace(releaseTitle)
	if season <= 0 && episode <= 0 {
		return fmt.Sprintf("%s:%s:%s", contentType, contentID, releaseTitle)
	}
	return fmt.Sprintf("%s:%s:%d:%d:%s", contentType, contentID, season, episode, releaseTitle)
}

func (ls *LibraryStore) StoreItem(item *LibraryItem) error {
	if ls == nil || ls.db == nil || item == nil {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()

	item.ContentType = strings.ToLower(strings.TrimSpace(item.ContentType))
	item.ContentID = strings.ToLower(strings.TrimSpace(item.ContentID))
	item.ImdbID = strings.ToLower(strings.TrimSpace(item.ImdbID))
	item.TmdbID = strings.ToLower(strings.TrimSpace(item.TmdbID))
	item.TvdbID = strings.ToLower(strings.TrimSpace(item.TvdbID))
	item.KitsuID = strings.ToLower(strings.TrimSpace(item.KitsuID))
	if item.ID == "" {
		item.ID = buildLibraryItemID(item.ContentType, item.ContentID, item.Season, item.Episode, item.ReleaseTitle)
	}
	now := time.Now().Unix()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Unix(now, 0)
	}
	if item.LastAccessedAt.IsZero() {
		item.LastAccessedAt = time.Unix(now, 0)
	}

	compressedNZB, err := compressNZB(item.NZBData)
	if err != nil {
		return fmt.Errorf("compress nzb data: %w", err)
	}

	rowToken, err := newRowToken()
	if err != nil {
		return fmt.Errorf("row token: %w", err)
	}

	tx, err := ls.wdb.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	pinnedInt := boolToInt(item.Pinned)

	// Status defaults to pending; a re-save can promote to good/bad but a later
	// pending save must never downgrade an existing verdict.
	status := strings.ToLower(strings.TrimSpace(item.Status))
	if status == "" {
		status = LibraryStatusPending
	}
	res, err := tx.Exec(`
		INSERT INTO library_nzbs (
			id, content_type, content_id, imdb_id, tmdb_id, tvdb_id, kitsu_id, season, episode, release_title, details_url, indexer_name, size_bytes, nzb_data, created_at, last_accessed_at, last_verified_at, pinned, status, status_reason, poster, usenet_date, air_date, row_token
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			imdb_id = CASE WHEN excluded.imdb_id != '' THEN excluded.imdb_id ELSE library_nzbs.imdb_id END,
			tmdb_id = CASE WHEN excluded.tmdb_id != '' THEN excluded.tmdb_id ELSE library_nzbs.tmdb_id END,
			tvdb_id = CASE WHEN excluded.tvdb_id != '' THEN excluded.tvdb_id ELSE library_nzbs.tvdb_id END,
			kitsu_id = CASE WHEN excluded.kitsu_id != '' THEN excluded.kitsu_id ELSE library_nzbs.kitsu_id END,
			release_title = excluded.release_title,
			details_url = excluded.details_url,
			indexer_name = excluded.indexer_name,
			size_bytes = excluded.size_bytes,
			nzb_data = CASE WHEN length(excluded.nzb_data) > 0 THEN excluded.nzb_data ELSE library_nzbs.nzb_data END,
			last_accessed_at = excluded.last_accessed_at,
			last_verified_at = excluded.last_verified_at,
			pinned = CASE WHEN excluded.pinned = 1 THEN 1 ELSE library_nzbs.pinned END,
			status = CASE WHEN excluded.status IN ('good','bad') THEN excluded.status ELSE library_nzbs.status END,
			status_reason = CASE WHEN excluded.status IN ('good','bad') THEN excluded.status_reason ELSE library_nzbs.status_reason END,
			poster = CASE WHEN excluded.poster != '' AND excluded.usenet_date != '' THEN excluded.poster ELSE library_nzbs.poster END,
			usenet_date = CASE WHEN excluded.poster != '' AND excluded.usenet_date != '' THEN excluded.usenet_date ELSE library_nzbs.usenet_date END,
			air_date = CASE WHEN excluded.air_date != '' THEN excluded.air_date ELSE library_nzbs.air_date END,
			missing_since = CASE WHEN excluded.status = 'good' OR (length(excluded.nzb_data) > 0 AND excluded.nzb_data != library_nzbs.nzb_data) THEN 0 ELSE library_nzbs.missing_since END,
			row_token = excluded.row_token
	`,
		item.ID, item.ContentType, item.ContentID, item.ImdbID, item.TmdbID, item.TvdbID, item.KitsuID,
		item.Season, item.Episode, item.ReleaseTitle, item.DetailsURL, item.IndexerName, item.SizeBytes,
		compressedNZB, item.CreatedAt.Unix(), item.LastAccessedAt.Unix(), now, pinnedInt, status, item.StatusReason,
		item.Poster, item.UsenetDate, item.AirDate, rowToken,
	)
	if err != nil {
		return fmt.Errorf("insert library_nzbs: %w", err)
	}
	_ = res

	hasBlueprintRow := item.BlueprintJSON != "" || item.MediaCapsJSON != "" ||
		item.MediaFileName != "" || item.VideoCodec != "" || item.Height > 0 ||
		item.BitDepth > 0 || item.HDR != "" || item.DolbyVision || item.AudioCodec != ""
	if hasBlueprintRow {
		dvInt := boolToInt(item.DolbyVision)
		_, err = tx.Exec(`
			INSERT INTO library_blueprints (
				nzb_id, blueprint_json, media_file_name, media_file_size, media_caps_json,
				video_codec, height, bit_depth, hdr, dolby_vision, audio_codec, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(nzb_id) DO UPDATE SET
				blueprint_json = excluded.blueprint_json,
				media_file_name = excluded.media_file_name,
				media_file_size = excluded.media_file_size,
				media_caps_json = CASE WHEN length(excluded.media_caps_json) > 0 THEN excluded.media_caps_json ELSE library_blueprints.media_caps_json END,
				video_codec = CASE WHEN excluded.video_codec != '' THEN excluded.video_codec ELSE library_blueprints.video_codec END,
				height = CASE WHEN excluded.height > 0 THEN excluded.height ELSE library_blueprints.height END,
				bit_depth = CASE WHEN excluded.bit_depth > 0 THEN excluded.bit_depth ELSE library_blueprints.bit_depth END,
				hdr = CASE WHEN excluded.hdr != '' THEN excluded.hdr ELSE library_blueprints.hdr END,
				dolby_vision = CASE WHEN excluded.dolby_vision = 1 THEN 1 ELSE library_blueprints.dolby_vision END,
				audio_codec = CASE WHEN excluded.audio_codec != '' THEN excluded.audio_codec ELSE library_blueprints.audio_codec END
		`, item.ID, item.BlueprintJSON, item.MediaFileName, item.MediaFileSize, item.MediaCapsJSON,
			item.VideoCodec, item.Height, item.BitDepth, item.HDR, dvInt, item.AudioCodec, item.CreatedAt.Unix())
		if err != nil {
			return fmt.Errorf("insert library_blueprints: %w", err)
		}
	}

	return tx.Commit()
}

// candidatesSelectSQL selects every candidate column joined with its blueprint.
// The WHERE clause and ORDER are appended by the query helpers.
const candidatesSelectSQL = `
	SELECT n.id, n.content_type, n.content_id, n.imdb_id, n.tmdb_id, n.tvdb_id, n.kitsu_id,
	       n.season, n.episode, n.release_title, n.details_url, n.indexer_name, n.size_bytes,
	       n.nzb_data, n.created_at, n.last_accessed_at, n.last_verified_at, n.pinned,
	       n.status, n.status_reason, n.poster, n.usenet_date, COALESCE(n.air_date, ''),
	       b.blueprint_json, b.media_file_name, b.media_file_size, b.media_caps_json,
	       b.video_codec, b.height, b.bit_depth, b.hdr, b.dolby_vision, b.audio_codec,
	       n.row_token, n.missing_since
	FROM library_nzbs n
	LEFT JOIN library_blueprints b ON n.id = b.nzb_id
	WHERE `

// GetCandidates returns cached releases for a single content id (back-compat).
func (ls *LibraryStore) GetCandidates(contentType, contentID string, season, episode int, airDate string) ([]*LibraryItem, error) {
	contentID = strings.ToLower(strings.TrimSpace(contentID))
	if contentID == "" {
		return nil, nil
	}
	return ls.queryCandidates(contentType, "n.content_id = ?", []any{contentID}, season, episode, airDate)
}

// GetCandidatesByIDs returns cached releases reachable by ANY of the supplied
// per-scheme content ids, so a request addressed by a different id scheme than
// the one under which the item was originally stored still hits. Rows written
// before the multi-id migration carry only content_id, which is also matched.
func (ls *LibraryStore) GetCandidatesByIDs(contentType, imdb, tmdb, tvdb, kitsu string, season, episode int, airDate string) ([]*LibraryItem, error) {
	var ors []string
	var args []any
	addCol := func(col, val string) {
		val = strings.ToLower(strings.TrimSpace(val))
		if val == "" {
			return
		}
		ors = append(ors, "n."+col+" = ?")
		args = append(args, val)
	}
	addCol("imdb_id", imdb)
	addCol("tmdb_id", tmdb)
	addCol("tvdb_id", tvdb)
	addCol("kitsu_id", kitsu)
	// Back-compat: legacy rows only populated content_id (the canonical id), so
	// match it against every provided id too.
	for _, v := range []string{imdb, tmdb, tvdb, kitsu} {
		v = strings.ToLower(strings.TrimSpace(v))
		if v != "" {
			ors = append(ors, "n.content_id = ?")
			args = append(args, v)
		}
	}
	if len(ors) == 0 {
		return nil, nil
	}
	return ls.queryCandidates(contentType, strings.Join(ors, " OR "), args, season, episode, airDate)
}

func (ls *LibraryStore) queryCandidates(contentType, idWhere string, idArgs []any, season, episode int, airDate string) ([]*LibraryItem, error) {
	if ls == nil || ls.db == nil {
		return nil, nil
	}
	ls.mu.RLock()
	defer ls.mu.RUnlock()

	contentType = strings.ToLower(strings.TrimSpace(contentType))
	// Bad releases stay stored (visible in the Library UI) but are never offered
	// as playback candidates.
	// Nor is one whose articles were found missing, until a check clears it.
	query := candidatesSelectSQL + "n.status != 'bad' AND n.missing_since = 0 AND n.content_type = ? AND (" + idWhere + ")"
	args := append([]any{contentType}, idArgs...)
	if contentType == "series" {
		if airDate = strings.TrimSpace(airDate); airDate != "" && (season > 0 || episode > 0) {
			// A request for an air date that also knows its episode: rows
			// filed under that date, plus rows with no date that the
			// episode rules below admit.
			query += " AND (n.air_date = ? OR COALESCE(n.air_date, '') = '')"
			args = append(args, airDate)
		} else if airDate != "" {
			// A date and nothing else: only rows filed under that date. A
			// numbered row of the same show says nothing about the day.
			query += " AND n.air_date = ?"
			args = append(args, airDate)
		} else {
			// A row filed only by air date says nothing about an episode
			// asked for by number; without this it would match every one.
			query += " AND NOT (COALESCE(n.air_date, '') <> '' AND n.episode = 0)"
		}
		if season > 0 {
			query += " AND (n.season = ? OR n.season = 0)"
			args = append(args, season)
		}
		if episode > 0 {
			query += " AND (n.episode = ? OR n.episode = 0)"
			args = append(args, episode)
		}
	}
	query += " ORDER BY n.pinned DESC, n.last_accessed_at DESC"

	rows, err := ls.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []*LibraryItem
	for rows.Next() {
		item, err := scanCandidateRow(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func scanCandidateRow(rows *sql.Rows) (*LibraryItem, error) {
	var item LibraryItem
	var createdUnix, accessedUnix, verifiedUnix, missingUnix int64
	var pinnedInt int
	var compressedNZB []byte
	var imdbID, tmdbID, tvdbID, kitsuID, statusStr, statusReason sql.NullString
	var poster, usenetDate sql.NullString
	var airDate string
	var bpJSON, mediaName, capsJSON, videoCodec, hdr, audioCodec sql.NullString
	var mediaSize, height, bitDepth sql.NullInt64
	var dolbyVision sql.NullInt64

	if err := rows.Scan(
		&item.ID, &item.ContentType, &item.ContentID, &imdbID, &tmdbID, &tvdbID, &kitsuID,
		&item.Season, &item.Episode, &item.ReleaseTitle, &item.DetailsURL, &item.IndexerName, &item.SizeBytes,
		&compressedNZB, &createdUnix, &accessedUnix, &verifiedUnix, &pinnedInt,
		&statusStr, &statusReason, &poster, &usenetDate, &airDate,
		&bpJSON, &mediaName, &mediaSize, &capsJSON,
		&videoCodec, &height, &bitDepth, &hdr, &dolbyVision, &audioCodec,
		&item.snapshotToken, &missingUnix,
	); err != nil {
		return nil, err
	}
	item.Status = statusStr.String
	item.StatusReason = statusReason.String
	item.Poster = poster.String
	item.UsenetDate = usenetDate.String
	item.AirDate = airDate
	item.CreatedAt = time.Unix(createdUnix, 0)
	item.LastAccessedAt = time.Unix(accessedUnix, 0)
	if verifiedUnix > 0 {
		item.LastVerifiedAt = time.Unix(verifiedUnix, 0)
	}
	item.snapshotVerified = verifiedUnix
	item.snapshotMissing = missingUnix
	if missingUnix > 0 {
		item.MissingSince = time.Unix(missingUnix, 0)
	}
	item.Pinned = pinnedInt == 1
	item.ImdbID = imdbID.String
	item.TmdbID = tmdbID.String
	item.TvdbID = tvdbID.String
	item.KitsuID = kitsuID.String
	if bpJSON.Valid {
		item.BlueprintJSON = bpJSON.String
	}
	if mediaName.Valid {
		item.MediaFileName = mediaName.String
	}
	if mediaSize.Valid {
		item.MediaFileSize = mediaSize.Int64
	}
	if capsJSON.Valid {
		item.MediaCapsJSON = capsJSON.String
	}
	item.VideoCodec = videoCodec.String
	item.Height = int(height.Int64)
	item.BitDepth = int(bitDepth.Int64)
	item.HDR = hdr.String
	item.DolbyVision = dolbyVision.Int64 == 1
	item.AudioCodec = audioCodec.String
	if len(compressedNZB) > 0 {
		if decompressed, err := DecompressNZB(compressedNZB); err == nil {
			item.NZBData = decompressed
		}
	}
	return &item, nil
}

// GetItem returns a single library item by id, including its decompressed NZB
// payload, or nil when not found.
func (ls *LibraryStore) GetItem(id string) (*LibraryItem, error) {
	if ls == nil || ls.db == nil || strings.TrimSpace(id) == "" {
		return nil, nil
	}
	ls.mu.RLock()
	defer ls.mu.RUnlock()

	rows, err := ls.db.Query(candidatesSelectSQL+"n.id = ?", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	return scanCandidateRow(rows)
}

// markStatusWhere applies a status verdict to all rows matching the WHERE
// clause. A good verdict also refreshes last_verified_at: sustained playback is
// proof the articles exist, so the freshness sweep need not re-check soon and
// an earlier missing mark is void.
func (ls *LibraryStore) markStatusWhere(where, status, reason string, matchArg any) {
	if ls == nil || ls.db == nil {
		return
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if status == LibraryStatusGood {
		_, _ = ls.wdb.Exec(`UPDATE library_nzbs SET status = ?, status_reason = ?, last_verified_at = ?, missing_since = 0 WHERE `+where, status, reason, time.Now().Unix(), matchArg)
		return
	}
	_, _ = ls.wdb.Exec(`UPDATE library_nzbs SET status = ?, status_reason = ? WHERE `+where, status, reason, matchArg)
}

// MarkStatus sets the status verdict (good/bad/pending) with a reason on one item.
func (ls *LibraryStore) MarkStatus(id, status, reason string) {
	if id == "" {
		return
	}
	ls.markStatusWhere("id = ?", status, reason, id)
}

// MarkStatusByDetailsURL sets the status verdict on every item with the given
// details URL. A bad verdict leaves rows marked missing alone: those are for
// the freshness sweep to confirm (see MarkExportedMissing).
func (ls *LibraryStore) MarkStatusByDetailsURL(detailsURL, status, reason string) {
	detailsURL = strings.TrimSpace(detailsURL)
	if detailsURL == "" {
		return
	}
	ls.markStatusWhere("details_url = ?"+unlessMissing(status), status, reason, detailsURL)
}

// MarkStatusByTitle sets the status verdict on every item with the given
// release title, with the same exception as MarkStatusByDetailsURL.
func (ls *LibraryStore) MarkStatusByTitle(title, status, reason string) {
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	ls.markStatusWhere("release_title = ?"+unlessMissing(status), status, reason, title)
}

func unlessMissing(status string) string {
	if status == LibraryStatusBad {
		return " AND missing_since = 0"
	}
	return ""
}

// MarkMissing records that a read found the row's articles gone. False when
// that was already known, or the row is bad or no longer there.
func (ls *LibraryStore) MarkMissing(id string) (bool, error) {
	n, err := ls.markMissingWhere("id = ?", id)
	return n > 0, err
}

// MarkExportedMissing is MarkMissing for the exported rows of a release that
// failed to play, found by details URL or title; either may be empty. A file
// on the export is not taken away over one failed play.
func (ls *LibraryStore) MarkExportedMissing(detailsURL, title string) (int64, error) {
	return ls.markMissingWhere(`((details_url = ? AND details_url != '') OR (release_title = ? AND release_title != '')) AND id IN (`+exportedIDsSQL+`)`,
		strings.TrimSpace(detailsURL), strings.TrimSpace(title))
}

func (ls *LibraryStore) markMissingWhere(where string, args ...any) (int64, error) {
	if ls == nil || ls.db == nil {
		return 0, nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	res, err := ls.wdb.Exec(`UPDATE library_nzbs SET missing_since = ? WHERE missing_since = 0 AND status != 'bad' AND `+where, append([]any{time.Now().Unix()}, args...)...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RecheckSiblings makes the other files of every release marked missing due
// for a check now, and returns how many there were. The files of a pack are
// separate rows holding the same NZB, and a takedown rarely spares the rest.
// Files checked since the mark was made are left alone.
func (ls *LibraryStore) RecheckSiblings() (int64, error) {
	if ls == nil || ls.db == nil {
		return 0, nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	res, err := ls.wdb.Exec(`UPDATE library_nzbs SET last_verified_at = 0
		WHERE missing_since = 0 AND status != 'bad' AND last_verified_at != 0 AND length(nzb_data) > 0 AND EXISTS (
			SELECT 1 FROM library_nzbs m WHERE m.missing_since > library_nzbs.last_verified_at AND m.status != 'bad'
			AND m.content_type = library_nzbs.content_type AND m.content_id = library_nzbs.content_id
			AND length(m.nzb_data) = length(library_nzbs.nzb_data) AND m.nzb_data = library_nzbs.nzb_data)`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TooManyMissing reports whether removal is held; see LibraryStats.RemovalHeld.
func (ls *LibraryStore) TooManyMissing() (held bool, missing, total int64, err error) {
	if ls == nil || ls.db == nil {
		return false, 0, 0, nil
	}
	ls.mu.RLock()
	defer ls.mu.RUnlock()
	missing, total, err = ls.missingReleasesLocked()
	return tooManyMissing(missing, total), missing, total, err
}

// missingReleasesLocked counts releases rather than rows, so one pack taken
// down counts once. An NZB is told apart by its title's content id and its
// stored size, which needs no blob read. The caller must hold ls.mu.
func (ls *LibraryStore) missingReleasesLocked() (missing, total int64, err error) {
	const release = `content_id || ':' || CAST(length(nzb_data) AS TEXT)`
	err = ls.db.QueryRow(`SELECT COUNT(DISTINCT CASE WHEN missing_since > 0 THEN `+release+` END), COUNT(DISTINCT `+release+`) FROM library_nzbs WHERE status != 'bad'`).Scan(&missing, &total)
	return missing, total, err
}

// StaleItems returns up to limit items due for the background freshness sweep,
// oldest check first, including their NZBData: those last verified before
// `before`, and those found missing at least MissingConfirmDelay ago.
func (ls *LibraryStore) StaleItems(before time.Time, limit int) ([]*LibraryItem, error) {
	if ls == nil || ls.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	ls.mu.RLock()
	defer ls.mu.RUnlock()
	// Sampled before the select and not held across it: a Reopen during the
	// query leaves the rows with a superseded generation, which the guarded
	// writeback drops.
	gen := ls.mgr.dbGen()

	query := candidatesSelectSQL + "n.status != 'bad' AND ((n.missing_since = 0 AND n.last_verified_at < ?) OR (n.missing_since > 0 AND n.missing_since <= ?)) ORDER BY n.last_verified_at ASC LIMIT ?"
	rows, err := ls.db.Query(query, before.Unix(), time.Now().Add(-MissingConfirmDelay).Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []*LibraryItem
	for rows.Next() {
		item, err := scanCandidateRow(rows)
		if err != nil {
			return nil, err
		}
		item.snapshotGen = gen
		items = append(items, item)
	}
	return items, rows.Err()
}

// MarkVerifiedIfSnapshot refreshes the freshness timestamp only if the row still
// is the snapshot StaleItems returned. applied=false with a nil error means the
// row was replaced, marked missing or bad, or deleted meanwhile, or the database was
// switched or closed, so the caller's verdict is stale and was discarded.
func (ls *LibraryStore) MarkVerifiedIfSnapshot(item *LibraryItem, t time.Time) (applied bool, err error) {
	return ls.updateIfSnapshot(item, "last_verified_at = ?, missing_since = 0", t.Unix())
}

// MarkMissingIfSnapshot is MarkVerifiedIfSnapshot for articles found missing
// but not confirmed. On a row already marked it starts the wait again.
func (ls *LibraryStore) MarkMissingIfSnapshot(item *LibraryItem, t time.Time) (applied bool, err error) {
	return ls.updateIfSnapshot(item, "missing_since = ?", t.Unix())
}

// MarkBadIfSnapshot is MarkVerifiedIfSnapshot for a confirmed-unavailable verdict.
func (ls *LibraryStore) MarkBadIfSnapshot(item *LibraryItem, reason string) (applied bool, err error) {
	return ls.updateIfSnapshot(item, "status = 'bad', missing_since = 0, status_reason = ?", reason)
}

// updateIfSnapshot is one atomic compare-and-update. Generation: same database.
// id: same row. row_token: same NZB; every StoreItem draws a new one, so a
// replaced, deleted-and-recreated or re-imported row never matches. last_verified_at
// as read: nobody verified the row since (playback's good-mark advances it
// without touching the token). missing_since as read: no read failed on it
// since. Eligibility: still not bad.
func (ls *LibraryStore) updateIfSnapshot(item *LibraryItem, set string, arg any) (bool, error) {
	if ls == nil || ls.db == nil || item == nil || item.ID == "" {
		return false, nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.mgr.execIfGen(item.snapshotGen,
		`UPDATE library_nzbs SET `+set+` WHERE id = ? AND row_token = ? AND last_verified_at = ? AND missing_since = ? AND status != 'bad'`,
		arg, item.ID, item.snapshotToken, item.snapshotVerified, item.snapshotMissing)
}

// SetMediaFile records the media file's name and exact size on a row that
// was stored before they were known (rows saved before the columns existed
// carry a size of 0). The export reports this size to clients, and a client
// that is told the release size instead reads past the real end of the
// file looking for a Matroska index that is not there.
func (ls *LibraryStore) SetMediaFile(id, name string, size int64) error {
	if ls == nil || ls.db == nil || id == "" || size <= 0 {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	res, err := ls.wdb.Exec(`UPDATE library_blueprints SET media_file_name = ?, media_file_size = ? WHERE nzb_id = ?`, name, size, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// A row with no blueprint yet: keep the size somewhere a listing
		// reads from, with an empty plan the replay path treats as absent.
		_, err = ls.wdb.Exec(`INSERT INTO library_blueprints (nzb_id, blueprint_json, media_file_name, media_file_size, created_at) VALUES (?, '', ?, ?, ?)`, id, name, size, time.Now().Unix())
	}
	return err
}

func (ls *LibraryStore) TouchItem(id string) {
	if ls == nil || ls.db == nil || id == "" {
		return
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	_, _ = ls.wdb.Exec(`UPDATE library_nzbs SET last_accessed_at = ? WHERE id = ?`, time.Now().Unix(), id)
}

// Library listing page bounds: a limit of zero or less means the default,
// anything above the maximum is cut to it.
const (
	LibraryPageDefault = 50
	LibraryPageMax     = 200
)

// ClampLibraryPage returns the offset and limit GetFilteredItems actually
// uses for the requested ones, so a caller can report the page it got.
func ClampLibraryPage(offset, limit int) (int, int) {
	if limit <= 0 {
		limit = LibraryPageDefault
	}
	if limit > LibraryPageMax {
		limit = LibraryPageMax
	}
	if offset < 0 {
		offset = 0
	}
	return offset, limit
}

func (ls *LibraryStore) GetFilteredItems(search, contentType string, pinnedOnly bool, statusFilter string, offset, limit int) ([]*LibraryItem, int, error) {
	if ls == nil || ls.db == nil {
		return nil, 0, nil
	}
	ls.mu.RLock()
	defer ls.mu.RUnlock()

	search = strings.TrimSpace(search)
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	statusFilter = strings.ToLower(strings.TrimSpace(statusFilter))

	whereClauses := []string{"1=1"}
	var args []any

	if contentType != "" && contentType != "all" {
		whereClauses = append(whereClauses, "n.content_type = ?")
		args = append(args, contentType)
	}
	if pinnedOnly {
		whereClauses = append(whereClauses, "n.pinned = 1")
	}
	switch statusFilter {
	case "", "all":
		// no status restriction
	case LibraryStatusGood, LibraryStatusBad, LibraryStatusPending:
		whereClauses = append(whereClauses, "n.status = ?")
		args = append(args, statusFilter)
	}
	if search != "" {
		likePattern := "%" + strings.ToLower(search) + "%"
		whereClauses = append(whereClauses, "(LOWER(n.release_title) LIKE ? OR LOWER(n.content_id) LIKE ? OR LOWER(n.indexer_name) LIKE ?)")
		args = append(args, likePattern, likePattern, likePattern)
	}

	whereSQL := strings.Join(whereClauses, " AND ")

	countQuery := "SELECT COUNT(*) FROM library_nzbs n WHERE " + whereSQL
	var total int
	if err := ls.db.QueryRow(countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	offset, limit = ClampLibraryPage(offset, limit)

	query := `
		SELECT n.id, n.content_type, n.content_id, n.season, n.episode, n.release_title,
		       n.details_url, n.indexer_name, n.size_bytes, COALESCE(length(n.nzb_data), 0), n.created_at,
		       n.last_accessed_at, n.last_verified_at, n.pinned, n.status, n.status_reason,
		       b.blueprint_json, b.media_file_name, b.media_file_size,
		       b.video_codec, b.height, b.bit_depth, b.hdr, b.dolby_vision, b.audio_codec,
		       COALESCE(n.imdb_id, ''), COALESCE(n.tmdb_id, ''), COALESCE(n.tvdb_id, ''), COALESCE(n.kitsu_id, ''),
		       CASE WHEN EXISTS (SELECT 1 FROM export_nodes e WHERE e.item_id = n.id) THEN 1 ELSE 0 END
		FROM library_nzbs n
		LEFT JOIN library_blueprints b ON n.id = b.nzb_id
		WHERE ` + whereSQL + `
		ORDER BY n.pinned DESC, n.last_accessed_at DESC
		LIMIT ? OFFSET ?
	`
	queryArgs := append(append([]any(nil), args...), limit, offset)

	rows, err := ls.db.Query(query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []*LibraryItem
	for rows.Next() {
		var item LibraryItem
		var createdUnix, accessedUnix, verifiedUnix int64
		var pinnedInt, exportedInt int
		var statusStr, statusReason sql.NullString
		var bpJSON, mediaName, videoCodec, hdr, audioCodec sql.NullString
		var mediaSize, height, bitDepth, dolbyVision sql.NullInt64

		err := rows.Scan(
			&item.ID, &item.ContentType, &item.ContentID, &item.Season, &item.Episode,
			&item.ReleaseTitle, &item.DetailsURL, &item.IndexerName, &item.SizeBytes, &item.NZBSizeBytes,
			&createdUnix, &accessedUnix, &verifiedUnix, &pinnedInt, &statusStr, &statusReason,
			&bpJSON, &mediaName, &mediaSize,
			&videoCodec, &height, &bitDepth, &hdr, &dolbyVision, &audioCodec,
			&item.ImdbID, &item.TmdbID, &item.TvdbID, &item.KitsuID, &exportedInt,
		)
		if err != nil {
			return nil, 0, err
		}
		item.Exported = exportedInt == 1
		item.CreatedAt = time.Unix(createdUnix, 0)
		item.LastAccessedAt = time.Unix(accessedUnix, 0)
		if verifiedUnix > 0 {
			item.LastVerifiedAt = time.Unix(verifiedUnix, 0)
		}
		item.Pinned = pinnedInt == 1
		item.Status = statusStr.String
		item.StatusReason = statusReason.String
		if bpJSON.Valid {
			item.BlueprintJSON = bpJSON.String
		}
		if mediaName.Valid {
			item.MediaFileName = mediaName.String
		}
		if mediaSize.Valid {
			item.MediaFileSize = mediaSize.Int64
		}
		item.VideoCodec = videoCodec.String
		item.Height = int(height.Int64)
		item.BitDepth = int(bitDepth.Int64)
		item.HDR = hdr.String
		item.DolbyVision = dolbyVision.Int64 == 1
		item.AudioCodec = audioCodec.String
		items = append(items, &item)
	}

	return items, total, rows.Err()
}

func (ls *LibraryStore) SetPinned(id string, pinned bool) error {
	if ls == nil || ls.db == nil || id == "" {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	pinnedInt := boolToInt(pinned)
	_, err := ls.wdb.Exec(`UPDATE library_nzbs SET pinned = ? WHERE id = ?`, pinnedInt, id)
	return err
}

// DeleteItem removes a row and its blueprint whether or not the export
// aliases it. It is for re-keying a row that was just stored again under a
// new id; an admin delete goes through DeleteItemChecked.
func (ls *LibraryStore) DeleteItem(id string) error {
	return ls.DeleteItemChecked(id, true)
}

// DeleteItemChecked removes a row and its blueprint in one transaction. A row
// a file on the NFS export aliases is refused with ErrLibraryItemExported
// unless includeExported is set. Deleting an id that does not exist is not an
// error. The aliases themselves are left alone: they stop being listed once
// their row is gone, and come back if the same release is stored again.
func (ls *LibraryStore) DeleteItemChecked(id string, includeExported bool) error {
	if ls == nil || ls.db == nil || id == "" {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.wdb.withTx(func(tx *txn) error {
		if !includeExported {
			var aliases int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM export_nodes WHERE item_id = ?`, id).Scan(&aliases); err != nil {
				return err
			}
			if aliases > 0 {
				return ErrLibraryItemExported
			}
		}
		if _, err := tx.Exec(`DELETE FROM library_blueprints WHERE nzb_id = ?`, id); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM library_nzbs WHERE id = ?`, id)
		return err
	})
}

// RekeyItem retires oldID after its row was stored again under newID (a
// renumbered or renamed file): the NFS aliases pointing at oldID move to
// newID, then the old row and its blueprint go, in one transaction. Deleting
// the old row alone left the aliases pointing at nothing, so a file a
// download client had already imported vanished from the share.
func (ls *LibraryStore) RekeyItem(oldID, newID string) error {
	if ls == nil || ls.db == nil || oldID == "" || newID == "" || oldID == newID {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.wdb.withTx(func(tx *txn) error {
		if _, err := tx.Exec(`UPDATE export_nodes SET item_id = ? WHERE item_id = ?`, newID, oldID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM library_blueprints WHERE nzb_id = ?`, oldID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM library_nzbs WHERE id = ?`, oldID)
		return err
	})
}

// DeleteAll empties the library in one transaction and returns the number of
// rows removed. Pinned rows go too: it is only reached from an explicit admin
// "clear" action, where pinning (an LRU-eviction guard) should not veto the
// request. With includeExported false, rows a file on the NFS export aliases
// are kept, the same rows EnforceQuota never evicts.
func (ls *LibraryStore) DeleteAll(includeExported bool) (int, error) {
	if ls == nil || ls.db == nil {
		return 0, nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()

	var deleted int64
	err := ls.wdb.withTx(func(tx *txn) error {
		blueprints, rows := `DELETE FROM library_blueprints`, `DELETE FROM library_nzbs`
		if !includeExported {
			blueprints += ` WHERE nzb_id IN (SELECT id FROM library_nzbs WHERE ` + notExportedSQL + `)`
			rows += ` WHERE ` + notExportedSQL
		}
		if _, err := tx.Exec(blueprints); err != nil {
			return err
		}
		res, err := tx.Exec(rows)
		if err != nil {
			return err
		}
		deleted, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(deleted), nil
}

// DeleteUnvalidatedIngests removes the pending rows a download-client ingest
// stored and never settled, and returns how many went. An ingest writes its
// row pending before validating and deletes it again on failure; an ingest
// cut short by a stop, and every failed one before that cleanup existed, left
// its row behind for good, since nothing revisits a job that is not retried.
//
// An ingest row is told apart from a play's by its source: the release came
// from no indexer, so it has no details URL and the source label (one of
// sources) as its indexer. A play's pending row is a deliberate record of an
// interrupted play and is kept. A row a file on the export aliases is kept
// whatever its status. Call it only while no ingest is running.
func (ls *LibraryStore) DeleteUnvalidatedIngests(sources []string) (int, error) {
	if ls == nil || ls.db == nil || len(sources) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(sources)), ",")
	where := `status = 'pending' AND COALESCE(details_url, '') = '' AND indexer_name IN (` + placeholders + `) AND ` + notExportedSQL
	args := make([]any, len(sources))
	for i, s := range sources {
		args[i] = s
	}

	ls.mu.Lock()
	defer ls.mu.Unlock()
	var deleted int64
	err := ls.wdb.withTx(func(tx *txn) error {
		if _, err := tx.Exec(`DELETE FROM library_blueprints WHERE nzb_id IN (SELECT id FROM library_nzbs WHERE `+where+`)`, args...); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM library_nzbs WHERE `+where, args...)
		if err != nil {
			return err
		}
		deleted, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(deleted), nil
}

func (ls *LibraryStore) DeleteByDetailsURL(detailsURL string) error {
	detailsURL = strings.TrimSpace(detailsURL)
	if ls == nil || ls.db == nil || detailsURL == "" {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.deleteItemsLocked(ls.idsWhereLocked("details_url", detailsURL))
	return nil
}

func (ls *LibraryStore) DeleteByTitle(title string) error {
	title = strings.TrimSpace(title)
	if ls == nil || ls.db == nil || title == "" {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.deleteItemsLocked(ls.idsWhereLocked("release_title", title))
	return nil
}

func (ls *LibraryStore) GetStats() (LibraryStats, error) {
	var stats LibraryStats
	if ls == nil || ls.db == nil {
		return stats, nil
	}
	ls.mu.RLock()
	defer ls.mu.RUnlock()

	// SUM over a 64-bit column yields numeric on Postgres, which will not scan
	// into an int64; the CAST pins it to an integer on both backends.
	if err := ls.db.QueryRow(`
		SELECT COUNT(*),
		       COALESCE(CAST(SUM(length(nzb_data)) AS BIGINT), 0),
		       COALESCE(CAST(SUM(size_bytes) AS BIGINT), 0)
		FROM library_nzbs
	`).Scan(&stats.TotalItems, &stats.TotalNZBBytes, &stats.TotalSizeBytes); err != nil {
		return LibraryStats{}, fmt.Errorf("library totals: %w", err)
	}

	var err error
	if stats.QuotaItems, stats.QuotaNZBBytes, err = ls.quotaUsageLocked(); err != nil {
		return LibraryStats{}, fmt.Errorf("library quota usage: %w", err)
	}
	if stats.MissingReleases, stats.Releases, err = ls.missingReleasesLocked(); err != nil {
		return LibraryStats{}, fmt.Errorf("library missing releases: %w", err)
	}

	for _, q := range []struct {
		dst   *int64
		label string
		query string
	}{
		{&stats.TotalMediaBytes, "media bytes", `SELECT COALESCE(CAST(SUM(media_file_size) AS BIGINT), 0) FROM library_blueprints`},
		{&stats.PinnedItems, "pinned", `SELECT COUNT(*) FROM library_nzbs WHERE pinned = 1`},
		{&stats.GoodItems, "good", `SELECT COUNT(*) FROM library_nzbs WHERE status = 'good'`},
		{&stats.PendingItems, "pending", `SELECT COUNT(*) FROM library_nzbs WHERE status = 'pending'`},
		{&stats.BadItems, "bad", `SELECT COUNT(*) FROM library_nzbs WHERE status = 'bad'`},
		{&stats.ExportedItems, "exported", `SELECT COUNT(*) FROM library_nzbs WHERE id IN (` + exportedIDsSQL + `)`},
	} {
		if err := ls.db.QueryRow(q.query).Scan(q.dst); err != nil {
			return LibraryStats{}, fmt.Errorf("library %s count: %w", q.label, err)
		}
	}
	return stats, nil
}

// notExportedSQL keeps the quota away from rows any file on the NFS export
// still aliases — in a download client's folder, or wherever an *arr renamed
// it to on import. The *arr holds those as files; the quota evicting one
// would make the file vanish from its library with no word to anyone. Rows
// the generated library/ tree shows are not aliases and stay subject to the
// quota.
const notExportedSQL = `id NOT IN (` + exportedIDsSQL + `)`

// evictableSQL selects the rows the quota may evict, which are also the only
// ones it counts. Counting a row it cannot evict would let imported releases
// use up the budget, and every new row would then go the moment it is stored.
const evictableSQL = `pinned = 0 AND ` + notExportedSQL

// exportedIDsSQL lists the library ids a file on the export aliases.
const exportedIDsSQL = `SELECT item_id FROM export_nodes WHERE item_id IS NOT NULL AND item_id <> ''`

// quotaUsageLocked measures the rows the quota counts. The caller must hold
// ls.mu.
func (ls *LibraryStore) quotaUsageLocked() (items, nzbBytes int64, err error) {
	err = ls.db.QueryRow(`SELECT COUNT(*), COALESCE(CAST(SUM(length(nzb_data)) AS BIGINT), 0) FROM library_nzbs WHERE `+evictableSQL).Scan(&items, &nzbBytes)
	return items, nzbBytes, err
}

// HoldQuota puts eviction off until release is called. An import holds it from
// its first stored row until its files are published: until then nothing marks
// the rows as exported, and evicting one fails the import. The last release
// runs the enforcement that was put off. Calling release again does nothing.
func (ls *LibraryStore) HoldQuota() (release func()) {
	if ls == nil {
		return func() {}
	}
	ls.mu.Lock()
	ls.quotaHolds++
	ls.mu.Unlock()
	return sync.OnceFunc(func() {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		ls.quotaHolds--
		if held := ls.heldQuota; held != nil && ls.quotaHolds == 0 {
			ls.heldQuota = nil
			ls.enforceQuotaLocked(held.maxItems, held.maxSizeMB)
		}
	})
}

// EnforceQuota evicts the least recently used rows beyond either limit; a limit
// of zero or less is not applied. Only evictable rows count (evictableSQL).
func (ls *LibraryStore) EnforceQuota(maxItems int, maxSizeMB int) error {
	if ls == nil || ls.db == nil {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.quotaHolds > 0 {
		ls.heldQuota = &quotaLimits{maxItems: maxItems, maxSizeMB: maxSizeMB}
		return nil
	}
	ls.enforceQuotaLocked(maxItems, maxSizeMB)
	return nil
}

func (ls *LibraryStore) enforceQuotaLocked(maxItems int, maxSizeMB int) {
	// 1. Count-based: evict the oldest rows beyond maxItems.
	if maxItems > 0 {
		count, _, _ := ls.quotaUsageLocked()
		if count > int64(maxItems) {
			ls.deleteItemsLocked(ls.oldestEvictableIDsLocked(int(count) - maxItems))
		}
	}

	// 2. Size-based: evict the oldest rows until the stored footprint
	//    (compressed nzb_data bytes) is within budget.
	if maxSizeMB > 0 {
		limit := int64(maxSizeMB) * 1024 * 1024
		_, total, _ := ls.quotaUsageLocked()
		if total > limit {
			rows, err := ls.db.Query(`SELECT id, length(nzb_data) FROM library_nzbs WHERE ` + evictableSQL + ` ORDER BY last_accessed_at ASC`)
			if err == nil {
				var ids []string
				for total > limit && rows.Next() {
					var id string
					var sz int64
					if err := rows.Scan(&id, &sz); err == nil {
						ids = append(ids, id)
						total -= sz
					}
				}
				rows.Close()
				ls.deleteItemsLocked(ids)
			}
		}
	}
}

// oldestEvictableIDsLocked returns up to n evictable ids, oldest-accessed first.
// The caller must hold ls.mu.
func (ls *LibraryStore) oldestEvictableIDsLocked(n int) []string {
	if n <= 0 {
		return nil
	}
	rows, err := ls.db.Query(`SELECT id FROM library_nzbs WHERE `+evictableSQL+` ORDER BY last_accessed_at ASC LIMIT ?`, n)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// deleteItemsLocked removes each id from both library tables (no orphaned
// blueprint rows). The caller must hold ls.mu.
// idsWhereLocked collects library_nzbs ids matching one column value.
// Callers must already hold ls.mu.
func (ls *LibraryStore) idsWhereLocked(col, val string) []string {
	var ids []string
	rows, err := ls.db.Query(`SELECT id FROM library_nzbs WHERE `+col+` = ?`, val)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func (ls *LibraryStore) deleteItemsLocked(ids []string) {
	for _, id := range ids {
		_, _ = ls.wdb.Exec(`DELETE FROM library_blueprints WHERE nzb_id = ?`, id)
		_, _ = ls.wdb.Exec(`DELETE FROM library_nzbs WHERE id = ?`, id)
	}
}
