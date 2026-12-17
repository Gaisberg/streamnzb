package tvdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/metacache"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/language"
)

const (
	baseURL        = "https://api4.thetvdb.com/v4"
	stateKey       = "tvdb_token"
	tokenKey       = "token"
	createdAtKey   = "created_at"
	statusKey      = "status"
	successVal     = "success"
	tokenValidDays = 25
)

// metadataCacheTTL bounds the in-memory response caches. Content metadata is
// effectively immutable, so a generous TTL only guards against unbounded growth
// of rarely-repeated keys.
const metadataCacheTTL = 24 * time.Hour

type cacheEntry struct {
	value   interface{}
	expires time.Time
}

func cacheGet(m *sync.Map, key string) (interface{}, bool) {
	v, ok := m.Load(key)
	if !ok {
		return nil, false
	}
	entry := v.(cacheEntry)
	if time.Now().After(entry.expires) {
		m.Delete(key)
		return nil, false
	}
	return entry.value, true
}

func cachePut(m *sync.Map, key string, value interface{}) {
	m.Store(key, cacheEntry{value: value, expires: time.Now().Add(metadataCacheTTL)})
}

// credentialFingerprint identifies which key a cached token was minted from,
// without the persisted state ever holding the key itself. An empty key has no
// fingerprint: there is nothing to log in with.
func credentialFingerprint(apiKey string) string {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(apiKey))
	return hex.EncodeToString(sum[:])
}

type Client struct {
	apiKey  string
	dataDir string
	client  *http.Client
	BaseURL string

	// tokenMu guards tokenCache; the client is shared across concurrent
	// requests and a 401 storm must not interleave invalidate/refresh. It is
	// a one-slot channel, not a mutex, so a request waiting for another's
	// login can give up when its context ends (lockToken).
	tokenMu    chan struct{}
	tokenCache string

	resolveCache sync.Map // remoteID -> string (TVDB id)
	seriesCache  sync.Map // seriesID -> *SeriesDetails

	// cache backs the meta-source endpoints (extended details, episodes) with
	// the shared persistent response cache. The auth token lives in a header,
	// never in the key.
	cache *metacache.Cache
}

func NewClient(apiKey, dataDir string) *Client {
	return NewClientWithCache(apiKey, dataDir, nil)
}

// Configured reports whether the client has a key to ask TVDB with. A client
// is built even without one, and every lookup then fails; callers that treat
// an absent TVDB differently from a failing one check this first.
func (c *Client) Configured() bool {
	return c != nil && c.apiKey != ""
}

// NewClientWithCache builds a client backed by the shared persistent response
// cache. A nil cache degrades to in-memory-only caching.
func NewClientWithCache(apiKey, dataDir string, cache *metacache.Cache) *Client {
	baseURL := "https://api4.thetvdb.com/v4"
	if envURL := os.Getenv("STREAMNZB_TVDB_BASE_URL"); envURL != "" {
		baseURL = envURL
	}
	if cache == nil {
		cache = metacache.New(nil, "tvdb")
	}
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 100,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Client{
		apiKey:  strings.TrimSpace(apiKey),
		dataDir: dataDir,
		client: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
		},
		BaseURL: baseURL,
		cache:   cache,
		tokenMu: make(chan struct{}, 1),
	}
}

func (c *Client) Ping() error {
	if c.apiKey == "" {
		return fmt.Errorf("TVDB API key not configured")
	}
	_, err := c.login(context.Background())
	return err
}

// lockToken takes tokenMu, or returns ctx's error if ctx ends first.
func (c *Client) lockToken(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case c.tokenMu <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) unlockToken() { <-c.tokenMu }

// EnglishISO3 is the translation TVDB is asked for when the display language
// is English or unset. TVDB's default record is the series' original language
// (Squid Game is 오징어 게임, Attack on Titan is 進撃の巨人), so English is a
// translation like any other and has to be requested explicitly.
const EnglishISO3 = "eng"

// LanguageToISO3 converts a TMDB-style display-language tag ("de-DE") to the
// ISO 639-3 code TVDB's translation endpoints address ("deu"). An empty or
// unparseable tag, or English, yields EnglishISO3: translations are never
// off, because the default record is not English. Callers that want the raw
// default record use the untranslated getters with "". The client is shared
// by every stream, so language is always a per-call parameter derived from
// the requesting stream's metadata profile, never client state.
func LanguageToISO3(tag string) string {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return EnglishISO3
	}
	parsed, err := language.Parse(tag)
	if err != nil {
		logger.Debug("TVDB display language tag not parseable, staying English", "tag", tag, "err", err)
		return EnglishISO3
	}
	base, _ := parsed.Base()
	if iso3 := base.ISO3(); iso3 != "" {
		return iso3
	}
	return EnglishISO3
}

type loginResponse struct {
	Status string `json:"status"`
	Data   struct {
		Token string `json:"token"`
	} `json:"data"`
}

type searchRemoteIDResponse struct {
	Status string `json:"status"`
	Data   []struct {
		Episode *struct {
			SeriesID int `json:"seriesId"`
		} `json:"episode"`
		Series *struct {
			ID int `json:"id"`
		} `json:"series"`
	} `json:"data"`
}

// SearchResult is the series-shaped portion of TVDB's unified search
// response. The API has changed field casing over time, so decoding keeps the
// documented tvdb_id alongside the older id/objectID alternatives.
type SearchResult struct {
	TVDBID         string `json:"tvdb_id"`
	ID             string `json:"id"`
	ObjectID       string `json:"objectID"`
	Name           string `json:"name"`
	NameTranslated string `json:"name_translated"`
	// RawTitle is TVDB search's own "title" field. Some result shapes carry a
	// title but no name/name_translated, so Title() falls back to it before
	// giving up on the row entirely.
	RawTitle string `json:"title"`
	ImageURL string `json:"image_url"`
	// Year is the first-air year, when the record publishes one at all — a
	// search row carries no full date.
	Year string `json:"year"`
	// Translations is the search endpoint's own name-per-language map, keyed
	// by ISO 639-3 ("eng", "jpn"). It is the only place a search row carries a
	// readable name for a series whose record is not in the display language.
	Translations map[string]string `json:"translations"`
	Overview     string            `json:"overview"`
	// Status is a plain string on a search row and an object on the full
	// record. It is decoded tolerantly because it is only ever a hint here:
	// one shape change upstream must not fail an entire search.
	Status SearchStatus `json:"status"`
	// RemoteIDs are the record's ids at other providers, which search already
	// returns — an IMDb id costs no extra request.
	RemoteIDs []struct {
		ID         string `json:"id"`
		SourceName string `json:"sourceName"`
	} `json:"remote_ids"`
}

// IMDbID is the record's IMDb id from the ids search already returned, or ""
// when TVDB knows none.
func (r SearchResult) IMDbID() string {
	for _, remote := range r.RemoteIDs {
		if id := strings.TrimSpace(remote.ID); strings.HasPrefix(id, "tt") {
			return id
		}
	}
	return ""
}

// SearchStatus is a search row's status, from either spelling TVDB uses.
type SearchStatus struct {
	Name string
}

func (s *SearchStatus) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		s.Name = name
		return nil
	}
	var object struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &object); err == nil {
		s.Name = object.Name
	}
	return nil
}

// Unreleased reports that TVDB says the record has not aired yet. It is a
// statement, unlike an absent date, which is only an absence.
func (r SearchResult) Unreleased() bool {
	return strings.EqualFold(strings.TrimSpace(r.Status.Name), "upcoming")
}

// TMDBID is the record's TMDB id from the same ids, or 0 when TVDB knows
// none. It is what reaches TMDB for a record that has no IMDb id at all.
func (r SearchResult) TMDBID() int {
	for _, remote := range r.RemoteIDs {
		if !strings.Contains(strings.ToLower(remote.SourceName), "themoviedb") {
			continue
		}
		if id, err := strconv.Atoi(strings.TrimSpace(remote.ID)); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

type searchResponse struct {
	Status string         `json:"status"`
	Data   []SearchResult `json:"data"`
}

// SeriesID returns the numeric TVDB id regardless of which response spelling
// the upstream currently uses ("123", "series-123", or tvdb_id).
func (r SearchResult) SeriesID() string {
	for _, raw := range []string{r.TVDBID, r.ID, r.ObjectID} {
		id := strings.TrimPrefix(strings.TrimSpace(raw), "series-")
		if _, err := strconv.Atoi(id); err == nil && id != "" {
			return id
		}
	}
	return ""
}

func (r SearchResult) Title() string {
	if title := strings.TrimSpace(r.NameTranslated); title != "" {
		return title
	}
	if title := strings.TrimSpace(r.RawTitle); title != "" {
		return title
	}
	return strings.TrimSpace(r.Name)
}

// TitleIn is the result's name in lang3, then English, then whatever the
// record itself is named. Search rows need this for the same reason series
// records do: TVDB's default name is the show's original language, so a
// search for Solo Leveling answers with 俺だけレベルアップな件 unless the
// translation the row already carries is used.
func (r SearchResult) TitleIn(lang3 string) string {
	for _, code := range []string{lang3, EnglishISO3} {
		if title := strings.TrimSpace(r.Translations[code]); title != "" {
			return title
		}
	}
	return r.Title()
}

type tokenState struct {
	Token     string `json:"token"`
	CreatedAt string `json:"created_at"`
	// Fingerprint pins the token to the key it was minted from. The token stays
	// valid for 25 days, so without this a key change kept authenticating as
	// the old key until the stored token finally expired.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// ensureToken returns the token to call TVDB with, logging in when there is
// none. Callers share one token and one login at a time; one whose ctx ends
// while it waits for another's login, or during its own, gets ctx's error.
func (c *Client) ensureToken(ctx context.Context) (string, error) {
	if c.apiKey == "" {
		return "", fmt.Errorf("TVDB API key not configured")
	}

	if err := c.lockToken(ctx); err != nil {
		return "", err
	}
	defer c.unlockToken()

	if c.tokenCache != "" {
		return c.tokenCache, nil
	}

	manager, err := persistence.GetManager(c.dataDir)
	if err != nil {
		return "", fmt.Errorf("failed to get state manager: %w", err)
	}
	fingerprint := credentialFingerprint(c.apiKey)
	var stored tokenState
	if found, _ := manager.GetContext(ctx, stateKey, &stored); found && stored.Token != "" {
		if stored.Fingerprint != fingerprint {
			// A token written before this field existed, or one minted from a
			// key the user has since replaced. Either way it does not speak
			// for the key in use now.
			logger.Debug("TVDB token was minted from a different API key, refreshing")
		} else if created, err := time.Parse(time.RFC3339, stored.CreatedAt); err == nil {
			age := time.Since(created)
			if age < tokenValidDays*24*time.Hour {
				c.tokenCache = stored.Token
				return c.tokenCache, nil
			}
			logger.Debug("TVDB token expired, refreshing", "age_days", int(age.Hours()/24))
		}
	}

	token, err := c.login(ctx)
	if err != nil {
		return "", err
	}

	state := tokenState{
		Token:       token,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		Fingerprint: fingerprint,
	}
	if err := manager.SetContext(ctx, stateKey, state); err != nil {
		logger.Warn("Failed to save TVDB token to state", "err", err)
	}
	c.tokenCache = token
	return token, nil
}

func (c *Client) login(ctx context.Context) (string, error) {
	body := map[string]string{"apikey": c.apiKey}
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/login", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("TVDB login request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// TVDB answers a key it will not accept with a bare 401. Only keys that
		// log in on their own work here, so name the way out rather than
		// leaving the operator with a status number.
		if resp.StatusCode == http.StatusUnauthorized {
			return "", fmt.Errorf("TVDB rejected the API key (401) — check the key, or leave the field blank to use the built-in one")
		}
		return "", fmt.Errorf("TVDB login returned status: %d", resp.StatusCode)
	}

	var out loginResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("failed to decode TVDB login response: %w", err)
	}
	if out.Status != successVal || out.Data.Token == "" {
		return "", fmt.Errorf("TVDB login failed: status=%s", out.Status)
	}
	logger.Debug("TVDB login successful")
	return out.Data.Token, nil
}

func (c *Client) invalidateToken(ctx context.Context) {
	if c.lockToken(ctx) != nil {
		return // the request has ended; its retry fails on the same context
	}
	c.tokenCache = ""
	c.unlockToken()
	// Clear the persisted copy too, or ensureToken would reload the same
	// server-rejected token and the retry could never succeed.
	if manager, err := persistence.GetManager(c.dataDir); err == nil {
		_ = manager.SetContext(ctx, stateKey, tokenState{})
	}
}

func (c *Client) doRequest(method, path string, body []byte) (*http.Response, error) {
	return c.doRequestCtx(context.Background(), method, path, body)
}

// doRequestCtx is doRequest bounded by ctx as well as the client's timeout:
// the wait for the token lock and the login it may need end with ctx too.
func (c *Client) doRequestCtx(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	// One retry: the persisted token can be expired (e.g. past day 25); a 401
	// invalidates it and the second attempt logs in fresh instead of failing
	// the first request after every expiry.
	for attempt := 0; ; attempt++ {
		token, err := c.ensureToken(ctx)
		if err != nil {
			return nil, err
		}
		var req *http.Request
		if body != nil {
			req, err = http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(body))
		} else {
			req, err = http.NewRequestWithContext(ctx, method, c.BaseURL+path, nil)
		}
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			resp.Body.Close()
			c.invalidateToken(ctx)
			if attempt == 0 {
				continue
			}
			return nil, fmt.Errorf("TVDB token invalid or expired")
		}
		return resp, nil
	}
}

// ResolveTVDBID resolves a remote id (IMDb, usually) to a TVDB series id.
// Movie matches are deliberately not decoded: TVDB movie ids live in a
// namespace separate from series ids, and every caller reads the result as a
// series id — returning a movie id would address whatever unrelated series
// happens to share the number.
func (c *Client) ResolveTVDBID(remoteID string) (string, error) {
	if c.apiKey == "" {
		return "", fmt.Errorf("TVDB API key not configured")
	}
	if cached, ok := cacheGet(&c.resolveCache, remoteID); ok {
		return cached.(string), nil
	}
	resp, err := c.doRequest("GET", "/search/remoteid/"+remoteID, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("TVDB search/remoteid returned status: %d", resp.StatusCode)
	}

	var out searchRemoteIDResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("failed to decode TVDB response: %w", err)
	}
	if out.Status != successVal {
		return "", fmt.Errorf("TVDB search failed: status=%s", out.Status)
	}
	if len(out.Data) == 0 {
		return "", fmt.Errorf("no TVDB result for remote ID: %s", remoteID)
	}

	for _, item := range out.Data {
		if item.Episode != nil && item.Episode.SeriesID != 0 {
			logger.Debug("Resolved TVDB ID from remote ID", "remote", remoteID, "tvdb", item.Episode.SeriesID)
			id := strconv.Itoa(item.Episode.SeriesID)
			cachePut(&c.resolveCache, remoteID, id)
			return id, nil
		}
		if item.Series != nil && item.Series.ID != 0 {
			logger.Debug("Resolved TVDB ID from remote ID (series)", "remote", remoteID, "tvdb", item.Series.ID)
			id := strconv.Itoa(item.Series.ID)
			cachePut(&c.resolveCache, remoteID, id)
			return id, nil
		}
	}
	return "", fmt.Errorf("no TVDB series ID found for remote ID: %s", remoteID)
}

// SearchSeries returns TVDB's own series results for a title. Keeping this in
// the TVDB client is important: callers must not substitute a broad Kitsu
// search when TVDB is the user-selected primary source.
func (c *Client) SearchSeries(query string) ([]SearchResult, error) {
	if c == nil || c.apiKey == "" {
		return nil, fmt.Errorf("TVDB API key not configured")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	path := "/search?query=" + url.QueryEscape(query) + "&type=series&limit=20"
	body, err := c.getBodyCached(path, listingCacheTTL)
	if err != nil {
		return nil, err
	}
	var out searchResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("failed to decode TVDB series search: %w", err)
	}
	if out.Status != successVal {
		return nil, fmt.Errorf("TVDB series search failed: status=%s", out.Status)
	}
	return out.Data, nil
}

// episodesCacheTTL bounds the episode-list cache: air dates and late episode
// additions of running shows change, unlike the rest of TVDB's metadata.
const episodesCacheTTL = 6 * time.Hour

// getBodyCached GETs path through the shared response cache. Only 200 bodies
// are cached; the auth token lives in a header and never reaches the key.
func (c *Client) getBodyCached(path string, ttl time.Duration) ([]byte, error) {
	body, ok, err := c.getBodyCachedOptional(path, ttl, false)
	if err == nil && !ok {
		return nil, fmt.Errorf("TVDB %s returned status: %d", path, http.StatusNotFound)
	}
	return body, err
}

// notFoundSentinel marks a cached 404 so known-absent records (translations
// in niche languages, mostly) do not re-hit the API on every meta request.
var notFoundSentinel = []byte(`{"status":"notfound"}`)

// getBodyCachedOptional fetches like getBodyCached, but with allowNotFound a
// 404 is a cacheable "record does not exist" answer — ok=false, no error —
// instead of a failure. TVDB answers 404 for translations that simply were
// never written, which is the normal case, not an incident.
func (c *Client) getBodyCachedOptional(path string, ttl time.Duration, allowNotFound bool) ([]byte, bool, error) {
	if body, ok := c.cache.Get(path); ok {
		if bytes.Equal(body, notFoundSentinel) {
			return nil, false, nil
		}
		return body, true, nil
	}
	resp, err := c.doRequest("GET", path, nil)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		if allowNotFound {
			c.cache.Put(path, notFoundSentinel, ttl)
		}
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("TVDB %s returned status: %d", path, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false, err
	}
	c.cache.Put(path, body, ttl)
	return body, true, nil
}

// SeriesExtended carries the display fields of /series/{id}/extended — the
// meta-source record, unlike the resolution-only SeriesDetails.
type SeriesExtended struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Overview   string `json:"overview"`
	Image      string `json:"image"` // poster; TVDB returns absolute URLs
	FirstAired string `json:"firstAired"`
	LastAired  string `json:"lastAired"`
	Year       string `json:"year"`
	Status     struct {
		Name string `json:"name"`
	} `json:"status"`
	AverageRuntime int `json:"averageRuntime"`
	Genres         []struct {
		Name string `json:"name"`
	} `json:"genres"`
	Artworks []struct {
		Image string `json:"image"`
		Type  int    `json:"type"`
		Score int64  `json:"score"`
	} `json:"artworks"`
	RemoteIDs []struct {
		ID         string `json:"id"`
		SourceName string `json:"sourceName"`
	} `json:"remoteIds"`
	// Characters carries the cast (and other people) in TVDB's sort order.
	Characters []struct {
		Name         string `json:"name"` // character name
		PersonName   string `json:"personName"`
		PeopleType   string `json:"peopleType"`
		PersonImgURL string `json:"personImgURL"` // actor headshot
	} `json:"characters"`
	Trailers []struct {
		URL string `json:"url"`
	} `json:"trailers"`
	// ContentRatings carries per-country age certifications (e.g. USA/TV-14).
	ContentRatings []ContentRating `json:"contentRatings"`
}

// ContentRating is one country-labeled certification from a TVDB record.
type ContentRating struct {
	Name    string `json:"name"`    // e.g. "TV-14"
	Country string `json:"country"` // TVDB uses 3-letter names, e.g. "usa"
}

// CastMember is one credited actor, with the character and headshot when TVDB
// publishes them.
type CastMember struct {
	Name      string
	Character string
	Photo     string
}

// CastMembers returns the actors in TVDB's order, capped at limit.
func (s *SeriesExtended) CastMembers(limit int) []CastMember {
	var cast []CastMember
	seen := make(map[string]bool)
	for _, ch := range s.Characters {
		if !strings.EqualFold(ch.PeopleType, "Actor") || ch.PersonName == "" || seen[ch.PersonName] {
			continue
		}
		seen[ch.PersonName] = true
		cast = append(cast, CastMember{Name: ch.PersonName, Character: ch.Name, Photo: ch.PersonImgURL})
		if len(cast) >= limit {
			break
		}
	}
	return cast
}

// Cast returns the actor names in TVDB's order, capped at limit.
func (s *SeriesExtended) Cast(limit int) []string {
	members := s.CastMembers(limit)
	names := make([]string, len(members))
	for i, m := range members {
		names[i] = m.Name
	}
	return names
}

// IMDbID returns the IMDb remote id ("tt..."), or "".
func (s *SeriesExtended) IMDbID() string {
	for _, remote := range s.RemoteIDs {
		if strings.EqualFold(remote.SourceName, "IMDB") && strings.HasPrefix(remote.ID, "tt") {
			return remote.ID
		}
	}
	return ""
}

// TVDB artwork type ids for series records.
const (
	artworkTypeSeriesBackground = 3  // 1920x1080 fanart
	artworkTypeSeriesClearLogo  = 23 // transparent PNG title logo
)

// bestArtwork returns the highest-scored artwork of the given type, or "".
// Artworks arrive in no useful order, and the first one is frequently a bad
// one; score is TVDB's community ranking.
func (s *SeriesExtended) bestArtwork(artworkType int) string {
	best, bestScore := "", int64(-1)
	for _, art := range s.Artworks {
		if art.Type == artworkType && art.Image != "" && art.Score > bestScore {
			best, bestScore = art.Image, art.Score
		}
	}
	return best
}

// Background returns the highest-scored background artwork, or "".
func (s *SeriesExtended) Background() string {
	return s.bestArtwork(artworkTypeSeriesBackground)
}

// ClearLogo returns the highest-scored transparent title logo, or "".
func (s *SeriesExtended) ClearLogo() string {
	return s.bestArtwork(artworkTypeSeriesClearLogo)
}

type seriesExtendedResponse struct {
	Status string         `json:"status"`
	Data   SeriesExtended `json:"data"`
}

// GetSeriesExtended fetches the extended series record (artwork, overview,
// genres, status), untranslated. Use GetSeriesExtendedTranslated for display
// paths; id-resolution fan-outs stay on this one so they never pay for
// translation lookups they don't render.
func (c *Client) GetSeriesExtended(seriesID string) (*SeriesExtended, error) {
	return c.GetSeriesExtendedTranslated(seriesID, "")
}

// GetSeriesExtendedTranslated fetches the extended series record with the
// display language's name and overview overlaid. lang3 is an ISO 639-3 code
// (see LanguageToISO3); "" skips the overlay. The cached body is always the
// untranslated record — translations live at their own cached paths — so
// per-call languages never contaminate the cache.
func (c *Client) GetSeriesExtendedTranslated(seriesID, lang3 string) (*SeriesExtended, error) {
	if c == nil {
		return nil, fmt.Errorf("TVDB client not configured")
	}
	if c.apiKey == "" {
		return nil, fmt.Errorf("TVDB API key not configured")
	}
	body, err := c.getBodyCached("/series/"+seriesID+"/extended", metadataCacheTTL)
	if err != nil {
		return nil, err
	}
	var out seriesExtendedResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("failed to decode TVDB response: %w", err)
	}
	if out.Status != successVal {
		return nil, fmt.Errorf("TVDB series extended failed: status=%s", out.Status)
	}
	c.applySeriesTranslation(seriesID, lang3, &out.Data)
	return &out.Data, nil
}

type seriesTranslationResponse struct {
	Status string `json:"status"`
	Data   struct {
		Name     string `json:"name"`
		Overview string `json:"overview"`
	} `json:"data"`
}

// SeriesTranslation returns the given language's name and overview for the
// series, or empty strings when translations are off (lang3 "") or TVDB has
// none. Public because some callers need to know whether a real translation
// exists — the anime path keeps Kitsu's English synopsis unless one does.
func (c *Client) SeriesTranslation(seriesID, lang3 string) (name, overview string) {
	if c == nil || lang3 == "" {
		return "", ""
	}
	body, ok, err := c.getBodyCachedOptional(fmt.Sprintf("/series/%s/translations/%s", seriesID, lang3), metadataCacheTTL, true)
	if err != nil {
		logger.Debug("TVDB series translation fetch failed", "series_id", seriesID, "lang", lang3, "err", err)
		return "", ""
	}
	if !ok {
		// No translation record exists — the expected case for niche
		// languages, answered from the cached 404 after the first look.
		logger.Trace("TVDB series translation absent", "series_id", seriesID, "lang", lang3)
		return "", ""
	}
	var out seriesTranslationResponse
	if err := json.Unmarshal(body, &out); err != nil || out.Status != successVal {
		return "", ""
	}
	return out.Data.Name, out.Data.Overview
}

// applySeriesTranslation overlays the display language's name and overview
// onto the extended record. Missing translations (404, empty fields) keep the
// default-language record — localization never loses data.
func (c *Client) applySeriesTranslation(seriesID, lang3 string, ext *SeriesExtended) {
	name, overview := c.SeriesTranslation(seriesID, lang3)
	if name != "" {
		ext.Name = name
	}
	if overview != "" {
		ext.Overview = overview
	}
}

// Episode is one episode from /series/{id}/episodes/default, in TVDB's
// default (aired) season order.
type Episode struct {
	SeasonNumber int    `json:"seasonNumber"`
	Number       int    `json:"number"`
	Name         string `json:"name"`
	Aired        string `json:"aired"`
	Overview     string `json:"overview"`
	Image        string `json:"image"`
	Runtime      int    `json:"runtime"` // minutes, 0 when TVDB has none
	// AbsoluteNumber is TVDB's absolute order, 0 when TVDB has none. It can
	// count specials TVDB files under season 0 (Mushoku Tensei's S00E01 is
	// absolute 17), so it is not always the number releases are named by.
	AbsoluteNumber int `json:"absoluteNumber"`
}

type seriesEpisodesResponse struct {
	Status string `json:"status"`
	Data   struct {
		Episodes []Episode `json:"episodes"`
	} `json:"data"`
	Links struct {
		Next *string `json:"next"`
	} `json:"links"`
}

// episodesMaxPages caps pagination; TVDB pages hold 500 episodes, so the cap
// only truncates extreme long-runners.
const episodesMaxPages = 6

// GetSeriesEpisodes fetches the full default-order episode list,
// untranslated — what id-resolution and air-date gating need.
func (c *Client) GetSeriesEpisodes(seriesID string) ([]Episode, error) {
	return c.GetSeriesEpisodesTranslated(seriesID, "")
}

// GetSeriesEpisodesTranslated fetches the episode list with names and
// overviews translated to the given language where TVDB has them. lang3 is an
// ISO 639-3 code (see LanguageToISO3); "" skips the overlay.
func (c *Client) GetSeriesEpisodesTranslated(seriesID, lang3 string) ([]Episode, error) {
	if c == nil {
		return nil, fmt.Errorf("TVDB client not configured")
	}
	if c.apiKey == "" {
		return nil, fmt.Errorf("TVDB API key not configured")
	}
	episodes, err := c.fetchEpisodePages(fmt.Sprintf("/series/%s/episodes/default", seriesID), false)
	if err != nil {
		return nil, err
	}
	c.applyEpisodeTranslations(seriesID, lang3, episodes)
	return episodes, nil
}

// GetSeriesEpisode fetches one default-order episode by season and number,
// filtered server-side. It is one small request where GetSeriesEpisodes
// pages through the whole run — and stops at episodesMaxPages, short of the
// recent seasons of a long-running daily show. ok is false when TVDB holds no
// such episode; that answer is cached like any other.
func (c *Client) GetSeriesEpisode(seriesID string, season, number int) (ep Episode, ok bool, err error) {
	if c == nil {
		return Episode{}, false, fmt.Errorf("TVDB client not configured")
	}
	if c.apiKey == "" {
		return Episode{}, false, fmt.Errorf("TVDB API key not configured")
	}
	path := fmt.Sprintf("/series/%s/episodes/default?page=0&season=%d&episodeNumber=%d", seriesID, season, number)
	body, found, err := c.getBodyCachedOptional(path, episodesCacheTTL, true)
	if err != nil || !found {
		return Episode{}, false, err
	}
	var out seriesEpisodesResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return Episode{}, false, fmt.Errorf("failed to decode TVDB episode response: %w", err)
	}
	if out.Status != successVal {
		return Episode{}, false, fmt.Errorf("TVDB series episode failed: status=%s", out.Status)
	}
	// The filter is checked rather than trusted: an API that ignored it would
	// answer with the series' first page, and any episode taken from that is
	// the wrong one.
	for _, ep := range out.Data.Episodes {
		if ep.SeasonNumber == season && ep.Number == number {
			return ep, true, nil
		}
	}
	return Episode{}, false, nil
}

// fetchEpisodePages walks one paginated episodes endpoint to the end. With
// optional, a 404 on the first page means the endpoint has no record (an
// untranslated language variant) and yields an empty list with the absence
// cached, rather than an error.
func (c *Client) fetchEpisodePages(basePath string, optional bool) ([]Episode, error) {
	var episodes []Episode
	for page := 0; page < episodesMaxPages; page++ {
		body, ok, err := c.getBodyCachedOptional(fmt.Sprintf("%s?page=%d", basePath, page), episodesCacheTTL, optional)
		if err == nil && !ok {
			if !optional && page == 0 {
				return nil, fmt.Errorf("TVDB %s returned status: %d", basePath, http.StatusNotFound)
			}
			break
		}
		if err != nil {
			// A missing later page must not throw away what is already fetched.
			if page > 0 {
				break
			}
			return nil, err
		}
		var out seriesEpisodesResponse
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("failed to decode TVDB episodes response: %w", err)
		}
		if out.Status != successVal {
			return nil, fmt.Errorf("TVDB series episodes failed: status=%s", out.Status)
		}
		episodes = append(episodes, out.Data.Episodes...)
		if out.Links.Next == nil || *out.Links.Next == "" {
			break
		}
	}
	return episodes, nil
}

// applyEpisodeTranslations overlays translated names and overviews onto the
// default-language episodes. The translated endpoint serves the same episode
// list; entries TVDB has no translation for carry empty text and keep their
// default-language fields.
func (c *Client) applyEpisodeTranslations(seriesID, lang3 string, episodes []Episode) {
	if lang3 == "" || len(episodes) == 0 {
		return
	}
	translated, err := c.fetchEpisodePages(fmt.Sprintf("/series/%s/episodes/default/%s", seriesID, lang3), true)
	if err != nil {
		logger.Debug("TVDB episode translations fetch failed", "series_id", seriesID, "lang", lang3, "err", err)
		return
	}
	byNumber := make(map[[2]int]*Episode, len(episodes))
	for i := range episodes {
		byNumber[[2]int{episodes[i].SeasonNumber, episodes[i].Number}] = &episodes[i]
	}
	for _, tr := range translated {
		ep, ok := byNumber[[2]int{tr.SeasonNumber, tr.Number}]
		if !ok {
			continue
		}
		if tr.Name != "" {
			ep.Name = tr.Name
		}
		if tr.Overview != "" {
			ep.Overview = tr.Overview
		}
	}
}

// SeriesListing is one row of a /series/filter listing.
type SeriesListing struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Image    string `json:"image"`
	Year     string `json:"year"`
	Overview string `json:"overview"`
}

type seriesFilterResponse struct {
	Status string          `json:"status"`
	Data   []SeriesListing `json:"data"`
}

// listingCacheTTL bounds filter listings, whose ordering drifts.
const listingCacheTTL = 3 * time.Hour

// FilterSeries fetches one page of TVDB's series filter listing. sort is
// "score" (TVDB's popularity ranking) or "firstAired". The endpoint requires
// a country and language; english-language titles are the pragmatic default.
func (c *Client) FilterSeries(sort string, page int) ([]SeriesListing, error) {
	if c == nil {
		return nil, fmt.Errorf("TVDB client not configured")
	}
	if c.apiKey == "" {
		return nil, fmt.Errorf("TVDB API key not configured")
	}
	path := fmt.Sprintf("/series/filter?country=usa&lang=eng&sort=%s&sortType=desc&page=%d", sort, page)
	body, err := c.getBodyCached(path, listingCacheTTL)
	if err != nil {
		return nil, err
	}
	var out seriesFilterResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("failed to decode TVDB filter response: %w", err)
	}
	if out.Status != successVal {
		return nil, fmt.Errorf("TVDB series filter failed: status=%s", out.Status)
	}
	return out.Data, nil
}

type SeriesDetails struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	OriginalName string `json:"originalName"`
	FirstAired   string `json:"firstAired"`
}

type seriesDetailsResponse struct {
	Status string        `json:"status"`
	Data   SeriesDetails `json:"data"`
}

func (c *Client) GetSeriesDetails(seriesID string) (*SeriesDetails, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("TVDB API key not configured")
	}
	if cached, ok := cacheGet(&c.seriesCache, seriesID); ok {
		return cached.(*SeriesDetails), nil
	}
	resp, err := c.doRequest("GET", "/series/"+seriesID, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("TVDB /series/%s returned status: %d", seriesID, resp.StatusCode)
	}

	var out seriesDetailsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("failed to decode TVDB response: %w", err)
	}
	if out.Status != successVal {
		return nil, fmt.Errorf("TVDB get series failed: status=%s", out.Status)
	}
	cachePut(&c.seriesCache, seriesID, &out.Data)
	return &out.Data, nil
}
