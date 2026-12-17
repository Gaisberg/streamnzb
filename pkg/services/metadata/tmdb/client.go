package tmdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/release"
	"streamnzb/pkg/services/metadata/metacache"
	"strings"
	"sync"
	"time"

	xhtml "golang.org/x/net/html"
)

// responseCacheTTL is the default response TTL. TMDB metadata is effectively
// immutable for our purposes; the TTL only caps growth of rarely-repeated keys.
const responseCacheTTL = 24 * time.Hour

// volatileCacheTTL covers endpoints whose results are expected to change
// between visits (trending, popular, search listings).
const volatileCacheTTL = 3 * time.Hour

const publicListPageMaxBody = 4 << 20

// publicListRequestTimeout bounds one public list-page fetch.
const publicListRequestTimeout = 15 * time.Second

// publicListHTTPClient fetches the public list pages an operator pasted. Those
// hosts are checked before the request, but a redirect is not: without a guard
// letterboxd.com could bounce the fetch onto an internal address, so this
// client refuses any non-public destination and any non-HTTPS redirect. It is
// a var because that guard deliberately refuses to dial a loopback test
// server; tests swap it for a plain client.
var publicListHTTPClient = httpx.GuardedClient(publicListRequestTimeout, nil)

const publicListMaxPages = 100

var (
	// TMDB has emitted both attribute orders on list anchors, so each order
	// gets its own pattern; publicListMatches normalises the capture groups.
	publicListTitleFirstPattern = regexp.MustCompile(`(?is)<a[^>]*\btitle="([^"]+)"[^>]*\bhref="/(movie|tv)/(\d+)[^"]*"`)
	publicListHrefFirstPattern  = regexp.MustCompile(`(?is)<a[^>]*\bhref="/(movie|tv)/(\d+)[^"]*"[^>]*\btitle="([^"]+)"`)
)

// publicListMatches returns [title, type, id] for every list anchor.
func publicListMatches(body string) [][3]string {
	var out [][3]string
	for _, m := range publicListTitleFirstPattern.FindAllStringSubmatch(body, -1) {
		out = append(out, [3]string{m[1], m[2], m[3]})
	}
	for _, m := range publicListHrefFirstPattern.FindAllStringSubmatch(body, -1) {
		out = append(out, [3]string{m[3], m[1], m[2]})
	}
	return out
}

var (
	mdbListTitlePattern = regexp.MustCompile(`(?is)<title>\s*([^<]+?)\s*,?\s*(?:a list by .+?)?\s*-\s*mdblist\.com\s*</title>`)
	mdbListTMDBPattern  = regexp.MustCompile(`^https://www\.themoviedb\.org/(movie|tv)/(\d+)`)
	// The whole path must be the title id: a longer id or a further segment is
	// a different resource, not a prefix to truncate.
	mdbListIMDbPathPattern = regexp.MustCompile(`^/title/(tt\d{7,8})/?$`)
)

// Client is shared by every stream; display language is a per-call parameter
// on the meta-path methods (metadata profiles differ per stream), never
// client state — a mutable language field here would be a data race.
type Client struct {
	apiKey  string
	client  *http.Client
	BaseURL string

	cache *metacache.Cache // request path -> body; L1 + persistent L2
}

func NewClient(apiKey string) *Client {
	return NewClientWithCache(apiKey, nil)
}

// NewClientWithCache builds a client backed by the shared persistent response
// cache. A nil cache degrades to in-memory-only caching, which is what the
// plain NewClient and tests get.
func NewClientWithCache(apiKey string, cache *metacache.Cache) *Client {
	baseURL := "https://api.themoviedb.org/3"
	if envURL := os.Getenv("STREAMNZB_TMDB_BASE_URL"); envURL != "" {
		baseURL = envURL
	}
	if cache == nil {
		cache = metacache.New(nil, "tmdb")
	}
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 100,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Client{
		apiKey: apiKey,
		client: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
		},
		BaseURL: baseURL,
		cache:   cache,
	}
}

func (c *Client) Ping() error {
	if c.apiKey == "" {
		return fmt.Errorf("TMDB Read Access Token not configured")
	}

	// Uncached: Ping exists to verify live connectivity and the token.
	resp, err := c.fetch(c.BaseURL + "/configuration?")
	if err != nil {
		return fmt.Errorf("TMDB ping request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("TMDB returned status: %d (verify your Read Access Token)", resp.StatusCode)
	}

	return nil
}

type FindResponse struct {
	MovieResults     []Result `json:"movie_results"`
	PersonResults    []Result `json:"person_results"`
	TVResults        []Result `json:"tv_results"`
	TVEpisodeResults []Result `json:"tv_episode_results"`
	TVSeasonResults  []Result `json:"tv_season_results"`
}

type Result struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	Title            string `json:"title"`
	OriginalName     string `json:"original_name"`
	OriginalTitle    string `json:"original_title"`
	OriginalLanguage string `json:"original_language"`
	MediaType        string `json:"media_type"`
	Overview         string `json:"overview"`
	ReleaseDate      string `json:"release_date"`
	FirstAirDate     string `json:"first_air_date"`
	// Artwork and rating, for filling the gaps a thinner source left in a
	// catalog row.
	PosterPath   string  `json:"poster_path"`
	BackdropPath string  `json:"backdrop_path"`
	VoteAverage  float64 `json:"vote_average"`
}

type SearchMultiResponse struct {
	Page         int                 `json:"page"`
	Results      []SearchMultiResult `json:"results"`
	TotalPages   int                 `json:"total_pages"`
	TotalResults int                 `json:"total_results"`
}

type SearchMultiResult struct {
	ID            int     `json:"id"`
	Title         string  `json:"title"`
	Name          string  `json:"name"`
	MediaType     string  `json:"media_type"`
	ReleaseDate   string  `json:"release_date"`
	FirstAirDate  string  `json:"first_air_date"`
	OriginalTitle string  `json:"original_title"`
	OriginalName  string  `json:"original_name"`
	PosterPath    string  `json:"poster_path"`
	BackdropPath  string  `json:"backdrop_path"`
	Overview      string  `json:"overview"`
	VoteAverage   float64 `json:"vote_average"`
	// Popularity orders a person's credits and Adult marks the ones a catalog
	// row never lists; both are read from a person's combined credits.
	Popularity float64 `json:"popularity"`
	Adult      bool    `json:"adult"`
	// GenreIDs name the row's genres by id; GenreList turns them into names.
	GenreIDs []int `json:"genre_ids"`
}

type ExternalIDsResponse struct {
	ID          int    `json:"id"`
	IMDbID      string `json:"imdb_id"`
	TVDBID      int    `json:"tvdb_id"`
	FreebaseID  string `json:"freebase_id"`
	WikidataID  string `json:"wikidata_id"`
	FacebookID  string `json:"facebook_id"`
	InstagramID string `json:"instagram_id"`
	TwitterID   string `json:"twitter_id"`
}

type MovieTranslationsResponse struct {
	ID           int                     `json:"id"`
	Translations []MovieTranslationEntry `json:"translations"`
}

type TVTranslationsResponse struct {
	ID           int                  `json:"id"`
	Translations []TVTranslationEntry `json:"translations"`
}

type AlternativeTitle struct {
	ISO3166_1 string `json:"iso_3166_1"`
	Title     string `json:"title"`
	Type      string `json:"type"`
}

type MovieAlternativeTitlesResponse struct {
	ID     int                `json:"id"`
	Titles []AlternativeTitle `json:"titles"`
}

type TVAlternativeTitlesResponse struct {
	ID      int                `json:"id"`
	Results []AlternativeTitle `json:"results"`
}

type MovieTranslationEntry struct {
	ISO639_1    string               `json:"iso_639_1"`
	ISO3166_1   string               `json:"iso_3166_1"`
	Name        string               `json:"name"`
	EnglishName string               `json:"english_name"`
	Data        MovieTranslationData `json:"data"`
}

type MovieTranslationData struct {
	Title    string `json:"title"`
	Overview string `json:"overview"`
}

type TVTranslationEntry struct {
	ISO639_1    string            `json:"iso_639_1"`
	ISO3166_1   string            `json:"iso_3166_1"`
	Name        string            `json:"name"`
	EnglishName string            `json:"english_name"`
	Data        TVTranslationData `json:"data"`
}

type TVTranslationData struct {
	Name     string `json:"name"`
	Overview string `json:"overview"`
}

// fetch performs an uncached GET against the TMDB API.
func (c *Client) fetch(reqURL string) (*http.Response, error) {
	return c.fetchCtx(context.Background(), reqURL)
}

// fetchCtx is fetch bound to ctx: a cancelled context ends the request.
func (c *Client) fetchCtx(ctx context.Context, reqURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("accept", "application/json")
	return c.client.Do(req)
}

// doRequest performs a GET against the TMDB API with a response cache.
// Caching sits here so every endpoint method benefits without per-method
// bookkeeping; only 200 responses are cached. Cache keys are the request path
// relative to BaseURL so persisted entries are independent of base-URL
// overrides (tests, STREAMNZB_TMDB_BASE_URL), except for checked answers
// (doRequestChecked). refresh skips the cached copy but still stores the
// answer, so later cached reads see it.
func (c *Client) doRequest(endpoint string, params url.Values, refresh bool) (*http.Response, error) {
	return c.doRequestCtx(context.Background(), endpoint, params, refresh)
}

// doRequestCtx is doRequest bound to ctx. A context that is already done makes
// no request and reads no cache: the caller is told, never given an answer.
func (c *Client) doRequestCtx(ctx context.Context, endpoint string, params url.Values, refresh bool) (*http.Response, error) {
	return c.doRequestChecked(ctx, endpoint, params, refresh, nil)
}

// ErrInvalidResponse marks a 200 answer whose body is not a complete answer in
// the shape its endpoint promises. It is never cached.
var ErrInvalidResponse = errors.New("invalid TMDB response")

// doRequestChecked is doRequestCtx with a vetting step: check, when not nil,
// sees every 200 body before it is returned or stored. A fetched body it
// rejects is an error and is never cached; a cached body it rejects counts as
// a miss, so a provider's later valid answer replaces it. The cache reads and
// writes run under ctx too, so a request waiting on the persistent layer's
// database lock ends with its context.
//
// A checked answer is one a decision rests on, so its key also names the
// source it came from (Source: the endpoint and token, as a digest), and a
// client for another endpoint or account never reads it, while an equivalent
// rebuilt client does, under the same scope (metacache.WithScope): what was
// read under one scope is never read under another. Unchecked reads keep
// their path-only keys, shared by every client as they always were.
func (c *Client) doRequestChecked(ctx context.Context, endpoint string, params url.Values, refresh bool, check func([]byte) error) (*http.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reqURL := fmt.Sprintf("%s?%s", endpoint, params.Encode())
	path := strings.TrimPrefix(reqURL, c.BaseURL)
	cacheKey := path
	if check != nil {
		cacheKey = "source/" + c.Source() + metacache.Scope(ctx) + path
	}

	if !refresh {
		body, ok, err := c.cache.GetContext(ctx, cacheKey)
		if err != nil {
			return nil, err
		}
		if ok && (check == nil || check(body) == nil) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}
	}

	resp, err := c.fetchCtx(ctx, reqURL)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if check != nil {
		if err := check(body); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidResponse, err)
		}
	}
	if err := c.cache.PutContext(ctx, cacheKey, body, ttlForEndpoint(path)); err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// ttlForEndpoint picks the cache TTL by endpoint class: listing endpoints whose
// contents drift (trending, popular, search, ...) get a short TTL, everything
// else the long default.
func ttlForEndpoint(cacheKey string) time.Duration {
	if strings.HasPrefix(cacheKey, "/trending/") || strings.HasPrefix(cacheKey, "/search/") || strings.HasPrefix(cacheKey, "/discover/") {
		return volatileCacheTTL
	}
	for _, listing := range []string{"/popular", "/top_rated", "/now_playing", "/upcoming", "/on_the_air"} {
		if strings.Contains(cacheKey, listing) {
			return volatileCacheTTL
		}
	}
	return responseCacheTTL
}

// getJSON performs a cached GET against endpoint and decodes the JSON body
// into a fresh T. It is a free function because Go does not allow type
// parameters on methods. label appears in errors, e.g. "movie details".
func getJSON[T any](c *Client, endpoint string, params url.Values, label string) (*T, error) {
	return requestJSON[T](c, endpoint, params, label, false)
}

// requestJSON is getJSON with doRequest's refresh.
func requestJSON[T any](c *Client, endpoint string, params url.Values, label string, refresh bool) (*T, error) {
	return requestJSONCtx[T](context.Background(), c, endpoint, params, label, refresh)
}

// requestJSONCtx is requestJSON bound to ctx.
func requestJSONCtx[T any](ctx context.Context, c *Client, endpoint string, params url.Values, label string, refresh bool) (*T, error) {
	var out T
	if err := request(ctx, c, endpoint, params, label, refresh, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// requestVerifiedCtx is requestJSONCtx for an answer a decision rests on.
// check judges the shape of the strictly parsed body (decodeVerified) before
// it is returned or stored: a fetched body it rejects is ErrInvalidResponse
// and is never cached, and a cached one it rejects is a miss, so TMDB's next
// valid answer replaces it at once. Such an answer is also bound to its
// source (see doRequestChecked), so a client for another endpoint or token
// never reads it.
func requestVerifiedCtx[T any](ctx context.Context, c *Client, endpoint string, params url.Values, label string, check func(map[string]any) error) (*T, error) {
	var out T
	vet := func(body []byte) error {
		var v T
		if err := decodeVerified(body, check, &v); err != nil {
			return err
		}
		out = v
		return nil
	}
	if err := request(ctx, c, endpoint, params, label, false, vet, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// request runs one cached GET into out: through vet when it is not nil, which
// then also decodes, otherwise with the lenient decode.
func request(ctx context.Context, c *Client, endpoint string, params url.Values, label string, refresh bool, vet func([]byte) error, out any) error {
	if c.apiKey == "" {
		return fmt.Errorf("TMDB Read Access Token not configured")
	}
	resp, err := c.doRequestChecked(ctx, endpoint, params, refresh, vet)
	if err != nil {
		return fmt.Errorf("TMDB %s request failed: %w", label, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: TMDB returned status: %d", ErrNotFound, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("TMDB returned status: %d", resp.StatusCode)
	}
	if vet != nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("failed to decode TMDB %s response: %w", label, err)
	}
	return nil
}

func (c *Client) Find(externalID, source string) (*FindResponse, error) {
	params := url.Values{}
	params.Set("external_source", source)
	return getJSON[FindResponse](c, fmt.Sprintf(c.BaseURL+"/find/%s", externalID), params, "find")
}

// FindIMDbVerifiedCtx is Find by IMDb id for an answer a decision rests on: every
// movie and series record TMDB has for imdbID, read strictly (checkFindIMDb)
// under ctx and cached bound to its source, as requestVerifiedCtx does.
func (c *Client) FindIMDbVerifiedCtx(ctx context.Context, imdbID string) (*FindResponse, error) {
	params := url.Values{}
	params.Set("external_source", "imdb_id")
	return requestVerifiedCtx[FindResponse](ctx, c, fmt.Sprintf(c.BaseURL+"/find/%s", url.PathEscape(imdbID)), params, "find", checkFindIMDb)
}

func (c *Client) SearchMulti(query string) (*SearchMultiResponse, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("page", "1")
	return getJSON[SearchMultiResponse](c, c.BaseURL+"/search/multi", params, "search")
}

// ListingResponse is the shared shape of TMDB's paged listing endpoints
// (trending, popular, per-type search); results reuse the search result shape.
type ListingResponse struct {
	Page       int                 `json:"page"`
	Results    []SearchMultiResult `json:"results"`
	TotalPages int                 `json:"total_pages"`
}

// MaxListingPage is the last page TMDB serves of any paged listing: it caps
// every listing at 10,000 results and answers a later page with 400.
const MaxListingPage = 500

// getListing fetches one page of a paged listing. A page past TMDB's cap is
// the end of the listing, not an error, so it comes back empty without a
// request: clients that page until a catalog runs dry reach it routinely.
func getListing(c *Client, endpoint string, params url.Values, page int, label string) (*ListingResponse, error) {
	if page > MaxListingPage {
		return &ListingResponse{Page: page, Results: []SearchMultiResult{}, TotalPages: MaxListingPage}, nil
	}
	return getJSON[ListingResponse](c, endpoint, params, label)
}

// PublicListItem is one title visible on TMDB's public list page. TMDB's
// documented /list endpoint currently returns an empty results array for
// public lists despite the page containing entries, so public-list sources
// deliberately use the public page the user supplied as their source.
type PublicListItem struct {
	ID     int
	IMDbID string
	Type   string
	Name   string
}

// ErrPublicListPageNotFound marks the natural end of a public HTML list.
// Consumers use it to stop pagination rather than turn a request beyond the
// final page into a failed catalog response.
var ErrPublicListPageNotFound = errors.New("public list page not found")

// maxPublicListTitle bounds a scraped name. Letterboxd's longest real list
// titles are well under this.
const maxPublicListTitle = 300

var (
	letterboxdFilmPattern    = regexp.MustCompile(`data-target-link="(/film/[^"]+/)"`)
	letterboxdOGTitlePattern = regexp.MustCompile(`(?is)<meta[^>]+property="og:title"[^>]+content="([^"]+)"`)
	// Both title patterns match inside the title element only ([^<] stops at
	// the closing tag). With a dot they ran on past </title> to the first
	// "(YYYY)" anywhere in the document, so a list page — whose title carries
	// no year — captured tens of kilobytes of page source as its name.
	letterboxdFilmTitlePattern = regexp.MustCompile(`(?is)<title[^>]*>\s*(?:&lrm;|&#x200e;)?\s*([^<]*?)\s*\(\d{4}\)`)
	letterboxdPageTitlePattern = regexp.MustCompile(`(?is)<title[^>]*>\s*(?:&lrm;|&#x200e;)?\s*([^<]*?)\s*(?:&bull;|•|\|)\s*Letterboxd`)
	letterboxdIMDbPattern      = regexp.MustCompile(`imdb\.com/title/(tt\d{7,8})`)
)

func letterboxdTitle(body []byte) string {
	// Film pages' og:title often includes a tagline, while their document title
	// holds the canonical year-qualified name. List titles do not match the
	// film pattern and naturally fall through to og:title.
	patterns := []*regexp.Regexp{letterboxdFilmTitlePattern, letterboxdOGTitlePattern, letterboxdPageTitlePattern}
	for _, pattern := range patterns {
		if m := pattern.FindStringSubmatch(string(body)); len(m) == 2 {
			title := strings.TrimSpace(html.UnescapeString(m[1]))
			// html.UnescapeString has already turned &lrm; into U+200E, so
			// strip the actual directional marks rather than the entity text.
			title = strings.TrimSpace(strings.TrimLeft(title, "\u200e\u200f"))
			// A name is a name. Anything page-sized is a pattern that escaped
			// its element, and belongs nowhere near the catalog editor.
			if title != "" && len(title) <= maxPublicListTitle {
				return title
			}
		}
	}
	return ""
}

// resolveLetterboxdFilms reads each public film page and pulls out the
// canonical IMDb id it exposes, preserving list order.
//
// Film pages are the public canonical-ID boundary. Fetching them serially made
// one 100-row Letterboxd page take long enough for Jellyfin clients to abandon
// the catalog, so this uses a small, polite pool. A film page that 404s is a
// title removed from Letterboxd — a row with no canonical id, exactly like one
// whose page carries no IMDb link — and is skipped rather than failing the
// page: returning it wrapped would hand ErrPublicListPageNotFound to the
// catalog, which reads that sentinel as "the list ended here" and would
// silently drop every later page of the list.
//
// Any other failure fails the whole page. Never silently change a page's
// membership between requests: a caller can retry a failed page, but serving a
// partial one causes duplicate and missing items once the client follows Skip
// pagination.
func resolveLetterboxdFilms(ctx context.Context, filmURLs []string) ([]PublicListItem, error) {
	resolved := make([]PublicListItem, len(filmURLs))
	jobs := make(chan int)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	for range min(12, len(filmURLs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				film, err := fetchPublicHTML(ctx, filmURLs[i])
				if err != nil {
					if errors.Is(err, ErrPublicListPageNotFound) {
						continue
					}
					errMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("fetch Letterboxd film %s: %w", filmURLs[i], err)
					}
					errMu.Unlock()
					continue
				}
				id := letterboxdIMDbPattern.FindStringSubmatch(string(film))
				name := letterboxdTitle(film)
				if len(id) == 2 && name != "" {
					resolved[i] = PublicListItem{IMDbID: id[1], Type: "movie", Name: name}
				}
			}
		}()
	}
	for i := range filmURLs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return resolved, nil
}

// FetchLetterboxdPage reads a public Letterboxd list page and resolves the
// IMDb id exposed by each public film page. No account, API key or title guess
// is used; rows without a canonical IMDb id are omitted.
func FetchLetterboxdPage(ctx context.Context, rawURL string, pageNumber int) (PublicListPage, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || (u.Host != "letterboxd.com" && u.Host != "www.letterboxd.com") || !strings.Contains(u.Path, "/list/") {
		return PublicListPage{}, fmt.Errorf("invalid public Letterboxd list URL")
	}
	if pageNumber > 1 {
		u.Path = strings.TrimSuffix(u.Path, "/") + "/page/" + strconv.Itoa(pageNumber) + "/"
	}
	cacheKey := u.String()
	if cached, ok := loadPublicListPage(cacheKey); ok {
		return cached, nil
	}
	body, err := fetchPublicHTML(ctx, u.String())
	if err != nil {
		return PublicListPage{}, err
	}
	out := PublicListPage{Items: []PublicListItem{}}
	out.Name = letterboxdTitle(body)
	seen := map[string]bool{}
	filmURLs := make([]string, 0)
	for _, m := range letterboxdFilmPattern.FindAllStringSubmatch(string(body), -1) {
		filmURL := "https://letterboxd.com" + m[1]
		if seen[filmURL] {
			continue
		}
		seen[filmURL] = true
		filmURLs = append(filmURLs, filmURL)
	}

	items, err := resolveLetterboxdFilms(ctx, filmURLs)
	if err != nil {
		return PublicListPage{}, err
	}
	for _, item := range items {
		if item.IMDbID != "" {
			out.Items = append(out.Items, item)
		}
	}
	storePublicListPage(cacheKey, out)
	return out, nil
}

const publicHTMLMaxAttempts = 3

// fetchPublicHTML retries the throttling and transient server failures public
// list sites commonly return. Letterboxd rows depend on every film page being
// canonical, so a short bounded retry is safer than serving a partial page.
func fetchPublicHTML(ctx context.Context, rawURL string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < publicHTMLMaxAttempts; attempt++ {
		body, retryAfter, retry, err := fetchPublicHTMLOnce(ctx, rawURL)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if !retry || attempt == publicHTMLMaxAttempts-1 {
			break
		}
		if retryAfter <= 0 {
			retryAfter = time.Duration(attempt+1) * 250 * time.Millisecond
		}
		timer := time.NewTimer(retryAfter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func fetchPublicHTMLOnce(ctx context.Context, rawURL string) ([]byte, time.Duration, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, false, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("User-Agent", "StreamNZB catalog source checker")
	resp, err := publicListHTTPClient.Do(req)
	if err != nil {
		return nil, 0, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, 0, false, fmt.Errorf("%w: %s", ErrPublicListPageNotFound, resp.Status)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
		return nil, publicHTMLRetryAfter(resp.Header.Get("Retry-After")), true, fmt.Errorf("public list returned %s", resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, false, fmt.Errorf("public list returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, publicListPageMaxBody))
	return body, 0, false, err
}

func publicHTMLRetryAfter(raw string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds <= 0 {
		return 0
	}
	// A public site can ask for minutes. Keep the configuration request and a
	// client catalog response bounded; later requests can retry from cache.
	return min(time.Duration(seconds)*time.Second, 2*time.Second)
}

// PublicListPage is the title and canonical TMDB rows exposed by a public
// list page. It contains no account identity, credentials, or playback data.
type PublicListPage struct {
	Name  string
	Items []PublicListItem
}

// Public list pages are re-read constantly: one Stremio page at skip=380
// walks every upstream page before it, and a Jellyfin client asks for ten
// such windows to fill one view. Without this cache that is quadratic
// outbound traffic for a list whose contents change on a human timescale.
const (
	publicListCacheTTL = 15 * time.Minute
	publicListCacheMax = 512
)

type cachedPublicListPage struct {
	page      PublicListPage
	expiresAt time.Time
}

var publicListCache = struct {
	sync.Mutex
	pages map[string]cachedPublicListPage
}{pages: make(map[string]cachedPublicListPage)}

func loadPublicListPage(key string) (PublicListPage, bool) {
	publicListCache.Lock()
	defer publicListCache.Unlock()
	cached, ok := publicListCache.pages[key]
	if !ok || time.Now().After(cached.expiresAt) {
		delete(publicListCache.pages, key)
		return PublicListPage{}, false
	}
	return clonePublicListPage(cached.page), true
}

// storePublicListPage caches a page that actually parsed. A 200 carrying no
// recognizable rows — an anti-bot interstitial, a loading shell, or markup
// that has moved on — must never be cached: publicListCatalog reads an empty
// page as the end of the list, so one bad scrape would truncate or empty the
// catalog for the whole TTL, and the source tester would keep reporting that
// same cached emptiness. Leaving it uncached costs one refetch and self-heals.
func storePublicListPage(key string, page PublicListPage) {
	if len(page.Items) == 0 {
		return
	}
	publicListCache.Lock()
	defer publicListCache.Unlock()
	if len(publicListCache.pages) >= publicListCacheMax {
		var oldestKey string
		var oldestExpiry time.Time
		for candidate, cached := range publicListCache.pages {
			if oldestKey == "" || cached.expiresAt.Before(oldestExpiry) {
				oldestKey, oldestExpiry = candidate, cached.expiresAt
			}
		}
		delete(publicListCache.pages, oldestKey)
	}
	publicListCache.pages[key] = cachedPublicListPage{page: clonePublicListPage(page), expiresAt: time.Now().Add(publicListCacheTTL)}
}

func clonePublicListPage(page PublicListPage) PublicListPage {
	cloned := page
	cloned.Items = append([]PublicListItem(nil), page.Items...)
	return cloned
}

// FetchPublicListPage reads one page of a public TMDB list. It accepts only
// TMDB list URLs, makes no authenticated request, and returns the media IDs
// exposed by the page itself.
func FetchPublicListPage(ctx context.Context, rawURL string, page int) ([]PublicListItem, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || (u.Host != "www.themoviedb.org" && u.Host != "themoviedb.org") {
		return nil, fmt.Errorf("invalid public TMDB list URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "list" {
		return nil, fmt.Errorf("invalid public TMDB list URL")
	}
	q := u.Query()
	q.Set("page", strconv.Itoa(max(page, 1)))
	q.Set("language", "en-US")
	u.RawQuery = q.Encode()
	cacheKey := u.String()
	if cached, ok := loadPublicListPage(cacheKey); ok {
		return cached.Items, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("User-Agent", "StreamNZB catalog source checker")
	resp, err := publicListHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("TMDB public list returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, publicListPageMaxBody))
	if err != nil {
		return nil, err
	}
	matches := publicListMatches(string(body))
	items := make([]PublicListItem, 0, len(matches))
	seen := make(map[string]struct{}, len(matches))
	for _, match := range matches {
		id, err := strconv.Atoi(match[2])
		name := strings.TrimSpace(html.UnescapeString(match[0]))
		if err != nil || id <= 0 || name == "" {
			continue
		}
		key := match[1] + ":" + strconv.Itoa(id)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		items = append(items, PublicListItem{ID: id, Type: match[1], Name: name})
	}
	storePublicListPage(cacheKey, PublicListPage{Items: items})
	return items, nil
}

// FetchAllPublicListPages reads all reachable public TMDB list pages. This is
// used by source inspection so the UI reports the full catalog size rather
// than just the first website page.
func FetchAllPublicListPages(ctx context.Context, rawURL string) ([]PublicListItem, error) {
	items := make([]PublicListItem, 0)
	seen := make(map[string]struct{})
	for page := 1; page <= publicListMaxPages; page++ {
		current, err := FetchPublicListPage(ctx, rawURL, page)
		if err != nil {
			return nil, err
		}
		if len(current) == 0 {
			break
		}
		added := 0
		for _, item := range current {
			key := item.Type + ":" + strconv.Itoa(item.ID)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			items = append(items, item)
			added++
		}
		if added == 0 {
			break
		}
	}
	return items, nil
}

// FetchMDBListPage reads one public MDBList page. MDBList renders canonical
// TMDB links into its public HTML, which makes it suitable for a catalog-only
// import without requesting the administrator's MDBList API key or account.
func FetchMDBListPage(ctx context.Context, rawURL string, pageNumber int) (PublicListPage, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || (u.Host != "mdblist.com" && u.Host != "www.mdblist.com") {
		return PublicListPage{}, fmt.Errorf("invalid public MDBList URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "lists" {
		return PublicListPage{}, fmt.Errorf("invalid public MDBList URL")
	}
	// MDBList's later infinite-scroll pages use the public list page with
	// append enabled. Page zero stays the normal document so its list title is
	// available to the selector.
	if pageNumber > 0 {
		query := u.Query()
		query.Set("append", "yes")
		query.Set("q_current_page", strconv.Itoa(pageNumber))
		query.Set("filter", "")
		query.Set("new_items", "false")
		query.Set("show_hidden", "false")
		query.Set("item_filter", "")
		query.Set("mediatype", "")
		u.RawQuery = query.Encode()
	}
	cacheKey := u.String()
	if cached, ok := loadPublicListPage(cacheKey); ok {
		return cached, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return PublicListPage{}, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("User-Agent", "StreamNZB catalog source checker")
	resp, err := publicListHTTPClient.Do(req)
	if err != nil {
		return PublicListPage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return PublicListPage{}, fmt.Errorf("MDBList public list returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, publicListPageMaxBody))
	if err != nil {
		return PublicListPage{}, err
	}
	page := PublicListPage{Items: make([]PublicListItem, 0)}
	if title := mdbListTitlePattern.FindStringSubmatch(string(body)); len(title) == 2 {
		page.Name = strings.TrimSpace(html.UnescapeString(title[1]))
	}
	page.Items = parseMDBListItems(string(body))
	storePublicListPage(cacheKey, page)
	return page, nil
}

// parseMDBListItems reads the cards of one MDBList page from its DOM, so a
// card's TMDB link, title and IMDb rating anchor can only come from inside
// that card element: a card with no TMDB link is skipped, and links between or
// after cards are never read.
func parseMDBListItems(body string) []PublicListItem {
	items := make([]PublicListItem, 0)
	root, err := xhtml.Parse(strings.NewReader(body))
	if err != nil {
		return items
	}
	seen := make(map[string]struct{})
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if isMDBListCard(n) {
			if mt := attrValue(n, "data-mediatype"); mt == "movie" || mt == "show" {
				if item, ok := mdbListCardItem(n); ok {
					key := item.Type + ":" + strconv.Itoa(item.ID)
					if _, exists := seen[key]; !exists {
						seen[key] = struct{}{}
						items = append(items, item)
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return items
}

// mdbListCardItem reads one card's identifiers. The IMDb id is set only when
// every qualifying rating anchor in the card names the same title; none, or a
// conflict, leaves the TMDB-only item.
func mdbListCardItem(card *xhtml.Node) (PublicListItem, bool) {
	var item PublicListItem
	var imdbID string
	conflict := false
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n != card && isMDBListCard(n) { // a nested card owns its own fields
			return
		}
		if n.Type == xhtml.ElementNode {
			switch {
			case n.Data == "a":
				href := attrValue(n, "href")
				if m := mdbListTMDBPattern.FindStringSubmatch(href); m != nil && item.ID == 0 {
					if id, err := strconv.Atoi(m[2]); err == nil && id > 0 {
						item.ID, item.Type = id, m[1]
					}
				}
				if id := mdbListRatingIMDbID(n, href); id != "" {
					conflict = conflict || (imdbID != "" && imdbID != id)
					imdbID = id
				}
			case n.Data == "div" && item.Name == "" && hasClass(n, "movie-title"):
				item.Name = strings.TrimSpace(attrValue(n, "title"))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(card)
	if item.ID == 0 || item.Name == "" {
		return PublicListItem{}, false
	}
	if !conflict {
		item.IMDbID = imdbID
	}
	return item, true
}

// mdbListRatingIMDbID is the title id of an MDBList IMDb rating anchor, or ""
// for any other link.
func mdbListRatingIMDbID(a *xhtml.Node, href string) string {
	if !hasClass(a, "card-rating") {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil || u.Scheme != "https" || (u.Host != "www.imdb.com" && u.Host != "imdb.com") {
		return ""
	}
	if m := mdbListIMDbPathPattern.FindStringSubmatch(u.Path); m != nil {
		return m[1]
	}
	return ""
}

func attrValue(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *xhtml.Node, class string) bool {
	return slices.Contains(strings.Fields(attrValue(n, "class")), class)
}

// FetchAllMDBListPages follows MDBList's public infinite-scroll pages until
// the source is exhausted. It powers the source tester's total row count;
// runtime catalog requests still fetch only as deep as their Stremio skip
// requires.
func FetchAllMDBListPages(ctx context.Context, rawURL string) (PublicListPage, error) {
	all := PublicListPage{Items: make([]PublicListItem, 0)}
	seen := make(map[string]struct{})
	for pageNumber := 0; pageNumber < publicListMaxPages; pageNumber++ {
		page, err := FetchMDBListPage(ctx, rawURL, pageNumber)
		if err != nil {
			return PublicListPage{}, err
		}
		if all.Name == "" {
			all.Name = page.Name
		}
		added := 0
		for _, item := range page.Items {
			key := item.Type + ":" + strconv.Itoa(item.ID)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			all.Items = append(all.Items, item)
			added++
		}
		if len(page.Items) == 0 || added == 0 {
			break
		}
	}
	if len(all.Items) == 0 {
		return PublicListPage{}, fmt.Errorf("MDBList exposes no fetchable TMDB items on this public list")
	}
	return all, nil
}

// GetListing fetches one paged listing. mediaType is "movie" or "tv"; kind is
// "trending" (the weekly window) or one of TMDB's list endpoints (popular,
// top_rated, now_playing, upcoming, on_the_air). lang is the display language
// tag; "" keeps the request parameter-free (English, stable cache keys).
func (c *Client) GetListing(mediaType, kind string, page int, lang string) (*ListingResponse, error) {
	params := url.Values{}
	params.Set("page", strconv.Itoa(max(page, 1)))
	if lang != "" {
		params.Set("language", lang)
	}
	var endpoint string
	switch kind {
	case "trending":
		endpoint = fmt.Sprintf(c.BaseURL+"/trending/%s/week", mediaType)
	case "popular", "top_rated", "now_playing", "upcoming", "on_the_air":
		endpoint = fmt.Sprintf(c.BaseURL+"/%s/%s", mediaType, kind)
	default:
		return nil, fmt.Errorf("unknown TMDB listing kind %q", kind)
	}
	return getListing(c, endpoint, params, page, "listing "+kind)
}

// GetRecommendations fetches TMDB's recommendations for one title — the seed
// of "Because You Watched" catalog rows. mediaType is "movie" or "tv"; lang
// is the display language tag, "" for the parameter-free English default.
func (c *Client) GetRecommendations(mediaType string, tmdbID, page int, lang string) (*ListingResponse, error) {
	params := url.Values{}
	params.Set("page", strconv.Itoa(max(page, 1)))
	if lang != "" {
		params.Set("language", lang)
	}
	endpoint := fmt.Sprintf(c.BaseURL+"/%s/%d/recommendations", mediaType, tmdbID)
	return getListing(c, endpoint, params, page, "recommendations")
}

// DiscoverFilters are the server-side filters a discover listing applies —
// what makes purpose-built catalog rows (family, animated, kids) dense by
// construction instead of thinned-out general rows.
type DiscoverFilters struct {
	// Genres is a comma-separated TMDB genre id list (with_genres).
	Genres string
	// MaxCert caps movie results at a US certification ("PG", "PG-13").
	// Movies only — TMDB's TV discover has no certification filter.
	MaxCert string
	// SortBy overrides the popularity.desc default ("vote_average.desc").
	SortBy string
	// MinVotes is vote_count.gte; a rating sort needs it, or titles with a
	// single perfect vote lead the listing.
	MinVotes int
}

// Discover fetches one page of /discover/{movie|tv}, sorted by popularity
// unless filters.SortBy says otherwise.
// lang is the display language tag, "" for the parameter-free English
// default. Filters ride the query string, so every (filters, page, lang)
// combination caches under its own key.
func (c *Client) Discover(mediaType string, filters DiscoverFilters, page int, lang string) (*ListingResponse, error) {
	params := url.Values{}
	params.Set("page", strconv.Itoa(max(page, 1)))
	sortBy := filters.SortBy
	if sortBy == "" {
		sortBy = "popularity.desc"
	}
	params.Set("sort_by", sortBy)
	if lang != "" {
		params.Set("language", lang)
	}
	if filters.MinVotes > 0 {
		params.Set("vote_count.gte", strconv.Itoa(filters.MinVotes))
	}
	if filters.Genres != "" {
		params.Set("with_genres", filters.Genres)
	}
	if filters.MaxCert != "" && mediaType == "movie" {
		params.Set("certification_country", "US")
		params.Set("certification.lte", filters.MaxCert)
	}
	endpoint := fmt.Sprintf(c.BaseURL+"/discover/%s", mediaType)
	return getListing(c, endpoint, params, page, "discover")
}

// SearchByType searches one media type ("movie" or "tv") — unlike SearchMulti,
// results are homogeneous, which is what a typed catalog needs.
// SearchByType searches one media type. lang localizes the names and
// overviews the same way the browse listings are localized; "" sends no
// parameter at all, which is what an English profile resolves to and what
// keeps its cache keys stable.
func (c *Client) SearchByType(mediaType, query string, page int, lang string) (*ListingResponse, error) {
	params := url.Values{}
	params.Set("query", query)
	params.Set("page", strconv.Itoa(max(page, 1)))
	if lang != "" {
		params.Set("language", lang)
	}
	endpoint := fmt.Sprintf(c.BaseURL+"/search/%s", mediaType)
	return getListing(c, endpoint, params, page, "search")
}

func (c *Client) GetExternalIDs(tmdbID int, mediaType string) (*ExternalIDsResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/%s/%d/external_ids", mediaType, tmdbID)
	return getJSON[ExternalIDsResponse](c, endpoint, url.Values{}, "external_ids")
}

// GetExternalIDsVerifiedCtx is GetExternalIDs for a caller that decides a
// title's identity with the answer, bound to ctx. The answer must be for
// tmdbID and say what its IMDb id is: a well-formed id, or null or "" for
// none, which is TMDB saying the title has no IMDb id. Anything else (no
// imdb_id field, a malformed id, another record's answer, a damaged body)
// is ErrInvalidResponse and is never cached; a cached copy of it is a miss.
// A 404 is ErrNotFound.
func (c *Client) GetExternalIDsVerifiedCtx(ctx context.Context, tmdbID int, mediaType string) (*ExternalIDsResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/%s/%d/external_ids", mediaType, tmdbID)
	return requestVerifiedCtx[ExternalIDsResponse](ctx, c, endpoint, url.Values{}, "external_ids", checkExternalIDs(tmdbID))
}

// Genre is a TMDB genre.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// genreListResponse is /genre/{type}/list, read strictly: a body that is not a
// list of genres (an empty list is one) is an error, never "no genres".
type genreListResponse struct {
	Genres []Genre `json:"genres"`
}

// GenreList is TMDB's genre list for mediaType ("movie" or "tv") in lang;
// "" is TMDB's default language. It changes rarely, so it is cached like any
// other details response.
func (c *Client) GenreList(mediaType, lang string) ([]Genre, error) {
	params := url.Values{}
	if lang != "" {
		params.Set("language", lang)
	}
	resp, err := getJSON[struct {
		Genres []Genre `json:"genres"`
	}](c, c.BaseURL+"/genre/"+mediaType+"/list", params, "genre list")
	if err != nil {
		return nil, err
	}
	return resp.Genres, nil
}

// GenreListVerifiedCtx is GenreList for a caller that names rows with the
// genres and so cannot do with "none" for a damaged answer: the response has
// to be a list of genres (an empty list is one), or the error is
// ErrInvalidResponse and nothing is cached; a cached copy that is not one is a
// miss. It is bound to ctx.
func (c *Client) GenreListVerifiedCtx(ctx context.Context, mediaType, lang string) ([]Genre, error) {
	params := url.Values{}
	if lang != "" {
		params.Set("language", lang)
	}
	resp, err := requestVerifiedCtx[genreListResponse](ctx, c, c.BaseURL+"/genre/"+mediaType+"/list", params, "genre list", checkGenreList)
	if err != nil {
		return nil, err
	}
	return resp.Genres, nil
}

type MovieDetails struct {
	ID               int     `json:"id"`
	Title            string  `json:"title"`
	ReleaseDate      string  `json:"release_date"`
	OriginalTitle    string  `json:"original_title"`
	OriginalLanguage string  `json:"original_language"`
	Genres           []Genre `json:"genres"`
	// Display fields, used by the Stremio meta resource.
	Overview     string  `json:"overview"`
	PosterPath   string  `json:"poster_path"`
	BackdropPath string  `json:"backdrop_path"`
	Runtime      int     `json:"runtime"`
	VoteAverage  float64 `json:"vote_average"`
	IMDbID       string  `json:"imdb_id"`
	Tagline      string  `json:"tagline"`
	// Credits, Videos, Images and ReleaseDates are populated only when the
	// details request appended them (GetMovieDetailsFull).
	Credits      *Credits              `json:"credits"`
	Videos       *Videos               `json:"videos"`
	Images       *Images               `json:"images"`
	ReleaseDates *ReleaseDatesResponse `json:"release_dates"`
}

// ReleaseDatesResponse carries per-country movie certifications from
// /movie/{id}/release_dates (standalone or appended).
type ReleaseDatesResponse struct {
	Results []struct {
		ISO3166_1    string `json:"iso_3166_1"`
		ReleaseDates []struct {
			Certification string `json:"certification"`
		} `json:"release_dates"`
	} `json:"results"`
}

// Certifications flattens the response into (country, label) pairs, skipping
// empty labels.
func (r *ReleaseDatesResponse) Certifications() [][2]string {
	if r == nil {
		return nil
	}
	var out [][2]string
	for _, res := range r.Results {
		for _, rd := range res.ReleaseDates {
			if rd.Certification != "" {
				out = append(out, [2]string{res.ISO3166_1, rd.Certification})
			}
		}
	}
	return out
}

// ContentRatingsResponse carries per-country TV certifications from
// /tv/{id}/content_ratings (standalone or appended).
type ContentRatingsResponse struct {
	Results []struct {
		ISO3166_1 string `json:"iso_3166_1"`
		Rating    string `json:"rating"`
	} `json:"results"`
}

// Certifications flattens the response into (country, label) pairs, skipping
// empty labels.
func (r *ContentRatingsResponse) Certifications() [][2]string {
	if r == nil {
		return nil
	}
	var out [][2]string
	for _, res := range r.Results {
		if res.Rating != "" {
			out = append(out, [2]string{res.ISO3166_1, res.Rating})
		}
	}
	return out
}

// Credits is the appended credits payload shared by movie and TV details.
type Credits struct {
	Cast []struct {
		ID          PersonID `json:"id"`
		Name        string   `json:"name"`
		Character   string   `json:"character"`
		ProfilePath string   `json:"profile_path"`
		Order       int      `json:"order"`
	} `json:"cast"`
	Crew []struct {
		ID   PersonID `json:"id"`
		Name string   `json:"name"`
		Job  string   `json:"job"`
	} `json:"crew"`
}

// UnmarshalJSON rebuilds the receiver from nothing. Left to the default, a
// second decode into a Credits that already holds people (a reused value, a
// repeated credits key, or a repeated cast or crew key) reuses the old slice
// elements, and a credit that omits a field, its id included, keeps the
// previous person's. Each array is kept raw while the object is read, so a
// repeated key leaves only its last occurrence, then decoded once into a nil
// slice, whose elements are all new.
func (c *Credits) UnmarshalJSON(b []byte) error {
	var raw struct {
		Cast json.RawMessage `json:"cast"`
		Crew json.RawMessage `json:"crew"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	var out Credits
	if len(raw.Cast) > 0 {
		if err := json.Unmarshal(raw.Cast, &out.Cast); err != nil {
			return err
		}
	}
	if len(raw.Crew) > 0 {
		if err := json.Unmarshal(raw.Crew, &out.Crew); err != nil {
			return err
		}
	}
	*c = out
	return nil
}

// PersonID is a credit's TMDB person id, or 0 when the response has none this
// program can use: absent, null, not an integer, or outside 1..MaxInt32. It
// never fails the decode, so one odd id cannot take the whole credits payload
// (and the title's metadata) with it, and it always fits an int, on 32-bit
// builds too.
type PersonID int32

// UnmarshalJSON implements json.Unmarshaler.
func (p *PersonID) UnmarshalJSON(b []byte) error {
	*p = 0
	if n, err := strconv.ParseInt(string(b), 10, 64); err == nil && n >= 1 && n <= math.MaxInt32 {
		*p = PersonID(n)
	}
	return nil
}

// ErrNotFound marks a TMDB 404: the record does not exist, as opposed to a
// request that failed.
var ErrNotFound = errors.New("TMDB record not found")

// PersonDetails is /person/{id}: what a person's own page renders.
type PersonDetails struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Biography   string `json:"biography"`
	ProfilePath string `json:"profile_path"`
}

// GetPersonDetails fetches one person. lang is the display language tag; ""
// keeps the English default and the parameter-free cache key.
func (c *Client) GetPersonDetails(personID int, lang string) (*PersonDetails, error) {
	params := url.Values{}
	if lang != "" {
		params.Set("language", lang)
	}
	return getJSON[PersonDetails](c, fmt.Sprintf(c.BaseURL+"/person/%d", personID), params, "person details")
}

// PersonCredits is /person/{id}/combined_credits: the person's movie and TV
// credits as listing rows (MediaType "movie" or "tv"). A title the person is
// credited on more than once appears more than once.
type PersonCredits struct {
	Cast []SearchMultiResult `json:"cast"`
	Crew []SearchMultiResult `json:"crew"`
}

// GetPersonCredits fetches one person's combined credits through the response
// cache. lang is the display language tag; "" keeps the parameter-free key.
// The answer is checked (checkPersonCredits): a damaged or incomplete one,
// {} included, is ErrInvalidResponse, never an empty filmography, and is
// never cached; a cached copy of it is a miss.
func (c *Client) GetPersonCredits(ctx context.Context, personID int, lang string) (*PersonCredits, error) {
	params := url.Values{}
	if lang != "" {
		params.Set("language", lang)
	}
	return requestVerifiedCtx[PersonCredits](ctx, c, fmt.Sprintf(c.BaseURL+"/person/%d/combined_credits", personID), params, "person credits", checkPersonCredits(personID))
}

// appendedLanguages lists the languages appended images and videos are
// filtered to: the display language plus the English and textless/undubbed
// entries the pickers fall back to. lang is a TMDB-style tag ("de-DE").
func appendedLanguages(lang string) string {
	base, _, _ := strings.Cut(lang, "-")
	if base != "" && base != "en" {
		return base + ",en,null"
	}
	return "en,null"
}

// applyLanguage adds the display-language parameters to a details request;
// "" adds nothing, keeping the default path parameter-free (stable cache
// keys). include_video_language exists because a bare language param makes
// TMDB return only trailers dubbed in that language — usually none.
func applyLanguage(params url.Values, lang string) {
	if lang == "" {
		return
	}
	params.Set("language", lang)
	params.Set("include_video_language", appendedLanguages(lang))
}

// Images is the appended images payload; only logos are consumed (posters and
// backdrops already arrive as poster_path/backdrop_path on the details).
type Images struct {
	Logos []struct {
		FilePath    string  `json:"file_path"`
		ISO639_1    string  `json:"iso_639_1"`
		VoteAverage float64 `json:"vote_average"`
	} `json:"logos"`
}

// BestLogo returns the file path of the highest-voted logo, preferring the
// given ISO 639-1 language, then English, then textless entries, or "".
func (im *Images) BestLogo(preferred string) string {
	if im == nil {
		return ""
	}
	langs := []string{"en", ""}
	if preferred != "" && preferred != "en" {
		langs = []string{preferred, "en", ""}
	}
	for _, lang := range langs {
		best, bestVotes := "", -1.0
		for _, logo := range im.Logos {
			if logo.ISO639_1 == lang && logo.FilePath != "" && logo.VoteAverage > bestVotes {
				best, bestVotes = logo.FilePath, logo.VoteAverage
			}
		}
		if best != "" {
			return best
		}
	}
	return ""
}

// Videos is the appended videos payload; Key is a YouTube id for Site YouTube.
type Videos struct {
	Results []struct {
		Key      string `json:"key"`
		Site     string `json:"site"`
		Type     string `json:"type"`
		Official bool   `json:"official"`
	} `json:"results"`
}

// GetMovieDetailsFull fetches movie details with credits, videos, images and
// release dates appended — one request, everything the meta resource renders.
// lang is the display language tag; "" keeps the English default.
func (c *Client) GetMovieDetailsFull(tmdbID int, lang string) (*MovieDetails, error) {
	params := url.Values{}
	params.Set("append_to_response", "credits,videos,images,release_dates")
	params.Set("include_image_language", appendedLanguages(lang))
	applyLanguage(params, lang)
	return getJSON[MovieDetails](c, fmt.Sprintf(c.BaseURL+"/movie/%d", tmdbID), params, "movie details")
}

type TVDetails struct {
	ID               int            `json:"id"`
	Name             string         `json:"name"`
	OriginalName     string         `json:"original_name"`
	OriginalLanguage string         `json:"original_language"`
	FirstAirDate     string         `json:"first_air_date"`
	NumberOfSeasons  int            `json:"number_of_seasons"`
	Seasons          []TVSeasonInfo `json:"seasons"`
	Genres           []Genre        `json:"genres"`
	// Display fields, used by the Stremio meta resource.
	Overview       string  `json:"overview"`
	PosterPath     string  `json:"poster_path"`
	BackdropPath   string  `json:"backdrop_path"`
	VoteAverage    float64 `json:"vote_average"`
	EpisodeRunTime []int   `json:"episode_run_time"`
	Status         string  `json:"status"`
	LastAirDate    string  `json:"last_air_date"`
	// ExternalIDs, Credits, Videos, Images and ContentRatings are populated
	// only when the details request appended them (see GetTVDetailsWithSeasons).
	ExternalIDs    *ExternalIDsResponse    `json:"external_ids"`
	Credits        *Credits                `json:"credits"`
	Videos         *Videos                 `json:"videos"`
	Images         *Images                 `json:"images"`
	ContentRatings *ContentRatingsResponse `json:"content_ratings"`
}

type TVSeasonInfo struct {
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
	Name         string `json:"name"`
}

type TVSeasonDetails struct {
	SeasonNumber int             `json:"season_number"`
	Episodes     []TVEpisodeInfo `json:"episodes"`
}

type TVEpisodeInfo struct {
	EpisodeNumber int    `json:"episode_number"`
	SeasonNumber  int    `json:"season_number"`
	Name          string `json:"name"`
	Overview      string `json:"overview"`
	AirDate       string `json:"air_date"`
	StillPath     string `json:"still_path"`
	Runtime       int    `json:"runtime"` // minutes, 0 when TMDB has none
}

func (c *Client) GetMovieTitle(imdbID string, tmdbID string) (string, error) {
	title, _, err := c.GetMovieTitleAndYear(imdbID, tmdbID)
	return title, err
}

func (c *Client) GetMovieTitleAndYear(imdbID string, tmdbID string) (title string, year string, err error) {
	if tmdbID != "" {
		if id, parseErr := strconv.Atoi(tmdbID); parseErr == nil {
			d, getErr := c.GetMovieDetails(id)
			if getErr != nil {
				return "", "", getErr
			}
			year = ""
			if len(d.ReleaseDate) >= 4 {
				year = d.ReleaseDate[:4]
			}
			return d.Title, year, nil
		}
	}
	if imdbID != "" {
		find, findErr := c.Find(imdbID, "imdb_id")
		if findErr != nil {
			return "", "", findErr
		}
		if len(find.MovieResults) > 0 {
			return find.MovieResults[0].Title, "", nil
		}
	}
	return "", "", fmt.Errorf("could not resolve movie title")
}

func (c *Client) GetTVShowName(tmdbID string, imdbID string) (string, error) {
	name, _, err := c.GetTVShowTitleAndYear(tmdbID, imdbID)
	return name, err
}

func (c *Client) GetTVShowTitleAndYear(tmdbID string, imdbID string) (title string, year string, err error) {
	if tmdbID != "" {
		if id, err := strconv.Atoi(tmdbID); err == nil {
			d, err := c.GetTVDetails(id)
			if err != nil {
				return "", "", err
			}
			if len(d.FirstAirDate) >= 4 {
				year = d.FirstAirDate[:4]
			}
			return d.Name, year, nil
		}
	}
	if imdbID != "" {
		find, err := c.Find(imdbID, "imdb_id")
		if err != nil {
			return "", "", err
		}
		if len(find.TVResults) > 0 {
			if len(find.TVResults[0].FirstAirDate) >= 4 {
				year = find.TVResults[0].FirstAirDate[:4]
			}
			return find.TVResults[0].Name, year, nil
		}
	}
	return "", "", fmt.Errorf("could not resolve TV show name")
}

func (c *Client) GetMovieDetails(tmdbID int) (*MovieDetails, error) {
	return c.GetMovieDetailsWithLanguage(tmdbID, "")
}

func (c *Client) GetMovieDetailsWithLanguage(tmdbID int, language string) (*MovieDetails, error) {
	params := url.Values{}
	if language != "" {
		params.Set("language", language)
	}
	return getJSON[MovieDetails](c, fmt.Sprintf(c.BaseURL+"/movie/%d", tmdbID), params, "movie details")
}

// GetMovieReleaseDates fetches just the certification payload for one movie —
// the small cached lookup catalog filtering and the playback gate use.
func (c *Client) GetMovieReleaseDates(movieID int) (*ReleaseDatesResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/movie/%d/release_dates", movieID)
	return getJSON[ReleaseDatesResponse](c, endpoint, url.Values{}, "movie release dates")
}

// FetchMovieCertifications asks TMDB for one movie's ratings and reads the
// answer strictly, for a caller that decides on it (the certification
// authority). It reads and writes no response cache: the caller keeps what it
// needs, parsed, for as long as it chooses. The answer has to be one complete,
// well-formed list of ratings, an empty list included (that is "unrated");
// anything else (not JSON, a field missing or null or twice, text that is not
// Unicode, a status other than 200) is an error, ErrInvalidResponse for a body
// that is not an answer and ErrNotFound for a movie TMDB has no record of.
func (c *Client) FetchMovieCertifications(ctx context.Context, movieID int) (*ReleaseDatesResponse, error) {
	var out ReleaseDatesResponse
	if err := c.fetchVerified(ctx, fmt.Sprintf(c.BaseURL+"/movie/%d/release_dates", movieID), "movie release dates", checkMovieCertifications, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTVContentRatings fetches just the certification payload for one series —
// the small cached lookup catalog filtering and the playback gate use.
func (c *Client) GetTVContentRatings(tmdbID int) (*ContentRatingsResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/tv/%d/content_ratings", tmdbID)
	return getJSON[ContentRatingsResponse](c, endpoint, url.Values{}, "TV content ratings")
}

// FetchTVCertifications is FetchMovieCertifications for a series' content
// ratings.
func (c *Client) FetchTVCertifications(ctx context.Context, tmdbID int) (*ContentRatingsResponse, error) {
	var out ContentRatingsResponse
	if err := c.fetchVerified(ctx, fmt.Sprintf(c.BaseURL+"/tv/%d/content_ratings", tmdbID), "TV content ratings", checkTVCertifications, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// maxVerifiedBody bounds what a verified fetch reads: a certification answer
// is a few kilobytes.
const maxVerifiedBody = 1 << 20

// fetchVerified is one uncached GET of endpoint, read strictly into dst.
func (c *Client) fetchVerified(ctx context.Context, endpoint, label string, check func(map[string]any) error, dst any) error {
	if c.apiKey == "" {
		return fmt.Errorf("TMDB Read Access Token not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := c.fetchCtx(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("TMDB %s request failed: %w", label, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: TMDB returned status: %d", ErrNotFound, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("TMDB returned status: %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxVerifiedBody+1))
	if err != nil {
		return fmt.Errorf("TMDB %s request failed: %w", label, err)
	}
	if len(body) > maxVerifiedBody {
		return fmt.Errorf("%w: TMDB %s answer is too large", ErrInvalidResponse, label)
	}
	if err := decodeVerified(body, check, dst); err != nil {
		return fmt.Errorf("%w: TMDB %s: %w", ErrInvalidResponse, label, err)
	}
	return nil
}

// Source identifies the TMDB account and endpoint this client talks to, as a
// digest that is the same for any two clients that talk to the same one and
// reveals neither the credential nor the address. Rebuilding a client from
// unchanged settings does not change it; changing the token or the endpoint
// does.
func (c *Client) Source() string {
	if c == nil {
		return ""
	}
	sum := sha256.Sum256([]byte(c.BaseURL + "\x00" + c.apiKey))
	return hex.EncodeToString(sum[:])
}

func (c *Client) GetMovieTranslations(movieID int) (*MovieTranslationsResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/movie/%d/translations", movieID)
	return getJSON[MovieTranslationsResponse](c, endpoint, url.Values{}, "movie translations")
}

func (c *Client) GetMovieAlternativeTitles(movieID int) (*MovieAlternativeTitlesResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/movie/%d/alternative_titles", movieID)
	return getJSON[MovieAlternativeTitlesResponse](c, endpoint, url.Values{}, "movie alternative titles")
}

func movieTitleFromTranslations(translations *MovieTranslationsResponse, language string) string {
	if translations == nil || language == "" {
		return ""
	}
	langCode, countryCode := splitLanguageTag(language)
	for i := range translations.Translations {
		t := &translations.Translations[i]
		if t.Data.Title == "" {
			continue
		}

		if countryCode != "" {
			if strings.EqualFold(t.ISO639_1, langCode) && strings.EqualFold(t.ISO3166_1, countryCode) {
				logger.Debug("TMDB translation match", "requested", language, "iso_639_1", t.ISO639_1, "iso_3166_1", t.ISO3166_1, "title", t.Data.Title)
				return t.Data.Title
			}
		} else {
			if strings.EqualFold(t.ISO639_1, langCode) {
				logger.Debug("TMDB translation match (language only)", "requested", language, "iso_639_1", t.ISO639_1, "title", t.Data.Title)
				return t.Data.Title
			}
		}
	}

	for i := range translations.Translations {
		t := &translations.Translations[i]
		if t.Data.Title != "" && strings.EqualFold(t.ISO639_1, langCode) {
			logger.Debug("TMDB translation match (fallback)", "requested", language, "iso_639_1", t.ISO639_1, "iso_3166_1", t.ISO3166_1, "title", t.Data.Title)
			return t.Data.Title
		}
	}
	logger.Debug("TMDB no translation for language", "requested", language, "lang_code", langCode, "country_code", countryCode, "available", len(translations.Translations))
	return ""
}

func splitLanguageTag(tag string) (lang, country string) {
	tag = strings.TrimSpace(tag)
	if i := strings.Index(tag, "-"); i >= 0 {
		return tag[:i], tag[i+1:]
	}
	return tag, ""
}

func (c *Client) GetMovieTitleForSearch(imdbID, tmdbID, language string, includeYear, normalize bool) (string, error) {
	var movieID int
	var title, year string

	if tmdbID != "" {
		if id, err := strconv.Atoi(tmdbID); err == nil {
			movieID = id
			d, err := c.GetMovieDetails(id)
			if err == nil {
				title = d.Title
				if includeYear && len(d.ReleaseDate) >= 4 {
					year = d.ReleaseDate[:4]
				}
				logger.Debug("TMDB movie title from details", "tmdb_id", movieID, "title", title, "language", language)
			}
		}
	}
	if movieID == 0 && imdbID != "" {
		find, err := c.Find(imdbID, "imdb_id")
		if err != nil {
			return "", err
		}
		if len(find.MovieResults) > 0 {
			movieID = find.MovieResults[0].ID
			title = find.MovieResults[0].Title
			if includeYear && find.MovieResults[0].ReleaseDate != "" && len(find.MovieResults[0].ReleaseDate) >= 4 {
				year = find.MovieResults[0].ReleaseDate[:4]
			}
			logger.Debug("TMDB movie resolved from IMDb Find", "imdb_id", imdbID, "tmdb_id", movieID, "default_title", title)
		}
	}

	if language != "" && movieID != 0 {
		tr, err := c.GetMovieTranslations(movieID)
		if err != nil {
			logger.Debug("TMDB translations not used, falling back to default title", "movie_id", movieID, "language", language, "err", err)
		} else if t := movieTitleFromTranslations(tr, language); t != "" {
			title = t
			logger.Debug("TMDB movie title for search (translated)", "language", language, "title", title)
		}
	}

	if title == "" {
		return "", fmt.Errorf("could not resolve movie title")
	}
	out := strings.TrimSpace(title)
	if year != "" {
		out = out + " " + year
	}
	if normalize {
		out = release.NormalizeTitleForFilename(out)
	}
	return out, nil
}

func (c *Client) GetTVDetails(tmdbID int) (*TVDetails, error) {
	return c.GetTVDetailsWithLanguage(tmdbID, "")
}

func (c *Client) GetTVDetailsWithLanguage(tmdbID int, language string) (*TVDetails, error) {
	params := url.Values{}
	if language != "" {
		params.Set("language", language)
	}
	return getJSON[TVDetails](c, fmt.Sprintf(c.BaseURL+"/tv/%d", tmdbID), params, "TV details")
}

// RefreshTVDetails is GetTVDetails asked of TMDB again rather than the
// cache, for a caller with reason to think the cached copy predates a season.
func (c *Client) RefreshTVDetails(tmdbID int) (*TVDetails, error) {
	return requestJSON[TVDetails](c, fmt.Sprintf(c.BaseURL+"/tv/%d", tmdbID), url.Values{}, "TV details", true)
}

func (c *Client) GetTVTranslations(tmdbID int) (*TVTranslationsResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/tv/%d/translations", tmdbID)
	return getJSON[TVTranslationsResponse](c, endpoint, url.Values{}, "TV translations")
}

func (c *Client) GetTVAlternativeTitles(tmdbID int) (*TVAlternativeTitlesResponse, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/tv/%d/alternative_titles", tmdbID)
	return getJSON[TVAlternativeTitlesResponse](c, endpoint, url.Values{}, "TV alternative titles")
}

func (c *Client) GetTVSeasonDetails(seriesID, seasonNumber int) (*TVSeasonDetails, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/tv/%d/season/%d", seriesID, seasonNumber)
	return getJSON[TVSeasonDetails](c, endpoint, url.Values{}, "TV season details")
}

// RefreshTVSeasonDetails is GetTVSeasonDetails asked of TMDB again rather
// than the cache, for a caller with reason to think the cached copy predates
// an episode.
func (c *Client) RefreshTVSeasonDetails(seriesID, seasonNumber int) (*TVSeasonDetails, error) {
	endpoint := fmt.Sprintf(c.BaseURL+"/tv/%d/season/%d", seriesID, seasonNumber)
	return requestJSON[TVSeasonDetails](c, endpoint, url.Values{}, "TV season details", true)
}

// maxAppendedSeasons caps the seasons batched into one details request.
// append_to_response accepts at most 20 appended resources; the first batch
// also carries external_ids, credits and videos.
const maxAppendedSeasons = 17

// GetTVDetailsWithSeasons fetches TV details plus the given seasons' episode
// lists using append_to_response, so a whole series costs ceil(n/19) requests
// instead of one per season. The first batch also appends external_ids into
// TVDetails.ExternalIDs. Appended seasons arrive as top-level "season/N" keys,
// which is why the body is decoded twice: once into TVDetails, once into a raw
// map the season payloads are picked from. lang is the display language tag;
// "" keeps the English default.
func (c *Client) GetTVDetailsWithSeasons(tmdbID int, seasonNumbers []int, lang string) (*TVDetails, map[int]*TVSeasonDetails, error) {
	if c.apiKey == "" {
		return nil, nil, fmt.Errorf("TMDB Read Access Token not configured")
	}
	var details *TVDetails
	seasons := make(map[int]*TVSeasonDetails, len(seasonNumbers))
	for start := 0; start == 0 || start < len(seasonNumbers); start += maxAppendedSeasons {
		batch := seasonNumbers[min(start, len(seasonNumbers)):min(start+maxAppendedSeasons, len(seasonNumbers))]
		appends := make([]string, 0, len(batch)+4)
		params := url.Values{}
		if start == 0 {
			appends = append(appends, "external_ids", "credits", "videos", "images", "content_ratings")
			params.Set("include_image_language", appendedLanguages(lang))
		}
		for _, n := range batch {
			appends = append(appends, fmt.Sprintf("season/%d", n))
		}
		params.Set("append_to_response", strings.Join(appends, ","))
		// Every batch localizes: appended season episode names follow the
		// language param of their own request.
		applyLanguage(params, lang)

		resp, err := c.doRequest(fmt.Sprintf(c.BaseURL+"/tv/%d", tmdbID), params, false)
		if err != nil {
			return nil, nil, fmt.Errorf("TMDB TV details request failed: %w", err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("TMDB returned status: %d", resp.StatusCode)
		}
		if start == 0 {
			details = &TVDetails{}
			if err := json.Unmarshal(body, details); err != nil {
				return nil, nil, fmt.Errorf("failed to decode TMDB TV details response: %w", err)
			}
		}
		var sidecar map[string]json.RawMessage
		if err := json.Unmarshal(body, &sidecar); err != nil {
			return nil, nil, fmt.Errorf("failed to decode TMDB appended seasons: %w", err)
		}
		for _, n := range batch {
			raw, ok := sidecar[fmt.Sprintf("season/%d", n)]
			if !ok {
				continue
			}
			var sd TVSeasonDetails
			if err := json.Unmarshal(raw, &sd); err == nil {
				seasons[n] = &sd
			}
		}
	}
	return details, seasons, nil
}

func (c *Client) ResolveTVDBID(imdbID string) (string, error) {

	findResp, err := c.Find(imdbID, "imdb_id")
	if err != nil {
		return "", err
	}

	if len(findResp.TVResults) == 0 {
		return "", fmt.Errorf("no TV show found for IMDb ID: %s", imdbID)
	}

	tmdbID := findResp.TVResults[0].ID
	logger.Debug("Resolved TMDB ID from IMDb", "imdb", imdbID, "tmdb", tmdbID)

	extIDs, err := c.GetExternalIDs(tmdbID, "tv")
	if err != nil {
		return "", err
	}

	if extIDs.TVDBID == 0 {
		return "", fmt.Errorf("no TVDB ID found for TMDB ID: %d", tmdbID)
	}

	logger.Debug("Resolved TVDB ID", "tvdb", extIDs.TVDBID)
	return strconv.Itoa(extIDs.TVDBID), nil
}

func isMDBListCard(n *xhtml.Node) bool {
	return n.Type == xhtml.ElementNode && n.Data == "div" && hasClass(n, "card") && attrValue(n, "data-media-id") != ""
}
