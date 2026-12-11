package playback

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/usenet/pool"
)

var firstSegment = regexp.MustCompile(`<segment [^>]*number="1">[^<]*</segment>`)

// headerlessRAR posts a one-file release and removes its first article from the
// NZB, so the file starts at segment 2: the header article is the NZB's own gap.
func headerlessRAR(f *archiveFetcher, payload []byte) string {
	return firstSegment.ReplaceAllString(f.postFile("Movie.part01.rar", storedRAR("Movie.mkv", payload), 16<<10), "")
}

func TestHeaderArticleAbsentFromTheNZBIsStructuralNotProviderAbsence(t *testing.T) {
	f := &archiveFetcher{}
	svc, sess := archiveSession(t, "headerless", f, nil, headerlessRAR(f, mkvPayload(48<<10)))

	_, err := svc.Prepare(context.Background(), sess)
	if err == nil {
		t.Fatal("a release without its header article opened")
	}
	if !errors.Is(err, ErrNZBStructurallyIncomplete) || !errors.Is(err, loader.ErrSegmentNotInNZB) {
		t.Fatalf("want the structural cause preserved: %v", err)
	}
	if errors.Is(err, ErrFirstSegmentUnavailable) || errors.Is(err, pool.ErrArticleMissingEverywhere) || errors.Is(err, loader.ErrSegmentMissing) {
		t.Fatalf("a structural gap was reported as provider absence: %v", err)
	}
	if n := f.stats.Load(); n != 0 {
		t.Fatalf("%d STATs were sent for an article the NZB does not have", n)
	}
	if strings.Contains(err.Error(), "every provider") || strings.Contains(err.Error(), "430") {
		t.Fatalf("described as provider absence: %v", err)
	}
}

func TestHeaderStatControls(t *testing.T) {
	movie := mkvPayload(48 << 10)
	t.Run("present but unavailable through STAT stays the confirmed sentinel", func(t *testing.T) {
		f := &archiveFetcher{}
		svc, sess := archiveSession(t, "stat-missing", f, nil, f.postFile("Movie.part01.rar", storedRAR("Movie.mkv", movie), 16<<10))
		fn := func(string) (bool, error) { return false, nil }
		f.statFn.Store(&fn)
		_, err := svc.Prepare(context.Background(), sess)
		if !errors.Is(err, ErrFirstSegmentUnavailable) || errors.Is(err, ErrNZBStructurallyIncomplete) {
			t.Fatalf("legitimate confirmed STAT behavior changed: %v", err)
		}
	})
	t.Run("temporary STAT failure opens anyway and plays", func(t *testing.T) {
		f := &archiveFetcher{}
		svc, sess := archiveSession(t, "stat-temp", f, nil, f.postFile("Movie.part01.rar", storedRAR("Movie.mkv", movie), 16<<10))
		fn := func(string) (bool, error) { return false, fmt.Errorf("read tcp: connection reset") }
		f.statFn.Store(&fn)
		requireEpisodeBytes(t, svc, sess, "Movie.mkv", movie)
	})
	t.Run("valid header succeeds", func(t *testing.T) {
		f := &archiveFetcher{}
		svc, sess := archiveSession(t, "stat-ok", f, nil, f.postFile("Movie.part01.rar", storedRAR("Movie.mkv", movie), 16<<10))
		requireEpisodeBytes(t, svc, sess, "Movie.mkv", movie)
	})
}

// A blank id at the header is the same structural verdict at the loader itself,
// for a single file and for a stat of that very segment; segment zero is never padded.
func TestLoaderHeaderChecksNeverClaimProviderAbsenceForABlankID(t *testing.T) {
	f := &archiveFetcher{}
	file := loader.NewFile(context.Background(), &nzb.File{Subject: `"Movie.part01.rar" yEnc (1/2)`, Groups: []string{"alt.test"},
		Segments: []nzb.Segment{{ID: "", Number: 1, Bytes: 4096}, {ID: "a@x", Number: 2, Bytes: 4096}}}, nil, f)
	if ok, err := file.CheckFirstSegmentExists(context.Background()); ok || !errors.Is(err, loader.ErrSegmentNotInNZB) {
		t.Fatalf("CheckFirstSegmentExists = %v, %v", ok, err)
	}
	if ok, err := file.StatSegmentAt(context.Background(), 0); ok || !errors.Is(err, loader.ErrSegmentNotInNZB) {
		t.Fatalf("StatSegmentAt = %v, %v", ok, err)
	}
	if f.stats.Load() != 0 {
		t.Fatal("a STAT was sent for a blank id")
	}
}
