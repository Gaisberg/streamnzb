package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/indexer"
)

type fakeCapsIndexer struct {
	name string
	caps *indexer.Caps
	err  error
}

func (f fakeCapsIndexer) Search(context.Context, indexer.SearchRequest) (*indexer.SearchResponse, error) {
	return nil, nil
}
func (f fakeCapsIndexer) DownloadNZB(context.Context, string) ([]byte, error) { return nil, nil }
func (f fakeCapsIndexer) Ping(context.Context) error                          { return nil }
func (f fakeCapsIndexer) Name() string                                        { return f.name }
func (f fakeCapsIndexer) GetUsage() indexer.Usage                             { return indexer.Usage{} }
func (f fakeCapsIndexer) GetCaps() (*indexer.Caps, error)                     { return f.caps, f.err }

// A refresh that times out for one indexer used to drop its known
// capabilities from the list; it keeps them now, and only an indexer that is
// no longer configured goes.
func TestRefreshIndexerCapsKeepsKnownCapsOnFailure(t *testing.T) {
	known := &indexer.Caps{}
	fresh := &indexer.Caps{}
	s := &Server{
		config: &config.Config{AdminUsername: "admin"},
		indexer: &indexer.Aggregator{Indexers: []indexer.Indexer{
			fakeCapsIndexer{name: "slow", err: errors.New("timeout")},
			fakeCapsIndexer{name: "ok", caps: fresh},
		}},
		indexerCaps: map[string]*indexer.Caps{"slow": known, "removed": known},
	}
	rr := httptest.NewRecorder()
	s.handleRefreshIndexerCaps(rr, adminStreamRequest(http.MethodPost, "/api/indexer/caps/refresh", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	if s.indexerCaps["slow"] != known {
		t.Fatal("a failed refresh dropped the indexer's known caps")
	}
	if s.indexerCaps["ok"] != fresh {
		t.Fatal("a successful refresh was not applied")
	}
	if _, ok := s.indexerCaps["removed"]; ok {
		t.Fatal("an indexer no longer configured kept its caps")
	}
}
