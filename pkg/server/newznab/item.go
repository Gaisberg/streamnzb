package newznab

import (
	"context"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/indexer"
)

// handleItem serves the per-release functions: details, getnfo and comments.
// The id is either the one in a result's download link, which names the
// indexer to ask, or the indexer's own guid, which does not — then every
// indexer is asked and the first that knows the release answers.
func (s *Server) handleItem(w http.ResponseWriter, r *http.Request, function string) {
	query := r.URL.Query()
	id := strings.TrimSpace(query.Get("id"))
	if id == "" {
		s.writeError(w, r, http.StatusBadRequest, errMissingParameter, "Missing parameter (id)")
		return
	}

	params := forwardedParams(query)
	params.Del("id")
	// Details are rebuilt here to rewrite their links. The other two are
	// passed on as they come, so the indexer picks up the output format.
	if format := strings.ToLower(strings.TrimSpace(query.Get("o"))); format != "" && function != "details" {
		params.Set("o", format)
	}

	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()

	idx := s.currentIndexer()
	var resp *indexer.ItemResponse
	var err error
	if ref, openErr := openGrabRef(s.grabSecret(), id); openErr == nil {
		source := findIndexer(idx, ref.Indexer)
		itemID := ref.itemID()
		if source == nil || itemID == "" {
			s.writeError(w, r, http.StatusNotFound, errNoSuchItem, "No such item")
			return
		}
		resp, err = indexer.QueryItem(ctx, source, function, itemID, params)
	} else {
		resp, err = indexer.QueryAnyItem(ctx, indexersOf(idx), function, id, params)
	}
	if err != nil {
		logger.Debug("Newznab item request failed", "function", function, "err", err)
		s.writeFailure(w, r, classifyFailure(err, itemRequest))
		return
	}
	logger.Info("Newznab item request", "function", function, "indexer", resp.Source.Name())

	if function == "details" {
		s.writeDetails(w, r, resp)
		return
	}
	s.relayItem(w, r, resp)
}

// writeDetails renders t=details like a search result, with the same rewritten
// download links.
func (s *Server) writeDetails(w http.ResponseWriter, r *http.Request, resp *indexer.ItemResponse) {
	items := resp.Items
	for i := range items {
		items[i].SourceIndexer = resp.Source
		if items[i].Link == "" && items[i].Enclosure.URL == "" {
			items[i].Link = resp.DownloadURL
		}
		indexer.NormalizeItem(&items[i])
	}
	s.writeFeed(w, r, items, 0, len(items))
}

// relayItem passes an answer on as the indexer sent it, minus its credentials.
// The content is a third party's but the origin is ours, so the type is one of
// a fixed few and the browser is told not to run any of it.
func (s *Server) relayItem(w http.ResponseWriter, r *http.Request, resp *indexer.ItemResponse) {
	body := newRedactor(s.currentConfig()).text(string(resp.Data))
	upstreamType := resp.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(upstreamType)
	start := strings.TrimSpace(body[:min(len(body), 64)])
	contentType := "text/plain; charset=utf-8"
	switch {
	case mediaType == "text/plain":
		contentType = upstreamType
	case wantsJSON(r) && (strings.HasPrefix(start, "{") || strings.HasPrefix(start, "[")):
		contentType = jsonMediaType
	case strings.HasPrefix(start, "<?xml"), strings.HasPrefix(start, "<rss"):
		// No charset: the document declares its own.
		contentType = "application/rss+xml"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if _, err := w.Write([]byte(body)); err != nil {
		logger.Debug("Newznab response write failed", "err", err)
	}
}

// itemID is the indexer's own id for the release, as its API functions expect
// it.
func (ref grabRef) itemID() string {
	if ref.ID != "" {
		return ref.ID
	}
	return idFromLink(ref.URL)
}

// upstreamID finds the id an indexer's API knows item by. The download link is
// the authority, since t=get takes the same id; the guid is often a web page
// whose last segment is the id.
func upstreamID(item *indexer.Item) string {
	if parsed, err := url.Parse(item.Link); err == nil {
		if id := trimNZB(parsed.Query().Get("id")); id != "" {
			return id
		}
	}
	for _, attr := range item.Attributes {
		if strings.EqualFold(attr.Name, "guid") && attr.Value != "" {
			return attr.Value
		}
	}
	guid := strings.TrimSpace(item.GUID)
	if guid == "" {
		return idFromLink(item.Link)
	}
	if !strings.Contains(guid, "://") {
		return guid
	}
	return idFromLink(guid)
}

// idFromLink reads a release id out of a link: its id or guid parameter, else
// the last path segment.
func idFromLink(link string) string {
	parsed, err := url.Parse(link)
	if err != nil {
		return ""
	}
	query := parsed.Query()
	if id := firstNonEmpty(query.Get("id"), query.Get("guid")); id != "" {
		return trimNZB(id)
	}
	base := path.Base(parsed.Path)
	if base == "." || base == "/" {
		return ""
	}
	return trimNZB(base)
}

// trimNZB drops the file extension some download links put on the id.
func trimNZB(id string) string {
	return strings.TrimSuffix(id, ".nzb")
}
