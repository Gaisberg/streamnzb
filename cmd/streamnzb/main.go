package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/app"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/env"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/paths"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/initialization"
	"streamnzb/pkg/server/api"
	"streamnzb/pkg/server/jellyfin"
	"streamnzb/pkg/server/newznab"
	"streamnzb/pkg/server/nfs"
	"streamnzb/pkg/server/sabnzbd"
	"streamnzb/pkg/server/stremio"
	"streamnzb/pkg/server/web"
	"streamnzb/pkg/services/availnzb"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/nntp/proxy"

	"github.com/joho/godotenv"
)

var (
	AvailNZBURL    = "https://snzb.stream"
	AvailNZBAPIKey = ""

	TMDBKey = ""

	TVDBKey = ""

	SimklKey = ""

	MDBListKey = ""

	Version = "dev"
)

// firstNonEmpty returns the first non-empty value, or "" when all are empty.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func main() {
	var configPath string
	var logFilePath string
	flag.StringVar(&configPath, "config", "", "Path to configuration file or directory")
	flag.StringVar(&configPath, "c", "", "Path to configuration file or directory (shorthand)")
	flag.StringVar(&logFilePath, "log-file", "", "Path to the log file, or a directory to write streamnzb.log into")
	flag.Parse()

	if err := godotenv.Load(); err != nil {
		fmt.Println("No .env file found, using environment variables")
	}

	env.DefaultIndexerUserAgent = "StreamNZB/" + Version

	// Pin the data directory from the -config flag before anything (logger,
	// persistence, builders) resolves it independently. Re-pinned below from
	// cfg.LoadedPath once the config file location is authoritative.
	if p := strings.TrimSpace(configPath); p != "" {
		clean := filepath.Clean(p)
		if fi, err := os.Stat(clean); err == nil && fi.IsDir() {
			paths.SetDataDir(clean)
		} else {
			paths.SetDataDir(filepath.Dir(clean))
		}
	}

	// The flag outranks LOG_PATH. Nothing opens the log file yet: the default
	// destination follows the data directory, which is only authoritative once
	// the config has been located. Startup records buffer until then.
	logPath := firstNonEmpty(logFilePath, env.LogPath())
	logger.Init(env.LogLevel())

	logger.Info("Starting StreamNZB", "version", Version)

	cfg, err := config.LoadWithPath(configPath)
	if err != nil {
		// Open the log file early on this path so the startup records —
		// including this failure — land somewhere before we exit.
		logger.SetLogPath(logPath)
		initialization.WaitForInputAndExit(fmt.Errorf("configuration error: %w", err))
	}
	logger.SetLevel(cfg.LogLevel)
	logger.SetVerboseNNTPLogging(cfg.VerboseNNTPLogging)

	// An environment variable set to something that is not a boolean leaves the
	// default in place rather than flipping it, which is safe but silent — the
	// operator wrote something and nothing happened. Reported here rather than
	// in pkg/core/env, which cannot log: logger imports env.
	for _, bad := range env.MalformedBooleans() {
		logger.Warn("Ignoring environment variable: not a boolean",
			"name", bad.Name, "value", bad.Value,
			"accepted", "1/true/yes/on or 0/false/no/off")
	}

	if cfg.MemoryLimitMB > 0 {
		limit := int64(cfg.MemoryLimitMB) * 1024 * 1024
		debug.SetMemoryLimit(limit)
		logger.Info("Go memory limit set", "mb", cfg.MemoryLimitMB)
		// Note: SetMemoryLimit is soft — the runtime may temporarily exceed it. We reserve 150 MB
		// for non-cache (session, NZB, runtime) and use the rest for segment cache so we stay closer to the limit.
	}

	// Precedence for each: environment, then the user's config, then the
	// key baked in at build time.
	availNZBUrl := firstNonEmpty(os.Getenv(env.AvailNZBURL), AvailNZBURL)
	availNZBAPIKey := firstNonEmpty(os.Getenv(env.AvailNZBAPIKey), AvailNZBAPIKey)
	userTMDBKey := firstNonEmpty(os.Getenv(env.TMDBAPIKey), strings.TrimSpace(cfg.TMDBAPIKey))
	userTVDBKey := firstNonEmpty(os.Getenv(env.TVDBAPIKey), strings.TrimSpace(cfg.TVDBAPIKey))
	userSimklID := firstNonEmpty(os.Getenv(env.SimklClientID), strings.TrimSpace(cfg.SimklClientID))
	userMDBListID := firstNonEmpty(os.Getenv(env.MDBListClientID), strings.TrimSpace(cfg.MDBListClientID))
	effectiveTMDBKey := firstNonEmpty(strings.TrimSpace(userTMDBKey), strings.TrimSpace(TMDBKey))
	effectiveTVDBKey := firstNonEmpty(userTVDBKey, TVDBKey)
	if effectiveTMDBKey == "" && cfg.EffectiveMetadataEnabled() {
		logger.Warn("TMDB Read Access Token missing: TMDB catalogs and movie metadata will be empty until one is set")
	}
	env.SetRuntimeHeaders(cfg.IndexerQueryHeader, cfg.IndexerGrabHeader, cfg.ProviderHeader)

	dataDir := filepath.Dir(cfg.LoadedPath)
	if dataDir == "" || dataDir == "." {
		dataDir, _ = os.Getwd()
	}
	// Authoritative pin: every later paths.GetDataDir() (builders, logger
	// rotation, TVDB state) now agrees with where the config actually lives.
	paths.SetDataDir(dataDir)

	// Open the log file only now: the default destination is the data dir just
	// pinned, and purging has to run against wherever it landed.
	logger.SetLogPath(logPath)
	logger.PurgeOldLogs(cfg.KeepLogFiles)

	// Must precede the first GetManager: the manager is a singleton bound to
	// whatever backend was configured when it opened.
	persistence.Configure(persistence.Settings{
		Backend:     cfg.DatabaseDriver,
		DSN:         cfg.DatabaseURL,
		MigrateData: !cfg.DatabaseSkipMigration,
	})

	stateMgr, err := persistence.GetManager(dataDir)
	if err != nil {
		initialization.WaitForInputAndExit(fmt.Errorf("failed to get state manager: %v", err))
	}
	logger.Info("Database ready", "backend", stateMgr.Backend())

	{
		var stateAdmin struct {
			PasswordHash       string `json:"password_hash"`
			MustChangePassword bool   `json:"must_change_password"`
		}
		if found, _ := stateMgr.Get("admin", &stateAdmin); found {
			cfg.AdminPasswordHash = stateAdmin.PasswordHash
			cfg.AdminMustChangePassword = stateAdmin.MustChangePassword
			if cfg.AdminToken == "" {
				if tok, err := auth.GenerateToken(); err == nil {
					cfg.AdminToken = tok
				}
			}
			if err := cfg.Save(); err != nil {
				logger.Warn("Failed to save config after admin migration", "err", err)
			} else {
				stateMgr.Delete("admin")
				stateMgr.Delete("admin_sessions")
				_ = stateMgr.Flush()
				logger.Info("Migrated admin credentials from state.json to config.json")
			}
		}
	}

	{
		if !cfg.ResetLegacyStreamState {
			var stateStreams map[string]*auth.Stream
			if found, _ := stateMgr.Get("devices", &stateStreams); found && len(stateStreams) > 0 {
				if cfg.Streams == nil {
					cfg.Streams = make(map[string]*config.StreamEntry)
				}
				for k, stream := range stateStreams {
					if stream == nil {
						continue
					}
					if _, exists := cfg.Streams[k]; exists {
						continue
					}
					ov := stream.IndexerOverrides
					if ov == nil {
						ov = make(map[string]config.IndexerSearchConfig)
					}
					cfg.Streams[k] = &config.StreamEntry{
						Username:         stream.Username,
						Token:            stream.Token,
						IndexerOverrides: ov,
					}
				}
				if err := cfg.Save(); err != nil {
					logger.Warn("Failed to save config after streams migration", "err", err)
				} else {
					stateMgr.Delete("devices")
					stateMgr.Delete("users")
					_ = stateMgr.Flush()
					logger.Info("Migrated streams from state.json to config.json")
				}
			}
		}
	}

	// AvailNZB is opt-in, and registering a key is itself outbound contact —
	// so the bootstrap only runs once the user has turned the integration on.
	// Enabling it later registers through ensureAvailNZBReadyForReload without
	// a restart. See issue #194.
	if config.NormalizeAvailNZBMode(cfg.AvailNZBMode) != "off" {
		availNZBAPIKey, err = availnzb.ResolveAPIKey(stateMgr, availNZBUrl, availNZBAPIKey, availnzb.DefaultAppName)
		if err != nil {
			initialization.WaitForInputAndExit(fmt.Errorf("failed to resolve AvailNZB API key: %w", err))
		}
	} else {
		logger.Debug("AvailNZB key bootstrap skipped", "reason", "not enabled")
	}

	application := app.New()
	comp, err := application.Build(cfg, app.BuildOpts{
		AvailNZBURL:             availNZBUrl,
		AvailNZBAPIKey:          availNZBAPIKey,
		TMDBAPIKey:              userTMDBKey,
		TVDBAPIKey:              userTVDBKey,
		SimklClientID:           userSimklID,
		MDBListClientID:         userMDBListID,
		FallbackTMDBAPIKey:      TMDBKey,
		FallbackTVDBAPIKey:      TVDBKey,
		FallbackSimklClientID:   SimklKey,
		FallbackMDBListClientID: MDBListKey,
		DataDir:                 dataDir,
		SessionTTL:              30 * time.Minute,
	})
	if err != nil {
		initialization.WaitForInputAndExit(fmt.Errorf("failed to build components: %w", err))
	}

	sessionTTL := time.Duration(cfg.EffectiveSessionTTLSeconds()) * time.Second
	postPlaybackTTL := time.Duration(cfg.EffectiveSessionPostPlaybackTTLSeconds()) * time.Second
	sessionManager := session.NewManager(comp.UsenetPool, sessionTTL)
	sessionManager.SetPostPlaybackEvictTTL(postPlaybackTTL)
	logger.Info("Session manager initialized", "ttl", sessionTTL, "post_playback_ttl", postPlaybackTTL)

	saveConfig := func() error { return cfg.Save() }
	streamManager, err := auth.NewStreamManagerFromConfig(cfg, saveConfig)
	if err != nil {
		initialization.WaitForInputAndExit(fmt.Errorf("failed to initialize device manager: %v", err))
	}
	stremioServer, err := stremio.NewServer(&stremio.ServerOptions{
		Config:               comp.Config,
		BaseURL:              comp.Config.AddonBaseURL,
		Port:                 comp.Config.AddonPort,
		Indexer:              comp.Indexer,
		QueryCache:           comp.QueryCache,
		Validator:            comp.Validator,
		SessionManager:       sessionManager,
		TriageService:        comp.Triage,
		AvailClient:          comp.AvailClient,
		AvailNZBIndexerHosts: comp.AvailNZBIndexerHosts,
		TMDBClient:           comp.TMDBClient,
		TVDBClient:           comp.TVDBClient,
		SimklClients:         comp.SimklClients,
		MDBListClients:       comp.MDBListClients,
		StreamManager:        streamManager,
		Version:              Version,
		AttemptRecorder:      stateMgr,
	})
	if err != nil {
		initialization.WaitForInputAndExit(fmt.Errorf("failed to initialize Stremio server: %v", err))
	}

	apiServer := api.NewServerWithApp(comp.Config, comp.ProviderPools, sessionManager, stremioServer, comp.Indexer, streamManager, application, availNZBUrl, availNZBAPIKey, effectiveTMDBKey, effectiveTVDBKey)
	apiServer.SetIndexerCaps(comp.IndexerCaps)
	apiServer.SetAttemptLister(stateMgr)
	// Jellyfin Quick Connect requests wait here for the dashboard's approval.
	quickConnect := &auth.QuickConnect{}
	apiServer.SetQuickConnect(quickConnect)
	if settings, err := env.OIDC(); err != nil {
		logger.Warn("OIDC login is off; password login is unaffected", "err", err)
	} else if settings != nil {
		apiServer.SetOIDC(auth.NewOIDC(*settings, nil))
		logger.Info("OIDC login enabled", "issuer", settings.Issuer, "redirect_uri", settings.RedirectURI)
	}
	stremioServer.SetWebHandler(web.Handler())
	stremioServer.SetAPIHandler(apiServer.Handler())
	stremioServer.SetOnAttemptRecorded(apiServer.BroadcastNZBAttemptsUpdate)

	mux := http.NewServeMux()
	stremioServer.SetupRoutes(mux)

	mux.Handle("/api/", apiServer.Handler())

	// The configured indexers, re-served as one Newznab API for any
	// Newznab-compatible application. Everything it needs — including whether it is switched on —
	// is read back off the API server per request, so a config reload reaches
	// it without rebinding anything.
	newznabServer := newznab.New(newznab.Options{
		Enabled: func() bool {
			liveCfg := apiServer.Config()
			return liveCfg != nil && liveCfg.NewznabEnabled
		},
		Indexer: apiServer.Indexer,
		Caps:    apiServer.IndexerCaps,
		Config:  apiServer.Config,
		APIKey: func() string {
			if liveCfg := apiServer.Config(); liveCfg != nil {
				return liveCfg.NewznabAPIKey
			}
			return ""
		},
		GrabSecret: func() string {
			if liveCfg := apiServer.Config(); liveCfg != nil {
				return liveCfg.AdminToken
			}
			return ""
		},
		Version: Version,
	})
	mux.Handle(newznab.Mount, newznabServer.Handler())
	if comp.Config.NewznabEnabled {
		logger.Info("Newznab endpoint enabled", "path", newznab.APIPath)
	} else {
		logger.Info("Newznab endpoint disabled")
	}

	// The catalogs and playback pipeline, re-served as an always-on Jellyfin
	// server for clients that speak Jellyfin rather than Stremio. Every useful
	// route remains stream-authenticated; there is no unauthenticated library
	// or playback surface to disable separately.
	jellyfinServer := jellyfin.New(jellyfin.Options{
		ServerID: func() string {
			if liveCfg := apiServer.Config(); liveCfg != nil {
				return liveCfg.JellyfinServerID
			}
			return ""
		},
		BaseURL: func() string {
			if liveCfg := apiServer.Config(); liveCfg != nil {
				return liveCfg.AddonBaseURL
			}
			return ""
		},
		Admin: func() (string, string, string) {
			liveCfg := apiServer.Config()
			if liveCfg == nil {
				return "", "", ""
			}
			return liveCfg.GetAdminUsername(), liveCfg.AdminPasswordHash, liveCfg.AdminToken
		},
		MaxPlaybackSources: func() int {
			if liveCfg := apiServer.Config(); liveCfg != nil {
				return liveCfg.JellyfinMaxPlaybackSources
			}
			return 0
		},
		ResolveOnOpen: func() bool {
			liveCfg := apiServer.Config()
			return liveCfg == nil || liveCfg.EffectiveJellyfinResolveOnOpen()
		},
		Streams:    streamManager,
		Catalog:    stremioServer,
		Playstate:  stateMgr.JellyfinPlaystateStore(),
		UserConfig: stateMgr.JellyfinPlaystateStore(),
		Version:    Version,
		// The same store the dashboard API approves requests in.
		QuickConnect: quickConnect,
	})
	mux.Handle(jellyfin.Mount, jellyfinServer.Handler())
	logger.Info("Jellyfin endpoint enabled", "path", jellyfin.Mount)

	// The release library as a read-only NFSv3 export, for media servers
	// that want files on a mount (Plex). It opens a port of its own and its
	// only credential is the stream token in the mount path, so it stays off
	// until the operator turns it on. See docs/nfs.md.
	newNFSServer := func(host string, port int) *nfs.Server {
		return nfs.New(nfs.Options{
			Host:    host,
			Port:    port,
			Streams: streamManager,
			Admin: func() (string, string) {
				liveCfg := apiServer.Config()
				if liveCfg == nil {
					return "", ""
				}
				return liveCfg.GetAdminUsername(), liveCfg.AdminToken
			},
			Library: stateMgr.LibraryStore(),
			Open: func(ctx context.Context, stream *auth.Stream, item *persistence.LibraryItem, clientAddr string) (io.ReadSeekCloser, int64, error) {
				f, err := stremioServer.OpenLibraryFile(ctx, stream, item, clientAddr)
				if err != nil {
					return nil, 0, err
				}
				return f, f.Size, nil
			},
			Titles: stremioServer.LibraryTitle,
			Export: stateMgr.ExportStore(),
		})
	}
	var nfsServer *nfs.Server
	if comp.Config.NFSEnabled {
		nfsServer = newNFSServer(comp.Config.NFSHost, comp.Config.NFSPort)
		// Kept even when the bind fails, so the settings page can read the
		// reason off it: an optional feature, a non-fatal failure.
		if err := nfsServer.Listen(); err != nil {
			logger.Warn("NFS export is not listening", "err", err)
		} else {
			go func() {
				if err := nfsServer.Serve(); err != nil {
					logger.Error("NFS export stopped serving", "err", err)
				}
			}()
		}
	} else {
		logger.Debug("NFS export disabled")
	}
	// The API owns it from here: a settings change stops, starts or rebinds it.
	apiServer.SetNFSExport(nfsServer, newNFSServer)

	// A SABnzbd-compatible download-client API: Radarr and Sonarr hand over
	// the NZBs they grab, each is validated and stored in the library, and
	// the "download" completes at the file's path on the NFS export. Rides
	// on the addon listener; a stream token is the API key. See docs/sabnzbd.md.
	// Always mounted; whether it answers is read off the live config per
	// request, so the switch applies without a restart.
	sabnzbdServer := sabnzbd.New(sabnzbd.Options{
		Enabled: func() bool {
			liveCfg := apiServer.Config()
			return liveCfg != nil && liveCfg.SabnzbdEnabled
		},
		Streams: streamManager,
		Admin: func() (string, string) {
			liveCfg := apiServer.Config()
			if liveCfg == nil {
				return "", ""
			}
			return liveCfg.GetAdminUsername(), liveCfg.AdminToken
		},
		CompleteDir: func() string { return apiServer.Config().EffectiveSabnzbdCompleteDir() },
		Categories: func() []string {
			return strings.Split(apiServer.Config().SabnzbdCategories, ",")
		},
		Ingest:      stremioServer.IngestLibraryRelease,
		HoldLibrary: func() func() { return stateMgr.LibraryStore().HoldQuota() },
		DiscardUnvalidated: func(sources []string) (int, error) {
			return stateMgr.LibraryStore().DeleteUnvalidatedIngests(sources)
		},
		ExportEnabled: func() bool { return apiServer.Config().NFSEnabled },
		// Read live: the export can be switched on or rebound after startup.
		Publish: func(ctx context.Context, jobName string, item *persistence.LibraryItem) (string, bool) {
			if n := apiServer.NFSServer(); n != nil {
				return n.PublishDownload(ctx, jobName, item)
			}
			return "", false
		},
		State:   stateMgr,
		Version: Version,
	})
	sabnzbdServer.Start()
	apiServer.SetDownloadClientStats(func() *api.DownloadClientStats {
		if !apiServer.Config().SabnzbdEnabled {
			return nil
		}
		st := sabnzbdServer.Stats()
		return &api.DownloadClientStats{Queued: st.Queued, Validating: st.Validating, Completed: st.Completed, Failed: st.Failed,
			Reasons: st.Reasons, LastCompletedAt: st.LastCompletedAt, LastFailedAt: st.LastFailedAt}
	})
	mux.Handle(sabnzbd.Mount, sabnzbdServer.Handler())
	if comp.Config.SabnzbdEnabled {
		logger.Info("SABnzbd-compatible download client API enabled", "path", sabnzbd.APIPath)
	} else {
		logger.Debug("SABnzbd-compatible download client API disabled")
	}

	{
		if comp.Config.ProxyEnabled {
			proxyServer := proxy.NewServer(comp.Config.ProxyHost, comp.Config.ProxyPort, comp.UsenetPool, comp.Config.ProxyAuthUser, comp.Config.ProxyAuthPass)
			// Registered before the bind attempt so a failed listener still has
			// somewhere to report from: the dashboard reads its status.
			apiServer.SetProxyServer(proxyServer)

			logger.Info("Starting NNTP proxy", "host", comp.Config.ProxyHost, "port", comp.Config.ProxyPort)
			if err := proxyServer.Listen(); err != nil {
				// Optional feature, non-fatal failure: everything else still boots.
				logger.Warn("NNTP proxy is not listening", "err", err)
			} else {
				go func() {
					if err := proxyServer.Serve(); err != nil {
						logger.Error("NNTP proxy stopped serving", "err", err)
					}
				}()
			}
		} else {
			logger.Info("NNTP proxy disabled")
		}
	}

	addonServer := newRebindableServer(mux)
	// Lets a config reload move the addon to a new port without a restart.
	apiServer.SetAddonRebinder(addonServer.rebind)

	logger.Info("Stremio addon server starting", "base_url", comp.Config.AddonBaseURL, "port", comp.Config.AddonPort)
	logger.Info("Note: Access requires stream authentication tokens")

	// Registered before the listener binds, so a signal arriving during startup
	// is queued rather than killing the process outright.
	signals := shutdownSignals()

	if err := addonServer.start(comp.Config.AddonPort); err != nil {
		initialization.WaitForInputAndExit(fmt.Errorf("server failed: %w", err))
	}

	var serveErr error
	select {
	case serveErr = <-addonServer.failures():
		logger.Error("Addon server stopped serving", "err", serveErr)
	case sig := <-signals:
		logger.Info("Received termination signal", "signal", sig.String())
	}

	// Runs on both paths. A listener that died still leaves sessions, provider
	// connections and unflushed usage counters behind.
	gracefulShutdown(addonServer, stremioServer, apiServer, sabnzbdServer, sessionManager, application, stateMgr)

	if serveErr != nil {
		initialization.WaitForInputAndExit(fmt.Errorf("server failed: %w", serveErr))
	}
}
