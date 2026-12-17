package stremio

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/session"
)

// countingIndexer answers every search with two releases of the anime (a
// fallback for the first) and counts searches and NZB downloads: a blocked
// request must reach neither.
type countingIndexer struct {
	searches, downloads atomic.Int32
}

func (c *countingIndexer) Search(context.Context, indexer.SearchRequest) (*indexer.SearchResponse, error) {
	c.searches.Add(1)
	var items []indexer.Item
	for _, title := range []string{"A1001.1080p.BluRay.x264-GRP", "A1001.720p.WEB-DL.x264-OTHER"} {
		items = append(items, indexer.Item{
			Title: title, Link: "https://example.invalid/nzb/" + title, GUID: "https://example.invalid/" + title,
			Comments: "https://example.invalid/" + title, Size: 4 << 30, ActualIndexer: "Counting",
		})
	}
	return &indexer.SearchResponse{Channel: indexer.Channel{Items: items}}, nil
}
func (*countingIndexer) Name() string               { return "Counting" }
func (*countingIndexer) GetUsage() indexer.Usage    { return indexer.Usage{} }
func (*countingIndexer) Ping(context.Context) error { return nil }
func (c *countingIndexer) DownloadNZB(context.Context, string) ([]byte, error) {
	c.downloads.Add(1)
	return nil, io.ErrUnexpectedEOF
}

// tvdbRatingSource is a TVDB endpoint whose answer for series 4242 can change.
// onRating, when set (a func(context.Context)), runs at the start of a rating
// read with its context and may hold it open.
type tvdbRatingSource struct {
	url      string
	status   atomic.Int32
	body     atomic.Value // string
	onRating atomic.Value
}

func newTVDBRatingSource(t *testing.T, status int, body string) *tvdbRatingSource {
	t.Helper()
	src := &tvdbRatingSource{}
	src.set(status, body)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			_, _ = io.WriteString(w, `{"status":"success","data":{"token":"t"}}`)
		case "/series/4242/extended":
			if hold, _ := src.onRating.Load().(func(context.Context)); hold != nil {
				hold(r.Context())
			}
			if s := src.status.Load(); s != 0 {
				w.WriteHeader(int(s))
			}
			_, _ = io.WriteString(w, src.body.Load().(string))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	src.url = ts.URL
	return src
}

func (s *tvdbRatingSource) set(status int, body string) {
	s.status.Store(int32(status))
	s.body.Store(body)
}

func (s *tvdbRatingSource) client(t *testing.T, key string) *tvdb.Client {
	c := tvdb.NewClient(key, t.TempDir())
	c.BaseURL = s.url
	return c
}

const (
	tvdbPG = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-PG"}]}}`
	tvdbMA = `{"status":"success","data":{"id":4242,"contentRatings":[{"country":"usa","name":"TV-MA"}]}}`
)

// playbackServer is a server with kitsu:1001 (an anime film, Kitsu rating
// k.ageRating) mapped to TVDB series 4242 served by tv, the counting indexer,
// a session manager, and a capped profile with the anime sources given.
func playbackServer(t *testing.T, k *animeKitsu, tv *tvdbRatingSource, sources ...string) (*Server, *auth.Stream, *countingIndexer, *filmographyAPI) {
	t.Helper()
	logger.Init("ERROR")
	profile := capped13()
	profile.AnimeSources = sources
	srv, _, api := mappedServer(t, 1, k, profile)
	// The anime's TMDB record is movie 1, rated PG; there is no series 1.
	api.missing = map[string]bool{"tv/1": true}
	rows := []persistence.AnimeMapping{{KitsuID: 1001, IMDbID: "tt0000001", TMDBID: "1", TVDBID: "4242", EntryType: "Movie"}}
	if err := mappingStoreForTest(t).Replace(rows, time.Now()); err != nil {
		t.Fatal(err)
	}
	srv.tvdbClient = tv.client(t, "key-a")
	idx := &countingIndexer{}
	srv.indexer = idx
	srv.uniqueIndexerHits = make(map[string]int64)
	srv.config.MovieSearchQueries = []config.SearchQueryConfig{config.DefaultMoviePlan("Movie")}
	srv.config.SeriesSearchQueries = []config.SearchQueryConfig{config.DefaultTVPlan("TV")}
	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	srv.sessionManager = manager
	// What /play admits is played: it fetches the NZB (counted, and refused).
	srv.playback = &playback.Service{Sessions: manager, StartupTimeout: func() time.Duration { return time.Second }}
	stream := &auth.Stream{Username: "kids", MetadataProfileName: "Default", MovieSearchQueries: []string{"Movie"}, SeriesSearchQueries: []string{"TV"}}
	return srv, stream, idx, api
}

// streamRequest runs /stream/anime/kitsu:1001.json through the public handler
// and returns the number of streams it answered with.
func streamRequest(t *testing.T, srv *Server, stream *auth.Stream) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/stream/anime/kitsu:1001.json", nil)
	req = req.WithContext(auth.ContextWithStream(req.Context(), stream))
	rec := httptest.NewRecorder()
	srv.handleStream(rec, req, stream)
	if rec.Code != http.StatusOK {
		t.Fatalf("/stream status %d", rec.Code)
	}
	return strings.Count(rec.Body.String(), `"url"`)
}

// metaAnswered runs /meta/anime/kitsu:1001.json through the public handler
// and reports whether it served the page.
func metaAnswered(t *testing.T, srv *Server) bool {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.handleMeta(rec, streamTestRequest(http.MethodGet, "/meta/anime/kitsu:1001.json"))
	return rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"kitsu:1001"`)
}

// /stream and /meta decide an anime alike, through the public handlers: a
// title one serves the other serves, and one blocked (restricted, unrated,
// unavailable, or a provider failure) reaches no indexer.
func TestStreamAndMetaHandlersShareTheAnimeDecision(t *testing.T) {
	cases := []struct {
		name     string
		sources  []string
		status   int
		body     string
		kitsu    string
		kitsu404 bool
		allowed  bool
	}{
		{name: "TVDB first: TV-PG and Kitsu G play", sources: []string{"tvdb", "kitsu"}, body: tvdbPG, allowed: true},
		{name: "TVDB first: TV-MA is restricted", sources: []string{"tvdb", "kitsu"}, body: tvdbMA},
		{name: "TVDB first: Kitsu's R18 still restricts", sources: []string{"tvdb", "kitsu"}, body: tvdbPG, kitsu: "R18"},
		{name: "TVDB first: no ratings is unrated", sources: []string{"tvdb", "kitsu"}, body: `{"status":"success","data":{"id":4242,"contentRatings":[]}}`},
		{name: "TVDB first: a failed read blocks", sources: []string{"tvdb", "kitsu"}, status: http.StatusInternalServerError},
		{name: "TVDB first: 404 falls back to Kitsu", sources: []string{"tvdb", "kitsu"}, status: http.StatusNotFound, allowed: true},
		{name: "TVDB only: 404 is unavailable", sources: []string{"tvdb"}, status: http.StatusNotFound},
		{name: "TVDB only: Kitsu is not asked", sources: []string{"tvdb"}, body: tvdbPG, kitsu: "R18", allowed: true},
		{name: "Kitsu first: Kitsu's R18 is restricted", sources: []string{"kitsu", "tvdb"}, body: tvdbPG, kitsu: "R18"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, stream, idx, _ := playbackServer(t, &animeKitsu{ageRating: tc.kitsu, notFound: tc.kitsu404}, newTVDBRatingSource(t, tc.status, tc.body), tc.sources...)
			streamRequest(t, srv, stream)
			if searched := idx.searches.Load() > 0; searched != tc.allowed {
				t.Fatalf("%d indexer searches, want allowed=%v", idx.searches.Load(), tc.allowed)
			}
			if page := metaAnswered(t, srv); page != tc.allowed {
				t.Fatalf("page served=%v, playback allowed=%v", page, tc.allowed)
			}
		})
	}
}

// playRequest runs /play/<slot 0 of kitsu:1001> through the public handler.
func playRequest(t *testing.T, srv *Server, stream *auth.Stream) int {
	t.Helper()
	slot := StreamSlotKey{StreamID: streamID(stream), ContentType: "anime", ID: "kitsu:1001"}.SlotPath(0)
	req := httptest.NewRequest(http.MethodGet, "/play/"+slot, nil)
	req = req.WithContext(auth.ContextWithStream(req.Context(), stream))
	rec := httptest.NewRecorder()
	srv.handlePlay(rec, req, stream)
	return rec.Code
}

// What a TVDB source allowed stops authorizing playback once that source is
// retired: the playlist /stream cached, the search behind it and the session
// /play opened from it are all of the old epoch. Under the new source (B,
// rating TV-MA) /play is blocked with no indexer search and no NZB download;
// when the old source returns (A again) it is a new epoch, so the title is
// certified and searched afresh rather than served from what A answered before.
func TestPlayHandlerRefusesRetiredAuthorization(t *testing.T) {
	tv := newTVDBRatingSource(t, 0, tvdbPG)
	srv, stream, idx, _ := playbackServer(t, &animeKitsu{}, tv, "tvdb", "kitsu")
	reload := func(key string) {
		srv.Reload(&ServerOptions{Config: srv.config, Indexer: idx, TMDBClient: srv.tmdbClient, TVDBClient: tv.client(t, key)})
	}
	// The epoch is the one this server first certified under.
	srv.runtimeEpoch()

	if n := streamRequest(t, srv, stream); n == 0 || idx.searches.Load() == 0 {
		t.Fatalf("source A: %d streams, %d searches; want the title to play", n, idx.searches.Load())
	}
	// A session opened under A (what a first /play does).
	key := StreamSlotKey{StreamID: streamID(stream), ContentType: "anime", ID: "kitsu:1001"}
	if _, err := srv.resolveStreamSlot(context.Background(), key, 0, stream); err != nil {
		t.Fatalf("session under A: %v", err)
	}

	tv.set(0, tvdbMA)
	reload("key-b")
	idx.searches.Store(0)
	// The playlist /stream cached is not offered either (Jellyfin consults it).
	if _, ok := srv.PlaylistCached(stream, "anime", "kitsu:1001"); ok {
		t.Fatal("PlaylistCached offered the playlist source A allowed")
	}
	if code := playRequest(t, srv, stream); code == http.StatusOK || code == http.StatusPartialContent {
		t.Fatalf("/play under B answered %d", code)
	}
	if s, d := idx.searches.Load(), idx.downloads.Load(); s != 0 || d != 0 {
		t.Fatalf("/play under B: %d searches, %d NZB downloads; want none", s, d)
	}
	if n := streamRequest(t, srv, stream); n != 0 || idx.searches.Load() != 0 {
		t.Fatalf("/stream under B: %d streams, %d searches; want none", n, idx.searches.Load())
	}

	tv.set(0, tvdbPG)
	reload("key-a")
	if n := streamRequest(t, srv, stream); n == 0 || idx.searches.Load() == 0 {
		t.Fatalf("A again: %d streams, %d searches; want a fresh certification and search", n, idx.searches.Load())
	}
}

// A session is the last thing playback authorizes: a playlist certified in an
// epoch that has since been retired opens none, whichever path hands it over.
func TestSlotSessionNeedsACurrentCertification(t *testing.T) {
	tv := newTVDBRatingSource(t, 0, tvdbPG)
	srv, stream, idx, _ := playbackServer(t, &animeKitsu{}, tv, "tvdb", "kitsu")
	key := StreamSlotKey{StreamID: streamID(stream), ContentType: "anime", ID: "kitsu:1001"}
	list, err := srv.buildPlaylist(context.Background(), key, false, stream)
	if err != nil || list == nil || len(list.Candidates) == 0 {
		t.Fatalf("playlist under A: %v", err)
	}
	srv.Reload(&ServerOptions{Config: srv.config, Indexer: idx, TMDBClient: srv.tmdbClient, TVDBClient: tv.client(t, "key-b")})
	if sess, err := srv.resolveStreamSlotFromPlaylist(key, 0, list, stream); err == nil || sess != nil {
		t.Fatalf("session from a retired playlist: %v, %v", sess, err)
	}
	if srv.sessionManager.PeekSession(key.SlotPath(0)) != nil {
		t.Fatal("a session was created")
	}
}
