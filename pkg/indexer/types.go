package indexer

import (
	"context"
	"encoding/xml"
	"net/url"
	"strconv"
	"strings"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/language"
	"streamnzb/pkg/release"
)

type Indexer interface {
	Search(ctx context.Context, req SearchRequest) (*SearchResponse, error)
	DownloadNZB(ctx context.Context, nzbURL string) ([]byte, error)
	Ping(ctx context.Context) error
	Name() string
	GetUsage() Usage
}

type Usage struct {
	APIHitsLimit         int
	APIHitsUsed          int
	APIHitsRemaining     int
	DownloadsLimit       int
	DownloadsUsed        int
	DownloadsRemaining   int
	AllTimeAPIHitsUsed   int
	AllTimeDownloadsUsed int
	SearchesCount        int
	AvgResponseMS        float64
	// GrabsCount is NZB downloads that returned bytes this session, and
	// AvgGrabMS their mean round-trip. Separate from DownloadsUsed, which is
	// the daily quota counter and survives restarts.
	GrabsCount int
	AvgGrabMS  float64
}

type SearchRequest struct {
	Query   string
	IMDbID  string
	TMDBID  string
	TVDBID  string
	KitsuID string
	Cat     string
	Limit   int
	Season  string
	Episode string
	// AbsoluteEpisode is the anime absolute episode number for the requested
	// season/episode (e.g. S02E02 of One Piece = 63). When set, validation
	// also accepts absolute-numbered releases ("Show - 63", "Show S01E63").
	AbsoluteEpisode string
	// AirDate is the requested episode's air date (YYYY-MM-DD, "" when
	// unknown). Validation also accepts releases named only by that date, the
	// way daily shows are released. Only an air-date scope sends it to an
	// indexer, as the season and episode (see config.ParseAirDateTerms).
	AirDate string
	// OVASeries marks a request for an entry Kitsu types as an OVA, whose
	// episodes are OVAs: validation then lets an OVA-numbered release be the
	// episode. Without that metadata an OVA is never a regular episode.
	OVASeries bool
	// ContentIsAnime marks the request as anime content (Kitsu-addressed, or
	// TMDB metadata: animation not originally in English). Per-indexer
	// content_scope decides participation from it.
	ContentIsAnime    bool
	SeriesSearchScope string
	// Class is what the request is after — movie, tv or tv_anime — in the
	// terms each indexer's category vocabulary answers. Indexers translate it
	// into their own category ids; nothing upstream names a category number.
	Class string
	// AttemptLabel names which attempt of the plan this is ("id·episode"), for
	// logs and the search funnel.
	AttemptLabel string
	// AcceptPacks accepts a season or complete-series pack that contains the
	// requested episode. The plan's acceptance decides it.
	AcceptPacks             bool
	SearchMode              string
	DisableResultFiltering  bool
	EnableYearValidation    bool
	IndexerMode             string
	ValidationQuery         string
	ValidationQueries       []string
	ValidationQueryProfiles []ValidationQueryProfile
	StreamLabel             string `json:"-"`
	RequestLabel            string `json:"-"`

	// Passthrough carries a verbatim Newznab query from the Newznab endpoint.
	// When set, a Newznab-speaking client forwards the function and parameters
	// as the caller sent them instead of deriving them from the fields above,
	// which exist to serve stream searches and would rewrite a proxied query
	// (dropping season/ep on a text tvsearch, for one).
	Passthrough *PassthroughQuery `json:"-"`

	EffectiveByIndexer map[string]*config.IndexerSearchConfig `json:"-"`

	OptionalOverrides *config.IndexerSearchConfig `json:"-"`
}

// PassthroughQuery is one Newznab request as a client sent it: the function
// (t=) and the parameters to forward. Credentials and output/paging params are
// deliberately absent — each client fills in its own.
type PassthroughQuery struct {
	Function string
	Params   url.Values
	Offset   int
}

// CacheKey renders the query as a stable string for the query cache.
func (p *PassthroughQuery) CacheKey() string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.Function) + "?" + p.Params.Encode() + "#" + strconv.Itoa(p.Offset)
}

type ValidationQueryProfile struct {
	Languages []string
	Query     string
}

type SearchResponse struct {
	XMLName  xml.Name           `xml:"rss"`
	Channel  Channel            `xml:"channel"`
	Releases []*release.Release `xml:"-"`
	// Incomplete marks a response missing part of what the indexer had (a later
	// page failed): still worth returning, never worth caching.
	Incomplete bool `xml:"-"`
	// Skipped marks an empty response from a client that never asked its
	// indexer, because the request is not one it can answer.
	Skipped bool `xml:"-"`
}

type NewznabResponse struct {
	Offset int `xml:"offset,attr"`
	Total  int `xml:"total,attr"`
}

type Channel struct {
	Response NewznabResponse `xml:"http://www.newznab.com/DTD/2010/feeds/attributes/ response"`
	Items    []Item          `xml:"item"`
}

type Item struct {
	Title       string      `xml:"title"`
	Link        string      `xml:"link"`
	GUID        string      `xml:"guid"`
	PubDate     string      `xml:"pubDate"`
	Categories  []string    `xml:"category"`
	Author      string      `xml:"author"`
	Source      *ItemSource `xml:"source"`
	Description string      `xml:"description"`
	Comments    string      `xml:"comments"`
	// Languages are plain <language> elements, which some indexers send in place
	// of the newznab attribute.
	Languages  []string    `xml:"language"`
	Size       int64       `xml:"size"`
	Enclosure  Enclosure   `xml:"enclosure"`
	Attributes []Attribute `xml:"attr"`

	SourceIndexer Indexer `xml:"-"`

	ActualIndexer string `xml:"-"`

	ActualGUID string `xml:"-"`

	QuerySource string `xml:"-"`

	Duration float64 `xml:"-"`
}

// ItemSource is the RSS <source> element: the channel an item came from.
type ItemSource struct {
	URL  string `xml:"url,attr"`
	Name string `xml:",chardata"`
}

type Attribute struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type Enclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

func (i *Item) GetAttribute(name string) string {
	for _, attr := range i.Attributes {
		if attr.Name == name {
			return attr.Value
		}
	}
	return ""
}

func (i *Item) ToRelease() *release.Release {
	if i == nil {
		return nil
	}
	grabs := 0
	if s := i.GetAttribute("grabs"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			grabs = n
		}
	}

	// The newznab "language" and "subs" attributes are what the indexer knows
	// and the title often does not — an Arabic dub whose name carries no
	// language token is only ever tagged here, and a release name never
	// lists its subtitle tracks at all. Normalizing to the same two-letter
	// codes the title parser emits lets filters and clients treat every
	// source alike.
	languages := i.languageAttribute("language")
	if len(languages) == 0 {
		languages = normalizeLanguages(i.Languages)
	}
	subtitles := i.languageAttribute("subs")
	indexerName := i.ActualIndexer
	if indexerName == "" && i.SourceIndexer != nil {
		indexerName = i.SourceIndexer.Name()
	}
	// usenetdate is when the release hit usenet; pubDate is when the indexer
	// listed it. Retention and age both care about the former.
	pubDate := i.PubDate
	usenetDate := strings.TrimSpace(i.GetAttribute("usenetdate"))
	if usenetDate != "" {
		if _, ok := release.ParseDate(usenetDate); ok {
			pubDate = usenetDate
		}
	}
	password := passwordProtected(i.GetAttribute("password"))
	return &release.Release{
		Title:         i.Title,
		Link:          i.Link,
		DetailsURL:    i.ReleaseDetailsURL(),
		Size:          i.Size,
		Indexer:       indexerName,
		SourceIndexer: i.SourceIndexer,
		PubDate:       pubDate,
		GUID:          i.GUID,
		QuerySource:   i.QuerySource,
		Grabs:         grabs,
		Languages:     languages,
		Subtitles:     subtitles,
		Password:      password,
		// poster and usenetdate travel verbatim to AvailNZB, which mints the
		// Warden dead-release fingerprint from the pair. Both are in the
		// extended attribute set executeSearch always asks for. Indexers that
		// report neither leave the pair empty, which fails open.
		Poster:     strings.TrimSpace(i.GetAttribute("poster")),
		UsenetDate: usenetDate,
		Duration:   i.Duration,
	}
}

// passwordProtected reads the newznab password attribute as an assertion that
// the release is passworded.
//
// The spec names three values — 0 (none), 1 (rar password) and 2 (passworded
// inner archive) — but indexers running nZEDb and nntmux publish their raw
// passwordstatus column, which also carries 10 ("definitely passworded") and
// negative values meaning the release has not been post-processed yet. Reading
// anything but an explicit 0 as protected therefore condemned whole catalogues
// the moment StreamNZB started asking for the extended attribute set: Treasure
// Maps answers -1 for every release it returns, and the default-on block
// rejected all of them (#331).
//
// So only the values that assert a password count. An absent, unparseable,
// negative or unrecognized status is inconclusive and fails open, on the same
// grounds as every other bound in limitRejections: a release the indexer cannot
// speak to is not judged by that bound.
func passwordProtected(attr string) bool {
	status, err := strconv.Atoi(strings.TrimSpace(attr))
	if err != nil {
		return false
	}
	switch status {
	case 1, 2, 10:
		return true
	default:
		return false
	}
}

// languageAttribute reads a language attribute as ISO 639-1 codes, in
// whichever spelling the indexer's source used: "Arabic", "ara" and "ar" all
// come back as "ar". Nil when the attribute is absent.
//
// Indexers also disagree on shape. Most write one attribute holding a
// comma-separated list; NZBgeek repeats the attribute once per language
// (eight <newznab:attr name="subs"> elements for eight subtitle tracks), so
// reading only the first match would tag every one of its releases with
// English subtitles and nothing else. Every occurrence is read.
func (i *Item) languageAttribute(name string) []string {
	var values []string
	for _, attr := range i.Attributes {
		if attr.Name == name {
			values = append(values, attr.Value)
		}
	}
	return normalizeLanguages(values)
}

// normalizeLanguages reads values that each name one language or a
// comma-separated list of them.
func normalizeLanguages(values []string) []string {
	var names []string
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if t := strings.TrimSpace(part); t != "" {
				names = append(names, t)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return language.NormalizeLanguageSlice(names)
}

func (i *Item) ReleaseDetailsURL() string {
	if i.ActualGUID != "" && strings.Contains(i.ActualGUID, "://") {
		return i.ActualGUID
	}
	if i.Comments != "" && strings.Contains(i.Comments, "://") {
		return i.Comments
	}
	if i.GUID != "" && strings.Contains(i.GUID, "://") {
		return i.GUID
	}
	return ""
}

func NormalizeItem(item *Item) {
	if item == nil {
		return
	}
	if item.Link == "" && item.Enclosure.URL != "" {
		item.Link = item.Enclosure.URL
	}
	if item.Size <= 0 {
		if item.Enclosure.Length > 0 {
			item.Size = item.Enclosure.Length
		} else if s := item.GetAttribute("size"); s != "" {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				item.Size = n
			}
		}
	}
}

func NormalizeSearchResponse(resp *SearchResponse) {
	if resp == nil {
		return
	}
	for i := range resp.Channel.Items {
		NormalizeItem(&resp.Channel.Items[i])
	}
	resp.Releases = make([]*release.Release, 0, len(resp.Channel.Items))
	for i := range resp.Channel.Items {
		if rel := resp.Channel.Items[i].ToRelease(); rel != nil {
			resp.Releases = append(resp.Releases, rel)
		}
	}
}
