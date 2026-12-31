package indexer

import (
	"context"
	"net/http"
	"net/url"
	"sync"

	"streamnzb/pkg/core/health"
)

// NZBDownload is an NZB with the response headers it came with. Newznab
// indexers describe the release in them (X-DNZB-*, Content-Disposition), which
// matters to a caller passing the download on.
type NZBDownload struct {
	Data   []byte
	Header http.Header
}

// NZBFetcher is implemented by clients that can report download headers.
type NZBFetcher interface {
	FetchNZB(ctx context.Context, nzbURL string) (*NZBDownload, error)
}

// FetchNZB downloads through idx, with headers when the backend has any.
func FetchNZB(ctx context.Context, idx Indexer, nzbURL string) (*NZBDownload, error) {
	if fetcher, ok := idx.(NZBFetcher); ok {
		return fetcher.FetchNZB(ctx, nzbURL)
	}
	data, err := idx.DownloadNZB(ctx, nzbURL)
	if err != nil {
		return nil, err
	}
	return &NZBDownload{Data: data}, nil
}

// ItemResponse is an indexer's answer about one release (t=details, t=getnfo,
// t=comments), as it was sent.
type ItemResponse struct {
	Data   []byte
	Header http.Header
	// Items is the parsed answer to t=details.
	Items []Item
	// Empty marks a feed without entries. An indexer may answer that way for a
	// release without comments and for one it has never heard of.
	Empty bool
	// DownloadURL is where the indexer serves this release's NZB.
	DownloadURL string
	// Source is the indexer that answered.
	Source Indexer
}

// ItemQuerier is implemented by backends with per-release API functions.
type ItemQuerier interface {
	QueryItem(ctx context.Context, function, id string, params url.Values) (*ItemResponse, error)
}

// QueryItem asks idx about one release, under the same health rules as a
// search. A backend without such functions yields ErrFunctionUnsupported.
func QueryItem(ctx context.Context, idx Indexer, function, id string, params url.Values) (*ItemResponse, error) {
	querier, ok := idx.(ItemQuerier)
	if !ok {
		return nil, ErrFunctionUnsupported
	}
	if health.Global().Blocked(health.KindIndexer, idx.Name()) {
		return nil, errIndexerBlocked
	}
	resp, err := querier.QueryItem(ctx, function, id, params)
	// Only a verdict about the account belongs in the health state: a release
	// with no NFO is an error here and says nothing about the indexer.
	if err != nil {
		ReportHealth(idx.Name(), err)
		return nil, err
	}
	resp.Source = idx
	return resp, nil
}

// QueryAnyItem asks every indexer about an id that does not say whose it is.
// The first in configured order with something to say answers; an empty feed
// only counts when nobody has more.
func QueryAnyItem(ctx context.Context, indexers []Indexer, function, id string, params url.Values) (*ItemResponse, error) {
	answers := make([]*ItemResponse, len(indexers))
	errs := make([]error, len(indexers))
	var wg sync.WaitGroup
	for i, idx := range indexers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i], errs[i] = QueryItem(ctx, idx, function, id, params)
		}()
	}
	wg.Wait()

	var empty *ItemResponse
	failed := &FanOutError{}
	for i, idx := range indexers {
		switch {
		case errs[i] != nil:
			failed.Failures = append(failed.Failures, IndexerFailure{Indexer: idx.Name(), Err: errs[i]})
		case !answers[i].Empty:
			return answers[i], nil
		case empty == nil:
			empty = answers[i]
		}
	}
	if empty != nil {
		return empty, nil
	}
	if len(failed.Failures) == 0 {
		return nil, ErrFunctionUnsupported
	}
	return nil, failed
}
