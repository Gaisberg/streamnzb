package stremio

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/media/ffprobe"
	"streamnzb/pkg/playback"
	"streamnzb/pkg/search/ranking"
	"streamnzb/pkg/search/triage"
	"streamnzb/pkg/services/availnzb"
	"streamnzb/pkg/services/metadata/animelists"
	"streamnzb/pkg/services/metadata/cinemeta"
	"streamnzb/pkg/services/metadata/kitsu"
	"streamnzb/pkg/services/metadata/mdblist"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/seadex"
	"streamnzb/pkg/services/metadata/simkl"
	"streamnzb/pkg/services/metadata/tmdb"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/services/metadata/tvmaze"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/validation"
)

var (
	availTrue  = true
	availFalse = false
)

type Server struct {
	mu                   sync.RWMutex
	availStatsMu         sync.RWMutex
	manifest             *Manifest
	version              string
	baseURL              string
	config               *config.Config
	indexer              indexer.Indexer
	queryCache           *indexer.QueryCache
	validator            *validation.Checker
	sessionManager       *session.Manager
	triageService        *triage.Service
	rankingService       *ranking.Service
	availClient          *availnzb.Client
	availReporter        *availnzb.Reporter
	availNZBIndexerHosts map[string]string
	tmdbClient           *tmdb.Client
	tvdbClient           *tvdb.Client
	simklClients         *simkl.Registry
	mdblistClients       *mdblist.Registry
	kitsuClient          *kitsu.Client
	tvmazeClient         *tvmaze.Client
	animeLists           *animelists.Store
	seadexClient         *seadex.Client
	cinemetaClient       *cinemeta.Client
	// overlayCache remembers which titles the profile's poster overlay
	// service actually has artwork for.
	overlayCache  *metacache.Cache
	streamManager *auth.StreamManager
	// Caches and registries keyed by something other than a session. Anything
	// that *is* per-session lives on the session itself (see once_keys.go):
	// session IDs are reused slot paths, so a map out here needed a goroutine
	// parked on Done() to forget each entry before the slot came back.
	playlistCache    sync.Map         // cache key → *playlistCacheEntry
	rawSearchCache   sync.Map         // raw key → *rawSearchCacheEntry
	nextReleaseIndex sync.Map         // streamToken|key.CacheKey() → *nextReleaseCursor; tracks manual "next" progression
	preloadCancels   sync.Map         // StreamSlotKey.CacheKey() → *preloadCancelEntry; cancels the in-flight preload sweep when real playback starts
	clientPlayback   clientPlaybacks  // client-reported playback attempts (see client_scrobble.go)
	scrobbleLanes    scrobbleLanes    // scrobble sends, in order per target, stream and title
	scrobbleSends    pendingScrobbles // scrobble requests queued or in flight, and what may still make one (drainScrobbles)
	webHandler       http.Handler
	apiHandler       http.Handler
	playback         *playback.Service
	attemptRecorder  *persistence.StateManager
	// arrNotifier tells Radarr/Sonarr to rescan when an imported release
	// goes bad; built on first use from Config.ArrNotify.
	arrNotifier       *arrNotifier
	arrNotifyOnce     sync.Once
	onAttemptRecorded func()
	availIndexerStats map[string]AvailIndexerStats
	uniqueIndexerHits map[string]int64
	grabIndexerStats  map[string]GrabIndexerStats

	// stopCh is closed by Shutdown to stop the background sweeps. It is only
	// created by NewServer: tests build bare Servers, and those have no
	// goroutines to stop.
	stopCh   chan struct{}
	stopOnce sync.Once

	// certs answers a title's certification for the requests that must not
	// list one they cannot vouch for. It is the Server's own, not a part of
	// the runtime Reload replaces, so it survives a reload that keeps the TMDB
	// source (certification_authority.go).
	certs certAuthority

	// filmographyStage, when set (tests only), runs at the named points of a
	// filmography ("certified", "identified", "complete") on the worker that reached them.
	filmographyStage func(stage string)

	// beforeSessionStartup, when set (tests only), runs just before a play
	// request registers its startup on sess.
	beforeSessionStartup func(sess *session.Session)
}

// AvailIndexerStats stores per-indexer availability outcomes aggregated from
// playlist processing: AvailableReturned counts releases returned as available,
// and Discarded counts releases discarded as unavailable.
type AvailIndexerStats struct {
	AvailableReturned int64
	Discarded         int64
}

// GrabIndexerStats stores per-indexer grab outcomes: Successful counts NZBs
// grabbed from the indexer that went on to play, Failed counts those that
// never reached a playable candidate. A play that ended before the good
// threshold is inconclusive and lands in neither.
//
// UniqueSuccessful is the subset of Successful whose release no other indexer
// carried — content that was both exclusive to this indexer and usable, which
// is the pairing that decides whether a paid subscription is worth its price.
type GrabIndexerStats struct {
	Successful       int64
	Failed           int64
	UniqueSuccessful int64
}

const FailoverOrderPath = "/failover_order"

type ServerOptions struct {
	Config               *config.Config
	BaseURL              string
	Port                 int
	Indexer              indexer.Indexer
	QueryCache           *indexer.QueryCache
	Validator            *validation.Checker
	SessionManager       *session.Manager
	TriageService        *triage.Service
	AvailClient          *availnzb.Client
	AvailNZBIndexerHosts map[string]string
	TMDBClient           *tmdb.Client
	TVDBClient           *tvdb.Client
	SimklClients         *simkl.Registry
	MDBListClients       *mdblist.Registry
	StreamManager        *auth.StreamManager
	Version              string
	AttemptRecorder      *persistence.StateManager
}

func NewServer(opts *ServerOptions) (*Server, error) {
	if opts == nil {
		return nil, fmt.Errorf("ServerOptions is required")
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	availNZBMode := ""
	if opts.Config != nil {
		availNZBMode = config.NormalizeAvailNZBMode(opts.Config.AvailNZBMode)
	}
	var resolvedAvailClient *availnzb.Client
	if availNZBMode != "off" {
		resolvedAvailClient = opts.AvailClient
	}
	var availReporter *availnzb.Reporter
	if resolvedAvailClient != nil {
		availReporter = availnzb.NewReporter(resolvedAvailClient, opts.Validator)
	}
	s := &Server{
		manifest:             NewManifest(version),
		version:              version,
		baseURL:              opts.BaseURL,
		config:               opts.Config,
		indexer:              opts.Indexer,
		queryCache:           opts.QueryCache,
		validator:            opts.Validator,
		sessionManager:       opts.SessionManager,
		triageService:        opts.TriageService,
		rankingService:       newRankingService(opts.Config),
		availClient:          resolvedAvailClient,
		availReporter:        availReporter,
		availNZBIndexerHosts: opts.AvailNZBIndexerHosts,
		tmdbClient:           opts.TMDBClient,
		tvdbClient:           opts.TVDBClient,
		simklClients:         opts.SimklClients,
		mdblistClients:       opts.MDBListClients,
		kitsuClient:          kitsu.NewClientWithCache(nil, metacache.New(opts.AttemptRecorder.MetadataCacheStore(), "kitsu")),
		tvmazeClient:         tvmaze.NewClient(nil, metacache.New(opts.AttemptRecorder.MetadataCacheStore(), "tvmaze")),
		animeLists:           animelists.GetStore(opts.AttemptRecorder.AnimeMappingStore()),
		seadexClient:         seadex.NewClientWithCache(nil, metacache.New(opts.AttemptRecorder.MetadataCacheStore(), "seadex")),
		cinemetaClient:       cinemeta.NewClientWithCache(nil, metacache.New(opts.AttemptRecorder.MetadataCacheStore(), "cinemeta")),
		overlayCache:         metacache.New(opts.AttemptRecorder.MetadataCacheStore(), "posteroverlay"),
		streamManager:        opts.StreamManager,
		attemptRecorder:      opts.AttemptRecorder,
		availIndexerStats:    make(map[string]AvailIndexerStats),
		uniqueIndexerHits:    make(map[string]int64),
		grabIndexerStats:     make(map[string]GrabIndexerStats),
		stopCh:               make(chan struct{}),
	}

	playbackSvc := &playback.Service{
		Sessions:                   opts.SessionManager,
		FFprobePath:                s.effectiveFFprobePath,
		StartupTimeout:             s.playbackStartupTimeout,
		PreloadArticleCensus:       s.preloadArticleCensus,
		AllowLargestDirectFallback: allowLargestDirectFallbackForSession,
		SaveToLibrary:              s.saveSessionToLibrary,
		NotePendingLibrarySave:     s.notePendingLibrarySave,
	}
	if opts.Validator != nil {
		playbackSvc.Validator = opts.Validator
	}
	s.playback = playbackSvc

	if err := s.CheckPort(opts.Port); err != nil {
		return nil, err
	}

	go func() {
		customPath := ""
		if opts.Config != nil {
			customPath = opts.Config.EffectiveFFprobePath()
		}
		if _, err := ffprobe.EnsureFFprobe(context.Background(), customPath); err != nil {
			// Warn, not Debug: playback survives without ffprobe, but the
			// measured tier — stream capability badges, .Probed template
			// fields, probed.* rules — stays silently empty, and this line is
			// the only place the operator learns why.
			logger.Warn("ffprobe is unavailable and could not be downloaded; measured capabilities (badges, probed.* rules) will stay empty", "err", err)
		}
	}()

	s.certs.setSource(opts.TMDBClient, opts.TVDBClient)

	// Started once the constructor can no longer fail, so a rejected port does
	// not leave goroutines behind on a Server nobody holds.
	go s.searchCacheJanitor()
	s.startLibraryFreshnessSweeper()

	return s, nil
}

func (s *Server) CheckPort(port int) error {
	address := fmt.Sprintf(":%d", port)
	ln, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("addon port %d listen check failed: %w", port, err)
	}
	ln.Close()
	return nil
}

func (s *Server) SetWebHandler(h http.Handler) {
	s.webHandler = h
}

func (s *Server) SetAPIHandler(h http.Handler) {
	s.apiHandler = h
}

// clearSyncMap removes every entry from m and reports how many there were.
func clearSyncMap(m *sync.Map) int {
	cleared := 0
	m.Range(func(key, _ interface{}) bool {
		m.Delete(key)
		cleared++
		return true
	})
	return cleared
}

// Shutdown stops the server's background sweeps and client playback
// tracking, and gives the scrobbles already decided a bounded drain to go out
// (drainScrobbles). Safe on a Server that was never started through
// NewServer, and safe to call more than once.
func (s *Server) Shutdown() {
	s.stopOnce.Do(func() {
		s.certs.close()
		if s.stopCh != nil {
			close(s.stopCh)
		}
		s.drainScrobbles()
	})
}

func (s *Server) ClearSearchCaches() {
	rt := s.runtime()
	playlists := clearSyncMap(&s.playlistCache)
	raw := clearSyncMap(&s.rawSearchCache)
	clearSyncMap(&s.nextReleaseIndex)
	if rt.queryCache != nil {
		rt.queryCache.Clear()
	}
	// Empty caches clear silently — debounced profile auto-saves would
	// otherwise log this on every keystroke pause.
	if playlists+raw > 0 {
		logger.Info("Search caches cleared", "raw", raw, "playlists", playlists)
	}
}

// ClearPlaylistCaches clears only the playlist (filtered/sorted) cache while
// keeping the raw indexer search results cache intact. Use this when only
// filtering/sorting configuration changes (e.g. filter profiles, stream
// filter_sorting_mode) so subsequent requests reuse the cached indexer results
// and only re-run the cheap filter/sort step.
func (s *Server) ClearPlaylistCaches() {
	playlists := clearSyncMap(&s.playlistCache)
	clearSyncMap(&s.nextReleaseIndex)
	if playlists > 0 {
		logger.Info("Playlist caches cleared (raw search cache preserved)", "playlists", playlists)
	}
}

// SetOnAttemptRecorded sets a callback invoked after each NZB attempt is recorded (e.g. to broadcast to WS clients).
func (s *Server) SetOnAttemptRecorded(f func()) {
	s.onAttemptRecorded = f
}

func (s *Server) Version() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.version != "" {
		return s.version
	}
	return "dev"
}

func (s *Server) addAvailIndexerStats(availableByIndexer, discardedByIndexer map[string]int) {
	if len(availableByIndexer) == 0 && len(discardedByIndexer) == 0 {
		return
	}
	s.availStatsMu.Lock()
	defer s.availStatsMu.Unlock()
	for name, n := range availableByIndexer {
		if strings.TrimSpace(name) == "" || n <= 0 {
			continue
		}
		curr := s.availIndexerStats[name]
		curr.AvailableReturned += int64(n)
		s.availIndexerStats[name] = curr
	}
	for name, n := range discardedByIndexer {
		if strings.TrimSpace(name) == "" || n <= 0 {
			continue
		}
		curr := s.availIndexerStats[name]
		curr.Discarded += int64(n)
		s.availIndexerStats[name] = curr
	}
}

func (s *Server) addUniqueIndexerHits(hitsByIndexer map[string]int) {
	if len(hitsByIndexer) == 0 {
		return
	}
	s.availStatsMu.Lock()
	defer s.availStatsMu.Unlock()
	if s.uniqueIndexerHits == nil {
		s.uniqueIndexerHits = make(map[string]int64)
	}
	for name, n := range hitsByIndexer {
		if strings.TrimSpace(name) == "" || n <= 0 {
			continue
		}
		s.uniqueIndexerHits[name] += int64(n)
	}
}

// addGrabIndexerOutcome scores one graded grab against the indexer it came
// from. Callers gate on the session so a slot contributes exactly one outcome
// however many times the player re-requests it.
func (s *Server) addGrabIndexerOutcome(name string, success, unique bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	s.availStatsMu.Lock()
	defer s.availStatsMu.Unlock()
	if s.grabIndexerStats == nil {
		s.grabIndexerStats = make(map[string]GrabIndexerStats)
	}
	curr := s.grabIndexerStats[name]
	if success {
		curr.Successful++
		if unique {
			curr.UniqueSuccessful++
		}
	} else {
		curr.Failed++
	}
	s.grabIndexerStats[name] = curr
}

// GetGrabIndexerStats returns a snapshot copy of grabIndexerStats keyed by
// indexer name. The copy is read under availStatsMu to avoid exposing internal
// mutable state to callers.
func (s *Server) GetGrabIndexerStats() map[string]GrabIndexerStats {
	s.availStatsMu.RLock()
	defer s.availStatsMu.RUnlock()
	out := make(map[string]GrabIndexerStats, len(s.grabIndexerStats))
	for k, v := range s.grabIndexerStats {
		out[k] = v
	}
	return out
}

// GetAvailIndexerStats returns a snapshot copy of availIndexerStats keyed by
// indexer name. The copy is read under availStatsMu to avoid exposing internal
// mutable state to callers.
func (s *Server) GetAvailIndexerStats() map[string]AvailIndexerStats {
	s.availStatsMu.RLock()
	defer s.availStatsMu.RUnlock()
	out := make(map[string]AvailIndexerStats, len(s.availIndexerStats))
	for k, v := range s.availIndexerStats {
		out[k] = v
	}
	return out
}

// GetUniqueIndexerHits returns a snapshot copy of uniqueIndexerHits keyed by
// indexer name. The copy is read under availStatsMu to avoid exposing internal
// mutable state to callers.
func (s *Server) GetUniqueIndexerHits() map[string]int64 {
	s.availStatsMu.RLock()
	defer s.availStatsMu.RUnlock()
	out := make(map[string]int64, len(s.uniqueIndexerHits))
	for k, v := range s.uniqueIndexerHits {
		out[k] = v
	}
	return out
}

func (s *Server) Reload(opts *ServerOptions) {
	if opts == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.config = opts.Config
	s.baseURL = opts.BaseURL
	s.indexer = opts.Indexer
	s.queryCache = opts.QueryCache
	s.validator = opts.Validator
	s.triageService = opts.TriageService
	reloadRankingService(s.rankingService, opts.Config)
	reloadMode := ""
	if opts.Config != nil {
		reloadMode = config.NormalizeAvailNZBMode(opts.Config.AvailNZBMode)
	}
	if reloadMode == "off" {
		s.availClient = nil
		s.availReporter = nil
	} else if opts.AvailClient != nil {
		// The backbones map lives on the client and only needs refreshing when
		// the client instance was rebuilt (heavy reload, new URL/key) — the
		// config-only reloads every profile auto-save triggers reuse the same
		// client and must not hit the AvailNZB API each time.
		refreshBackbones := s.availClient != opts.AvailClient
		s.availClient = opts.AvailClient
		s.availReporter = availnzb.NewReporter(opts.AvailClient, opts.Validator)
		if refreshBackbones {
			go func(client *availnzb.Client) {
				if err := client.RefreshBackbones(); err != nil {
					logger.Debug("AvailNZB backbones refresh", "source", "stremio_reload", "err", err)
				}
			}(opts.AvailClient)
		}
	} else {
		s.availClient = nil
		s.availReporter = nil
	}
	s.availNZBIndexerHosts = opts.AvailNZBIndexerHosts
	s.tmdbClient = opts.TMDBClient
	s.certs.setSource(opts.TMDBClient, opts.TVDBClient)
	s.tvdbClient = opts.TVDBClient
	s.simklClients = opts.SimklClients
	s.mdblistClients = opts.MDBListClients
	s.streamManager = opts.StreamManager
}

// reloadRankingService compiles the config's filter profiles. The service is
// reloaded in place rather than replaced, so playlist builds running
// concurrently keep reading a service that guards itself.
//
// A profile that fails to compile is logged and skipped, degrading to "no
// filtering" for streams bound to it rather than breaking startup.
func newRankingService(cfg *config.Config) *ranking.Service {
	svc := ranking.NewService()
	reloadRankingService(svc, cfg)
	return svc
}

func reloadRankingService(svc *ranking.Service, cfg *config.Config) {
	if svc == nil {
		return
	}
	for _, err := range svc.Reload(cfg) {
		logger.Warn("Filter profile failed to compile", "err", err)
	}
}
