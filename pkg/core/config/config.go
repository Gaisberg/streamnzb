package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dreulavelle/jhin/rank"

	"streamnzb/pkg/core/env"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/paths"
)

// CatalogSourceAllowedNetworks parses CatalogSourceNetworks into the networks
// an external catalog fetch may reach despite the private-address guard.
//
// A malformed list is rejected when the config is saved; here it degrades to
// "no exceptions at all" rather than to a partial list, so a hand-edited or
// half-valid entry can never widen the guard by being invalid.
func (c *Config) CatalogSourceAllowedNetworks() []*net.IPNet {
	if c == nil || len(c.CatalogSourceNetworks) == 0 {
		return nil
	}
	nets, err := httpx.ParseNetworks(c.CatalogSourceNetworks, "catalog_source_networks")
	if err != nil {
		return nil
	}
	return nets
}

const (
	// The initial "admin" password, in the legacy unsalted SHA-256 format.
	// Passwords are argon2id now, but that hash is salted and so cannot be a
	// constant. Leaving the default in the old format costs nothing: it is
	// paired with AdminMustChangePassword, and auth.VerifyPassword still
	// accepts legacy digests and upgrades them on the first successful login.
	defaultAdminPasswordHash                = "8c6976e5b5410415bde908bd4dee15dfb167a9c873fc4bb8a81f6f2ab448a918"
	DefaultInternalIndexerTimeoutSeconds    = 5
	DefaultAggregatorIndexerTimeoutSeconds  = 10
	DefaultEasynewsIndexerTimeoutSeconds    = 15
	DefaultPlaybackStartupTimeoutSeconds    = 5
	MaxPlaybackStartupTimeoutSeconds        = 60
	DefaultSessionTTLMinutes                = 30
	MinSessionTTLMinutes                    = 1
	MaxSessionTTLMinutes                    = 1440
	DefaultSessionPostPlaybackTTLMinutes    = 240
	MinSessionPostPlaybackTTLMinutes        = 1
	MaxSessionPostPlaybackTTLMinutes        = 1440
	DefaultSpeculativePreProbingCount       = 3
	DefaultSpeculativePreProbingMaxAttempts = 3
	// CurrentConfigVersion 3 is the search-plan schema: a search request is an
	// ordered list of attempts rather than a set of interacting mode/scope
	// flags. StreamModelConfigVersion stays at 2 — it gates the stream reset,
	// which this schema change does not need.
	CurrentConfigVersion           = 3
	StreamModelConfigVersion       = 2
	defaultMigratedStreamID        = "default"
	SeriesSearchScopeSeasonEpisode = "season_episode"
	SeriesSearchScopeSeason        = "season"
	SeriesSearchScopeNone          = "none"
	// SeriesSearchScopeAirDate asks for the episode by its air date, the way
	// indexers file daily shows: season is the year, episode the month and
	// day (season=2026&ep=01/02). See ParseAirDateTerms.
	SeriesSearchScopeAirDate = "air_date"
	// SeriesSearchScopeEpisodeThenSeason and SeriesSearchScopeDynamic are
	// the pre-plan schema's two adaptive scopes. They named an ordered pair of
	// the concrete scopes above, which a plan's attempt list says outright, so
	// they survive only as values migrateSearchPlan reads.
	SeriesSearchScopeEpisodeThenSeason = "episode_then_season"
	SeriesSearchScopeDynamic           = "dynamic"
	SearchModeID                       = "id"
	SearchModeText                     = "text"
	// SearchModeDynamic was the same for addressing: an id search with a text
	// search behind it. Also pre-plan, also read only by migrateSearchPlan.
	SearchModeDynamic = "dynamic"
	// legacySeriesSearchScopeAbsolute was a dedicated scope that queried anime
	// by absolute episode number. Absolute querying is now a per-query
	// supplement (TryAbsoluteEpisode), so the scope migrates to season_episode
	// with the supplement enabled.
	legacySeriesSearchScopeAbsolute     = "absolute"
	legacySeriesSearchScopeEpisodeParam = "episode_param"
	legacySeriesSearchScopeEpisodeQuery = "episode_query"
	legacySeriesSearchScopeSeasonParam  = "season_param"
	legacySeriesSearchScopeSeasonQuery  = "season_query"
)

// DefaultProxyPort is deliberately unprivileged: ports below 1024 need root on
// Linux and macOS, so the standard NNTP port cannot be bound by a container
// that drops privileges. See issue #192.
const DefaultProxyPort = 1119

// DefaultNFSPort is the standard NFS port. It is above 1024, so unlike NNTP's
// 119 it binds without root. A portmapper on 111 is attempted alongside for
// clients that cannot be told a port; Linux and macOS name it in the mount
// options and do not need it.
const DefaultNFSPort = 2049

// DefaultSabnzbdCompleteDir is where the docs tell an *arr host to mount the
// NFS export; the download-client API reports completed paths under it.
const DefaultSabnzbdCompleteDir = "/mnt/streamnzb"

// EffectiveMetricsRetentionDays is how long dashboard metric samples are
// kept: the metrics setting when set, else the NZB history retention.
func (c *Config) EffectiveMetricsRetentionDays() int {
	if c == nil {
		return 90
	}
	if c.MetricsRetentionDays > 0 {
		return c.MetricsRetentionDays
	}
	if c.NZBHistoryRetentionDays > 0 {
		return c.NZBHistoryRetentionDays
	}
	return 90
}

// EffectiveSabnzbdCompleteDir is the mount point reported to download
// clients, without a trailing slash.
func (c *Config) EffectiveSabnzbdCompleteDir() string {
	if c != nil {
		if dir := strings.TrimRight(strings.TrimSpace(c.SabnzbdCompleteDir), "/\\"); dir != "" {
			return dir
		}
	}
	return DefaultSabnzbdCompleteDir
}

type Provider struct {
	Name        string `json:"name"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Connections int    `json:"connections"`
	UseSSL      bool   `json:"use_ssl"`
	Priority    *int   `json:"priority,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`

	// Backup holds the provider back for failover only: it is never raced for
	// a first segment and never picked while a non-backup provider can serve,
	// so a metered block account is charged for what the primaries could not
	// deliver and nothing else. Nil and false both mean an ordinary provider.
	Backup *bool `json:"backup,omitempty"`

	// PipelineDepth is how many article requests this provider may have
	// outstanding on one connection. Nil inherits the deployment default; 1
	// switches pipelining off for this provider alone. It is per-provider
	// because the useful depth follows the round-trip time to that particular
	// server, which a local primary and an overseas backup do not share.
	PipelineDepth *int `json:"pipeline_depth,omitempty"`

	// SubscriptionExpiresAt is the date (YYYY-MM-DD) the account runs out.
	// Informational only, like the indexer field of the same name: the UI
	// shows it, nothing here acts on it.
	SubscriptionExpiresAt string `json:"subscription_expires_at,omitempty"`
}

// RuntimeProviders returns a copy of list with the fields that only inform the
// UI cleared, so comparing two lists sees only what reaches a provider pool.
// Editing a subscription date must not rebuild the running pools.
func RuntimeProviders(list []Provider) []Provider {
	out := make([]Provider, len(list))
	for i, p := range list {
		p.SubscriptionExpiresAt = ""
		out[i] = p
	}
	return out
}

// SameDialTarget reports whether both entries log in to the same server as the
// same account. It is the one definition of "did the connection settings
// change" — anything that decides whether a provider needs a fresh dial (pool
// reuse on reload, settings validation, stored health verdicts) asks this, so a
// password edit is a change everywhere and a priority edit is a change nowhere.
func (p Provider) SameDialTarget(o Provider) bool {
	return p.Host == o.Host &&
		p.Port == o.Port &&
		p.UseSSL == o.UseSSL &&
		p.Username == o.Username &&
		p.Password == o.Password
}

// PoolName is the name pools, health rows and usage records file the provider
// under: the configured name, or the host for an unnamed entry.
func (p Provider) PoolName() string {
	if name := strings.TrimSpace(p.Name); name != "" {
		return name
	}
	return p.Host
}

func ptrBool(b bool) *bool { return &b }

func ptrString(s string) *string { return &s }

func IsAggregatorIndexerType(indexerType string) bool {
	switch strings.ToLower(strings.TrimSpace(indexerType)) {
	case "aggregator", "nzbhydra", "prowlarr":
		return true
	default:
		return false
	}
}

type IndexerSearchConfig struct {
	SearchResultLimit   int     `json:"search_result_limit,omitempty"`
	SearchTitleLanguage *string `json:"search_title_language,omitempty"`
	// MovieCategories and TVCategories are an indexer's own category
	// vocabulary, per content kind. Categories is the search plan's override
	// of it and wins for whatever kind the request is; both are optional, and
	// with both empty an indexer answers from its published caps.
	MovieCategories     *string `json:"movie_categories,omitempty"`
	TVCategories        *string `json:"tv_categories,omitempty"`
	Categories          *string `json:"categories,omitempty"`
	DisableIdSearch     *bool   `json:"disable_id_search,omitempty"`
	DisableStringSearch *bool   `json:"disable_string_search,omitempty"`
	ContentScope        *string `json:"content_scope,omitempty"`
}

// Indexer content scopes: which requests an indexer participates in.
const (
	IndexerContentScopeAll      = ""
	IndexerContentScopeAnime    = "anime"
	IndexerContentScopeNonAnime = "non_anime"
)

// NormalizeIndexerContentScope maps a raw content scope to "", "anime" or
// "non_anime"; unknown values fall back to all content.
func NormalizeIndexerContentScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case IndexerContentScopeAnime:
		return IndexerContentScopeAnime
	case IndexerContentScopeNonAnime:
		return IndexerContentScopeNonAnime
	}
	return IndexerContentScopeAll
}

// SearchQueryConfig is one named search plan, referenced by streams. See
// searchplan.go for the model: an ordered list of attempts, one stop rule, one
// statement of what counts as a match.
type SearchQueryConfig struct {
	Name string `json:"name"`

	// Attempts is the plan proper: the questions to ask indexers, in order.
	Attempts []SearchAttempt `json:"attempts,omitempty"`
	// Stop is when to stop walking them, Order whether to reorder them for
	// the state of the season, and Accept what counts as a match. MinHits is
	// the enough_hits threshold: how many distinct matching releases the
	// attempts so far must have found between them before the plan stops.
	Stop    string            `json:"stop,omitempty"`
	MinHits int               `json:"min_hits,omitempty"`
	Order   string            `json:"order,omitempty"`
	Accept  *SearchAcceptance `json:"accept,omitempty"`

	SearchResultLimit int `json:"search_result_limit,omitempty"`
	// Categories overrides the Newznab categories for this plan. Empty — the
	// default — lets each indexer answer for its own vocabulary, from its
	// published caps. A category id means different things on different
	// indexers, so it is theirs to name, not the plan's.
	Categories string `json:"categories,omitempty"`

	// Everything below is the pre-plan schema, read once on load, migrated
	// into the fields above, and then cleared. See migrateSearchPlan.
	LegacySearchMode             string   `json:"search_mode,omitempty"`
	LegacyIncludeYear            *bool    `json:"include_year,omitempty"`
	LegacyUseSeasonEpisodeParams *bool    `json:"use_season_episode_params,omitempty"`
	LegacySeriesSearchScope      string   `json:"series_search_scope,omitempty"`
	LegacyTryAbsoluteEpisode     *bool    `json:"try_absolute_episode,omitempty"`
	LegacySearchTitleLanguage    string   `json:"search_title_language,omitempty"`
	LegacySearchTitleLanguages   []string `json:"search_title_languages,omitempty"`
	LegacyIncludeYearInText      *bool    `json:"include_year_in_text_search,omitempty"`
	LegacyMovieCategories        string   `json:"movie_categories,omitempty"`
	LegacyTVCategories           string   `json:"tv_categories,omitempty"`
}

// FilterProfileConfig is one named filtering/ranking profile. Ranking holds
// jhin's profile verbatim and is what actually decides fetch/reject and score;
// the fields below it are the pre-jhin schema, kept so existing configs keep
// working and read-only after migration (see Synthesize).
type FilterProfileConfig struct {
	Name string `json:"name"`

	// Preset is the profile's baseline: "4k", "1080p" or "720p". It decides
	// the resolution ceiling and carries every other ranking default, so it
	// and Rules are the whole of a profile.
	Preset string `json:"preset,omitempty"`

	// Ranking is jhin's rank.Profile. It is legacy: profiles used to carry a
	// hand-tuned spec, which is migrated to a preset plus rules on load and
	// cleared. Nil on anything written since.
	Ranking *rank.Profile `json:"ranking,omitempty"`

	// LibraryScoreBonus is the ranking bonus added to cached library releases
	// for this profile. Nil uses the default (500); negative disables the bonus.
	LibraryScoreBonus *int `json:"library_score_bonus,omitempty"`

	// Limits bounds releases by NZB attributes (size, age, grabs), keyed by
	// content kind. The "default" entry applies to every kind; entries for
	// "movie", "series", "anime_movie" and "anime_show" override it field by
	// field, non-zero fields winning.
	Limits map[string]*LimitsConfig `json:"limits,omitempty"`

	// Scoring adds points for NZB attributes (size, age, grabs) on top of the
	// score the title earned, keyed by content kind exactly like Limits. Where
	// Limits decides eligibility, this decides order among the eligible.
	Scoring map[string]*ScoringConfig `json:"scoring,omitempty"`

	// BlockPassworded rejects releases the indexer flags as password
	// protected. Nil defaults to true; indexers that never report the flag
	// are unaffected.
	BlockPassworded *bool `json:"block_passworded,omitempty"`

	// Rules are named conditions over a release's attributes that reject it
	// or move its score. They are the general form of the weighted regex
	// patterns jhin used to own, and the only part of a profile that can read
	// what ffprobe measured or what the availability database reports.
	Rules []RuleConfig `json:"rules,omitempty"`

	// Source links the profile to the remote share code it was imported from,
	// for the manual Refresh flow. Nil for a profile made or pasted locally.
	Source *ProfileSourceConfig `json:"source,omitempty"`

	AllowedResolutions []string `json:"allowed_resolutions,omitempty"`
	BlockedResolutions []string `json:"blocked_resolutions,omitempty"`
	AllowedQualities   []string `json:"allowed_qualities,omitempty"`
	BlockedQualities   []string `json:"blocked_qualities,omitempty"`
	AllowedCodecs      []string `json:"allowed_codecs,omitempty"`
	BlockedCodecs      []string `json:"blocked_codecs,omitempty"`
	RequireHDR         *bool    `json:"require_hdr,omitempty"`
	AllowedHDRs        []string `json:"allowed_hdrs,omitempty"`
	BlockedHDRs        []string `json:"blocked_hdrs,omitempty"`
	RequiredKeywords   []string `json:"required_keywords,omitempty"`
	ExcludedKeywords   []string `json:"excluded_keywords,omitempty"`
	// AllowedLanguages filters releases to those whose parsed Languages include at least
	// one of the listed codes (e.g. "en", "fi"). Alias words like "nordic" are expanded
	// by the parser, so a release titled "...NORDIC..." will match "da","fi","no","sv".
	AllowedLanguages []string `json:"allowed_languages,omitempty"`
	// BlockedLanguages drops releases whose parsed Languages include any of the listed codes.
	BlockedLanguages []string `json:"blocked_languages,omitempty"`
	// PreferredLanguages is used by the "language" sort criterion: releases that include
	// any preferred language rank higher than releases that do not.
	PreferredLanguages []string `json:"preferred_languages,omitempty"`
}

type IndexerConfig struct {
	Name                   string `json:"name"`
	URL                    string `json:"url"`
	APIKey                 string `json:"api_key"`
	APIPath                string `json:"api_path"`
	Type                   string `json:"type"`
	APIHitsDay             int    `json:"api_hits_day"`
	DownloadsDay           int    `json:"downloads_day"`
	RateLimitRPS           int    `json:"rate_limit_rps,omitempty"`
	TimeoutSeconds         int    `json:"timeout_seconds,omitempty"`
	SearchResultsCacheTime int    `json:"search_results_cache_time,omitempty"`
	Enabled                *bool  `json:"enabled,omitempty"`

	Username string `json:"username"`
	Password string `json:"password"`

	MovieCategories     string `json:"movie_categories,omitempty"`
	TVCategories        string `json:"tv_categories,omitempty"`
	SearchResultLimit   int    `json:"search_result_limit,omitempty"`
	SearchTitleLanguage string `json:"search_title_language,omitempty"`
	DisableIdSearch     *bool  `json:"disable_id_search,omitempty"`
	DisableStringSearch *bool  `json:"disable_string_search,omitempty"`

	// ContentScope restricts which requests this indexer participates in:
	// "anime" queries it only for anime content, "non_anime" for everything
	// except anime, ""/"all" for everything. Anime detection: Kitsu-addressed
	// requests are anime by definition, otherwise TMDB metadata decides
	// (animation not originally in English).
	ContentScope string `json:"content_scope,omitempty"`

	// VerifyTLS enables TLS certificate verification for this indexer.
	// Defaults to false (certificates NOT verified) to keep the historical
	// behavior for self-signed private indexers.
	VerifyTLS bool `json:"verify_tls,omitempty"`

	// ProxyURL is an optional HTTP or HTTPS proxy for this indexer (http://host:port or https://...).
	// When empty, HTTP_PROXY / HTTPS_PROXY / NO_PROXY apply via the default proxy resolution.
	ProxyURL string `json:"proxy_url,omitempty"`

	// QueryHeader overrides the global indexer_query_header for search and capability requests to this indexer.
	// Some indexers (e.g. SceneNZBs) gate content by User-Agent; leave empty to use the global setting.
	QueryHeader string `json:"query_header,omitempty"`
	// GrabHeader overrides the global indexer_grab_header for NZB download requests to this indexer.
	// Some indexers (e.g. SceneNZBs) return different NZBs depending on the downloader UA; leave empty to use the global setting.
	GrabHeader string `json:"grab_header,omitempty"`

	// SubscriptionExpiresAt is the date (YYYY-MM-DD) a paid subscription runs
	// out. Informational only: the UI shows it, nothing here acts on it.
	SubscriptionExpiresAt string `json:"subscription_expires_at,omitempty"`
}

// RuntimeIndexers returns a copy of list with the fields that only inform the
// UI cleared, so comparing two lists sees only what reaches an indexer
// client. Editing a subscription date must not ping the indexer on save or
// rebuild the running clients.
func RuntimeIndexers(list []IndexerConfig) []IndexerConfig {
	out := make([]IndexerConfig, len(list))
	for i, idx := range list {
		idx.SubscriptionExpiresAt = ""
		out[i] = idx
	}
	return out
}

// SubscriptionDateLayout is the date-only format of the SubscriptionExpiresAt
// fields on IndexerConfig and Provider.
const SubscriptionDateLayout = "2006-01-02"

// ValidateSubscriptionExpiresAt returns nil if raw is empty or a YYYY-MM-DD date.
func ValidateSubscriptionExpiresAt(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if _, err := time.Parse(SubscriptionDateLayout, s); err != nil {
		return fmt.Errorf("subscription expiry must be a date in YYYY-MM-DD format")
	}
	return nil
}

// ValidateIndexerProxyURL returns nil if raw is empty or a valid http(s) proxy URL.
func ValidateIndexerProxyURL(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("invalid proxy URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("proxy URL scheme must be http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("proxy URL must include a host")
	}
	return nil
}

// ValidateIndexerProxyReachable performs a lightweight TCP dial check to ensure
// the proxy endpoint is reachable.
func ValidateIndexerProxyReachable(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("invalid proxy URL: %w", err)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return fmt.Errorf("proxy URL must include a host")
	}
	port := strings.TrimSpace(u.Port())
	if port == "" {
		switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
		case "https":
			port = "443"
		default:
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return fmt.Errorf("proxy is unreachable at %s: %w", addr, err)
	}
	_ = conn.Close()
	return nil
}

// RedactProxyURLForAPI strips userinfo from a proxy URL for non-admin API responses.
func RedactProxyURLForAPI(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	u.User = nil
	return u.String()
}

// RedactDatabaseURLForAPI strips the credentials from a Postgres DSN for
// display. URL-form DSNs keep their host and database so the settings page can
// show what is configured; keyword-form DSNs (host=... password=...) are
// blanked wholesale, because there the secret is not confined to a userinfo
// section url.Parse can remove.
func RedactDatabaseURLForAPI(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "postgres://") && !strings.HasPrefix(s, "postgresql://") {
		return ""
	}
	return RedactProxyURLForAPI(s)
}

func (ic IndexerConfig) EffectiveTimeoutSeconds() int {
	if ic.TimeoutSeconds > 0 {
		return ic.TimeoutSeconds
	}
	if strings.EqualFold(strings.TrimSpace(ic.Type), "easynews") {
		return DefaultEasynewsIndexerTimeoutSeconds
	}
	if IsAggregatorIndexerType(ic.Type) {
		return DefaultAggregatorIndexerTimeoutSeconds
	}
	return DefaultInternalIndexerTimeoutSeconds
}

func (ic IndexerConfig) EffectiveTimeout() time.Duration {
	return time.Duration(ic.EffectiveTimeoutSeconds()) * time.Second
}

func normalizePlaybackStartupTimeoutSeconds(timeout int) int {
	if timeout < 1 || timeout > MaxPlaybackStartupTimeoutSeconds {
		return DefaultPlaybackStartupTimeoutSeconds
	}
	return timeout
}

func (c *Config) EffectivePlaybackStartupTimeoutSeconds() int {
	if c != nil {
		return normalizePlaybackStartupTimeoutSeconds(c.PlaybackStartupTimeoutSeconds)
	}
	return DefaultPlaybackStartupTimeoutSeconds
}

func (c *Config) EffectivePlaybackStartupTimeout() time.Duration {
	return time.Duration(c.EffectivePlaybackStartupTimeoutSeconds()) * time.Second
}

func (c *Config) EffectiveSpeculativePreProbingMaxAttempts() int {
	if c != nil {
		if c.SpeculativePreProbingMaxAttempts != 0 {
			return normalizeSpeculativePreProbingCount(c.SpeculativePreProbingMaxAttempts)
		}
		return normalizeSpeculativePreProbingCount(c.SpeculativePreProbingCount)
	}
	return DefaultSpeculativePreProbingMaxAttempts
}

// EffectivePreloadArticleCensus reports whether preloading runs the full
// article census (opt-in) rather than the sampled sweep.
func (c *Config) EffectivePreloadArticleCensus() bool {
	if c != nil && c.PreloadArticleCensus != nil {
		return *c.PreloadArticleCensus
	}
	return false
}

func normalizeSessionTTLMinutes(ttl int) int {
	if ttl < MinSessionTTLMinutes || ttl > MaxSessionTTLMinutes {
		return DefaultSessionTTLMinutes
	}
	return ttl
}

func normalizeSessionPostPlaybackTTLMinutes(ttl int) int {
	if ttl < MinSessionPostPlaybackTTLMinutes || ttl > MaxSessionPostPlaybackTTLMinutes {
		return DefaultSessionPostPlaybackTTLMinutes
	}
	return ttl
}

// ClampPreloadAttempts bounds a per-stream preload attempt count the same way
// the deployment default is bounded: never negative, at most 5.
func ClampPreloadAttempts(count int) int {
	return normalizeSpeculativePreProbingCount(count)
}

func normalizeSpeculativePreProbingCount(count int) int {
	if count < 0 {
		return 0
	}
	if count > 5 {
		return 5
	}
	return count
}

func (c *Config) EffectiveSessionTTLSeconds() int {
	if c != nil {
		return normalizeSessionTTLMinutes(c.SessionTTLMinutes) * 60
	}
	return DefaultSessionTTLMinutes * 60
}

func (c *Config) EffectiveSessionPostPlaybackTTLSeconds() int {
	if c != nil {
		return normalizeSessionPostPlaybackTTLMinutes(c.SessionPostPlaybackTTLMinutes) * 60
	}
	return DefaultSessionPostPlaybackTTLMinutes * 60
}

const (
	DefaultLibrarySearchMode     = "combine"
	DefaultLibraryMaxItems       = 5000
	DefaultLibraryMaxSizeMB      = 250
	DefaultLibraryVerifyTTLHours = 168 // 7 days
	DefaultBadReleaseTTLHours    = 336 // 14 days
	// DefaultVariantAttempts is how many copies of one release playback tries
	// before moving on to a different release. One by default: the copies are
	// worth merging so the list is not cluttered with them, but a release that
	// is gone is gone in all of its copies, and walking a second one costs a
	// playback startup the failover walk would have spent on a different
	// release.
	DefaultVariantAttempts = 1
	// VariantAttemptsUnlimited asks for every copy the merge kept.
	VariantAttemptsUnlimited = -1
	// DefaultJellyfinMaxPlaybackSources is how many ranked candidates
	// PlaybackInfo offers when the operator has not set a limit.
	DefaultJellyfinMaxPlaybackSources = 20
)

func (c *Config) EffectiveLibrarySearchMode() string {
	if c != nil && strings.TrimSpace(c.LibrarySearchMode) != "" {
		mode := strings.ToLower(strings.TrimSpace(c.LibrarySearchMode))
		switch mode {
		case "library_first", "combine", "fallback_only", "disabled":
			return mode
		}
	}
	return DefaultLibrarySearchMode
}

func (c *Config) EffectiveLibraryMaxItems() int {
	if c != nil && c.LibraryMaxItems > 0 {
		return c.LibraryMaxItems
	}
	return DefaultLibraryMaxItems
}

func (c *Config) EffectiveLibraryMaxSizeMB() int {
	if c != nil && c.LibraryMaxSizeMB > 0 {
		return c.LibraryMaxSizeMB
	}
	return DefaultLibraryMaxSizeMB
}

// EffectiveJellyfinResolveOnOpen reports whether a Jellyfin item document
// resolves its releases when opened. Unset means yes: a picker built from
// placeholder sources is worse than paying for the search.
func (c *Config) EffectiveJellyfinResolveOnOpen() bool {
	if c != nil && c.JellyfinResolveOnOpen != nil {
		return *c.JellyfinResolveOnOpen
	}
	return true
}

func (c *Config) EffectiveLibraryAutoSave() bool {
	if c != nil && c.LibraryAutoSave != nil {
		return *c.LibraryAutoSave
	}
	return true
}

// EffectiveLibraryVerifyTTL is the age past which a cached release is re-STATed
// by the background freshness sweep. Returns 0 when disabled (config < 0).
func (c *Config) EffectiveLibraryVerifyTTL() time.Duration {
	hours := DefaultLibraryVerifyTTLHours
	if c != nil && c.LibraryVerifyTTLHours != 0 {
		if c.LibraryVerifyTTLHours < 0 {
			return 0 // disabled
		}
		hours = c.LibraryVerifyTTLHours
	}
	return time.Duration(hours) * time.Hour
}

// EffectiveBadReleaseTTL is how long a definitive bad-release verdict (article
// hole / corruption) keeps that release filtered from search results before it
// is eligible for retry. Returns 0 when disabled (config < 0).
func (c *Config) EffectiveBadReleaseTTL() time.Duration {
	hours := DefaultBadReleaseTTLHours
	if c != nil && c.BadReleaseTTLHours != 0 {
		if c.BadReleaseTTLHours < 0 {
			return 0 // disabled
		}
		hours = c.BadReleaseTTLHours
	}
	return time.Duration(hours) * time.Hour
}

func (c *Config) IsErrorVideoMuted() bool {
	if c != nil && c.MuteErrorVideo != nil {
		return *c.MuteErrorVideo
	}
	return false
}

// NormalizeAvailNZBMode collapses the stored mode onto "on" or "off". AvailNZB
// is opt-in: only a mode that explicitly names it resolves to "on", so an empty
// or unrecognized value stays off and the service is never contacted for a user
// who never asked for it. See issue #194.
func NormalizeAvailNZBMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "on", "full", "status_only":
		return "on"
	default:
		return "off"
	}
}

func NormalizeSearchTitleLanguage(language string) string {
	trimmed := strings.TrimSpace(language)
	if strings.EqualFold(trimmed, "original") {
		return ""
	}
	return trimmed
}

func NormalizeSearchTitleLanguages(languages []string) []string {
	if len(languages) == 0 {
		return nil
	}
	normalized := make([]string, 0, len(languages))
	seen := make(map[string]bool, len(languages))
	for _, language := range languages {
		value := NormalizeSearchTitleLanguage(language)
		key := strings.ToLower(value)
		if seen[key] {
			continue
		}
		seen[key] = true
		normalized = append(normalized, value)
	}
	if len(normalized) == 0 {
		return nil
	}
	return normalized
}

func DefaultIDSearchTitleLanguages() []string {
	return []string{"en-US", ""}
}

func NormalizeSeriesSearchScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case SeriesSearchScopeSeasonEpisode,
		SeriesSearchScopeSeason,
		SeriesSearchScopeNone,
		SeriesSearchScopeAirDate:
		return strings.ToLower(strings.TrimSpace(scope))
	case legacySeriesSearchScopeAbsolute,
		legacySeriesSearchScopeEpisodeParam,
		legacySeriesSearchScopeEpisodeQuery:
		return SeriesSearchScopeSeasonEpisode
	case legacySeriesSearchScopeSeasonParam,
		legacySeriesSearchScopeSeasonQuery:
		return SeriesSearchScopeSeason
	}
	return SeriesSearchScopeSeasonEpisode
}

func normalizeSeriesSearchScopeFromLegacy(scope string, useSeasonEpisodeParams *bool) string {
	normalizedScope := strings.ToLower(strings.TrimSpace(scope))
	if normalizedScope != "" {
		return NormalizeSeriesSearchScope(normalizedScope)
	}
	if useSeasonEpisodeParams != nil {
		return SeriesSearchScopeSeasonEpisode
	}
	return normalizedScope
}

// NormalizeSearchMode maps a raw search mode to "id", "dynamic" or "text";
// anything else is a text search, which is what an unset mode has always been.
func NormalizeSearchMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case SearchModeID:
		return SearchModeID
	case SearchModeDynamic:
		return SearchModeDynamic
	}
	return SearchModeText
}

func SeriesSearchScopeUsesSeasonParams(scope, searchMode string) bool {
	if !strings.EqualFold(strings.TrimSpace(searchMode), "id") {
		return false
	}
	switch NormalizeSeriesSearchScope(scope) {
	case SeriesSearchScopeSeasonEpisode, SeriesSearchScopeSeason, SeriesSearchScopeAirDate:
		return true
	default:
		return false
	}
}

// SeriesSearchScopeSearchTarget is the season and episode an id search sends
// for the scope. An air-date scope sends airDate's year and month/day in
// place of the request's own numbers, and nothing when there is no date.
func SeriesSearchScopeSearchTarget(scope, searchMode, season, episode, airDate string) (string, string) {
	if !SeriesSearchScopeUsesSeasonParams(scope, searchMode) {
		return "", ""
	}
	switch NormalizeSeriesSearchScope(scope) {
	case SeriesSearchScopeAirDate:
		terms, _ := ParseAirDateTerms(airDate)
		return terms.Season, terms.Episode
	case SeriesSearchScopeSeasonEpisode:
		return strings.TrimSpace(season), strings.TrimSpace(episode)
	case SeriesSearchScopeSeason:
		return strings.TrimSpace(season), ""
	default:
		return "", ""
	}
}

// AirDateTerms is how a daily show's air date (YYYY-MM-DD) is asked for: by id
// as the year and the month and day as MM/DD — the newznab convention Sonarr
// uses for daily series, which indexers that number such episodes 102 for 2
// January resolve the same way — and by title as "2026 01 02", spaced as
// normalized query text is.
type AirDateTerms struct {
	Season  string
	Episode string
	Text    string
}

// ParseAirDateTerms is the terms for airDate, and false for anything that is
// not a valid date. It is the one place an air date becomes a query, so the id
// request, the title request and the log say the same thing.
func ParseAirDateTerms(airDate string) (AirDateTerms, bool) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(airDate))
	if err != nil {
		return AirDateTerms{}, false
	}
	return AirDateTerms{Season: d.Format("2006"), Episode: d.Format("01/02"), Text: d.Format("2006 01 02")}, true
}

type Config struct {
	ConfigVersion int `json:"config_version,omitempty"`

	Indexers []IndexerConfig `json:"indexers"`

	AddonPort          int    `json:"addon_port"`
	AddonBaseURL       string `json:"addon_base_url"`
	LogLevel           string `json:"log_level"`
	VerboseNNTPLogging bool   `json:"verbose_nntp_logging,omitempty"`
	// SearchDebugStream prepends a non-playable-looking debug row to every
	// stream response summarizing the search funnel (per-indexer timings and
	// filter drops). Selecting it plays the top real result via redirect, so
	// autoplay clients lose nothing.
	SearchDebugStream bool `json:"search_debug_stream,omitempty"`

	AdminUsername           string `json:"admin_username"`
	AdminPasswordHash       string `json:"admin_password_hash"`
	AdminMustChangePassword bool   `json:"admin_must_change_password"`
	AdminToken              string `json:"admin_token"`

	// Trusted-proxy authentication. When both are set, a request that arrives
	// from one of TrustedProxies and carries a non-empty TrustedProxyAuthHeader
	// is treated as the admin without the dashboard login: the proxy in front
	// (Authelia, Authentik, oauth2-proxy) already authenticated the person and
	// wrote their name into that header. Entries are CIDRs or single addresses.
	// See docs/configuration.md, "Behind a reverse-proxy login".
	TrustedProxyAuthHeader string   `json:"trusted_proxy_auth_header,omitempty"`
	TrustedProxies         []string `json:"trusted_proxies,omitempty"`

	Providers []Provider `json:"providers"`

	ProxyPort     int    `json:"proxy_port"`
	ProxyHost     string `json:"proxy_host"`
	ProxyEnabled  bool   `json:"proxy_enabled"`
	ProxyAuthUser string `json:"proxy_auth_user"`
	ProxyAuthPass string `json:"proxy_auth_pass"`

	// NewznabEnabled serves the configured indexers as one Newznab API at
	// /newznab/api, for any Newznab-compatible application. It rides on
	// the addon listener, so unlike the NNTP proxy it needs no host or port —
	// only the credential below.
	NewznabEnabled bool `json:"newznab_enabled"`
	// NewznabAPIKey is that endpoint's only credential; clients send it as the
	// apikey parameter, the one form every Newznab client speaks. It is
	// generated when empty rather than defaulting to blank, because a blank
	// key would either lock the endpoint out of use or leave it open.
	NewznabAPIKey string `json:"newznab_api_key"`

	// JellyfinServerID is the stable id Jellyfin clients key their saved
	// servers and per-server state by. The Jellyfin endpoint itself is always
	// served at /jellyfin on the addon listener: like a manifest URL it is
	// only reachable with a stream's credentials, so it needs no switch.
	// Clients (Swiftfin, Infuse, Findroid, ...) sign in with a stream name
	// and that stream's password or token. Generated when empty and never
	// rotated afterwards: changing it makes every client forget its login.
	JellyfinServerID string `json:"jellyfin_server_id"`
	// JellyfinMaxPlaybackSources caps how many ranked candidates PlaybackInfo
	// hands a client as media sources. Some pickers (SenPlayer's) break on a
	// long list; the candidates are already ranked best-first, so capping
	// only drops the tail. Defaulted to 20 when zero.
	JellyfinMaxPlaybackSources int `json:"jellyfin_max_playback_sources,omitempty"`
	// JellyfinResolveOnOpen runs the indexer search when a title page is
	// opened, rather than waiting for PlaybackInfo. Clients build their
	// version picker from the item document's MediaSources (SenPlayer and
	// Infuse both do), so without this an unplayed title offers no list of
	// releases at all — only whatever the server nominated.
	//
	// Default true, at the cost of one indexer search per title page opened.
	// The alternative was fabricating placeholder sources to make a picker
	// appear, which is a picker with nothing real in it. A pointer so an
	// explicit false survives LoadFile, which replaces the whole struct and
	// would otherwise turn "off" back into the default.
	JellyfinResolveOnOpen *bool `json:"jellyfin_resolve_on_open,omitempty"`

	// NFSEnabled serves the release library as a read-only NFSv3 export, so a
	// media server that wants files (Plex) can mount it. Off by default; set
	// on the Integrations tab or by env. See docs/nfs.md.
	NFSEnabled bool `json:"nfs_enabled,omitempty"`
	// NFSHost is the address the export listens on. Empty means every
	// interface; the export has no authentication beyond the stream token in
	// the mount path, so a LAN or VPN address is the sensible setting.
	NFSHost string `json:"nfs_host,omitempty"`
	// NFSPort is the TCP port for both the MOUNT and NFS programs. Zero means
	// DefaultNFSPort.
	NFSPort int `json:"nfs_port,omitempty"`

	// SabnzbdEnabled serves a SABnzbd-compatible download-client API, so
	// Radarr and Sonarr can hand StreamNZB the NZBs they grab; each one is
	// validated and stored in the library and reported complete at its path
	// on the NFS export. A stream token is the API key. Off by default; set
	// on the Integrations tab or by env. See docs/sabnzbd.md.
	SabnzbdEnabled bool `json:"sabnzbd_enabled,omitempty"`
	// SabnzbdCompleteDir is where the *arr sees the NFS export mounted; the
	// completed path it is given is this directory plus the export path.
	// Empty means DefaultSabnzbdCompleteDir.
	SabnzbdCompleteDir string `json:"sabnzbd_complete_dir,omitempty"`
	// SabnzbdCategories lists extra category names get_config advertises,
	// comma-separated. An *arr refuses to save a download client whose
	// category the client does not list, so a name beyond the usual ones
	// (tv, movies, anime, sonarr, radarr) has to be declared here, or have
	// been seen on an earlier job. Env only (SABNZBD_CATEGORIES).
	SabnzbdCategories string `json:"sabnzbd_categories,omitempty"`
	// ArrNotify lists Radarr and Sonarr instances to tell when a release
	// they imported goes bad, as "url|apikey" entries separated by commas
	// (http://sonarr:8989|abc,http://radarr:7878|def). Each is asked to
	// rescan its files, so it notices the missing one and searches again.
	// Env only (ARR_NOTIFY).
	ArrNotify string `json:"arr_notify,omitempty"`

	AvailNZBURL    string `json:"-"`
	AvailNZBAPIKey string `json:"-"`

	TMDBAPIKey         string `json:"tmdb_api_key,omitempty"`
	IndexerQueryHeader string `json:"indexer_query_header,omitempty"`
	IndexerGrabHeader  string `json:"indexer_grab_header,omitempty"`
	ProviderHeader     string `json:"provider_header,omitempty"`
	IndexerProxyURL    string `json:"indexer_proxy_url,omitempty"`

	TVDBAPIKey string `json:"tvdb_api_key,omitempty"`

	// SimklClientID is the Simkl app the PIN account-link flow authorizes
	// against. Empty means the key baked in at build time; the account's
	// access token itself lives in the state store, not here.
	SimklClientID string `json:"simkl_client_id,omitempty"`
	// SimklScrobble was the server-wide scrobble switch.
	// Deprecated: superseded by StreamEntry.SimklScrobble, because the account
	// is one per stream and a server-wide switch filed every household
	// member's viewing into whoever linked it. Kept so old configs unmarshal
	// and are cleared on load (clearLegacyScrobbleSwitch).
	SimklScrobble bool `json:"simkl_scrobble,omitempty"`

	// MDBListClientID is the MDBList app the device-code account link
	// authorizes against. Empty means the id baked in at build time; the
	// account's tokens themselves live in the state store, not here.
	MDBListClientID string `json:"mdblist_client_id,omitempty"`

	// DatabaseDriver selects the persistence backend: "sqlite" (default,
	// <data dir>/streamnzb.db) or "postgres". DatabaseURL is the Postgres
	// connection string. Changing either is applied by a config reload —
	// see initialization.ReloadDatabase — not only at startup.
	DatabaseDriver string `json:"database_driver,omitempty"`
	DatabaseURL    string `json:"database_url,omitempty"`
	// DatabaseSkipMigration suppresses carrying data across when the backend
	// changes. The migration copies in whichever direction the switch goes and
	// leaves the database being left untouched, so the default is to run it.
	DatabaseSkipMigration bool `json:"database_skip_migration,omitempty"`

	Streams map[string]*StreamEntry `json:"streams,omitempty"`

	MovieSearchQueries  []SearchQueryConfig   `json:"movie_search_queries,omitempty"`
	SeriesSearchQueries []SearchQueryConfig   `json:"series_search_queries,omitempty"`
	FilterProfiles      []FilterProfileConfig `json:"filter_profiles,omitempty"`
	// MetadataProfiles are the named metadata profiles streams bind by name.
	// Deliberately not omitempty: nil means "never migrated" (the one-shot
	// legacy conversion runs), while a persisted [] means the user deleted
	// every profile and must stay that way.
	MetadataProfiles []MetadataProfileConfig `json:"metadata_profiles"`
	// FormatProfiles are the named result-format profiles streams bind by
	// name. Same nil-vs-empty marker semantics as MetadataProfiles.
	FormatProfiles []FormatProfileConfig `json:"format_profiles"`
	// DefineLibraries are shared bundles of define rules, available to every
	// filter profile through matched("Name") — see DefineLibraryConfig.
	DefineLibraries []DefineLibraryConfig `json:"define_libraries,omitempty"`

	// CatalogSourceNetworks lists the non-public networks a metadata profile's
	// external catalog source may resolve to. Fetching an operator-supplied URL
	// otherwise refuses to connect to any private, loopback or link-local
	// address, so that a pasted manifest cannot be turned into a probe of the
	// infrastructure this server runs on (SSRF).
	//
	// Listing a network here is how a self-hosted Stremio addon on the LAN
	// becomes reachable — "192.168.1.0/24", or the single host it runs on.
	// Entries are CIDRs or bare addresses, exactly like TrustedProxies, and a
	// catch-all such as 0.0.0.0/0 is rejected rather than silently disabling
	// the check. Subtitle providers on the LAN use the same list. See docs/metadata.md,
	// "Self-hosted catalog sources".
	CatalogSourceNetworks []string `json:"catalog_source_networks,omitempty"`

	// SubtitleProviders are Stremio-compatible subtitle add-ons the Stremio
	// adapter queries when a client asks for subtitles. Empty means the feature
	// is off. Each URL is a secret (many add-ons embed an API key in the path),
	// so RedactForAPI blanks it. See docs/integrations.md, "Subtitle providers".
	SubtitleProviders []SubtitleProvider `json:"subtitle_providers,omitempty"`

	// MemoryLimitMB sets a soft limit on total Go heap (runtime/debug.SetMemoryLimit). 0 = no limit.
	// When set, segment cache is automatically 80% of this limit.
	// Use this to stop memory climbing; the runtime will GC more aggressively to stay under the limit.
	MemoryLimitMB int `json:"memory_limit_mb,omitempty"`

	// KeepLogFiles is how many log files to keep (current streamnzb.log + rotated streamnzb-*.log). Default 9.
	// Where those files live is set by -log-file / LOG_PATH — see env.LogPath.
	KeepLogFiles int `json:"keep_log_files,omitempty"`

	// NZBHistoryRetentionDays controls how many days NZB attempt history is kept. Default 90.
	NZBHistoryRetentionDays int `json:"nzb_history_retention_days,omitempty"`
	// MetricsRetentionDays is how many days of dashboard metric samples
	// (provider, indexer and performance tables) are kept. 0 follows
	// NZBHistoryRetentionDays. Config file or METRICS_RETENTION_DAYS.
	MetricsRetentionDays int `json:"metrics_retention_days,omitempty"`

	// FFprobePath specifies an optional custom path to the ffprobe binary.
	FFprobePath string `json:"ffprobe_path,omitempty"`

	// PlaybackStartupTimeoutSeconds bounds probe/open work before the first playable response is ready. Default 5.
	PlaybackStartupTimeoutSeconds int `json:"playback_startup_timeout_seconds,omitempty"`
	// SessionTTLMinutes controls how long a deferred/inactive stream session is kept in memory. Default 30.
	SessionTTLMinutes int `json:"session_ttl_minutes,omitempty"`
	// SessionPostPlaybackTTLMinutes controls how long a session stays in memory after playback ends (paused/stopped). Default 240 (4 hours).
	SessionPostPlaybackTTLMinutes int `json:"session_post_playback_ttl_minutes,omitempty"`

	// SpeculativePreProbingMaxAttempts controls how many top candidate streams to speculatively probe sequentially until a working candidate is verified. Default 3 (max 5).
	SpeculativePreProbingMaxAttempts int `json:"speculative_preprobing_max_attempts,omitempty"`
	// SpeculativePreProbingCount is kept for backward compatibility with legacy configs.
	SpeculativePreProbingCount int `json:"speculative_pre_probing_count,omitempty"`
	// PreloadArticleCensus makes preloading STAT every article of the selected
	// file (in an order that keeps any prefix a uniform sample) instead of
	// sampling the first two volumes densely and six points per later volume.
	// Costs STAT connections and preload time; off by default.
	PreloadArticleCensus *bool `json:"preload_article_census,omitempty"`

	// LibrarySearchMode controls SQLite library search priority ("library_first", "combine", "fallback_only", "disabled"). Default "combine".
	LibrarySearchMode string `json:"library_search_mode,omitempty"`
	// LibraryMaxItems controls maximum number of entries cached in SQLite library. Default 5000.
	LibraryMaxItems int `json:"library_max_items,omitempty"`
	// LibraryMaxSizeMB controls maximum storage size in MB for SQLite library. Default 250.
	LibraryMaxSizeMB int `json:"library_max_size_mb,omitempty"`
	// LibraryVerifyTTLHours: a background sweep re-STATs cached releases older than this many hours and prunes dead ones. Default 168 (7 days); negative disables.
	LibraryVerifyTTLHours int `json:"library_verify_ttl_hours,omitempty"`
	// BadReleaseTTLHours: releases with a definitive bad verdict (missing/corrupt articles) are filtered from results for this many hours. Default 336 (14 days); negative disables.
	BadReleaseTTLHours int `json:"bad_release_ttl_hours,omitempty"`
	// LibraryAutoSave automatically persists successful NZBs and blueprints to SQLite. Default true.
	LibraryAutoSave *bool `json:"library_auto_save,omitempty"`
	// LibraryScoreBonus is the legacy global library ranking bonus.
	// Deprecated: superseded by FilterProfileConfig.LibraryScoreBonus; kept only
	// so old configs unmarshal and migrate their value into profiles on load.
	LibraryScoreBonus int `json:"library_score_bonus,omitempty"`

	// AvailNZBMode controls how the AvailNZB integration behaves. It is
	// opt-in — an install that never turned it on never contacts the service,
	// not even to register an API key.
	// "on"  - fetch availability status and report playback results.
	// "off" - disable AvailNZB entirely (no GET, no POST, no registration).
	AvailNZBMode string `json:"availnzb_mode,omitempty"`

	// MuteErrorVideo controls whether the "Failed to start video" playback error stream is muted.
	MuteErrorVideo *bool `json:"mute_error_video,omitempty"`

	// Metadata is the legacy global metadata-provider section.
	// Deprecated: superseded by MetadataProfiles + per-stream bindings; kept so
	// old configs unmarshal and migrate on load (seedMetadataProfiles). Only
	// the Enabled field is still live, as the METADATA_ENABLED env kill-switch
	// target read by EffectiveMetadataEnabled.
	Metadata MetadataConfig `json:"metadata,omitempty"`

	LoadedPath string `json:"-"`

	ResetLegacyStreamState bool `json:"-"`
}

// MetadataConfig is the metadata-provider section. Catalogs lists the enabled
// catalogs from the built-in registry in display order. nil means "never
// configured" (registry defaults apply); an explicitly saved empty list means
// none — the tag must not be omitempty or the two collapse on save. Unknown
// ids are ignored read-side so a stale config never breaks the manifest.
type MetadataConfig struct {
	// Enabled is the master switch, on by default — nil means on, so only an
	// explicit false turns the provider off (and survives saves).
	Enabled  *bool           `json:"enabled,omitempty"`
	Catalogs []CatalogToggle `json:"catalogs"`

	// Per-media-type meta sources. Empty means the default; unknown values
	// normalize to the default read-side. Today only series has a real
	// choice (TVDB default, TMDB alternative) — movies are TMDB-only and
	// anime Kitsu-only, the fields exist so future sources slot in without
	// a config migration.
	MovieSource  string `json:"movie_source,omitempty"`
	SeriesSource string `json:"series_source,omitempty"`
	AnimeSource  string `json:"anime_source,omitempty"`

	// TVMazeAirDates lets TVMaze override episode air dates (and drive the
	// unaired-episode gate). nil means enabled.
	TVMazeAirDates *bool `json:"tvmaze_air_dates,omitempty"`

	// Language is the display language for meta responses and catalog rows,
	// as a TMDB-style tag ("de-DE"). Empty means English. TMDB content
	// localizes fully; TVDB series overlay translated names and overviews
	// where TheTVDB has them, falling back to the default record.
	Language string `json:"language,omitempty"`
}

// EffectiveMetadataEnabled reports whether the metadata provider (meta +
// catalog resources) may serve at all. Default true. Since the profile
// migration this is a global kill-switch (METADATA_ENABLED env) layered above
// the per-stream profile bindings, which are what actually enable metadata
// for a stream; the migration reads the persisted value once, then clears it.
func (c *Config) EffectiveMetadataEnabled() bool {
	if c == nil || c.Metadata.Enabled == nil {
		return true
	}
	return *c.Metadata.Enabled
}

// EffectiveSeriesMetaSource returns the primary series meta source: "tvdb"
// (default) or "tmdb". Whichever is not primary stays the fallback.
func (c *Config) EffectiveSeriesMetaSource() string {
	if c != nil && c.Metadata.SeriesSource == "tmdb" {
		return "tmdb"
	}
	return "tvdb"
}

// EffectiveMetadataLanguage returns the configured metadata display language
// tag, or "" for the English default. en-US normalizes to "" — it is what the
// sources serve without a language anyway, so the default path stays
// parameter-free (and cache keys stay stable).
func (c *Config) EffectiveMetadataLanguage() string {
	if c == nil {
		return ""
	}
	lang := strings.TrimSpace(c.Metadata.Language)
	if strings.EqualFold(lang, "en-US") || strings.EqualFold(lang, "en") {
		return ""
	}
	return lang
}

// EffectiveTVMazeAirDates reports whether TVMaze air-date overlays and gating
// are enabled. Default true.
func (c *Config) EffectiveTVMazeAirDates() bool {
	if c == nil || c.Metadata.TVMazeAirDates == nil {
		return true
	}
	return *c.Metadata.TVMazeAirDates
}

// CatalogToggle enables or disables one registry catalog by id.
type CatalogToggle struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
	// Name replaces a built-in catalog's display name; empty keeps the default.
	// Imported catalogs are named by ExternalCatalogConfig.Name instead.
	Name string `json:"name,omitempty"`
}

// SubtitleProvider is one configured subtitle add-on. Name is the non-secret
// label shown in the UI and used in logs; URL is the add-on's manifest URL.
type SubtitleProvider struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type StreamEntry struct {
	Username string `json:"username"`
	Token    string `json:"token"`
	// PasswordHash lets a stream sign in with a password instead of its
	// token, for clients where the token is typed by hand on a remote. It is
	// an argon2id hash, empty when no password is set, and never leaves the
	// server. The token stays a valid password either way.
	PasswordHash      string `json:"password_hash,omitempty"`
	Order             int    `json:"order,omitempty"`
	FilterSortingMode string `json:"filter_sorting_mode,omitempty"`
	IndexerMode       string `json:"indexer_mode,omitempty"`
	UseAvailNZB       *bool  `json:"use_availnzb,omitempty"`
	FilterAvailNZB    *bool  `json:"filter_availnzb,omitempty"`
	EnableFailover    *bool  `json:"enable_failover,omitempty"`
	// VariantAttempts caps how many copies of one release playback may try
	// before moving on to a different release. 0 means the default
	// (DefaultVariantAttempts), -1 means every copy the merge kept.
	VariantAttempts  int    `json:"variant_attempts,omitempty"`
	ResultsMode      string `json:"results_mode,omitempty"`
	AutoAddProviders *bool  `json:"auto_add_providers,omitempty"`
	AutoAddIndexers  *bool  `json:"auto_add_indexers,omitempty"`
	// UnairedSearchGate skips this stream's indexer fan-out for an episode a
	// trusted source says has not aired yet. nil means enabled. It is per
	// stream rather than global because what counts as too early depends on
	// which indexers the stream asks and how fast their scene posts.
	UnairedSearchGate  *bool    `json:"unaired_search_gate,omitempty"`
	ProviderSelections []string `json:"provider_selections,omitempty"`
	// ProviderConnectionLimits caps how many of a provider's connections this
	// stream may hold at once during playback, by provider name. A missing or
	// zero entry means uncapped. It is a ceiling, not a reservation: it stops
	// one stream monopolizing a provider, but does not hold connections back
	// for anyone.
	ProviderConnectionLimits map[string]int `json:"provider_connection_limits,omitempty"`
	// DisabledProviders are selected providers this stream currently does not
	// use. Disabling rather than removing is what makes a stream-level opinion
	// survive automatic sync: sync owns which providers are in the list, this
	// owns which of them are active.
	DisabledProviders   []string                       `json:"disabled_providers,omitempty"`
	IndexerSelections   []string                       `json:"indexer_selections,omitempty"`
	IndexerOverrides    map[string]IndexerSearchConfig `json:"indexer_overrides,omitempty"`
	MovieSearchQueries  []string                       `json:"movie_search_queries,omitempty"`
	SeriesSearchQueries []string                       `json:"series_search_queries,omitempty"`
	FilterProfileName   string                         `json:"filter_profile_name,omitempty"`
	// FilterProfileByType selects a profile per content kind — "movie",
	// "series", "anime_movie" or "anime_show" — falling back to
	// FilterProfileName when a kind has no entry. Anime is matched first when
	// the request resolved via Kitsu.
	FilterProfileByType map[string]string `json:"filter_profile_by_type,omitempty"`
	// MetadataProfileName binds a metadata profile by name. Empty means
	// metadata off for this stream — the manifest stays stream-only.
	MetadataProfileName string `json:"metadata_profile_name,omitempty"`
	MuteErrorVideo      *bool  `json:"mute_error_video,omitempty"`
	// FormatProfileName binds a result-format profile by name. Empty means
	// the built-in format.
	FormatProfileName string `json:"format_profile_name,omitempty"`
	// ResultNameTemplate and ResultDescriptionTemplate are the legacy inline
	// result templates.
	// Deprecated: superseded by FormatProfileName; kept so old configs
	// unmarshal and migrate on load (migrateFormatProfiles), and as a
	// fallback for entries written by external tooling.
	ResultNameTemplate        string `json:"result_name_template,omitempty"`
	ResultDescriptionTemplate string `json:"result_description_template,omitempty"`
	// AddonName replaces the manifest name this stream reports to clients.
	// Empty keeps the default, which is the service name plus the stream name.
	AddonName string `json:"addon_name,omitempty"`
	// PreloadAttempts is how many of this stream's top search results are
	// preloaded in the background after a search — downloaded, mapped and
	// validated so the pick starts instantly. nil inherits the deployment
	// default (EffectiveSpeculativePreProbingMaxAttempts, historically a
	// global setting); 0 disables preloading for this stream.
	PreloadAttempts *int `json:"preload_attempts,omitempty"`
	// SimklScrobble and MDBListScrobble report this stream's playback to the
	// account this stream has linked for that service. Off by default, and
	// independent of the link: a stream may link Simkl for its watchlist rows
	// without reporting anything back to it.
	SimklScrobble   bool `json:"simkl_scrobble,omitempty"`
	MDBListScrobble bool `json:"mdblist_scrobble,omitempty"`
}

// DefaultLibraryScoreBonus is the ranking bonus added to cached library
// releases when a profile does not set its own value.
const DefaultLibraryScoreBonus = 500

// EffectiveLibraryScoreBonus is the ranking bonus added to cached library
// releases for this profile. Nil (unset) uses the default; negative disables
// the bonus entirely.
func (fp *FilterProfileConfig) EffectiveLibraryScoreBonus() int {
	if fp == nil || fp.LibraryScoreBonus == nil {
		return DefaultLibraryScoreBonus
	}
	if *fp.LibraryScoreBonus < 0 {
		return 0
	}
	return *fp.LibraryScoreBonus
}

// AsIndexerSearchConfigFor is the plan's per-indexer search config for one
// attempt. The address decides which kind of search the indexers are asked
// for, so an indexer that cannot answer that kind sits the attempt out — which
// is a capability of the indexer, not something the plan grants it. See
// MergeIndexerSearch.
func (sq *SearchQueryConfig) AsIndexerSearchConfigFor(attempt SearchAttempt) *IndexerSearchConfig {
	if sq == nil {
		return nil
	}
	out := &IndexerSearchConfig{SearchResultLimit: sq.SearchResultLimit}
	disableID := NormalizeSearchAddress(attempt.Address) != SearchAddressID
	disableString := !disableID
	out.DisableIdSearch = &disableID
	out.DisableStringSearch = &disableString
	if language := attempt.TitleLanguage(); language != "" {
		out.SearchTitleLanguage = &language
	}
	if categories := strings.TrimSpace(sq.Categories); categories != "" {
		out.Categories = &categories
	}
	return out
}

func (c *Config) GetSearchQueryByName(contentType, name string) *SearchQueryConfig {
	if c == nil || name == "" {
		return nil
	}
	target := strings.ToLower(strings.TrimSpace(name))
	var queries []SearchQueryConfig
	if contentType == "movie" {
		queries = c.MovieSearchQueries
	} else {
		queries = c.SeriesSearchQueries
	}
	for i := range queries {
		if strings.ToLower(strings.TrimSpace(queries[i].Name)) == target {
			return &queries[i]
		}
	}
	return nil
}

func MergeIndexerSearch(ic *IndexerConfig, override *IndexerSearchConfig, global *Config) *IndexerSearchConfig {
	out := &IndexerSearchConfig{}
	const defaultLimit = 0
	out.SearchResultLimit = defaultLimit
	if ic != nil && ic.SearchResultLimit > 0 {
		out.SearchResultLimit = ic.SearchResultLimit
	}
	if override != nil && override.SearchResultLimit > 0 {
		out.SearchResultLimit = override.SearchResultLimit
	}
	s := ""
	if ic != nil && ic.SearchTitleLanguage != "" {
		s = ic.SearchTitleLanguage
	}
	if override != nil && override.SearchTitleLanguage != nil {
		s = *override.SearchTitleLanguage
	}
	out.SearchTitleLanguage = &s

	mc := ""
	if ic != nil {
		mc = ic.MovieCategories
	}
	if override != nil && override.MovieCategories != nil {
		mc = *override.MovieCategories
	}
	if mc != "" {
		out.MovieCategories = &mc
	}

	tc := ""
	if ic != nil {
		tc = ic.TVCategories
	}
	if override != nil && override.TVCategories != nil {
		tc = *override.TVCategories
	}
	if tc != "" {
		out.TVCategories = &tc
	}

	if override != nil && override.Categories != nil && strings.TrimSpace(*override.Categories) != "" {
		planCategories := strings.TrimSpace(*override.Categories)
		out.Categories = &planCategories
	}

	// Whether an indexer can be asked by id, or by title text, is a capability
	// of the indexer — so either side saying no is a no. The override carries
	// the attempt's address (an id attempt disables text search and vice
	// versa); letting it win outright would have a plan force an id search on
	// an indexer configured not to serve one.
	disableID := false
	if ic != nil && ic.DisableIdSearch != nil {
		disableID = *ic.DisableIdSearch
	}
	if override != nil && override.DisableIdSearch != nil {
		disableID = disableID || *override.DisableIdSearch
	}
	out.DisableIdSearch = &disableID

	disableString := false
	if ic != nil && ic.DisableStringSearch != nil {
		disableString = *ic.DisableStringSearch
	}
	if override != nil && override.DisableStringSearch != nil {
		disableString = disableString || *override.DisableStringSearch
	}
	out.DisableStringSearch = &disableString

	scope := IndexerContentScopeAll
	if ic != nil {
		scope = NormalizeIndexerContentScope(ic.ContentScope)
	}
	if override != nil && override.ContentScope != nil {
		scope = NormalizeIndexerContentScope(*override.ContentScope)
	}
	if scope != IndexerContentScopeAll {
		out.ContentScope = &scope
	}

	return out
}

func (c *Config) GetAdminUsername() string {
	if c != nil && c.AdminUsername != "" {
		return c.AdminUsername
	}
	return "admin"
}

func ResolveConfigPath(explicitPath string) string {
	target := strings.TrimSpace(explicitPath)
	if target == "" {
		target = strings.TrimSpace(os.Getenv(env.ConfigPath))
	}
	if target == "" {
		dataDir := paths.GetDataDir()
		return filepath.Join(dataDir, "config.json")
	}

	target = filepath.Clean(target)
	if fi, err := os.Stat(target); err == nil && fi.IsDir() {
		return filepath.Join(target, "config.json")
	}
	if strings.HasSuffix(explicitPath, "/") || strings.HasSuffix(explicitPath, "\\") {
		return filepath.Join(target, "config.json")
	}
	return target
}

func Load() (*Config, error) {
	return LoadWithPath("")
}

func LoadWithPath(explicitPath string) (*Config, error) {
	configPath := ResolveConfigPath(explicitPath)
	dataDir := filepath.Dir(configPath)

	if err := os.MkdirAll(dataDir, 0755); err != nil {
		logger.Warn("Failed to create data directory", "dir", dataDir, "err", err)
	}

	// These apply to fresh installs only — LoadFile below overwrites every one
	// of them from an existing config.json. The proxy defaults are off and
	// unprivileged on purpose: 119 needs root, which no container that drops
	// privileges has, and an NNTP relay nobody asked for should not be
	// listening at all. See issue #192. The Newznab endpoint is off for the
	// same reason: an API that spends indexer quota should be asked for. And
	// AvailNZB is off because enabling it registers a key with a third-party
	// service — outbound contact nobody consented to reads as phoning home,
	// whatever the feature is worth. See issue #194.
	cfg := &Config{
		AddonPort:                        7000,
		AddonBaseURL:                     "http://localhost:7000",
		LogLevel:                         "INFO",
		VerboseNNTPLogging:               false,
		AdminUsername:                    "admin",
		ProxyPort:                        DefaultProxyPort,
		ProxyHost:                        "0.0.0.0",
		ProxyEnabled:                     false,
		NewznabEnabled:                   false,
		AvailNZBMode:                     "off",
		MemoryLimitMB:                    512,
		KeepLogFiles:                     9,
		NZBHistoryRetentionDays:          90,
		PlaybackStartupTimeoutSeconds:    DefaultPlaybackStartupTimeoutSeconds,
		SessionTTLMinutes:                DefaultSessionTTLMinutes,
		SessionPostPlaybackTTLMinutes:    DefaultSessionPostPlaybackTTLMinutes,
		SpeculativePreProbingMaxAttempts: DefaultSpeculativePreProbingMaxAttempts,
		SpeculativePreProbingCount:       DefaultSpeculativePreProbingCount,
		LoadedPath:                       configPath,
	}

	if err := cfg.LoadFile(configPath); err != nil {
		if os.IsNotExist(err) {
			logger.Info("No config found, creating new one", "path", configPath)
		} else {
			logger.Warn("Failed to load config, using defaults", "path", configPath, "err", err)
		}
	} else {
		logger.Info("Loaded configuration", "path", configPath)
	}
	needSave := false
	streamModelUpgrade := cfg.ConfigVersion < StreamModelConfigVersion
	if streamModelUpgrade {
		if len(cfg.Streams) > 0 {
			logger.Warn("Resetting legacy stream entries from config for stream-model upgrade", "count", len(cfg.Streams), "from_version", cfg.ConfigVersion, "to_version", CurrentConfigVersion)
		} else {
			logger.Info("Applying stream-model upgrade defaults", "from_version", cfg.ConfigVersion, "to_version", CurrentConfigVersion)
		}
		cfg.Streams = make(map[string]*StreamEntry)
		cfg.ResetLegacyStreamState = true
		needSave = true
	}
	if cfg.ConfigVersion < CurrentConfigVersion {
		cfg.ConfigVersion = CurrentConfigVersion
		needSave = true
	}
	if len(cfg.FilterProfiles) == 0 {
		cfg.FilterProfiles = []FilterProfileConfig{DefaultFilterProfile()}
		needSave = true
	}
	// Carry pre-jhin profiles onto rank.Profile once and write it back, so the
	// stored profile is what the UI edits and what ranking compiles.
	for i := range cfg.FilterProfiles {
		// Only a profile that predates jhin needs synthesizing, and only if it
		// has not already been collapsed onto a preset. Synthesizing a
		// preset-only profile would hand the preset migration below a spec to
		// re-derive a preset from, which is how a 1080p profile turned itself
		// into a 4K one.
		if cfg.FilterProfiles[i].Ranking == nil && cfg.FilterProfiles[i].Preset == "" && cfg.FilterProfiles[i].HasLegacyFields() {
			ranking := Synthesize(cfg.FilterProfiles[i])
			cfg.FilterProfiles[i].Ranking = &ranking
			needSave = true
		}
		// Migrate the legacy global library bonus into profiles that have no
		// value of their own, so an explicitly tuned bonus keeps applying.
		if cfg.FilterProfiles[i].LibraryScoreBonus == nil && cfg.LibraryScoreBonus != 0 {
			bonus := cfg.LibraryScoreBonus
			cfg.FilterProfiles[i].LibraryScoreBonus = &bonus
			needSave = true
		}
		// Move jhin's weighted patterns onto named rules. Clearing the jhin
		// side is what makes this idempotent: once moved there is nothing
		// left to move, and the pattern is scored exactly once.
		if cfg.FilterProfiles[i].migratePatternRanks() {
			needSave = true
		}
		// Then collapse whatever else the profile tuned into a preset plus
		// rules, which is all a profile carries now. Clearing the spec is
		// again what makes it idempotent.
		if cfg.FilterProfiles[i].MigrateToPreset() {
			needSave = true
		}
	}
	if cfg.KeepLogFiles < 1 {
		cfg.KeepLogFiles = 9
	}
	if cfg.NZBHistoryRetentionDays < 1 {
		cfg.NZBHistoryRetentionDays = 90
		needSave = true
	}
	if normalized := normalizePlaybackStartupTimeoutSeconds(cfg.PlaybackStartupTimeoutSeconds); normalized != cfg.PlaybackStartupTimeoutSeconds {
		cfg.PlaybackStartupTimeoutSeconds = normalized
		needSave = true
	}
	if normalized := normalizeSessionTTLMinutes(cfg.SessionTTLMinutes); normalized != cfg.SessionTTLMinutes {
		cfg.SessionTTLMinutes = normalized
		needSave = true
	}
	if normalized := normalizeSessionPostPlaybackTTLMinutes(cfg.SessionPostPlaybackTTLMinutes); normalized != cfg.SessionPostPlaybackTTLMinutes {
		cfg.SessionPostPlaybackTTLMinutes = normalized
		needSave = true
	}
	if normalized := normalizeSpeculativePreProbingCount(cfg.SpeculativePreProbingCount); normalized != cfg.SpeculativePreProbingCount {
		cfg.SpeculativePreProbingCount = normalized
		needSave = true
	}
	if normalizedMode := NormalizeAvailNZBMode(cfg.AvailNZBMode); normalizedMode != cfg.AvailNZBMode {
		cfg.AvailNZBMode = normalizedMode
		needSave = true
	}

	// Metadata-profile migration, phase one: capture the persisted master
	// switch and seed the profile list before env overrides can touch either.
	// Phase two (stream binding) runs after applyStreamModelUpgradeDefaults so
	// a fresh install's seeded default stream is bound too.
	persistedMetadataEnabled := cfg.EffectiveMetadataEnabled()
	migratedMetadataProfiles := cfg.seedMetadataProfiles()
	if migratedMetadataProfiles {
		needSave = true
	}
	// Fold any primary/backup source pair an unreleased build wrote into the
	// priority list that replaced it, before anything reads the sources.
	for i := range cfg.MetadataProfiles {
		if cfg.MetadataProfiles[i].MovieSource != "" || cfg.MetadataProfiles[i].MovieBackupSource != "" ||
			cfg.MetadataProfiles[i].SeriesSource != "" || cfg.MetadataProfiles[i].SeriesBackupSource != "" ||
			cfg.MetadataProfiles[i].AnimeSource != "" || cfg.MetadataProfiles[i].AnimeBackupSource != "" {
			cfg.MetadataProfiles[i].MigrateLegacySourcePairs()
			needSave = true
		}
	}

	overrides, keys := env.ReadConfigOverrides()
	ApplyEnvOverrides(cfg, overrides, keys)

	if cfg.MigrateLegacyIndexers() {
		needSave = true
	}

	if cfg.ApplyProviderDefaults() {
		needSave = true
	}
	if cfg.backfillLegacySearchQuerySettings() {
		needSave = true
	}
	if streamModelUpgrade && cfg.applyStreamModelUpgradeDefaults() {
		needSave = true
	}
	// Metadata-profile migration, phase two: every stream exists by now.
	if migratedMetadataProfiles && persistedMetadataEnabled {
		cfg.bindDefaultMetadataProfile()
	}
	if cfg.migrateFormatProfiles() {
		needSave = true
	}
	if cfg.clearLegacyScrobbleSwitch() {
		needSave = true
	}

	if cfg.AdminToken == "" {
		if token, err := NewAPIKey(); err == nil {
			cfg.AdminToken = token
			needSave = true
		}
	}
	if cfg.NewznabAPIKey == "" {
		if key, err := NewAPIKey(); err == nil {
			cfg.NewznabAPIKey = key
			needSave = true
		}
	}
	if cfg.JellyfinServerID == "" {
		if id, err := NewJellyfinServerID(); err == nil {
			cfg.JellyfinServerID = id
			needSave = true
		}
	}
	// Unlike the server id this default is not persisted: it is a computed
	// fallback, not a value the operator needs to see written to disk.
	if cfg.JellyfinMaxPlaybackSources <= 0 || cfg.JellyfinMaxPlaybackSources > 200 {
		cfg.JellyfinMaxPlaybackSources = DefaultJellyfinMaxPlaybackSources
	}
	if cfg.NFSPort <= 0 || cfg.NFSPort > 65535 {
		cfg.NFSPort = DefaultNFSPort
	}
	if cfg.AdminPasswordHash == "" {
		cfg.AdminPasswordHash = defaultAdminPasswordHash
		cfg.AdminMustChangePassword = true
		needSave = true
	}
	if needSave {
		logger.Info("Set default admin token/password in config")
	}

	if err := cfg.Save(); err != nil {
		logger.Warn("Failed to save config on startup", "err", err)
	} else {
		logger.Info("Saved merged configuration", "path", configPath)
	}

	if len(cfg.Providers) == 0 {
		logger.Warn("No NNTP providers configured. Add some via the web UI")
	}

	return cfg, nil
}

func (c *Config) applyStreamModelUpgradeDefaults() bool {
	changed := false
	if c.ensureDefaultMigrationSearchQueries() {
		changed = true
	}
	if c.ensureDefaultMigratedStream() {
		changed = true
	}
	return changed
}

// ensureDefaultMigrationSearchQueries seeds the two stock search plans, one
// per content kind. See DefaultMoviePlan and DefaultTVPlan.
func (c *Config) ensureDefaultMigrationSearchQueries() bool {
	changed := false
	if c.ensureMovieSearchQuery(DefaultMoviePlan("DefaultMovie")) {
		changed = true
	}
	if c.ensureSeriesSearchQuery(DefaultTVPlan("DefaultTV")) {
		changed = true
	}
	return changed
}

// backfillLegacySearchQuerySettings converts the pre-plan search-request
// schema. It is MigrateSearchPlans under the name the load path calls it by.
func (c *Config) backfillLegacySearchQuerySettings() bool {
	return c.MigrateSearchPlans()
}

func (c *Config) ensureMovieSearchQuery(query SearchQueryConfig) bool {
	for _, existing := range c.MovieSearchQueries {
		if strings.EqualFold(strings.TrimSpace(existing.Name), strings.TrimSpace(query.Name)) {
			return false
		}
	}
	c.MovieSearchQueries = append(c.MovieSearchQueries, query)
	return true
}

func (c *Config) ensureSeriesSearchQuery(query SearchQueryConfig) bool {
	for _, existing := range c.SeriesSearchQueries {
		if strings.EqualFold(strings.TrimSpace(existing.Name), strings.TrimSpace(query.Name)) {
			return false
		}
	}
	c.SeriesSearchQueries = append(c.SeriesSearchQueries, query)
	return true
}

func (c *Config) ensureDefaultMigratedStream() bool {
	if c.Streams == nil {
		c.Streams = make(map[string]*StreamEntry)
	}
	if _, exists := c.Streams[defaultMigratedStreamID]; exists {
		return false
	}
	token, err := generateConfigToken()
	if err != nil {
		logger.Warn("Failed to generate token for migrated default stream", "err", err)
		return false
	}
	c.Streams[defaultMigratedStreamID] = &StreamEntry{
		Username:            defaultMigratedStreamID,
		Token:               token,
		Order:               1,
		FilterSortingMode:   "aiostreams",
		IndexerMode:         "combine",
		UseAvailNZB:         ptrBool(true),
		EnableFailover:      ptrBool(true),
		VariantAttempts:     DefaultVariantAttempts,
		ResultsMode:         "display_all",
		AutoAddProviders:    ptrBool(true),
		AutoAddIndexers:     ptrBool(true),
		IndexerOverrides:    make(map[string]IndexerSearchConfig),
		ProviderSelections:  allProviderNames(c.Providers),
		IndexerSelections:   allIndexerNames(c.Indexers),
		MovieSearchQueries:  allSearchQueryNames(c.MovieSearchQueries),
		SeriesSearchQueries: allSearchQueryNames(c.SeriesSearchQueries),
	}
	return true
}

func generateConfigToken() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	hash := sha256.Sum256(bytes)
	return hex.EncodeToString(hash[:]), nil
}

func allProviderNames(providers []Provider) []string {
	names := make([]string, 0, len(providers))
	for _, provider := range providers {
		name := strings.TrimSpace(provider.Name)
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

func allIndexerNames(indexers []IndexerConfig) []string {
	names := make([]string, 0, len(indexers))
	for _, indexer := range indexers {
		name := strings.TrimSpace(indexer.Name)
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// SearchQueryNames lists the configured search requests by name, in
// configured order — what a new stream selects by default.
func SearchQueryNames(queries []SearchQueryConfig) []string {
	return allSearchQueryNames(queries)
}

func allSearchQueryNames(queries []SearchQueryConfig) []string {
	names := make([]string, 0, len(queries))
	for _, query := range queries {
		name := strings.TrimSpace(query.Name)
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

func (c *Config) LoadFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	type configAlias Config
	var raw struct {
		configAlias
		LegacyDevices map[string]*StreamEntry `json:"devices"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	*c = Config(raw.configAlias)
	if c.Streams == nil && raw.LegacyDevices != nil {
		c.Streams = raw.LegacyDevices
	}
	c.LoadedPath = path
	return nil
}

func (c *Config) ApplyProviderDefaults() bool {
	changed := false
	usedNames := make(map[string]bool, len(c.Providers))
	for i := range c.Providers {
		name := strings.TrimSpace(c.Providers[i].Name)
		if name == "" {
			continue
		}
		usedNames[strings.ToLower(name)] = true
	}
	for i := range c.Providers {
		p := &c.Providers[i]

		if strings.TrimSpace(p.Name) == "" {
			p.Name = uniqueProviderNameFromHost(p.Host, usedNames)
			changed = true
		}
		if trimmedName := strings.TrimSpace(p.Name); trimmedName != "" {
			usedNames[strings.ToLower(trimmedName)] = true
		}

		if p.Priority == nil {
			priority := i + 1
			p.Priority = &priority
			enabled := true
			p.Enabled = &enabled
			changed = true
		} else if p.Enabled == nil {

			enabled := true
			p.Enabled = &enabled
			changed = true
		}

	}
	return changed
}

func uniqueProviderNameFromHost(host string, usedNames map[string]bool) string {
	base := providerNameFromHost(host)
	name := base
	for suffix := 2; usedNames[strings.ToLower(name)]; suffix++ {
		name = base + "-" + strconv.Itoa(suffix)
	}
	return name
}

func providerNameFromHost(host string) string {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(host)), ".")
	filtered := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			filtered = append(filtered, part)
		}
	}
	if len(filtered) >= 2 {
		return filtered[len(filtered)-2]
	}
	if len(filtered) == 1 {
		return filtered[0]
	}
	return "provider"
}

func (c *Config) MigrateLegacyIndexers() bool {
	changed := false
	for i := range c.Indexers {
		if c.Indexers[i].Enabled == nil {
			enabled := true
			c.Indexers[i].Enabled = &enabled
			changed = true
		}
		if strings.EqualFold(strings.TrimSpace(c.Indexers[i].Type), "easynews") {
			if c.Indexers[i].TimeoutSeconds <= 0 {
				c.Indexers[i].TimeoutSeconds = DefaultEasynewsIndexerTimeoutSeconds
				changed = true
			}
		}
	}
	return changed
}

// Save writes the config back to the file it was loaded from. It deliberately
// does not fall back to a relative "config.json": that silently wrote a config
// into whatever the working directory happened to be (tests littered package
// directories this way). Callers that legitimately have no loaded path must
// pick one explicitly via SaveFile.
func (c *Config) Save() error {
	path := strings.TrimSpace(c.LoadedPath)
	if path == "" {
		return errors.New("config: cannot save, no config path is set (use SaveFile with an explicit path)")
	}
	return c.SaveFile(path)
}

func (c *Config) SaveFile(path string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()

	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(c); err != nil {
		return err
	}
	c.LoadedPath = path
	return nil
}

func keySet(list []string, s string) bool {
	for _, k := range list {
		if k == s {
			return true
		}
	}
	return false
}

// envFieldCopiers maps each env-override key to the single config field it
// drives. ApplyEnvOverrides and CopyEnvOverridesFrom both run off this table,
// so a new override is one entry instead of two hand-maintained mirrors that
// can (and did) drift apart.
var envFieldCopiers = map[string]func(dst, src *Config){
	env.KeyAddonPort:                  func(d, s *Config) { d.AddonPort = s.AddonPort },
	env.KeyAddonBaseURL:               func(d, s *Config) { d.AddonBaseURL = s.AddonBaseURL },
	env.KeyLogLevel:                   func(d, s *Config) { d.LogLevel = s.LogLevel },
	env.KeyKeepLogFiles:               func(d, s *Config) { d.KeepLogFiles = s.KeepLogFiles },
	env.KeyAvailNZBAPIKey:             func(d, s *Config) { d.AvailNZBAPIKey = s.AvailNZBAPIKey },
	env.KeyTMDBAPIKey:                 func(d, s *Config) { d.TMDBAPIKey = s.TMDBAPIKey },
	env.KeyTVDBAPIKey:                 func(d, s *Config) { d.TVDBAPIKey = s.TVDBAPIKey },
	env.KeySimklClientID:              func(d, s *Config) { d.SimklClientID = s.SimklClientID },
	env.KeyMDBListClientID:            func(d, s *Config) { d.MDBListClientID = s.MDBListClientID },
	env.KeyIndexerQueryHeader:         func(d, s *Config) { d.IndexerQueryHeader = s.IndexerQueryHeader },
	env.KeyIndexerGrabHeader:          func(d, s *Config) { d.IndexerGrabHeader = s.IndexerGrabHeader },
	env.KeyProviderHeader:             func(d, s *Config) { d.ProviderHeader = s.ProviderHeader },
	env.KeyProxyPort:                  func(d, s *Config) { d.ProxyPort = s.ProxyPort },
	env.KeyProxyHost:                  func(d, s *Config) { d.ProxyHost = s.ProxyHost },
	env.KeyProxyEnabled:               func(d, s *Config) { d.ProxyEnabled = s.ProxyEnabled },
	env.KeyProxyAuthUser:              func(d, s *Config) { d.ProxyAuthUser = s.ProxyAuthUser },
	env.KeyProxyAuthPass:              func(d, s *Config) { d.ProxyAuthPass = s.ProxyAuthPass },
	env.KeyNewznabEnabled:             func(d, s *Config) { d.NewznabEnabled = s.NewznabEnabled },
	env.KeyNewznabAPIKey:              func(d, s *Config) { d.NewznabAPIKey = s.NewznabAPIKey },
	env.KeyJellyfinMaxPlaybackSources: func(d, s *Config) { d.JellyfinMaxPlaybackSources = s.JellyfinMaxPlaybackSources },
	env.KeyJellyfinResolveOnOpen:      func(d, s *Config) { d.JellyfinResolveOnOpen = s.JellyfinResolveOnOpen },
	env.KeyNFSEnabled:                 func(d, s *Config) { d.NFSEnabled = s.NFSEnabled },
	env.KeyNFSHost:                    func(d, s *Config) { d.NFSHost = s.NFSHost },
	env.KeyNFSPort:                    func(d, s *Config) { d.NFSPort = s.NFSPort },
	env.KeySabnzbdEnabled:             func(d, s *Config) { d.SabnzbdEnabled = s.SabnzbdEnabled },
	env.KeySabnzbdCompleteDir:         func(d, s *Config) { d.SabnzbdCompleteDir = s.SabnzbdCompleteDir },
	env.KeySabnzbdCategories:          func(d, s *Config) { d.SabnzbdCategories = s.SabnzbdCategories },
	env.KeyMetricsRetentionDays:       func(d, s *Config) { d.MetricsRetentionDays = s.MetricsRetentionDays },
	env.KeyArrNotify:                  func(d, s *Config) { d.ArrNotify = s.ArrNotify },
	env.KeyAdminUsername:              func(d, s *Config) { d.AdminUsername = s.AdminUsername },
	env.KeyAdminMustChangePwd:         func(d, s *Config) { d.AdminMustChangePassword = s.AdminMustChangePassword },
	env.KeyTrustedProxyAuthHeader:     func(d, s *Config) { d.TrustedProxyAuthHeader = s.TrustedProxyAuthHeader },
	env.KeyTrustedProxies:             func(d, s *Config) { d.TrustedProxies = append([]string(nil), s.TrustedProxies...) },
	env.KeyCatalogSourceNetworks: func(d, s *Config) {
		d.CatalogSourceNetworks = append([]string(nil), s.CatalogSourceNetworks...)
	},
	env.KeyProviders:       func(d, s *Config) { d.Providers = cloneProviders(s.Providers) },
	env.KeyIndexers:        func(d, s *Config) { d.Indexers = cloneIndexers(s.Indexers) },
	env.KeyDatabaseDriver:  func(d, s *Config) { d.DatabaseDriver = s.DatabaseDriver },
	env.KeyDatabaseURL:     func(d, s *Config) { d.DatabaseURL = s.DatabaseURL },
	env.KeyMetadataEnabled: func(d, s *Config) { d.Metadata.Enabled = s.Metadata.Enabled },
}

// cloneProviders deep-copies the pointer fields so the two configs never share
// Priority/Enabled/Backup/PipelineDepth storage.
func cloneProviders(in []Provider) []Provider {
	out := make([]Provider, len(in))
	for i, p := range in {
		out[i] = p
		if p.Priority != nil {
			v := *p.Priority
			out[i].Priority = &v
		}
		if p.Enabled != nil {
			v := *p.Enabled
			out[i].Enabled = &v
		}
		if p.Backup != nil {
			v := *p.Backup
			out[i].Backup = &v
		}
		if p.PipelineDepth != nil {
			v := *p.PipelineDepth
			out[i].PipelineDepth = &v
		}
	}
	return out
}

func cloneIndexers(in []IndexerConfig) []IndexerConfig {
	out := make([]IndexerConfig, len(in))
	for i, idx := range in {
		out[i] = idx
		if idx.Enabled != nil {
			v := *idx.Enabled
			out[i].Enabled = &v
		}
	}
	return out
}

// copyEnvKeys copies just the named env-driven fields from src to dst.
func copyEnvKeys(dst, src *Config, keys []string) {
	for _, k := range keys {
		if copyField := envFieldCopiers[k]; copyField != nil {
			copyField(dst, src)
		}
	}
}

// envOverridesAsConfig projects the raw env overrides onto a Config, applying
// the normalizations that only make sense for env-declared entries (indexers
// declared via env are always newznab and default to enabled).
func envOverridesAsConfig(o env.ConfigOverrides) *Config {
	cfg := &Config{
		AddonPort:                  o.AddonPort,
		AddonBaseURL:               o.AddonBaseURL,
		LogLevel:                   o.LogLevel,
		KeepLogFiles:               o.KeepLogFiles,
		AvailNZBAPIKey:             o.AvailNZBAPIKey,
		TMDBAPIKey:                 o.TMDBAPIKey,
		TVDBAPIKey:                 o.TVDBAPIKey,
		SimklClientID:              o.SimklClientID,
		MDBListClientID:            o.MDBListClientID,
		IndexerQueryHeader:         o.IndexerQueryHeader,
		IndexerGrabHeader:          o.IndexerGrabHeader,
		ProviderHeader:             o.ProviderHeader,
		ProxyPort:                  o.ProxyPort,
		ProxyHost:                  o.ProxyHost,
		ProxyEnabled:               o.ProxyEnabled,
		ProxyAuthUser:              o.ProxyAuthUser,
		ProxyAuthPass:              o.ProxyAuthPass,
		NewznabEnabled:             o.NewznabEnabled,
		NewznabAPIKey:              o.NewznabAPIKey,
		JellyfinMaxPlaybackSources: o.JellyfinMaxPlaybackSources,
		JellyfinResolveOnOpen:      &o.JellyfinResolveOnOpen,
		NFSEnabled:                 o.NFSEnabled,
		NFSHost:                    o.NFSHost,
		NFSPort:                    o.NFSPort,
		SabnzbdEnabled:             o.SabnzbdEnabled,
		SabnzbdCompleteDir:         o.SabnzbdCompleteDir,
		SabnzbdCategories:          o.SabnzbdCategories,
		MetricsRetentionDays:       o.MetricsRetentionDays,
		ArrNotify:                  o.ArrNotify,
		AdminUsername:              o.AdminUsername,
		AdminMustChangePassword:    o.AdminMustChangePwd,
		TrustedProxyAuthHeader:     o.TrustedProxyAuthHeader,
		TrustedProxies:             append([]string(nil), o.TrustedProxies...),
		CatalogSourceNetworks:      append([]string(nil), o.CatalogSourceNetworks...),
		DatabaseDriver:             o.DatabaseDriver,
		DatabaseURL:                o.DatabaseURL,
		Metadata:                   MetadataConfig{Enabled: &o.MetadataEnabled},
	}
	cfg.Providers = make([]Provider, len(o.Providers))
	for i, p := range o.Providers {
		cfg.Providers[i] = Provider{
			Name:          p.Name,
			Host:          p.Host,
			Port:          p.Port,
			Username:      p.Username,
			Password:      p.Password,
			Connections:   p.Connections,
			UseSSL:        p.UseSSL,
			Priority:      p.Priority,
			Enabled:       p.Enabled,
			Backup:        p.Backup,
			PipelineDepth: p.PipelineDepth,

			SubscriptionExpiresAt: p.SubscriptionExpiresAt,
		}
	}
	cfg.Indexers = make([]IndexerConfig, len(o.Indexers))
	for i, idx := range o.Indexers {
		enabled := true
		if idx.Enabled != nil {
			enabled = *idx.Enabled
		}
		cfg.Indexers[i] = IndexerConfig{
			Name:    idx.Name,
			URL:     idx.URL,
			APIKey:  idx.APIKey,
			Type:    "newznab",
			Enabled: &enabled,
		}
	}
	return cfg
}

// ApplyEnvOverrides writes the env-declared values for keys onto cfg.
func ApplyEnvOverrides(cfg *Config, o env.ConfigOverrides, keys []string) {
	copyEnvKeys(cfg, envOverridesAsConfig(o), keys)
}

// CopyEnvOverridesFrom carries env-driven fields across a config replacement,
// so a UI save cannot clobber a value the environment owns.
func CopyEnvOverridesFrom(src, dst *Config) {
	if src == nil || dst == nil {
		return
	}
	copyEnvKeys(dst, src, env.OverrideKeys())
}

func GetEnvOverrideKeys() []string {
	return env.OverrideKeys()
}

// NewAPIKey returns a fresh 256-bit hex credential, the form every generated
// StreamNZB token takes.
func NewAPIKey() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	hash := sha256.Sum256(buf)
	return hex.EncodeToString(hash[:]), nil
}

// NewJellyfinServerID returns a random 32-hex id, the shape Jellyfin clients
// expect a server id to have (a GUID without dashes).
func NewJellyfinServerID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// clearLegacyScrobbleSwitch retires the server-wide Simkl scrobble switch.
//
// Scrobbling is per stream now, and so is the account it reports into. The
// switch cannot be carried onto a stream because the links it depended on are
// cleared on the same upgrade (see scrobble.ResetLegacyLinks) — a stream left
// switched on with nothing linked would report nowhere while claiming to. So
// it is simply dropped, and the log says where to turn it back on.
//
// Runs after applyStreamModelUpgradeDefaults so every stream exists.
func (c *Config) clearLegacyScrobbleSwitch() bool {
	if !c.SimklScrobble {
		return false
	}
	c.SimklScrobble = false
	logger.Info("Scrobbling is now set per stream. Re-link the account on the stream that should " +
		"report, then turn its Scrobble playback switch back on (Streams → edit).")
	return true
}

// RedactForAPI blanks every credential for the non-admin view of the config.
// The admin view keeps the ones the settings page has to display — the Newznab
// API key among them, since it is what gets pasted into the client — so those are
// stripped here and only here.
func (c *Config) RedactForAPI() Config {
	out := *c
	out.AdminPasswordHash = ""
	out.AdminToken = ""
	out.TrustedProxyAuthHeader = ""
	out.TrustedProxies = nil
	// Like TrustedProxies: an infrastructure allowlist, kept out of the
	// dashboard so a compromised session cannot widen the SSRF guard.
	out.CatalogSourceNetworks = nil
	// Names stay so a viewer can see which providers exist; the URL is the secret.
	out.SubtitleProviders = nil
	for _, provider := range c.SubtitleProviders {
		out.SubtitleProviders = append(out.SubtitleProviders, SubtitleProvider{Name: provider.Name})
	}
	out.NewznabAPIKey = ""
	out.ProxyAuthUser = ""
	out.ProxyAuthPass = ""
	out.IndexerQueryHeader = ""
	out.IndexerGrabHeader = ""
	out.ProviderHeader = ""
	out.IndexerProxyURL = RedactProxyURLForAPI(c.IndexerProxyURL)
	out.AvailNZBAPIKey = ""
	out.TMDBAPIKey = ""
	out.TVDBAPIKey = ""
	out.SimklClientID = ""
	out.MDBListClientID = ""
	out.DatabaseURL = RedactDatabaseURLForAPI(c.DatabaseURL)
	out.Providers = make([]Provider, len(c.Providers))
	for i, provider := range c.Providers {
		redactedProvider := provider
		redactedProvider.Username = ""
		redactedProvider.Password = ""
		out.Providers[i] = redactedProvider
	}
	out.Indexers = make([]IndexerConfig, len(c.Indexers))
	for i, indexer := range c.Indexers {
		redactedIndexer := indexer
		redactedIndexer.APIKey = ""
		redactedIndexer.Username = ""
		redactedIndexer.Password = ""
		redactedIndexer.ProxyURL = RedactProxyURLForAPI(indexer.ProxyURL)
		out.Indexers[i] = redactedIndexer
	}
	// A stream's token is the credential its device authenticates with, so the
	// map has to be rebuilt rather than shared: `out := *c` copies the map
	// header, and the values are pointers, so blanking a token in place would
	// erase it from the running configuration. A device already holds its own
	// token; what it must not receive is anybody else's.
	if c.Streams != nil {
		out.Streams = make(map[string]*StreamEntry, len(c.Streams))
		for name, entry := range c.Streams {
			if entry == nil {
				out.Streams[name] = nil
				continue
			}
			redactedStream := *entry
			redactedStream.Token = ""
			out.Streams[name] = &redactedStream
		}
	}
	return out
}

func (c *Config) EffectiveFFprobePath() string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.FFprobePath)
}
