package kitsu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/metadata/metacache"
)

// DisplayTitle picks the title to show a viewer: the English title when the
// profile's display language is English or unset (Kitsu has no other
// translations, so any other language keeps the canonical title). Falls back
// to whichever of the two is non-empty.
func DisplayTitle(lang, english, canonical string) string {
	isEnglish := lang == "" || strings.EqualFold(lang, "en") || strings.EqualFold(lang, "en-US")
	if isEnglish && english != "" {
		return english
	}
	if canonical != "" {
		return canonical
	}
	return english
}

type AnimeDetails struct {
	ID             string   `json:"id"`
	CanonicalTitle string   `json:"canonical_title"`
	EnglishTitle   string   `json:"english_title,omitempty"`
	RomajiTitle    string   `json:"romaji_title,omitempty"`
	Synonyms       []string `json:"synonyms,omitempty"`
	Year           string   `json:"year,omitempty"`
	ShowType       string   `json:"show_type,omitempty"`
	IMDbID         string   `json:"imdb_id,omitempty"`
	TVDBID         string   `json:"tvdb_id,omitempty"`
	TMDBID         string   `json:"tmdb_id,omitempty"`
	AgeRating      string   `json:"age_rating,omitempty"` // Kitsu enum: G / PG / R / R18
	Nsfw           bool     `json:"nsfw,omitempty"`
}

// ErrNotFound marks Kitsu answering that it has no such record (a 404).
var ErrNotFound = errors.New("not found")

// detailsCacheTTL is the response TTL for anime detail lookups.
const detailsCacheTTL = 24 * time.Hour

type Client struct {
	httpClient *http.Client
	cache      *metacache.Cache // request path -> body; L1 + persistent L2
	// BaseURL is the Kitsu API root; exported so tests can point at a stub.
	BaseURL string
}

func NewClient(httpClient *http.Client) *Client {
	return NewClientWithCache(httpClient, nil)
}

// NewClientWithCache builds a client backed by the shared persistent response
// cache. A nil cache degrades to in-memory-only caching.
func NewClientWithCache(httpClient *http.Client, cache *metacache.Cache) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 8 * time.Second}
	}
	if cache == nil {
		cache = metacache.New(nil, "kitsu")
	}
	return &Client{
		httpClient: httpClient,
		cache:      cache,
		BaseURL:    "https://kitsu.app/api/edge",
	}
}

// getBody GETs path (relative to BaseURL, cache key) through the response
// cache. Only 200 bodies are cached. The cache is read and written under ctx,
// so a request that ends is not held by the database; a cache that fails is a
// miss, as it always was (an ended ctx then fails the request below).
func (c *Client) getBody(ctx context.Context, path string, ttl time.Duration) (body []byte, fromCache bool, err error) {
	return c.getBodyChecked(ctx, path, path, ttl, nil)
}

// getBodyChecked is getBody with a vetting step and the cache key given
// apart from the path: check, when not nil, sees every body before it is
// returned or stored. A fetched body it rejects is an error and is not cached;
// a cached one it rejects (whoever stored it) is a miss, so Kitsu is asked
// again.
func (c *Client) getBodyChecked(ctx context.Context, key, path string, ttl time.Duration, check func([]byte) error) (body []byte, fromCache bool, err error) {
	if body, ok, _ := c.cache.GetContext(ctx, key); ok && (check == nil || check(body) == nil) {
		return body, true, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", "StreamNZB/1.0")
	req.Header.Set("Accept", "application/vnd.api+json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("kitsu API request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, false, fmt.Errorf("kitsu API returned status %d: %w", resp.StatusCode, ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("kitsu API returned status %d", resp.StatusCode)
	}
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, false, err
	}
	if check != nil {
		if err := check(body); err != nil {
			return nil, false, fmt.Errorf("invalid kitsu API response: %w", err)
		}
	}
	_ = c.cache.PutContext(ctx, key, body, ttl) // a failed store loses only the cache entry
	return body, false, nil
}

type apiResponse struct {
	Data struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Attributes struct {
			CanonicalTitle string `json:"canonicalTitle"`
			Titles         struct {
				EN   string `json:"en"`
				ENJP string `json:"en_jp"`
				JAJP string `json:"ja_jp"`
			} `json:"titles"`
			AbbreviatedTitles []string `json:"abbreviatedTitles"`
			StartDate         string   `json:"startDate"`
			ShowType          string   `json:"showType"`
			AgeRating         string   `json:"ageRating"`
			Nsfw              bool     `json:"nsfw"`
		} `json:"attributes"`
	} `json:"data"`
	Included []struct {
		Type       string `json:"type"`
		Attributes struct {
			ExternalSite string `json:"externalSite"`
			ExternalID   string `json:"externalId"`
		} `json:"attributes"`
	} `json:"included"`
}

func (c *Client) GetAnimeDetails(ctx context.Context, kitsuID string) (*AnimeDetails, error) {
	kitsuID = strings.TrimSpace(kitsuID)
	if kitsuID == "" {
		return nil, fmt.Errorf("empty kitsu id")
	}

	body, fromCache, err := c.getBody(ctx, fmt.Sprintf("/anime/%s?include=mappings", kitsuID), detailsCacheTTL)
	if err != nil {
		return nil, err
	}

	var apiResp apiResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode kitsu API response: %w", err)
	}

	attr := apiResp.Data.Attributes
	details := &AnimeDetails{
		ID:             apiResp.Data.ID,
		CanonicalTitle: strings.TrimSpace(attr.CanonicalTitle),
		EnglishTitle:   strings.TrimSpace(attr.Titles.EN),
		RomajiTitle:    strings.TrimSpace(attr.Titles.ENJP),
		Synonyms:       cleanSynonyms(attr.AbbreviatedTitles),
		ShowType:       strings.TrimSpace(attr.ShowType),
		AgeRating:      strings.TrimSpace(attr.AgeRating),
		Nsfw:           attr.Nsfw,
	}

	if len(attr.StartDate) >= 4 {
		details.Year = attr.StartDate[:4]
	}

	for _, inc := range apiResp.Included {
		if inc.Type == "mappings" {
			site := strings.ToLower(inc.Attributes.ExternalSite)
			extID := strings.TrimSpace(inc.Attributes.ExternalID)
			if extID == "" {
				continue
			}
			switch {
			case strings.HasPrefix(site, "thetvdb") || site == "tvdb":
				if details.TVDBID == "" {
					details.TVDBID = extID
				}
			case strings.HasPrefix(site, "imdb"):
				if details.IMDbID == "" {
					if !strings.HasPrefix(extID, "tt") && len(extID) > 0 && extID[0] >= '0' && extID[0] <= '9' {
						extID = "tt" + extID
					}
					details.IMDbID = extID
				}
			case strings.HasPrefix(site, "themoviedb") || site == "tmdb":
				if details.TMDBID == "" {
					details.TMDBID = extID
				}
			}
		}
	}

	if !fromCache {
		logger.Debug("Resolved Kitsu anime details",
			"kitsu_id", kitsuID,
			"canonical", details.CanonicalTitle,
			"english", details.EnglishTitle,
			"romaji", details.RomajiTitle,
			"year", details.Year,
			"imdb_id", details.IMDbID,
			"tvdb_id", details.TVDBID,
			"tmdb_id", details.TMDBID)
	}

	return details, nil
}

// AnimeMeta carries the display attributes the Stremio meta resource needs,
// which the search-oriented AnimeDetails deliberately does not decode.
type AnimeMeta struct {
	ID             string
	CanonicalTitle string
	EnglishTitle   string
	Synopsis       string
	PosterImage    string
	CoverImage     string
	StartDate      string
	AverageRating  string
	EpisodeCount   int
	ShowType       string
	AgeRating      string // Kitsu enum: G / PG / R / R18
	Nsfw           bool
}

type metaAPIResponse struct {
	Data struct {
		ID         string `json:"id"`
		Attributes struct {
			CanonicalTitle string `json:"canonicalTitle"`
			Titles         struct {
				EN string `json:"en"`
			} `json:"titles"`
			Synopsis      string `json:"synopsis"`
			StartDate     string `json:"startDate"`
			AverageRating string `json:"averageRating"`
			EpisodeCount  int    `json:"episodeCount"`
			ShowType      string `json:"showType"`
			AgeRating     string `json:"ageRating"`
			Nsfw          bool   `json:"nsfw"`
			PosterImage   struct {
				Medium   string `json:"medium"`
				Original string `json:"original"`
			} `json:"posterImage"`
			CoverImage struct {
				Original string `json:"original"`
			} `json:"coverImage"`
		} `json:"attributes"`
	} `json:"data"`
}

// GetAnimeMeta fetches the display attributes for one anime.
func (c *Client) GetAnimeMeta(ctx context.Context, kitsuID string) (*AnimeMeta, error) {
	kitsuID = strings.TrimSpace(kitsuID)
	if kitsuID == "" {
		return nil, fmt.Errorf("empty kitsu id")
	}
	body, _, err := c.getBody(ctx, fmt.Sprintf("/anime/%s", kitsuID), detailsCacheTTL)
	if err != nil {
		return nil, err
	}
	var resp metaAPIResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to decode kitsu API response: %w", err)
	}
	attr := resp.Data.Attributes
	poster := attr.PosterImage.Original
	if poster == "" {
		poster = attr.PosterImage.Medium
	}
	return &AnimeMeta{
		ID:             resp.Data.ID,
		CanonicalTitle: strings.TrimSpace(attr.CanonicalTitle),
		EnglishTitle:   strings.TrimSpace(attr.Titles.EN),
		Synopsis:       strings.TrimSpace(attr.Synopsis),
		PosterImage:    poster,
		CoverImage:     attr.CoverImage.Original,
		StartDate:      attr.StartDate,
		AverageRating:  attr.AverageRating,
		EpisodeCount:   attr.EpisodeCount,
		ShowType:       strings.TrimSpace(attr.ShowType),
		AgeRating:      strings.TrimSpace(attr.AgeRating),
		Nsfw:           attr.Nsfw,
	}, nil
}

// Rating is what one anime record says about its audience, read for a
// decision that gates content (GetAnimeRating).
type Rating struct {
	// AgeRating is Kitsu's ageRating label, "" when Unrated.
	AgeRating string
	// Unrated is Kitsu's null ageRating: the record has no rating.
	Unrated bool
	Nsfw    bool
}

// GetAnimeRating reads one anime record's rating strictly. The body must be
// one JSON object, with no field twice and well-formed Unicode
// (certification.ParseStrictJSON), whose data is the anime kitsuID asked for
// (id as the string Kitsu sends, type "anime"), with attributes that carry
// nsfw as a bool and ageRating as a string or null. Kitsu sends both fields
// on every record, null for a title without a rating, so null is the only
// "unrated"; a missing field is an incomplete answer, not that one. Anything
// else is an error: such a body is never cached, and a cached body that
// fails the check is a miss, so Kitsu is asked again. A label outside Kitsu's
// enum is returned as it is: it is an answer, which the caller cannot place.
//
// The record is cached under its own key ("rating" + path), which
// GetAnimeMeta and the other display reads never write, so a display read
// that answers late cannot replace the rating a decision was made on; and
// reads of one record run one at a time (metacache Exclusive), so neither can
// another rating read.
func (c *Client) GetAnimeRating(ctx context.Context, kitsuID string) (Rating, error) {
	kitsuID = strings.TrimSpace(kitsuID)
	if kitsuID == "" {
		return Rating{}, fmt.Errorf("empty kitsu id")
	}
	var out Rating
	check := func(body []byte) error {
		r, err := parseRating(body, kitsuID)
		if err == nil {
			out = r
		}
		return err
	}
	path := "/anime/" + kitsuID
	err := c.cache.Exclusive(ctx, "rating"+path, func() error {
		_, _, err := c.getBodyChecked(ctx, "rating"+path, path, detailsCacheTTL, check)
		return err
	})
	if err != nil {
		return Rating{}, err
	}
	return out, nil
}

// parseRating is GetAnimeRating's check of one body.
func parseRating(body []byte, kitsuID string) (Rating, error) {
	parsed, err := certification.ParseStrictJSON(body)
	if err != nil {
		return Rating{}, err
	}
	root, _ := parsed.(map[string]any)
	data, ok := root["data"].(map[string]any)
	if !ok {
		return Rating{}, errors.New("no anime record")
	}
	if id, _ := data["id"].(string); id != kitsuID {
		return Rating{}, fmt.Errorf("answer for anime %v, not %s", data["id"], kitsuID)
	}
	if kind, _ := data["type"].(string); kind != "anime" {
		return Rating{}, fmt.Errorf("record type %v, not anime", data["type"])
	}
	attrs, ok := data["attributes"].(map[string]any)
	if !ok {
		return Rating{}, errors.New("no attributes")
	}
	nsfw, ok := attrs["nsfw"].(bool)
	if !ok {
		return Rating{}, errors.New(`"nsfw" is not a bool`)
	}
	label, present := attrs["ageRating"]
	switch v := label.(type) {
	case string:
		return Rating{AgeRating: v, Nsfw: nsfw}, nil
	case nil:
		if present {
			return Rating{Unrated: true, Nsfw: nsfw}, nil
		}
		return Rating{}, errors.New(`no "ageRating"`)
	default:
		return Rating{}, errors.New(`"ageRating" is not a string or null`)
	}
}

// EpisodeInfo is one episode from the Kitsu episodes endpoint. Number is the
// entry-relative episode number — the same numbering kitsu:<id>:<ep> stream
// ids carry.
type EpisodeInfo struct {
	Number         int
	CanonicalTitle string
	EnglishTitle   string
	Synopsis       string
	Airdate        string
	Thumbnail      string
}

const (
	episodesPageSize = 20
	// episodesMaxPages caps pagination. Kitsu entries are per-cour, so almost
	// every entry fits in a page or two; the cap only truncates extreme
	// long-runners.
	episodesMaxPages = 15
)

type episodesAPIResponse struct {
	Data []struct {
		Attributes struct {
			CanonicalTitle string `json:"canonicalTitle"`
			Titles         struct {
				EN string `json:"en"`
			} `json:"titles"`
			Synopsis  string `json:"synopsis"`
			Number    int    `json:"number"`
			Airdate   string `json:"airdate"`
			Thumbnail struct {
				Original string `json:"original"`
			} `json:"thumbnail"`
		} `json:"attributes"`
	} `json:"data"`
}

// GetAnimeEpisodes fetches the episode list for one anime, paginating with
// explicit offsets so every page has a stable cache key.
func (c *Client) GetAnimeEpisodes(ctx context.Context, kitsuID string) ([]EpisodeInfo, error) {
	kitsuID = strings.TrimSpace(kitsuID)
	if kitsuID == "" {
		return nil, fmt.Errorf("empty kitsu id")
	}
	var episodes []EpisodeInfo
	for page := 0; page < episodesMaxPages; page++ {
		path := fmt.Sprintf("/anime/%s/episodes?page[limit]=%d&page[offset]=%d&sort=number",
			kitsuID, episodesPageSize, page*episodesPageSize)
		body, _, err := c.getBody(ctx, path, detailsCacheTTL)
		if err != nil {
			// A missing later page must not throw away what is already fetched.
			if page > 0 {
				break
			}
			return nil, err
		}
		var resp episodesAPIResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, fmt.Errorf("failed to decode kitsu episodes response: %w", err)
		}
		for _, ep := range resp.Data {
			episodes = append(episodes, EpisodeInfo{
				Number:         ep.Attributes.Number,
				CanonicalTitle: strings.TrimSpace(ep.Attributes.CanonicalTitle),
				EnglishTitle:   strings.TrimSpace(ep.Attributes.Titles.EN),
				Synopsis:       strings.TrimSpace(ep.Attributes.Synopsis),
				Airdate:        ep.Attributes.Airdate,
				Thumbnail:      ep.Attributes.Thumbnail.Original,
			})
		}
		if len(resp.Data) < episodesPageSize {
			break
		}
	}
	return episodes, nil
}

// listingCacheTTL covers trending and search listings, whose contents drift.
const listingCacheTTL = 3 * time.Hour

// AnimeListing is one row of a trending or search listing.
type AnimeListing struct {
	ID             string
	CanonicalTitle string
	EnglishTitle   string
	Synopsis       string
	PosterImage    string
	CoverImage     string
	AgeRating      string // Kitsu enum: G / PG / R / R18
	Nsfw           bool
	// StartDate is the entry's first air date ("2024-01-07"), empty when
	// Kitsu has none — an announced entry with no date yet.
	StartDate string
}

type listingAPIResponse struct {
	Data []struct {
		ID         string `json:"id"`
		Attributes struct {
			CanonicalTitle string `json:"canonicalTitle"`
			StartDate      string `json:"startDate"`
			Titles         struct {
				EN string `json:"en"`
			} `json:"titles"`
			Synopsis    string `json:"synopsis"`
			AgeRating   string `json:"ageRating"`
			Nsfw        bool   `json:"nsfw"`
			PosterImage struct {
				Medium   string `json:"medium"`
				Original string `json:"original"`
			} `json:"posterImage"`
			CoverImage struct {
				Original string `json:"original"`
			} `json:"coverImage"`
		} `json:"attributes"`
	} `json:"data"`
}

// GetAnimeListing fetches one listing by kind: "trending" (Kitsu's own
// trending feed, unpaged upstream), "top_rated" (by average rating) or
// "popular" (by user count).
func (c *Client) GetAnimeListing(ctx context.Context, kind string, offset int) ([]AnimeListing, error) {
	switch kind {
	case "trending":
		if offset > 0 {
			// The trending feed is a fixed top 20 with no paging; a later
			// page is empty, not the same twenty again.
			return nil, nil
		}
		return c.getListing(ctx, "/trending/anime?limit=20")
	case "top_rated":
		return c.getListing(ctx, fmt.Sprintf("/anime?sort=-averageRating&page[limit]=20&page[offset]=%d", offset))
	case "popular":
		return c.getListing(ctx, fmt.Sprintf("/anime?sort=-userCount&page[limit]=20&page[offset]=%d", offset))
	}
	return nil, fmt.Errorf("unknown kitsu listing kind %q", kind)
}

// GetAnimeKidsListing fetches the most popular anime within the given Kitsu
// age ratings ("G" or "G,PG"), filtered server-side — a kids row that is
// dense by construction instead of a thinned-out general listing.
func (c *Client) GetAnimeKidsListing(ctx context.Context, offset int, ratings string) ([]AnimeListing, error) {
	return c.getListing(ctx, fmt.Sprintf("/anime?filter[ageRating]=%s&sort=-userCount&page[limit]=20&page[offset]=%d", ratings, offset))
}

// GetAnimeCategoryListing fetches one page of anime in a Kitsu category
// (its slug, "slice-of-life"), ordered like the listing kind it narrows:
// "top_rated" by average rating, anything else by user count — the trending
// feed itself takes no filters. ratings, when set, restricts age ratings the
// way GetAnimeKidsListing does.
func (c *Client) GetAnimeCategoryListing(ctx context.Context, kind, category, ratings string, offset int) ([]AnimeListing, error) {
	sort := "-userCount"
	if kind == "top_rated" {
		sort = "-averageRating"
	}
	path := fmt.Sprintf("/anime?filter[categories]=%s", url.QueryEscape(category))
	if ratings != "" {
		path += "&filter[ageRating]=" + ratings
	}
	return c.getListing(ctx, path+fmt.Sprintf("&sort=%s&page[limit]=20&page[offset]=%d", sort, offset))
}

// SearchAnime searches anime by text with offset pagination.
func (c *Client) SearchAnime(ctx context.Context, text string, offset int) ([]AnimeListing, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	path := fmt.Sprintf("/anime?filter[text]=%s&page[limit]=20&page[offset]=%d", url.QueryEscape(text), offset)
	return c.getListing(ctx, path)
}

func (c *Client) getListing(ctx context.Context, path string) ([]AnimeListing, error) {
	body, _, err := c.getBody(ctx, path, listingCacheTTL)
	if err != nil {
		return nil, err
	}
	var resp listingAPIResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to decode kitsu listing response: %w", err)
	}
	listings := make([]AnimeListing, 0, len(resp.Data))
	for _, item := range resp.Data {
		poster := item.Attributes.PosterImage.Medium
		if poster == "" {
			poster = item.Attributes.PosterImage.Original
		}
		listings = append(listings, AnimeListing{
			ID:             item.ID,
			CanonicalTitle: strings.TrimSpace(item.Attributes.CanonicalTitle),
			EnglishTitle:   strings.TrimSpace(item.Attributes.Titles.EN),
			Synopsis:       strings.TrimSpace(item.Attributes.Synopsis),
			PosterImage:    poster,
			CoverImage:     item.Attributes.CoverImage.Original,
			AgeRating:      strings.TrimSpace(item.Attributes.AgeRating),
			Nsfw:           item.Attributes.Nsfw,
			StartDate:      strings.TrimSpace(item.Attributes.StartDate),
		})
	}
	return listings, nil
}

func cleanSynonyms(raw []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, s := range raw {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" && !seen[strings.ToLower(trimmed)] {
			seen[strings.ToLower(trimmed)] = true
			out = append(out, trimmed)
		}
	}
	return out
}
