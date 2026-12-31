package newznab

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"streamnzb/pkg/indexer"
)

const (
	codeNoSuchFunction = 202
	codeNoSuchItem     = 300
)

var _ indexer.NZBFetcher = (*Client)(nil)
var _ indexer.ItemQuerier = (*Client)(nil)

// QueryItem asks the indexer about one release: t=details, t=getnfo or
// t=comments, answered as sent.
func (c *Client) QueryItem(ctx context.Context, function, id string, params url.Values) (*indexer.ItemResponse, error) {
	if err := c.checkAPILimit(); err != nil {
		return nil, err
	}
	ctx, cancel := c.requestContext(ctx)
	defer cancel()

	resp, err := c.queryItem(ctx, function, id, params)
	// The spec calls it getnfo; nZEDb and nntmux only answer to info.
	var upstream *indexer.UpstreamError
	if function == "getnfo" && errors.As(err, &upstream) && upstream.Code == codeNoSuchFunction {
		return c.queryItem(ctx, "info", id, params)
	}
	return resp, err
}

func (c *Client) queryItem(ctx context.Context, function, id string, params url.Values) (*indexer.ItemResponse, error) {
	if err := c.waitForRateLimit(ctx); err != nil {
		return nil, err
	}
	query := url.Values{}
	for key, values := range params {
		if !c.pinsParam(key) {
			query[key] = values
		}
	}
	query.Set("t", function)
	query.Set("id", id)
	c.setAPIKey(query)
	if query.Get("o") == "" {
		query.Set("o", "xml")
	}
	body, header, err := c.fetchAPI(ctx, c.buildAPIURL(query))
	if err != nil {
		return nil, err
	}
	if err := c.checkJSONError(body); err != nil {
		return nil, err
	}

	grab := url.Values{"t": {"get"}, "id": {id}}
	c.setAPIKey(grab)
	resp := &indexer.ItemResponse{Data: body, Header: header, DownloadURL: c.buildAPIURL(grab)}
	switch function {
	case "details":
		var feed indexer.SearchResponse
		if err := xml.Unmarshal(body, &feed); err != nil {
			return nil, fmt.Errorf("failed to parse %s response: %w", c.Name(), err)
		}
		// Not every indexer sends an error for an id it does not know.
		if len(feed.Channel.Items) == 0 {
			return nil, c.apiError(codeNoSuchItem, "No such item")
		}
		resp.Items = feed.Channel.Items
	case "comments":
		resp.Empty = emptyFeed(body)
	}
	return resp, nil
}

// emptyFeed reports whether body is a feed, XML or JSON, without entries.
func emptyFeed(body []byte) bool {
	var feed indexer.SearchResponse
	if xml.Unmarshal(body, &feed) == nil {
		return len(feed.Channel.Items) == 0
	}
	var doc struct {
		Channel *struct {
			Item json.RawMessage `json:"item"`
		} `json:"channel"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Channel == nil {
		return false
	}
	item := string(doc.Channel.Item)
	return item == "" || item == "null" || item == "[]"
}

// checkJSONError finds the error document in an o=json answer. Indexers nest
// it differently: {"error":{"code":..}}, the same under "@attributes", or bare.
func (c *Client) checkJSONError(body []byte) error {
	if !strings.HasPrefix(strings.TrimSpace(string(body[:min(len(body), 64)])), "{") {
		return nil
	}
	type fields struct {
		Code        json.Number `json:"code"`
		Description string      `json:"description"`
	}
	var doc struct {
		fields
		Error *struct {
			fields
			Attributes fields `json:"@attributes"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	found := doc.fields
	if doc.Error != nil {
		if found = doc.Error.fields; found.Description == "" {
			found = doc.Error.Attributes
		}
	}
	code, err := found.Code.Int64()
	if err != nil || found.Description == "" {
		return nil
	}
	return c.apiError(int(code), found.Description)
}
