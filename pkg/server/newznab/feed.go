package newznab

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"net/url"
	"strconv"
	"strings"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/indexer"
)

// Newznab namespaces. Go's encoder has no notion of an output prefix, so the
// prefixed names below are written literally and the declarations ride along
// as plain attributes on <rss>.
const (
	newznabNamespace = "http://www.newznab.com/DTD/2010/feeds/attributes/"
	atomNamespace    = "http://www.w3.org/2005/Atom"
	nzbMediaType     = "application/x-nzb"
)

type feed struct {
	XMLName   xml.Name    `xml:"rss"`
	Version   string      `xml:"version,attr"`
	AtomNS    string      `xml:"xmlns:atom,attr"`
	NewznabNS string      `xml:"xmlns:newznab,attr"`
	Channel   feedChannel `xml:"channel"`
}

type feedChannel struct {
	AtomLink    *feedAtomLink `xml:"atom:link,omitempty"`
	Title       string        `xml:"title"`
	Description string        `xml:"description"`
	Link        string        `xml:"link"`
	Language    string        `xml:"language,omitempty"`
	Limits      *feedLimits   `xml:"newznab:apilimits,omitempty"`
	Response    feedResponse  `xml:"newznab:response"`
	Items       []feedItem    `xml:"item"`
}

type feedAtomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

type feedResponse struct {
	Offset int `xml:"offset,attr"`
	Total  int `xml:"total,attr"`
}

// feedLimits is the account usage element nZEDb-style indexers put in every
// feed. The maxima are strings so that an unlimited one can be left out.
type feedLimits struct {
	APICurrent  string `xml:"apicurrent,attr"`
	APIMax      string `xml:"apimax,attr,omitempty"`
	GrabCurrent string `xml:"grabcurrent,attr"`
	GrabMax     string `xml:"grabmax,attr,omitempty"`
}

type feedItem struct {
	Title       string        `xml:"title"`
	GUID        feedGUID      `xml:"guid"`
	Link        string        `xml:"link"`
	Comments    string        `xml:"comments,omitempty"`
	PubDate     string        `xml:"pubDate,omitempty"`
	Categories  []string      `xml:"category"`
	Author      string        `xml:"author,omitempty"`
	Source      *feedSource   `xml:"source,omitempty"`
	Languages   []string      `xml:"language"`
	Description string        `xml:"description,omitempty"`
	Enclosure   feedEnclosure `xml:"enclosure"`
	Attrs       []feedAttr    `xml:"newznab:attr"`
}

type feedSource struct {
	URL  string `xml:"url,attr"`
	Name string `xml:",chardata"`
}

type feedGUID struct {
	IsPermaLink string `xml:"isPermaLink,attr"`
	Value       string `xml:",chardata"`
}

type feedEnclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

type feedAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

// newFeed starts an empty feed with the channel metadata every response
// carries.
func newFeed(selfURL, siteURL string, offset int) *feed {
	f := &feed{
		Version:   "2.0",
		AtomNS:    atomNamespace,
		NewznabNS: newznabNamespace,
		Channel: feedChannel{
			Title:       serverTitle,
			Description: serverDescription,
			Link:        siteURL,
			Language:    "en-gb",
			Response:    feedResponse{Offset: offset},
			Items:       []feedItem{},
		},
	}
	if selfURL != "" {
		f.Channel.AtomLink = &feedAtomLink{Href: selfURL, Rel: "self", Type: "application/rss+xml"}
	}
	return f
}

// itemLinker turns one aggregated result into the download URL clients should
// call back on. It returns "" for a result whose origin cannot be sealed,
// which drops the item: a link we cannot rewrite is one that would hand the
// caller an indexer's API key.
type itemLinker func(item *indexer.Item) string

// buildFeedItems rewrites aggregated results into feed items. Every download
// URL is replaced by one of ours, and everything else is carried through as the
// indexer wrote it, minus its credentials, so clients keep the metadata their
// parsers rely on.
func buildFeedItems(items []indexer.Item, link itemLinker, redact redactor) []feedItem {
	out := make([]feedItem, 0, len(items))
	for i := range items {
		item := &items[i]
		downloadURL := link(item)
		if downloadURL == "" {
			continue
		}
		size := item.Size
		if size <= 0 {
			size = item.Enclosure.Length
		}
		converted := feedItem{
			Title:       item.Title,
			GUID:        guidFor(item, redact),
			Link:        downloadURL,
			Comments:    detailsLink(item, redact),
			PubDate:     item.PubDate,
			Categories:  item.Categories,
			Languages:   item.Languages,
			Author:      redact.text(item.Author),
			Description: redact.text(item.Description),
			Enclosure:   feedEnclosure{URL: downloadURL, Length: size, Type: nzbMediaType},
			Attrs:       make([]feedAttr, 0, len(item.Attributes)+1),
		}
		if item.Source != nil {
			converted.Source = &feedSource{URL: redact.link(item.Source.URL), Name: redact.text(item.Source.Name)}
		}
		hasSize := false
		for _, attr := range item.Attributes {
			if strings.EqualFold(attr.Name, "size") {
				hasSize = true
			}
			converted.Attrs = append(converted.Attrs, feedAttr{Name: attr.Name, Value: redact.text(attr.Value)})
		}
		if !hasSize && size > 0 {
			converted.Attrs = append(converted.Attrs, feedAttr{Name: "size", Value: strconv.FormatInt(size, 10)})
		}
		out = append(out, converted)
	}
	return out
}

// detailsLink is the release's page on the indexer's site: its comments link,
// or the guid where that one would expose the account.
func detailsLink(item *indexer.Item, redact redactor) string {
	if link := redact.link(item.ReleaseDetailsURL()); link != "" {
		return link
	}
	if strings.Contains(item.GUID, "://") {
		return redact.link(item.GUID)
	}
	return ""
}

// guidFor keeps the indexer's own guid. Clients recognize a release they have
// seen by it, so a guid that has to be replaced — because it is missing, or a
// link carrying the indexer account's credentials — gets a stand-in that is the
// same on every request, unlike the sealed download URL.
func guidFor(item *indexer.Item, redact redactor) feedGUID {
	guid := strings.TrimSpace(item.GUID)
	isLink := strings.Contains(guid, "://")
	switch {
	case guid != "" && !isLink && redact.text(guid) == guid:
		return feedGUID{IsPermaLink: "false", Value: guid}
	case isLink && !redact.exposes(guid):
		return feedGUID{IsPermaLink: "true", Value: guid}
	}
	name := ""
	if item.SourceIndexer != nil {
		name = item.SourceIndexer.Name()
	}
	sum := sha256.Sum256([]byte(name + "\x00" + firstNonEmpty(guid, item.Link)))
	return feedGUID{IsPermaLink: "false", Value: hex.EncodeToString(sum[:16])}
}

// jsonFeed mirrors the RSS document in the "@attributes" shape Newznab's
// o=json output uses, so a client that asks for JSON gets the same data under
// the field names it expects.
type jsonFeed struct {
	Channel jsonChannel `json:"channel"`
}

type jsonChannel struct {
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Link        string          `json:"link"`
	Language    string          `json:"language,omitempty"`
	Limits      *jsonAttributes `json:"apilimits,omitempty"`
	Response    jsonAttributes  `json:"response"`
	Items       []jsonItem      `json:"item"`
}

type jsonItem struct {
	Title       string           `json:"title"`
	GUID        string           `json:"guid"`
	Link        string           `json:"link"`
	Comments    string           `json:"comments,omitempty"`
	PubDate     string           `json:"pubDate,omitempty"`
	Category    any              `json:"category,omitempty"`
	Author      string           `json:"author,omitempty"`
	Source      *jsonSource      `json:"source,omitempty"`
	Language    any              `json:"language,omitempty"`
	Description string           `json:"description,omitempty"`
	Enclosure   jsonAttributes   `json:"enclosure"`
	Attrs       []jsonAttributes `json:"attr"`
}

type jsonSource struct {
	Attributes map[string]string `json:"@attributes"`
	Name       string            `json:"#text"`
}

type jsonAttributes struct {
	Attributes map[string]string `json:"@attributes"`
}

func attributes(pairs ...string) jsonAttributes {
	out := jsonAttributes{Attributes: make(map[string]string, len(pairs)/2)}
	for i := 0; i+1 < len(pairs); i += 2 {
		out.Attributes[pairs[i]] = pairs[i+1]
	}
	return out
}

func (f *feed) toJSON() jsonFeed {
	out := jsonFeed{Channel: jsonChannel{
		Title:       f.Channel.Title,
		Description: f.Channel.Description,
		Link:        f.Channel.Link,
		Language:    f.Channel.Language,
		Response: attributes(
			"offset", strconv.Itoa(f.Channel.Response.Offset),
			"total", strconv.Itoa(f.Channel.Response.Total),
		),
		Items: make([]jsonItem, 0, len(f.Channel.Items)),
	}}
	if limits := f.Channel.Limits; limits != nil {
		rendered := attributes("apicurrent", limits.APICurrent, "grabcurrent", limits.GrabCurrent)
		if limits.APIMax != "" {
			rendered.Attributes["apimax"] = limits.APIMax
		}
		if limits.GrabMax != "" {
			rendered.Attributes["grabmax"] = limits.GrabMax
		}
		out.Channel.Limits = &rendered
	}
	for _, item := range f.Channel.Items {
		converted := jsonItem{
			Title:       item.Title,
			GUID:        item.GUID.Value,
			Link:        item.Link,
			Comments:    item.Comments,
			PubDate:     item.PubDate,
			Category:    jsonValues(item.Categories),
			Language:    jsonValues(item.Languages),
			Author:      item.Author,
			Description: item.Description,
			Enclosure: attributes(
				"url", item.Enclosure.URL,
				"length", strconv.FormatInt(item.Enclosure.Length, 10),
				"type", item.Enclosure.Type,
			),
			Attrs: make([]jsonAttributes, 0, len(item.Attrs)),
		}
		if item.Source != nil {
			converted.Source = &jsonSource{Attributes: map[string]string{"url": item.Source.URL}, Name: item.Source.Name}
		}
		for _, attr := range item.Attrs {
			converted.Attrs = append(converted.Attrs, attributes("name", attr.Name, "value", attr.Value))
		}
		out.Channel.Items = append(out.Channel.Items, converted)
	}
	return out
}

// jsonValues follows the usual XML-to-JSON conversion: a lone element is a
// plain value, a repeated one an array.
func jsonValues(values []string) any {
	switch len(values) {
	case 0:
		return nil
	case 1:
		return values[0]
	default:
		return values
	}
}

// apiLimits totals what the indexers have used and allow today. A maximum is
// only stated when every indexer has one; nil when neither can be.
func apiLimits(indexers []indexer.Indexer) *feedLimits {
	var used indexer.Usage
	apiBounded, grabBounded := len(indexers) > 0, len(indexers) > 0
	for _, idx := range indexers {
		usage := idx.GetUsage()
		used.APIHitsUsed += usage.APIHitsUsed
		used.APIHitsLimit += usage.APIHitsLimit
		used.DownloadsUsed += usage.DownloadsUsed
		used.DownloadsLimit += usage.DownloadsLimit
		apiBounded = apiBounded && usage.APIHitsLimit > 0
		grabBounded = grabBounded && usage.DownloadsLimit > 0
	}
	if !apiBounded && !grabBounded {
		return nil
	}
	limits := &feedLimits{
		APICurrent:  strconv.Itoa(used.APIHitsUsed),
		GrabCurrent: strconv.Itoa(used.DownloadsUsed),
	}
	if apiBounded {
		limits.APIMax = strconv.Itoa(used.APIHitsLimit)
	}
	if grabBounded {
		limits.GrabMax = strconv.Itoa(used.DownloadsLimit)
	}
	return limits
}

// downloadURL builds the endpoint's own t=get link for a sealed reference.
func downloadURL(baseURL, apiKey, id string) string {
	params := url.Values{}
	params.Set("t", "get")
	params.Set("id", id)
	if apiKey != "" {
		params.Set("apikey", apiKey)
	}
	return baseURL + APIPath + "?" + params.Encode()
}

// linkerFor returns the itemLinker that seals each result's origin under
// secret and points it back at baseURL.
func linkerFor(secret, baseURL, apiKey string) itemLinker {
	return func(item *indexer.Item) string {
		source := strings.TrimSpace(item.Link)
		if source == "" {
			source = strings.TrimSpace(item.Enclosure.URL)
		}
		name := ""
		if item.SourceIndexer != nil {
			name = item.SourceIndexer.Name()
		}
		if source == "" || name == "" {
			logger.Debug("Newznab result dropped", "reason", "no resolvable download source", "title", item.Title, "indexer", name)
			return ""
		}
		id, err := sealGrabRef(secret, grabRef{Indexer: name, URL: source, Title: item.Title, ID: upstreamID(item)})
		if err != nil {
			logger.Warn("Newznab result dropped", "reason", "failed to seal download reference", "title", item.Title, "err", err)
			return ""
		}
		return downloadURL(baseURL, apiKey, id)
	}
}
