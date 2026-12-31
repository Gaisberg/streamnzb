package indexer

import (
	"context"
	"encoding/xml"
	"errors"
	"sort"
	"strings"
	"sync"

	"streamnzb/pkg/release"
)

// searchIDParams are the identifier parameters that make a query without text
// an id search. StreamNZB itself only models a few of them; the rest are
// listed so an indexer that does not know one is never asked for it.
var searchIDParams = []string{
	"imdbid", "tmdbid", "tvdbid", "tvmazeid", "traktid", "rid", "tvrageid",
	"anidbid", "anilistid", "malid", "doubanid", "simklid",
	"kitsu", "kitsu_id", "kitsuid",
}

// SearchIDs names the content identifiers the query carries.
func (p *PassthroughQuery) SearchIDs() []string {
	if p == nil {
		return nil
	}
	var carried []string
	for _, name := range searchIDParams {
		if strings.TrimSpace(p.Params.Get(name)) != "" {
			carried = append(carried, name)
		}
	}
	return carried
}

// searchPassthrough sends a proxied query to every indexer as it came and
// returns everything they answer.
//
// The caller's limit and offset hold for each indexer, not for the merged list,
// so a page can carry limit results per indexer. Cutting it down to limit would
// lose the rest: the next offset moves every indexer past them.
func (a *Aggregator) searchPassthrough(ctx context.Context, req SearchRequest) (*SearchResponse, error) {
	responses := make([]*SearchResponse, len(a.Indexers))
	errs := make([]error, len(a.Indexers))
	var wg sync.WaitGroup
	for i, idx := range a.Indexers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			responses[i], errs[i] = searchIndexer(ctx, idx, req)
		}()
	}
	wg.Wait()

	offset := req.Passthrough.Offset
	items := []Item{}
	seen := make(map[string]bool)
	total := 0
	answered := false
	var failures []IndexerFailure
	for i, idx := range a.Indexers {
		if err := errs[i]; err != nil {
			if !errors.Is(err, errIndexerBlocked) {
				logIndexerSearchFailure(idx.Name(), err)
			}
			failures = append(failures, IndexerFailure{Indexer: idx.Name(), Err: err})
			continue
		}
		resp := responses[i]
		if resp == nil || resp.Skipped {
			continue
		}
		answered = true
		found := 0
		if n := len(resp.Channel.Items); n > 0 {
			found = offset + n
		}
		total += max(resp.Channel.Response.Total, found)
		for _, item := range resp.Channel.Items {
			if key := dedupKey(&item); key != "" {
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			items = append(items, item)
		}
	}
	if !answered && len(failures) > 0 {
		return nil, &FanOutError{Failures: failures}
	}

	// A feed reads newest first, unless the caller asked the indexers for
	// another order.
	if req.Passthrough.Params.Get("sort") == "" {
		sortNewestFirst(items)
	}
	resp := &SearchResponse{
		XMLName: xml.Name{Local: "rss"},
		Channel: Channel{
			Response: NewznabResponse{Offset: offset, Total: total},
			Items:    items,
		},
	}
	NormalizeSearchResponse(resp)
	return resp, nil
}

func sortNewestFirst(items []Item) {
	dates := make(map[string]int64, len(items))
	for i := range items {
		if t, ok := release.ParseDate(items[i].PubDate); ok {
			dates[items[i].PubDate] = t.Unix()
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return dates[items[i].PubDate] > dates[items[j].PubDate] })
}
