package playback

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/indexer"
	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/release"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// An article the NZB never carried is the NZB's own gap. Wherever it surfaces —
// the startup sweep, a volume the sweep did not sample, the census or the dense
// sweep — it is the local structural verdict: never a clean STAT miss, never a
// transient provider error, and never worded as provider absence.

func requireStructural(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: a structural gap passed", what)
	}
	if !errors.Is(err, ErrNZBStructurallyIncomplete) || !errors.Is(err, loader.ErrSegmentNotInNZB) {
		t.Fatalf("%s: want the structural cause preserved: %v", what, err)
	}
	if errors.Is(err, ErrFirstSegmentUnavailable) || errors.Is(err, pool.ErrArticleMissingEverywhere) || errors.Is(err, loader.ErrSegmentMissing) {
		t.Fatalf("%s: a structural gap was reported as provider absence: %v", what, err)
	}
	if strings.Contains(err.Error(), "every provider") || strings.Contains(err.Error(), "all providers") {
		t.Fatalf("%s: described as provider absence: %v", what, err)
	}
}

// The header article is checked locally on every volume, including those the STAT
// sample skips, and before any STAT is sent.
func TestHeaderGapOnAnUnsampledVolumeIsStructural(t *testing.T) {
	f := &archiveFetcher{}
	var posts []string
	const volumes = 40 // the sample is 11 of 40: most volumes are never STATed
	for i := 0; i < volumes; i++ {
		name := fmt.Sprintf("Movie.part%02d.rar", i+1)
		post := f.postFile(name, mkvPayload(32<<10), 16<<10)
		if i == 17 {
			post = firstSegment.ReplaceAllString(post, "")
		}
		posts = append(posts, post)
	}
	svc, sess := archiveSession(t, "unsampled-header", f, nil, posts...)

	_, err := svc.Prepare(context.Background(), sess)
	requireStructural(t, err, "unsampled volume")
	if n := f.stats.Load(); n != 0 {
		t.Fatalf("%d STATs were sent before the local header check", n)
	}
}

// A header that is an ordinary clean STAT miss is still the confirmed provider
// verdict through Preload; removing text matching must not lose that rejection.
//
// The two shapes reach different code. With one volume the sweep answers (false, nil)
// and Preload itself must type the rejection; with several the sweep has already typed
// it and Preload's own branch is never reached, so only the single volume tests it.
func TestPreloadCleanSTATMissStaysTheConfirmedVerdict(t *testing.T) {
	for name, volumes := range map[string][]string{
		"single volume: Preload types the miss": {"Movie.part01.rar"},
		"control: two volumes, the sweep types": {"Movie.part01.rar", "Movie.part02.rar"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &archiveFetcher{}
			doc := `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">`
			for _, v := range volumes {
				doc += f.postFile(v, mkvPayload(32<<10), 16<<10)
			}
			doc += `</nzb>`
			mgr := session.NewManager(nil, time.Minute)
			t.Cleanup(mgr.Shutdown)
			// A deferred session: cold, so Preload downloads the NZB and runs its own STAT sweep.
			link := "https://idx.invalid/nzb"
			sess, err := mgr.CreateDeferredSessionWithFetcher("preload-miss", link, &release.Release{Title: "Movie-GRP", Link: link},
				nzbIndexer{doc}, nil, "", "", "", "", f, nil)
			if err != nil {
				t.Fatal(err)
			}
			fn := func(string) (bool, error) { return false, nil }
			f.statFn.Store(&fn)
			svc := &Service{Sessions: mgr, StartupTimeout: func() time.Duration { return 10 * time.Second }}

			_, err = svc.Preload(context.Background(), sess)
			if !errors.Is(err, ErrFirstSegmentUnavailable) || errors.Is(err, ErrNZBStructurallyIncomplete) {
				t.Fatalf("a clean STAT miss lost its typed verdict: %v", err)
			}
		})
	}
}

// nzbIndexer serves one NZB document.
type nzbIndexer struct{ doc string }

func (n nzbIndexer) Search(context.Context, indexer.SearchRequest) (*indexer.SearchResponse, error) {
	return nil, nil
}
func (n nzbIndexer) DownloadNZB(context.Context, string) ([]byte, error) { return []byte(n.doc), nil }
func (nzbIndexer) Ping(context.Context) error                            { return nil }
func (nzbIndexer) Name() string                                          { return "fake" }
func (nzbIndexer) GetUsage() indexer.Usage                               { return indexer.Usage{} }

func TestCensusAndDenseTypeAStructuralGap(t *testing.T) {
	gap := fmt.Errorf("%w: segment 7 has no message id", loader.ErrSegmentNotInNZB)

	t.Run("census", func(t *testing.T) {
		vols := []*censusVol{{name: "p1", segments: 20, width: 4, statErr: gap}}
		requireStructural(t, VerifySelectedFileArticles(context.Background(), censusBP(vols...)), "census")
	})
	t.Run("dense sweep", func(t *testing.T) {
		vols := []*statVol{{name: "p1", segments: 20, statErr: gap}}
		requireStructural(t, VerifySelectedFileArticlesDense(context.Background(), bpFromVols(vols...)), "dense sweep")
	})
	t.Run("a transient error is still never a verdict", func(t *testing.T) {
		transient := errors.New("read tcp: connection reset")
		if err := VerifySelectedFileArticles(context.Background(), censusBP(&censusVol{name: "p1", segments: 20, width: 4, statErr: transient})); err != nil {
			t.Fatalf("census rejected on a transient error: %v", err)
		}
		if err := VerifySelectedFileArticlesDense(context.Background(), bpFromVols(&statVol{name: "p1", segments: 20, statErr: transient})); err != nil {
			t.Fatalf("dense sweep rejected on a transient error: %v", err)
		}
	})
}
