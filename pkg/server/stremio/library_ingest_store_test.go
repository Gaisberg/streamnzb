package stremio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/release"
	"streamnzb/pkg/session"
)

func ingestStoreServer(t *testing.T) (*Server, *persistence.StateManager) {
	t.Helper()
	logger.Init("ERROR")
	mgr, err := persistence.GetManager(t.TempDir())
	if err != nil {
		t.Fatalf("get manager: %v", err)
	}
	t.Cleanup(func() { mgr.Close() })
	return &Server{attemptRecorder: mgr}, mgr
}

// A release no metadata provider could place is ingested under a title key.
// The row must be stored under that key too, or the ingest's own lookup
// misses it and reports "validated release was not stored".
func TestIngestWithoutProviderIDsStoresRowUnderTitleKey(t *testing.T) {
	server, _ := ingestStoreServer(t)
	const name = "Merry.Christmas.Drake.and.Josh.2008.1080p.AMZN.WEB-DL.DDP2.0.H.264-CRFW"
	const key = "title:merry christmas drake and josh"

	sess := &session.Session{ID: ingestSessionPrefix + "s/abc", ContentID: key, ContentIDs: &session.AvailReportMeta{}, NZBBytes: []byte("<nzb/>")}
	sess.SetRelease(&release.Release{Title: name})
	server.saveSessionToLibrary(sess, nil, "movie.mkv", 1, persistence.LibraryStatusGood)

	item, err := server.ingestedLibraryItem("movie", key, 0, 0, "", name)
	if err != nil {
		t.Fatalf("ingest lookup: %v", err)
	}
	if item.ContentID != key {
		t.Fatalf("content_id = %q, want %q", item.ContentID, key)
	}
}

// A play keeps its library key from provider ids only: its session content id
// is the request id, which is not a library key.
func TestPlayWithoutProviderIDsDoesNotUseRequestIDAsKey(t *testing.T) {
	server, mgr := ingestStoreServer(t)
	sess := &session.Session{ID: "play-1", ContentID: "tmdb:1:1:2", ContentIDs: &session.AvailReportMeta{}, NZBBytes: []byte("<nzb/>")}
	sess.SetRelease(&release.Release{Title: "Some.Movie.2020.1080p-GRP"})
	server.saveSessionToLibrary(sess, nil, "movie.mkv", 1, persistence.LibraryStatusGood)

	items, _, err := mgr.LibraryStore().GetFilteredItems("", "all", false, "all", 0, 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("list: err=%v n=%d", err, len(items))
	}
	if items[0].ContentID != "" {
		t.Fatalf("content_id = %q, want empty", items[0].ContentID)
	}
}

// A rejected ingest removes the pending row its preload stored, and leaves a
// row that already has a verdict alone.
func TestDiscardPendingIngestRowKeepsVerdicts(t *testing.T) {
	server, mgr := ingestStoreServer(t)
	store := mgr.LibraryStore()
	const pendingName = "Show.S01E01.1080p.WEB-DL-GRP"
	const goodName = "Show.S01E01.720p.WEB-DL-GRP"
	for _, it := range []*persistence.LibraryItem{
		{ContentType: "series", ContentID: "tt1", Season: 1, Episode: 1, ReleaseTitle: pendingName, NZBData: []byte("<nzb/>"), Status: persistence.LibraryStatusPending},
		{ContentType: "series", ContentID: "tt1", Season: 1, Episode: 1, ReleaseTitle: goodName, NZBData: []byte("<nzb/>"), Status: persistence.LibraryStatusGood},
	} {
		if err := store.StoreItem(it); err != nil {
			t.Fatalf("store: %v", err)
		}
	}

	server.discardPendingIngestRow("series", "tt1", 1, 1, "", pendingName)
	server.discardPendingIngestRow("series", "tt1", 1, 1, "", goodName)

	items, err := store.GetCandidates("series", "tt1", 1, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ReleaseTitle != goodName {
		t.Fatalf("rows left = %+v, want only the good one", items)
	}
}

func TestIngestFailureSeparatesVerdictsFromNoVerdict(t *testing.T) {
	inconclusive := map[string]error{
		"census unverified":  fmt.Errorf("preloading rejected stream: %w", playback.ErrArticlesUnverified),
		"stat inconclusive":  fmt.Errorf("%w: %w", playback.ErrStatInconclusive, errors.New("timeout")),
		"archive scan":       fmt.Errorf("media stream mapping: %w", unpack.ErrArchiveFastProbe),
		"listing incomplete": fmt.Errorf("x: %w", unpack.ErrArchiveListingIncomplete),
		"probe timed out":    fmt.Errorf("FFprobe validation failed: %w", context.DeadlineExceeded),
		"unsettled retrieval beside a budget verdict": fmt.Errorf("%w: %w", unpack.ErrTooManyZeroFills, unpack.ErrSegmentInconclusive),
		"deadline beside corruption":                  fmt.Errorf("read: %w: %w", context.DeadlineExceeded, decode.ErrCorrupt),
		"bare 430 evidence":                           fmt.Errorf("segment fetch failed: %w", unpack.ErrSegmentInconclusive),
	}
	for name, err := range inconclusive {
		if got := ingestFailure(err); !errors.Is(got, ErrIngestInconclusive) || errors.Is(got, ErrIngestRejected) {
			t.Errorf("%s: %v must be inconclusive", name, got)
		}
	}
	rejected := map[string]error{
		"article missing":            fmt.Errorf("preloading rejected stream: article census: %w", playback.ErrFirstSegmentUnavailable),
		"compressed":                 fmt.Errorf("media stream mapping: %w", unpack.ErrCompressedArchive),
		"audio only":                 errors.New("FFprobe verified media stream is audio-only"),
		"article missing everywhere": fmt.Errorf("read: %w", unpack.ErrSegmentMissing),
		"header absent from the NZB": fmt.Errorf("x: %w", unpack.ErrSegmentNotInNZB),
		"genuine corruption":         fmt.Errorf("read: %w", decode.ErrCorrupt),
		"missing beats slow":         fmt.Errorf("%w: %w", playback.ErrArticlesUnverified, playback.ErrFirstSegmentUnavailable),
	}
	for name, err := range rejected {
		if got := ingestFailure(err); !errors.Is(got, ErrIngestRejected) || errors.Is(got, ErrIngestInconclusive) {
			t.Errorf("%s: %v must be rejected", name, got)
		}
	}
}

// A retried job reuses the files an earlier attempt validated, and only
// those: a good row from before the job arrived is validated again.
func TestReusableIngestRowOnlyFromThisJob(t *testing.T) {
	server, mgr := ingestStoreServer(t)
	const name = "Show.S01.1080p-GRP [e1.mkv]"
	if err := mgr.LibraryStore().StoreItem(&persistence.LibraryItem{
		ContentType: "series", ContentID: "tt1", Season: 1, Episode: 1, ReleaseTitle: name,
		NZBData: []byte("<nzb/>"), Status: persistence.LibraryStatusGood,
	}); err != nil {
		t.Fatal(err)
	}
	if server.reusableIngestRow(time.Time{}, "series", "tt1", 1, 1, "", name) != nil {
		t.Fatal("a first attempt must not reuse anything")
	}
	if server.reusableIngestRow(time.Now().Add(-time.Minute), "series", "tt1", 1, 1, "", name) == nil {
		t.Fatal("a row validated after the job arrived must be reused")
	}
	if server.reusableIngestRow(time.Now().Add(time.Hour), "series", "tt1", 1, 1, "", name) != nil {
		t.Fatal("a row validated before the job arrived must be validated again")
	}
	if server.reusableIngestRow(time.Now().Add(-time.Minute), "series", "tt1", 1, 1, "", "Other.Name") != nil {
		t.Fatal("another release's row must not be reused")
	}
}

type nopReadSeekCloser struct{ *bytes.Reader }

func (nopReadSeekCloser) Close() error { return nil }

// An NFS read is playback like an HTTP serve, and is counted toward the
// session the same way: it decides whether the open is an active stream.
func TestLibraryFileCountsBytesRead(t *testing.T) {
	sess := &session.Session{ID: "lib"}
	f := &LibraryFile{ReadSeekCloser: nopReadSeekCloser{bytes.NewReader(make([]byte, 1000))}, sess: sess}
	if _, err := io.ReadFull(f, make([]byte, 600)); err != nil {
		t.Fatal(err)
	}
	if got := sess.BytesRead(); got != 600 {
		t.Fatalf("bytes read = %d, want 600", got)
	}
}
