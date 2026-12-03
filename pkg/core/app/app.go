package app

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/env"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/initialization"
	"streamnzb/pkg/search/triage"
	"streamnzb/pkg/services/availnzb"
	"streamnzb/pkg/services/metadata/mdblist"
	"streamnzb/pkg/services/metadata/metacache"
	"streamnzb/pkg/services/metadata/scrobble"
	"streamnzb/pkg/services/metadata/simkl"
	"streamnzb/pkg/services/metadata/tmdb"
	"streamnzb/pkg/services/metadata/tvdb"
	"streamnzb/pkg/usenet/nntp"
	"streamnzb/pkg/usenet/pool"
	"streamnzb/pkg/usenet/validation"
)

type BuildOpts struct {
	AvailNZBURL             string
	AvailNZBAPIKey          string
	TMDBAPIKey              string
	TVDBAPIKey              string
	SimklClientID           string
	MDBListClientID         string
	FallbackTMDBAPIKey      string
	FallbackTVDBAPIKey      string
	FallbackSimklClientID   string
	FallbackMDBListClientID string
	DataDir                 string
	SessionTTL              time.Duration
}

type Components struct {
	Config               *config.Config
	Indexer              indexer.Indexer
	QueryCache           *indexer.QueryCache
	ProviderPools        map[string]*nntp.ClientPool
	ProviderOrder        []string
	StreamingPools       []*nntp.ClientPool
	UsenetPool           *pool.Pool
	AvailNZBIndexerHosts map[string]string
	IndexerCaps          map[string]*indexer.Caps
	Validator            *validation.Checker
	Triage               *triage.Service
	AvailClient          *availnzb.Client
	TMDBClient           *tmdb.Client
	TVDBClient           *tvdb.Client
	SimklClients         *simkl.Registry
	MDBListClients       *mdblist.Registry
	SegmentCacheBudget   *pool.SegmentCacheBudget
}

type App struct {
	mu         sync.RWMutex
	components *Components
	opts       BuildOpts
}

func resolveDataDir(override, loadedPath string) string {
	dataDir := override
	if dataDir == "" {
		dataDir = filepath.Dir(loadedPath)
	}
	if dataDir == "" || dataDir == "." {
		dataDir, _ = filepath.Abs(".")
	}
	return dataDir
}

func New() *App {
	return &App{}
}

func (a *App) effectiveTMDBKey() string {
	if k := strings.TrimSpace(a.opts.TMDBAPIKey); k != "" {
		return k
	}
	return strings.TrimSpace(a.opts.FallbackTMDBAPIKey)
}

func (a *App) effectiveTVDBKey() string {
	if k := strings.TrimSpace(a.opts.TVDBAPIKey); k != "" {
		return k
	}
	return strings.TrimSpace(a.opts.FallbackTVDBAPIKey)
}

func (a *App) EffectiveTMDBKey() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.effectiveTMDBKey()
}

func (a *App) EffectiveTVDBKey() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.effectiveTVDBKey()
}

func (a *App) effectiveSimklClientID() string {
	if k := strings.TrimSpace(a.opts.SimklClientID); k != "" {
		return k
	}
	return strings.TrimSpace(a.opts.FallbackSimklClientID)
}

func (a *App) Build(cfg *config.Config, opts BuildOpts) (*Components, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.opts = opts

	comp, err := a.buildFull(cfg, opts)
	if err != nil {
		return nil, err
	}
	a.components = comp
	return comp, nil
}

func (a *App) SetAvailNZBAPIKey(apiKey string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	apiKey = strings.TrimSpace(apiKey)
	a.opts.AvailNZBAPIKey = apiKey
	if a.components != nil && a.components.AvailClient != nil {
		a.components.AvailClient.SetAPIKey(apiKey)
	}
}

const validationSampleSize = 5

// prefetchAvailNZBBackbones warms the provider-to-backbone map on the shared
// client. AvailNZB is opt-in, so an install that never enabled it must not be
// contacted here either — this prefetch was the one call that ran regardless of
// the mode, which is what made a fresh install look like it phones home. See
// issue #194.
func prefetchAvailNZBBackbones(cfg *config.Config, client *availnzb.Client) {
	if client == nil || config.NormalizeAvailNZBMode(cfg.AvailNZBMode) == "off" {
		return
	}
	go func() {
		if err := client.RefreshBackbones(); err != nil {
			logger.Debug("AvailNZB backbones refresh", "source", "app_build", "err", err)
		}
	}()
}

func (a *App) buildFull(cfg *config.Config, opts BuildOpts) (*Components, error) {
	env.SetRuntimeHeaders(cfg.IndexerQueryHeader, cfg.IndexerGrabHeader, cfg.ProviderHeader)
	base, err := initialization.BuildComponents(cfg)
	if err != nil {
		return nil, err
	}

	validator := validation.NewChecker(base.UsenetPool, validationSampleSize, 6)
	triageSvc := triage.NewService()
	// The client is always built so a reload can turn AvailNZB on without a
	// rebuild; whether anything goes out over it is the prefetch's call.
	availClient := availnzb.NewClient(opts.AvailNZBURL, opts.AvailNZBAPIKey)
	prefetchAvailNZBBackbones(cfg, availClient)
	dataDir := resolveDataDir(opts.DataDir, cfg.LoadedPath)
	// Display language is a per-call parameter on the shared clients, derived
	// from each stream's metadata profile — never client state.
	tmdbClient := tmdb.NewClientWithCache(a.effectiveTMDBKey(), metadataResponseCache(dataDir, "tmdb"))
	tvdbClient := tvdb.NewClientWithCache(a.effectiveTVDBKey(), dataDir, metadataResponseCache(dataDir, "tvdb"))
	// Accounts moved from one server-wide link to one per stream. Drop the old
	// links once, before any registry reads them, so nobody inherits an
	// account that was never theirs.
	scrobble.ResetLegacyLinks(dataDir, append(simkl.StateKeys(), mdblist.StateKeys()...)...)
	simklClients := a.simklRegistryFor(nil, dataDir)
	mdblistClients := a.mdblistRegistryFor(nil, dataDir)

	return &Components{
		Config:               base.Config,
		Indexer:              base.Indexer,
		QueryCache:           base.QueryCache,
		ProviderPools:        base.ProviderPools,
		ProviderOrder:        base.ProviderOrder,
		StreamingPools:       base.StreamingPools,
		UsenetPool:           base.UsenetPool,
		AvailNZBIndexerHosts: base.AvailNZBIndexerHosts,
		IndexerCaps:          base.IndexerCaps,
		Validator:            validator,
		Triage:               triageSvc,
		AvailClient:          availClient,
		TMDBClient:           tmdbClient,
		TVDBClient:           tvdbClient,
		SimklClients:         simklClients,
		MDBListClients:       mdblistClients,
		SegmentCacheBudget:   base.SegmentCacheBudget,
	}, nil
}

// simklRegistryFor keeps the existing Simkl registry across reloads whenever
// the effective client id is unchanged: it carries every stream's token mirror
// and cached watchlist, and Simkl's API terms punish clients that refetch an
// unchanged list — a debounced settings save must not cost one per stream.
func (a *App) simklRegistryFor(prev *simkl.Registry, dataDir string) *simkl.Registry {
	clientID := a.effectiveSimklClientID()
	if prev != nil && prev.ClientID() == clientID {
		return prev
	}
	return simkl.NewRegistry(clientID, dataDir)
}

func (a *App) effectiveMDBListClientID() string {
	if id := strings.TrimSpace(a.opts.MDBListClientID); id != "" {
		return id
	}
	return strings.TrimSpace(a.opts.FallbackMDBListClientID)
}

// mdblistRegistryFor keeps the existing MDBList registry across reloads
// whenever the effective client id is unchanged: it carries every stream's
// token mirror, and a rebuild mid-refresh would drop a renewed token the state
// store has not been told about yet.
func (a *App) mdblistRegistryFor(prev *mdblist.Registry, dataDir string) *mdblist.Registry {
	clientID := a.effectiveMDBListClientID()
	if prev != nil && prev.ClientID() == clientID {
		return prev
	}
	return mdblist.NewRegistry(clientID, dataDir)
}

// ReloadScope describes which runtime subsystems a config change invalidates.
// Each flag is independent so a reload rebuilds only what actually changed.
type ReloadScope struct {
	Indexers  bool
	Providers bool
	Proxy     bool
	// NFS is the library export's listener: host, port or on/off changed.
	NFS       bool
	Database  bool
	AddonPort bool
}

func (s ReloadScope) Any() bool {
	return s.Indexers || s.Providers || s.Proxy || s.NFS || s.Database || s.AddonPort
}

// ReloadScopeFull marks every rebuildable subsystem changed — used when there
// is no prior config to diff against. Database and AddonPort stay out of it on
// purpose: reopening the database and rebinding the listener are disruptive
// rather than merely expensive, so they only ever run off an observed change.
func ReloadScopeFull() ReloadScope {
	return ReloadScope{Indexers: true, Providers: true, Proxy: true}
}

func ConfigChanged(old, new_ *config.Config) ReloadScope {
	if old == nil || new_ == nil {
		return ReloadScopeFull()
	}

	return ReloadScope{
		// The global indexer proxy is a top-level field, but it is resolved
		// into every indexer client at build time (bootstrap falls back to it
		// when an indexer sets no proxy of its own). Diffing only the indexer
		// list would leave the running clients on their old transports until
		// a restart, so changing it counts as an indexer change.
		Indexers: !reflect.DeepEqual(config.RuntimeIndexers(old.Indexers), config.RuntimeIndexers(new_.Indexers)) ||
			old.IndexerProxyURL != new_.IndexerProxyURL,
		Providers: !reflect.DeepEqual(config.RuntimeProviders(old.Providers), config.RuntimeProviders(new_.Providers)),
		Proxy: old.ProxyHost != new_.ProxyHost ||
			old.ProxyPort != new_.ProxyPort ||
			old.ProxyEnabled != new_.ProxyEnabled ||
			old.ProxyAuthUser != new_.ProxyAuthUser ||
			old.ProxyAuthPass != new_.ProxyAuthPass,
		NFS: old.NFSEnabled != new_.NFSEnabled ||
			old.NFSHost != new_.NFSHost ||
			old.NFSPort != new_.NFSPort,
		Database: old.DatabaseDriver != new_.DatabaseDriver ||
			old.DatabaseURL != new_.DatabaseURL,
		AddonPort: old.AddonPort != new_.AddonPort,
	}
}

// metadataResponseCache builds the persistent L2-backed response cache for one
// metadata source. The persistence manager is a process singleton already
// opened by BuildComponents; if it is somehow unavailable the cache degrades to
// in-memory-only via a nil store.
func metadataResponseCache(dataDir, source string) *metacache.Cache {
	sm, err := persistence.GetManager(dataDir)
	if err != nil {
		return metacache.New(nil, source)
	}
	return metacache.New(sm.MetadataCacheStore(), source)
}

// refreshLightComponents applies the cheap per-reload swaps shared by every
// non-full reload path: config pointer, triage state, and metadata clients.
// Rebuilt clients only lose their in-memory L1 — the persistent response cache
// carries across reloads (and restarts).
func (a *App) refreshLightComponents(comp *Components, newCfg *config.Config) {
	comp.Config = newCfg
	comp.Triage = triage.NewService()
	dataDir := resolveDataDir(a.opts.DataDir, newCfg.LoadedPath)
	comp.TMDBClient = tmdb.NewClientWithCache(a.effectiveTMDBKey(), metadataResponseCache(dataDir, "tmdb"))
	comp.TVDBClient = tvdb.NewClientWithCache(a.effectiveTVDBKey(), dataDir, metadataResponseCache(dataDir, "tvdb"))
	comp.SimklClients = a.simklRegistryFor(comp.SimklClients, dataDir)
	comp.MDBListClients = a.mdblistRegistryFor(comp.MDBListClients, dataDir)
}

func (a *App) Reload(newCfg *config.Config) (*Components, ReloadScope, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.opts.TMDBAPIKey = strings.TrimSpace(newCfg.TMDBAPIKey)
	a.opts.TVDBAPIKey = strings.TrimSpace(newCfg.TVDBAPIKey)
	a.opts.SimklClientID = strings.TrimSpace(newCfg.SimklClientID)
	a.opts.MDBListClientID = strings.TrimSpace(newCfg.MDBListClientID)
	env.SetRuntimeHeaders(newCfg.IndexerQueryHeader, newCfg.IndexerGrabHeader, newCfg.ProviderHeader)

	old := a.components
	scope := ConfigChanged(old.Config, newCfg)

	// Indexers and providers changing together still go through the
	// incremental paths below. A full rebuild replaced every NNTP client pool
	// and the usenet pool with them, which broke every stream in flight and
	// left their sessions holding a second segment cache.
	comp := *old
	a.refreshLightComponents(&comp, newCfg)

	if scope.Indexers {
		logger.Info("Reload: rebuilding indexers - NNTP pools untouched")
		stack := initialization.BuildIndexerStack(newCfg)
		comp.Indexer = stack.Indexer
		comp.QueryCache = stack.QueryCache
		comp.IndexerCaps = stack.IndexerCaps
		comp.AvailNZBIndexerHosts = stack.AvailNZBIndexerHosts
	}
	if scope.Providers {
		logger.Info("Reload: rebuilding changed provider pools")
		pools := initialization.BuildProviderPools(newCfg, old.Config, &initialization.ProviderPoolSet{
			Pools:              old.ProviderPools,
			UsenetPool:         old.UsenetPool,
			SegmentCacheBudget: old.SegmentCacheBudget,
		})
		comp.ProviderPools = pools.Pools
		comp.ProviderOrder = pools.Order
		comp.StreamingPools = pools.StreamingPools
		comp.UsenetPool = pools.UsenetPool
		comp.SegmentCacheBudget = pools.SegmentCacheBudget
		comp.Validator = validation.NewChecker(pools.UsenetPool, validationSampleSize, 6)
	}
	if scope.Proxy {
		logger.Info("Reload: proxy config changed - restarting proxy listener only")
	}
	// Config-only reloads happen on every debounced settings save — Debug, or
	// profile editing floods the log.
	if !scope.Any() {
		logger.Debug("Reload: config-only - no NNTP/indexer restart")
	}

	a.components = &comp
	return &comp, scope, nil
}

func (a *App) Components() *Components {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.components
}
