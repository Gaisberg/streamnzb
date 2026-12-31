package newznab

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/indexer"
)

// passthroughUpstream answers caps advertising a tv-search that takes tvdbid
// and nothing else, and records every search it is asked.
func passthroughUpstream(t *testing.T) (*Client, *[]url.Values) {
	t.Helper()
	var searches []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("t") == "caps" {
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<caps>
  <limits max="100" default="100"/>
  <searching>
    <search available="yes" supportedParams="q"/>
    <tv-search available="yes" supportedParams="q,season,ep,tvdbid"/>
    <movie-search available="yes" supportedParams="q,imdbid"/>
  </searching>
</caps>`)
			return
		}
		searches = append(searches, r.URL.Query())
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel></channel></rss>`)
	}))
	t.Cleanup(server.Close)

	client := NewClient(config.IndexerConfig{Name: "Mock", URL: server.URL, APIKey: "k"}, nil)
	if _, err := client.GetCaps(); err != nil {
		t.Fatalf("GetCaps: %v", err)
	}
	return client, &searches
}

func passthroughRequest(function string, params url.Values) indexer.SearchRequest {
	return indexer.SearchRequest{
		SearchMode:  "id",
		Passthrough: &indexer.PassthroughQuery{Function: function, Params: params},
	}
}

// An indexer sent an id it never claimed does not fail — it ignores the
// parameter and answers with its latest listing, which would reach the caller
// as results it never asked for. So the query is not sent at all.
func TestPassthroughSkipsIDsTheIndexerDoesNotSupport(t *testing.T) {
	client, searches := passthroughUpstream(t)

	resp, err := client.Search(context.Background(), passthroughRequest("tvsearch", url.Values{"rid": {"12345"}}))
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(resp.Channel.Items) != 0 {
		t.Errorf("items = %d, want none", len(resp.Channel.Items))
	}
	if len(*searches) != 0 {
		t.Fatalf("indexer was queried with %v, want the request skipped", *searches)
	}
}

func TestPassthroughForwardsSupportedIDs(t *testing.T) {
	client, searches := passthroughUpstream(t)

	if _, err := client.Search(context.Background(), passthroughRequest("tvsearch", url.Values{"tvdbid": {"121361"}})); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(*searches) != 1 {
		t.Fatalf("searches = %d, want the request forwarded", len(*searches))
	}
	if got := (*searches)[0].Get("tvdbid"); got != "121361" {
		t.Errorf("tvdbid = %q, want it forwarded", got)
	}
}

// A text query still means what it says even when the indexer ignores the id
// riding along with it, so it is never declined.
func TestPassthroughKeepsTextQueriesWithUnsupportedIDs(t *testing.T) {
	client, searches := passthroughUpstream(t)

	params := url.Values{"rid": {"12345"}, "q": {"Some Show"}}
	if _, err := client.Search(context.Background(), passthroughRequest("tvsearch", params)); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(*searches) != 1 {
		t.Fatalf("searches = %d, want the text query forwarded", len(*searches))
	}
	if got := (*searches)[0].Get("q"); got != "Some Show" {
		t.Errorf("q = %q, want the caller's query", got)
	}
}

// Sonarr sends every id the merged caps advertise. NZBgeek answers nothing at
// all to a query naming an id it does not support, even beside one it does, so
// each indexer gets a single id it claims.
func TestPassthroughSendsOneSupportedID(t *testing.T) {
	ids := func() url.Values {
		return url.Values{
			"tvdbid": {"79222"}, "imdbid": {"0426769"}, "tmdbid": {"12225"}, "rid": {"5078"}, "tvmazeid": {"1078"},
			"season": {"1"},
		}
	}
	for name, tc := range map[string]struct {
		supported map[string]bool
		q         string
		want      string // the only id sent, "" for none
	}{
		"several claimed":           {supported: map[string]bool{"tvdbid": true, "rid": true, "tvmazeid": true}, want: "tvdbid"},
		"no preferred id claimed":   {supported: map[string]bool{"tvmazeid": true}, want: "tvmazeid"},
		"no caps":                   {want: "tvdbid"},
		"text beside a claimed id":  {supported: map[string]bool{"imdbid": true}, q: "Peppa Pig", want: "imdbid"},
		"text and nothing it knows": {supported: map[string]bool{"q": true}, q: "Peppa Pig"},
	} {
		t.Run(name, func(t *testing.T) {
			client, searches := passthroughUpstream(t)
			client.mu.Lock()
			client.caps.Searching.TVSearchSupportedParams = tc.supported
			client.mu.Unlock()
			params := ids()
			if tc.q != "" {
				params.Set("q", tc.q)
			}
			if _, err := client.Search(context.Background(), passthroughRequest("tvsearch", params)); err != nil {
				t.Fatalf("Search: %v", err)
			}
			if len(*searches) != 1 {
				t.Fatalf("searches = %d, want 1", len(*searches))
			}
			sent := (*searches)[0]
			for id := range ids() {
				if id != "season" && sent.Has(id) != (id == tc.want) {
					t.Errorf("%s sent = %v, want only %q", id, sent.Has(id), tc.want)
				}
			}
			if sent.Get("season") != "1" || sent.Get("q") != tc.q {
				t.Errorf("sent %v, want season and text kept", sent)
			}
			if params.Get("rid") == "" {
				t.Error("the caller's parameters were changed; other indexers share them")
			}
		})
	}
}

// A listing with no ids at all is not an id search and must reach everyone.
func TestPassthroughKeepsListingQueries(t *testing.T) {
	client, searches := passthroughUpstream(t)

	if _, err := client.Search(context.Background(), passthroughRequest("search", url.Values{"cat": {"5040"}})); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(*searches) != 1 {
		t.Fatalf("searches = %d, want the listing forwarded", len(*searches))
	}
}

func TestPassthroughSkipsFunctionsTheIndexerDoesNotOffer(t *testing.T) {
	client, searches := passthroughUpstream(t)
	client.mu.Lock()
	client.caps.Searching.TVSearch = false
	client.mu.Unlock()

	if _, err := client.Search(context.Background(), passthroughRequest("tvsearch", url.Values{"tvdbid": {"121361"}})); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(*searches) != 0 {
		t.Fatalf("indexer was queried with %v, want the request skipped", *searches)
	}
}

// What the configured URL pins is the operator's choice, not the caller's.
func TestPassthroughCannotOverrideURLParameters(t *testing.T) {
	var asked url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query()
		fmt.Fprint(w, `<rss><channel></channel></rss>`)
	}))
	defer server.Close()
	client := NewClient(config.IndexerConfig{Name: "Hydra", URL: server.URL + "/api?indexers=mine"}, nil)

	if _, err := client.Search(context.Background(), passthroughRequest("search", url.Values{"q": {"x"}, "indexers": {"other"}})); err != nil {
		t.Fatal(err)
	}
	if got := asked["indexers"]; len(got) != 1 || got[0] != "mine" {
		t.Errorf("indexers = %v, want the configured one", got)
	}
}

// An error document in place of an NZB is a refusal, whatever the status.
func TestDownloadReportsErrorDocuments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<?xml version="1.0"?><error code="300" description="No such item"/>`)
	}))
	defer server.Close()
	client := NewClient(config.IndexerConfig{Name: "Mock", URL: server.URL, DownloadsDay: 5}, nil)

	if _, err := client.DownloadNZB(context.Background(), server.URL+"/x"); err == nil {
		t.Fatal("DownloadNZB returned the error document as an NZB")
	}
	if used := client.GetUsage().DownloadsUsed; used != 0 {
		t.Errorf("downloads used = %d, want a refused grab not charged", used)
	}
}

// Categories in the configured URL are a default, which a caller naming its own
// replaces.
func TestPassthroughCategoriesWinOverTheURL(t *testing.T) {
	var asked url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query()
		fmt.Fprint(w, `<rss><channel></channel></rss>`)
	}))
	defer server.Close()
	client := NewClient(config.IndexerConfig{Name: "Mock", URL: server.URL + "/api?cat=5030,5040"}, nil)

	req := passthroughRequest("tvsearch", url.Values{"q": {"x"}, "cat": {"5040"}})
	req.Cat, req.Class = "5040", "tv"
	if _, err := client.Search(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := asked["cat"]; len(got) != 1 || got[0] != "5040" {
		t.Errorf("cat = %v, want the caller's", got)
	}
}
