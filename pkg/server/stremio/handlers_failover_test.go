package stremio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/release"
	"streamnzb/pkg/search/query"
	"streamnzb/pkg/search/triage"
	"streamnzb/pkg/services/availnzb"
	"streamnzb/pkg/session"
)

var testLoggerOnce sync.Once

func initFailoverTestLogger() {
	testLoggerOnce.Do(func() {
		logger.Init("ERROR")
	})
}

func TestSwitchToNextFallbackSkipsUnresolvableCandidate(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	server := &Server{config: &config.Config{}, sessionManager: manager}
	key := StreamSlotKey{StreamID: "stream_test", ContentType: "movie", ID: "tt123"}
	currentID := key.SlotPath(0)
	skippedID := key.SlotPath(1)
	wantID := key.SlotPath(2)

	server.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{
		result: &playlistResult{
			Candidates: []triage.Candidate{
				{Release: &release.Release{Link: "https://example.invalid/0"}},
				{},
				{Release: &release.Release{Link: "https://example.invalid/2"}},
			},
			Params: &query.SearchParams{ContentType: key.ContentType, ID: key.ID},
		},
		until: time.Now().Add(time.Minute),
	})
	server.rawSearchCache.Store(key.StreamID+":"+key.ContentType+":"+key.ID, &rawSearchCacheEntry{
		raw: &rawSearchResult{
			Params: &query.SearchParams{ContentType: key.ContentType, ID: key.ID},
		},
		until: time.Now().Add(time.Minute),
	})

	nextSess, nextID, err := server.switchToNextFallback(context.Background(), &session.Session{ID: currentID}, nil)
	if err != nil {
		t.Fatalf("switchToNextFallback returned error: %v", err)
	}
	if nextID != wantID {
		t.Fatalf("nextID = %q, want %q", nextID, wantID)
	}
	if nextSess == nil || nextSess.ID != wantID {
		t.Fatalf("next session = %#v, want id %q", nextSess, wantID)
	}
	if !manager.GetSlotFailedDuringPlayback(skippedID) {
		t.Fatalf("expected skipped slot %q to be marked failed", skippedID)
	}
	if got, err := manager.GetSession(wantID); err != nil || got == nil {
		t.Fatalf("expected resolved fallback session %q, got (%v, %v)", wantID, got, err)
	}
	if manager.GetSlotFailedDuringPlayback(wantID) {
		t.Fatalf("did not expect resolved slot %q to be marked failed", wantID)
	}
	if _, ok := server.playlistCache.Load(key.CacheKey()); !ok {
		t.Fatalf("expected playlist cache to survive failover skipping")
	}
	if _, ok := server.rawSearchCache.Load(key.StreamID + ":" + key.ContentType + ":" + key.ID); !ok {
		t.Fatalf("expected raw search cache to survive failover skipping")
	}
}

func TestDeriveNextSlotFollowsAIOStreamsOrderAfterPurge(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	key := StreamSlotKey{StreamID: "stream_test", ContentType: "series", ID: "tt0182576:24:2"}
	stream := &auth.Stream{Token: "tok", FilterSortingMode: "aiostreams"}

	tests := []struct {
		name      string
		order     []int
		remaining []int // slot paths left in the list after the purge, in posted order
		failed    int
		want      string
	}{
		// #392: :3 failed and was purged; :1 and :0 rank behind it but have lower indexes.
		{name: "lower indexes ranked after failed slot", order: []int{3, 1, 0}, remaining: []int{1, 0}, failed: 3, want: key.SlotPath(1)},
		// :2 and :3 both purged; :0 ranks before :8 and must not be skipped.
		{name: "does not skip a lower index for a higher one", order: []int{2, 3, 0, 8}, remaining: []int{0, 8}, failed: 3, want: key.SlotPath(0)},
		{name: "failed slot was last in the order", order: []int{1, 0, 3}, remaining: []int{1, 0}, failed: 3, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager := session.NewManager(nil, time.Minute)
			t.Cleanup(manager.Shutdown)
			server := &Server{config: &config.Config{}, sessionManager: manager}

			order := make([]string, 0, len(tt.order))
			for _, idx := range tt.order {
				order = append(order, key.SlotPath(idx))
			}
			manager.SetStreamFailoverOrder(stream.Token, key.CacheKey(), order)

			list := &playlistResult{}
			for _, idx := range tt.remaining {
				list.Candidates = append(list.Candidates, triage.Candidate{Release: &release.Release{Link: fmt.Sprintf("https://example.invalid/%d", idx)}})
				list.SlotPaths = append(list.SlotPaths, key.SlotPath(idx))
			}

			got := server.deriveNextSlotIDFromPlaylist(key.SlotPath(tt.failed), key, tt.failed, list, stream)
			if got != tt.want {
				t.Fatalf("next slot = %q, want %q", got, tt.want)
			}
		})
	}
}

// #413: recovery after eviction must honour the slot the user picked, not jump
// to the top of the AIOStreams order, and must continue from the picked slot in
// that order when the picked slot can't be resolved.
func TestRecoverPlaySessionAfterEvictionFollowsAIOStreamsOrder(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	key := StreamSlotKey{StreamID: "stream_test", ContentType: "series", ID: "tt0182576:24:2"}
	stream := &auth.Stream{Token: "tok", FilterSortingMode: "aiostreams"}

	tests := []struct {
		name      string
		order     []int
		broken    int // slot whose candidate has no release (unresolvable); -1 for none
		requested int
		want      int
	}{
		{name: "requested slot ranked below a higher index", order: []int{5, 1, 3, 4, 2}, broken: -1, requested: 2, want: 2},
		{name: "unresolvable requested slot continues in posted order", order: []int{5, 1, 2, 4, 3}, broken: 2, requested: 2, want: 4},
		// Slot 2 is a real candidate but not in the posted order; slot 1 ranks
		// first even though slot 5 is the first index above the requested one.
		{name: "requested slot outside the order starts from the top", order: []int{1, 5, 3}, broken: -1, requested: 2, want: 1},
		{name: "requested slot past the list starts from the top", order: []int{5, 1, 3}, broken: -1, requested: 9, want: 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager := session.NewManager(nil, time.Minute)
			t.Cleanup(manager.Shutdown)
			server := &Server{config: &config.Config{}, sessionManager: manager}

			order := make([]string, 0, len(tt.order))
			for _, idx := range tt.order {
				order = append(order, key.SlotPath(idx))
			}
			manager.SetStreamFailoverOrder(stream.Token, key.CacheKey(), order)

			list := &playlistResult{Params: &query.SearchParams{ContentType: key.ContentType, ID: key.ID}}
			for i := 0; i < 6; i++ {
				cand := triage.Candidate{Release: &release.Release{Link: fmt.Sprintf("https://example.invalid/%d", i)}}
				if i == tt.broken {
					cand = triage.Candidate{}
				}
				list.Candidates = append(list.Candidates, cand)
			}
			server.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{result: list, until: time.Now().Add(time.Minute)})

			sess, recoveredID, err := server.recoverPlaySessionAfterEviction(context.Background(), key.SlotPath(tt.requested), stream)
			if err != nil {
				t.Fatalf("recoverPlaySessionAfterEviction returned error: %v", err)
			}
			if want := key.SlotPath(tt.want); recoveredID != want || sess == nil || sess.ID != want {
				t.Fatalf("recovered %q, want %q", recoveredID, want)
			}
		})
	}
}

func TestApplyReportedBadReleaseToCachesMarksCachedReleaseUnavailable(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	server := &Server{sessionManager: manager}
	key := StreamSlotKey{StreamID: "stream_test", ContentType: "series", ID: "tt123:1:4"}
	failedDetailsURL := "https://example.invalid/details/failed"
	otherDetailsURL := "https://example.invalid/details/other"

	server.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{
		result: &playlistResult{
			Candidates: []triage.Candidate{
				{Release: &release.Release{Title: "failed", DetailsURL: failedDetailsURL}},
				{Release: &release.Release{Title: "other", DetailsURL: otherDetailsURL}},
			},
			CachedAvailable: map[string]bool{
				failedDetailsURL: true,
				otherDetailsURL:  true,
			},
			UnavailableDetailsURLs: map[string]bool{},
		},
		until: time.Now().Add(time.Minute),
	})
	server.rawSearchCache.Store(key.StreamID+":"+key.ContentType+":"+key.ID, &rawSearchCacheEntry{
		raw: &rawSearchResult{
			Params: &query.SearchParams{ContentType: key.ContentType, ID: key.ID},
			IndexerReleases: []*release.Release{
				{Title: "failed", DetailsURL: failedDetailsURL, Available: &availTrue},
				{Title: "other", DetailsURL: otherDetailsURL, Available: &availTrue},
			},
			Avail: &AvailContext{
				ByDetailsURL: map[string]*availnzb.ReleaseWithStatus{
					failedDetailsURL: {
						Release:   &release.Release{Title: "failed", DetailsURL: failedDetailsURL, Available: &availTrue},
						Available: true,
					},
				},
				AvailableByDetailsURL: map[string]bool{
					failedDetailsURL: true,
					otherDetailsURL:  true,
				},
				UnavailableByDetailsURL: map[string]bool{},
				Result: &availnzb.ReleasesResult{
					Releases: []*availnzb.ReleaseWithStatus{
						{
							Release:   &release.Release{Title: "failed", DetailsURL: failedDetailsURL, Available: &availTrue},
							Available: true,
						},
					},
				},
			},
		},
		until: time.Now().Add(time.Minute),
	})

	failedSess := &session.Session{ID: key.SlotPath(0)}
	failedSess.SetRelease(&release.Release{DetailsURL: failedDetailsURL})
	server.applyReportedBadReleaseToCaches(failedSess, availnzb.SentOutcome(false), true, false)

	cachedPlaylistValue, ok := server.playlistCache.Load(key.CacheKey())
	if !ok {
		t.Fatalf("expected playlist cache entry to remain available")
	}
	cachedPlaylist := cachedPlaylistValue.(*playlistCacheEntry).result
	if len(cachedPlaylist.Candidates) != 1 || cachedPlaylist.Candidates[0].Release == nil || cachedPlaylist.Candidates[0].Release.DetailsURL != otherDetailsURL {
		t.Fatalf("expected failed release to be removed from cached playlist, got %#v", cachedPlaylist.Candidates)
	}
	if len(cachedPlaylist.SlotPaths) != 1 || cachedPlaylist.SlotPaths[0] != key.SlotPath(1) {
		t.Fatalf("expected cached playlist slot paths to preserve original fallback order, got %#v", cachedPlaylist.SlotPaths)
	}
	if nextID := server.deriveNextSlotIDFromPlaylist(key.SlotPath(0), key, 0, cachedPlaylist, nil); nextID != key.SlotPath(1) {
		t.Fatalf("expected failover to advance to the next original slot after cache update, got %q", nextID)
	}
	if cachedPlaylist.FirstIsAvailGood != true {
		t.Fatalf("expected first remaining candidate to stay avail-good")
	}
	if !cachedPlaylist.UnavailableDetailsURLs[failedDetailsURL] {
		t.Fatalf("expected failed release to be marked unavailable in cached playlist")
	}
	if cachedPlaylist.CachedAvailable[failedDetailsURL] {
		t.Fatalf("expected failed release to be removed from cached available set")
	}

	cachedRawValue, ok := server.rawSearchCache.Load(key.StreamID + ":" + key.ContentType + ":" + key.ID)
	if !ok {
		t.Fatalf("expected raw search cache entry to remain available")
	}
	cachedRaw := cachedRawValue.(*rawSearchCacheEntry).raw
	if !cachedRaw.Avail.UnavailableByDetailsURL[failedDetailsURL] {
		t.Fatalf("expected raw avail context to mark failed release unavailable")
	}
	if cachedRaw.Avail.AvailableByDetailsURL[failedDetailsURL] {
		t.Fatalf("expected raw avail context to remove failed release from available set")
	}
	if rel := cachedRaw.Avail.ByDetailsURL[failedDetailsURL]; rel == nil || rel.Available {
		t.Fatalf("expected raw avail cache entry to be marked unavailable, got %#v", rel)
	}
	if cachedRaw.IndexerReleases[0].Available == nil || *cachedRaw.IndexerReleases[0].Available {
		t.Fatalf("expected cached raw indexer release to be marked unavailable")
	}
}

func TestRecoverPlaySessionAfterEvictionStartsFromFirstSlot(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	server := &Server{config: &config.Config{}, sessionManager: manager}
	key := StreamSlotKey{StreamID: "stream_test", ContentType: "movie", ID: "tt123"}

	server.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{
		result: &playlistResult{
			Candidates: []triage.Candidate{
				{Release: &release.Release{Link: "https://example.invalid/0"}},
				{Release: &release.Release{Link: "https://example.invalid/1"}},
			},
			Params: &query.SearchParams{ContentType: key.ContentType, ID: key.ID},
		},
		until: time.Now().Add(time.Minute),
	})

	sess, recoveredID, err := server.recoverPlaySessionAfterEviction(context.Background(), key.SlotPath(3), nil)
	if err != nil {
		t.Fatalf("recoverPlaySessionAfterEviction returned error: %v", err)
	}
	if recoveredID != key.SlotPath(0) {
		t.Fatalf("recoveredID = %q, want %q", recoveredID, key.SlotPath(0))
	}
	if sess == nil || sess.ID != key.SlotPath(0) {
		t.Fatalf("recovered session = %#v, want id %q", sess, key.SlotPath(0))
	}
}

func TestForceDisconnectRedirectsToErrorVideo(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://localhost:11470/play/test", nil)
	forceDisconnect(recorder, req, "http://localhost:11470/", false)
	response := recorder.Result()

	if response.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusTemporaryRedirect)
	}
	if got := response.Header.Get("Location"); got != "http://localhost:11470/error/failure.mp4" {
		t.Fatalf("Location = %q, want %q", got, "http://localhost:11470/error/failure.mp4")
	}
	if got := response.Header.Get("Connection"); got != "close" {
		t.Fatalf("Connection = %q, want %q", got, "close")
	}
	if got := response.Header.Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
		t.Fatalf("Cache-Control = %q, want %q", got, "no-cache, no-store, must-revalidate")
	}

	recorderMuted := httptest.NewRecorder()
	forceDisconnect(recorderMuted, req, "http://localhost:11470/", true)
	responseMuted := recorderMuted.Result()
	if got := responseMuted.Header.Get("Location"); got != "http://localhost:11470/error/failure_muted.mp4" {
		t.Fatalf("Muted Location = %q, want %q", got, "http://localhost:11470/error/failure_muted.mp4")
	}
}

func TestFailPlaybackAnswersDirectSessionsWithAnErrorStatus(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	// A direct-play session's consumer needs a status code, not the error video.
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://localhost:11470/play/direct-1", nil)
	directSess := &session.Session{ID: "direct-1", ContentType: "direct"}
	failPlayback(recorder, req, directSess, "http://localhost:11470/", false, errors.New("compressed 7z archive"))
	response := recorder.Result()
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusBadGateway)
	}
	body, _ := io.ReadAll(response.Body)
	if !strings.Contains(string(body), "compressed 7z archive") {
		t.Fatalf("body should carry the cause, got %q", string(body))
	}

	// A Stremio session keeps the error-video redirect.
	recorder = httptest.NewRecorder()
	stremioSess := &session.Session{ID: "movie-1", ContentType: "movie"}
	failPlayback(recorder, req, stremioSess, "http://localhost:11470/", false, errors.New("x"))
	if got := recorder.Result().StatusCode; got != http.StatusTemporaryRedirect {
		t.Fatalf("stremio status = %d, want %d", got, http.StatusTemporaryRedirect)
	}

	// No session at hand (evicted) defaults to the video, never to a guess.
	recorder = httptest.NewRecorder()
	failPlayback(recorder, req, nil, "http://localhost:11470/", false, nil)
	if got := recorder.Result().StatusCode; got != http.StatusTemporaryRedirect {
		t.Fatalf("nil-session status = %d, want %d", got, http.StatusTemporaryRedirect)
	}
}

func TestClassifyPlaybackStartupErrWrapsOwnTimeout(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()

	err := playback.ClassifyStartupErr("probe", 5*time.Second, ctx, context.DeadlineExceeded)
	if !errors.Is(err, ErrPlaybackStartupTimeout) {
		t.Fatalf("expected startup timeout error, got %v", err)
	}
	if isPlayPrepareCancellation(err) {
		t.Fatalf("startup timeout should trigger failover, got cancellation classification for %v", err)
	}
}

func TestClassifyPlaybackStartupErrKeepsProvenMissingArticleVerdict(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()

	// The field shape from the logs: the STAT sweep proves a 430 but the verdict
	// lands after the startup budget expired. The 430 must survive as-is — once
	// wrapped as a timeout it reads "may be temporary", records no durable bad
	// verdict, and the dead release is re-tried at full budget on every play.
	statVerdict := fmt.Errorf("archive volume part20.rar segment unavailable: %w", playback.ErrFirstSegmentUnavailable)
	err := playback.ClassifyStartupErr("probe", 5*time.Second, ctx, statVerdict)
	if !errors.Is(err, ErrFirstSegmentUnavailable) {
		t.Fatalf("expected the missing-article verdict to pass through, got %v", err)
	}
	if errors.Is(err, ErrPlaybackStartupTimeout) {
		t.Fatalf("a proven 430 was rebranded as a startup timeout: %v", err)
	}
	if !conclusiveBadRelease(err) {
		t.Fatalf("a proven 430 after the deadline must stay a conclusive bad-release verdict, got %v", err)
	}
}

func TestClassifyPlaybackStartupErrPreservesParentCancellation(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := playback.ClassifyStartupErr("open", 5*time.Second, ctx, context.Canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
	if !isPlayPrepareCancellation(err) {
		t.Fatalf("expected canceled prepare error to stay classified as cancellation, got %v", err)
	}
}

func TestIsIndexerLimitErr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "download limit", err: errors.New("failed to lazy download NZB: download limit reached for Easynews"), want: true},
		{name: "api limit", err: errors.New("API limit reached for NZBPlanet"), want: true},
		{name: "request limit", err: errors.New("NzbPlanet request limit reached (code 429): daily quota exhausted"), want: true},
		{
			name: "wrapped rate limit sentinel",
			err:  fmt.Errorf("failed to lazy download NZB: %w", fmt.Errorf("Treasuremaps NZB download returned status 429: %w", indexer.ErrRateLimited)),
			want: true,
		},
		{
			name: "bare 429 text with the wrap chain flattened",
			err:  errors.New("failed to lazy download NZB: Treasuremaps NZB download returned status 429"),
			want: true,
		},
		{name: "segment unavailable", err: errors.New("segment unavailable: first segment not found (430)"), want: false},
		{name: "not found", err: errors.New("Treasuremaps NZB download returned status 404"), want: false},
		{name: "nil", err: nil, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isIndexerLimitErr(tt.err); got != tt.want {
				t.Fatalf("isIndexerLimitErr(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestRecoverPlaySessionAfterEvictionPrioritizesRequestedSlot(t *testing.T) {
	initFailoverTestLogger()
	t.Parallel()

	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	server := &Server{config: &config.Config{}, sessionManager: manager}
	key := StreamSlotKey{StreamID: "stream_test", ContentType: "movie", ID: "tt123"}

	server.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{
		result: &playlistResult{
			Candidates: []triage.Candidate{
				{Release: &release.Release{Link: "https://example.invalid/0"}},
				{Release: &release.Release{Link: "https://example.invalid/1"}},
				{Release: &release.Release{Link: "https://example.invalid/2"}},
			},
			Params: &query.SearchParams{ContentType: key.ContentType, ID: key.ID},
		},
		until: time.Now().Add(time.Minute),
	})

	// When slot index 1 is requested and is valid, recoverPlaySessionAfterEviction should try index 1 first.
	sess, recoveredID, err := server.recoverPlaySessionAfterEviction(context.Background(), key.SlotPath(1), nil)
	if err != nil {
		t.Fatalf("recoverPlaySessionAfterEviction returned error: %v", err)
	}
	if recoveredID != key.SlotPath(1) {
		t.Fatalf("recoveredID = %q, want %q", recoveredID, key.SlotPath(1))
	}
	if sess == nil || sess.ID != key.SlotPath(1) {
		t.Fatalf("recovered session = %#v, want id %q", sess, key.SlotPath(1))
	}
}
