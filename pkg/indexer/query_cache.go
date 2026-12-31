package indexer

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/release"
	"streamnzb/pkg/search/diag"
)

type QueryCache struct {
	mu    sync.RWMutex
	items map[string]*queryCacheEntry
}

type queryCacheEntry struct {
	resp  *SearchResponse
	until time.Time
}

func NewQueryCache() *QueryCache {
	return &QueryCache{
		items: make(map[string]*queryCacheEntry),
	}
}

func BuildQueryCacheKey(indexerName string, req SearchRequest) string {
	parts := []string{
		"idx=" + strings.TrimSpace(indexerName),
		"mode=" + strings.ToLower(strings.TrimSpace(req.SearchMode)),
		"q=" + strings.TrimSpace(req.Query),
		"imdb=" + strings.TrimSpace(req.IMDbID),
		"tmdb=" + strings.TrimSpace(req.TMDBID),
		"tvdb=" + strings.TrimSpace(req.TVDBID),
		"kitsu=" + strings.TrimSpace(req.KitsuID),
		"cat=" + strings.TrimSpace(req.Cat),
		"s=" + strings.TrimSpace(req.Season),
		"ep=" + strings.TrimSpace(req.Episode),
		"abs=" + strings.TrimSpace(req.AbsoluteEpisode),
		"limit=" + fmt.Sprintf("%d", req.Limit),
		"scope=" + strings.TrimSpace(req.SeriesSearchScope),
		"no_filter=" + fmt.Sprintf("%t", req.DisableResultFiltering),
		"year_val=" + fmt.Sprintf("%t", req.EnableYearValidation),
		"pass=" + req.Passthrough.CacheKey(),
	}
	// The air date goes out only on an air-date request; anywhere else it is
	// acceptance, and keying on it would split identical requests whenever
	// the date was settled for one and not the other.
	if config.NormalizeSeriesSearchScope(req.SeriesSearchScope) == config.SeriesSearchScopeAirDate {
		parts = append(parts, "air="+strings.TrimSpace(req.AirDate))
	}
	// Every override that changes the outgoing indexer request must be part of
	// the key, or requests with different effective parameters share a cache
	// entry (e.g. anime-widened TV categories vs the plain default).
	if ov := req.OptionalOverrides; ov != nil {
		parts = append(parts,
			"ov_limit="+fmt.Sprintf("%d", ov.SearchResultLimit),
			"ov_movie_cats="+strPtrOrEmpty(ov.MovieCategories),
			"ov_tv_cats="+strPtrOrEmpty(ov.TVCategories),
			"ov_lang="+strPtrOrEmpty(ov.SearchTitleLanguage),
			"ov_no_id="+boolPtrKey(ov.DisableIdSearch),
			"ov_no_str="+boolPtrKey(ov.DisableStringSearch),
		)
	}
	return strings.Join(parts, "|")
}

func strPtrOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func boolPtrKey(p *bool) string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%t", *p)
}

func (qc *QueryCache) Get(key string) (*SearchResponse, bool) {
	if qc == nil {
		return nil, false
	}
	qc.mu.RLock()
	entry, ok := qc.items[key]
	if !ok || time.Now().After(entry.until) {
		qc.mu.RUnlock()
		return nil, false
	}
	resp := cloneSearchResponse(entry.resp)
	qc.mu.RUnlock()
	return resp, true
}

func (qc *QueryCache) Put(key string, resp *SearchResponse, ttl time.Duration) {
	if qc == nil || resp == nil {
		return
	}
	qc.mu.Lock()
	defer qc.mu.Unlock()
	qc.items[key] = &queryCacheEntry{
		resp:  cloneSearchResponse(resp),
		until: time.Now().Add(ttl),
	}
}

func (qc *QueryCache) Clear() {
	if qc == nil {
		return
	}
	qc.mu.Lock()
	defer qc.mu.Unlock()
	qc.items = make(map[string]*queryCacheEntry)
}

func cloneSearchResponse(resp *SearchResponse) *SearchResponse {
	if resp == nil {
		return nil
	}
	cloned := *resp
	if resp.Releases != nil {
		cloned.Releases = make([]*release.Release, len(resp.Releases))
		for i, rel := range resp.Releases {
			if rel != nil {
				relCopy := *rel
				if rel.Languages != nil {
					relCopy.Languages = append([]string(nil), rel.Languages...)
				}
				if rel.Subtitles != nil {
					relCopy.Subtitles = append([]string(nil), rel.Subtitles...)
				}
				cloned.Releases[i] = &relCopy
			}
		}
	}
	if resp.Channel.Items != nil {
		cloned.Channel.Items = make([]Item, len(resp.Channel.Items))
		for i, item := range resp.Channel.Items {
			itemCopy := item
			if item.Attributes != nil {
				itemCopy.Attributes = append([]Attribute(nil), item.Attributes...)
			}
			cloned.Channel.Items[i] = itemCopy
		}
	}
	return &cloned
}

type CachedIndexer struct {
	underlying Indexer
	cache      *QueryCache
	ttl        time.Duration
	sf         singleflight.Group
}

var _ Indexer = (*CachedIndexer)(nil)
var _ IndexerWithCaps = (*CachedIndexer)(nil)

func NewCachedIndexer(underlying Indexer, cache *QueryCache, ttl time.Duration) *CachedIndexer {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &CachedIndexer{
		underlying: underlying,
		cache:      cache,
		ttl:        ttl,
	}
}

func (c *CachedIndexer) Search(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	if c.underlying == nil {
		return nil, nil
	}
	// Every path out of this method reports here: this wrapper fronts every
	// concrete indexer client, which makes it the one place per-indexer search
	// timing can be captured without touching each client.
	started := time.Now()
	report := func(resp *SearchResponse, err error, cached bool) {
		col := diag.From(ctx)
		if col == nil {
			return
		}
		call := diag.IndexerCall{
			Indexer:    c.Name(),
			Mode:       strings.ToLower(strings.TrimSpace(req.SearchMode)),
			DurationMS: time.Since(started).Milliseconds(),
			Cached:     cached,
		}
		if resp != nil {
			call.Results = len(resp.Releases)
			if call.Results == 0 {
				call.Results = len(resp.Channel.Items)
			}
		}
		if err != nil {
			call.Error = err.Error()
		}
		col.AddIndexerCall(call)
	}

	if c.cache == nil {
		resp, err := c.underlying.Search(ctx, req)
		report(resp, err, false)
		return resp, err
	}

	key := BuildQueryCacheKey(c.Name(), req)
	if cachedResp, ok := c.cache.Get(key); ok {
		logger.Debug("Indexer query cache hit", "indexer", c.Name(), "key", key, "releases", len(cachedResp.Releases))
		report(cachedResp, nil, true)
		return cachedResp, nil
	}

	v, err, shared := c.sf.Do(key, func() (interface{}, error) {
		if cachedResp, ok := c.cache.Get(key); ok {
			return cachedResp, nil
		}
		logger.Debug("Indexer query cache miss", "indexer", c.Name(), "key", key)
		resp, err := c.underlying.Search(ctx, req)
		if err != nil || resp == nil || resp.Incomplete {
			return resp, err
		}
		c.cache.Put(key, resp, c.ttl)
		return resp, nil
	})

	if err != nil {
		report(nil, err, false)
		return nil, err
	}

	if shared {
		logger.Debug("Indexer query joined in-flight request", "indexer", c.Name(), "key", key)
	}

	resp, _ := v.(*SearchResponse)
	report(resp, nil, shared)
	return cloneSearchResponse(resp), nil
}

func (c *CachedIndexer) DownloadNZB(ctx context.Context, nzbURL string) ([]byte, error) {
	return c.underlying.DownloadNZB(ctx, nzbURL)
}

func (c *CachedIndexer) FetchNZB(ctx context.Context, nzbURL string) (*NZBDownload, error) {
	return FetchNZB(ctx, c.underlying, nzbURL)
}

func (c *CachedIndexer) QueryItem(ctx context.Context, function, id string, params url.Values) (*ItemResponse, error) {
	querier, ok := c.underlying.(ItemQuerier)
	if !ok {
		return nil, ErrFunctionUnsupported
	}
	return querier.QueryItem(ctx, function, id, params)
}

func (c *CachedIndexer) Ping(ctx context.Context) error {
	return c.underlying.Ping(ctx)
}

func (c *CachedIndexer) Name() string {
	return c.underlying.Name()
}

func (c *CachedIndexer) GetUsage() Usage {
	return c.underlying.GetUsage()
}

func (c *CachedIndexer) GetCaps() (*Caps, error) {
	if capsFetcher, ok := c.underlying.(IndexerWithCaps); ok {
		return capsFetcher.GetCaps()
	}
	return nil, fmt.Errorf("underlying indexer does not support GetCaps")
}

func (c *CachedIndexer) Unwrap() Indexer {
	return c.underlying
}
