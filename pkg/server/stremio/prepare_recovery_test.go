package stremio

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// blobFetcher serves one posted file whose articles are slices of blob; the articles in
// failAt answer with the error given until the test restores them.
type blobFetcher struct {
	*scriptedArticles
	blob []byte
}

func (b *blobFetcher) FetchSegment(ctx context.Context, seg *nzb.Segment, hosts []string) (pool.SegmentData, error) {
	if _, err := b.scriptedArticles.FetchSegment(ctx, seg, hosts); err != nil {
		return pool.SegmentData{}, err
	}
	i := seg.Number - 1
	return pool.SegmentData{Body: append([]byte(nil), b.blob[i*loaderSegSize:(i+1)*loaderSegSize]...), ProviderHost: "news.example"}, nil
}

func movieNZB(segments int) []byte {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file poster="p" date="1" subject="&quot;Movie.mkv&quot; yEnc (1/` + fmt.Sprint(segments) + `)"><groups><group>alt.test</group></groups><segments>`)
	for i := 0; i < segments; i++ {
		fmt.Fprintf(&sb, `<segment bytes="%d" number="%d">seg-%d@x</segment>`, loaderSegSize, i+1, i)
	}
	sb.WriteString(`</segments></file></nzb>`)
	return []byte(sb.String())
}

// The whole route, with nothing between the handler and the loader stood in for: the
// slot's session owns real loader files over a provider whose answers the test
// scripts, and the real playback service prepares and opens them. A bare 430 (no
// provider could vouch for the article) is a failure to look wherever it lands, in
// the startup probe or in the range's own first article: the client is told to retry,
// the copy stays put, and once the article is readable the same session, the same
// loader files and the same copy answer with exactly the release's bytes.
func TestPrepareAndServeRecoverOnTheSameCopyAfterABare430(t *testing.T) {
	for name, tc := range map[string]struct {
		article int    // the article the bare 430 lands on
		rng     string // the request
	}{
		"inside the startup probe":     {1, "bytes=0-1023"},
		"at the range's first article": {8, fmt.Sprintf("bytes=%d-%d", 8*loaderSegSize, 8*loaderSegSize+1023)},
	} {
		t.Run(name, func(t *testing.T) {
			f, mgr, urls := slotFixture(t, 2)
			counts := withAvailNZB(t, f)
			t.Cleanup(f.server.Shutdown)
			t.Cleanup(f.server.scrobbleSends.Wait)
			autoSave := false
			f.server.config.LibraryAutoSave = &autoSave
			f.server.playback = &playback.Service{Sessions: f.manager, StartupTimeout: func() time.Duration { return 30 * time.Second }}

			const segments = 16
			blob := matroskaBytes(segments * loaderSegSize)
			fetcher := &blobFetcher{scriptedArticles: &scriptedArticles{}, blob: blob}
			fetcher.set(tc.article, partial430(tc.article))
			doc, err := nzb.Parse(bytes.NewReader(movieNZB(segments)))
			if err != nil {
				t.Fatal(err)
			}
			var held *session.Session
			labeled(t, func() { held, err = f.manager.CreateSessionWithFetcher(f.slot, doc, f.rel, nil, fetcher, nil) })
			if err != nil {
				t.Fatal(err)
			}
			reportable(held)
			held.Once(onceFallbackPrefetched)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				labeled(t, func() { f.server.servePlaySlot(w, r, f.stream, f.slot) })
			}))
			t.Cleanup(srv.Close)
			// Registered last, so it runs first: the sessions end, then their readers are joined.
			t.Cleanup(func() { f.manager.Shutdown(); drainLabeled(t) })
			get := func() (int, http.Header, []byte) {
				req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
				req.Header.Set("Range", tc.rng)
				resp, err := (&http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
				if err != nil {
					t.Fatalf("GET: %v", err)
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, resp.Header, body
			}

			code, hdr, _ := get()
			if code != http.StatusServiceUnavailable || hdr.Get("Retry-After") != "1" {
				t.Fatalf("status %d Retry-After %q, want a retryable 503", code, hdr.Get("Retry-After"))
			}
			requireCopyUntouched(t, f, held, counts)
			requireNoDurableVerdict(t, mgr, urls)
			for _, row := range historyRows(t, mgr, f.slot) {
				if rowState(row) == "failed" {
					t.Fatalf("a failed History row was written: %s", describeRows(historyRows(t, mgr, f.slot)))
				}
			}

			fetcher.set(tc.article, nil)
			code, _, body := get()
			if code != http.StatusPartialContent {
				t.Fatalf("after the article came back: status %d", code)
			}
			from := int64(0)
			if tc.article == 8 {
				from = int64(8 * loaderSegSize)
			}
			if !bytes.Equal(body, blob[from:from+1024]) {
				t.Fatalf("the recovered range is not the release's own bytes (%d bytes)", len(body))
			}
			// The recovered play may legitimately report good; nothing negative may exist.
			requireNoNegativeSettlement(t, f, mgr, urls, counts)
			if f.manager.PeekSession(f.slot) != held {
				t.Fatal("the recovered request was served by another session")
			}
		})
	}
}
