import { useState, useEffect, useRef, useCallback, useMemo } from 'react'
import Login from '@/components/Login'
import ChangePassword from '@/components/ChangePassword'
import { AppRail } from "@/components/AppRail"
import { SiteHeader } from "@/components/SiteHeader"
import { DashboardPage } from "@/components/DashboardPage"
import { StatisticsPage } from "@/components/StatisticsPage"
import { LogsPage } from "@/components/LogsPage"
import { FiltersPage } from "@/components/FiltersPage"
import { FormattingPage } from "@/components/FormattingPage"
import { MetadataPage } from "@/components/MetadataPage"
import { SubtitlesPage } from "@/components/SubtitlesPage"
import { NZBHistoryPage } from "@/components/NZBHistoryPage"
import { LibraryPage } from "@/components/LibraryPage"
import { ProfilePage } from "@/components/ProfilePage"
import { DirectPlayPage } from "@/components/DirectPlayPage"
import { SearchPlansPage } from "@/components/SearchPlansPage"
import { IndexersPage, ProvidersPage } from "@/components/SourcesPages"
import { SystemPage } from "@/components/SystemPages"
import { StatusToast } from "@/components/StatusToast"
import { useStatusToast } from "@/hooks/useStatusToast"
import StreamManagement from '@/components/StreamManagement'
import { apiFetch, UNAUTHORIZED_EVENT } from '@/api'
import { streamSeriesKey } from '@/lib/utils'
import { AlertCircle, Loader2 } from "lucide-react"

import ErrorBoundary from '@/components/ErrorBoundary'
import { useAdminRuntime } from '@/hooks/useAdminRuntime'
import { isAvailNZBEnabled } from '@/lib/availnzb'
import { normalizeTheme, resolveTheme } from '@/lib/themes'
import { pageInfo, resolveRoute, routeHash } from '@/lib/navigation'
import { PageViews } from '@/components/PageViews'
import { CommandPalette } from '@/components/CommandPalette'

// The URL hash is the source of truth for the route. A legacy or unknown hash
// is rewritten in place to the route it resolved to, without adding a history
// entry, so the address bar always shows a link that will still work.
function routeFromLocation() {
  const raw = window.location.hash.replace(/^#\/?/, '')
  const route = resolveRoute(raw)
  const canonical = routeHash(route)
  if (raw && raw !== canonical) {
    window.history.replaceState(null, '', `#${canonical}`)
  }
  return route
}


// Stream speeds are namespaced so a stream name can never shadow the chart's own
// `time` / `speed` / `conns` keys.
function streamSeries(speeds) {
  const series = {}
  Object.entries(speeds || {}).forEach(([name, mbps]) => {
    series[streamSeriesKey(name)] = mbps
  })
  return series
}

function App() {
  const [authChecked, setAuthChecked] = useState(false)
  const [authenticated, setAuthenticated] = useState(false)
  const [currentUser, setCurrentUser] = useState(null)
  const [mustChangePassword, setMustChangePassword] = useState(false)
  const [theme, setTheme] = useState(() => normalizeTheme(localStorage.getItem('theme')))
  // The server redirects back with ?sso_error after a failed single sign-on.
  const [openedWithSsoError] = useState(() => new URLSearchParams(window.location.search).has('sso_error'))
  const [ssoFailed, setSsoFailed] = useState(openedWithSsoError)
  const hasLoggedOutRef = useRef(false)
  const [route, setRoute] = useState(routeFromLocation)
  const [paletteOpen, setPaletteOpen] = useState(false)
  const toast = useStatusToast()
  const activePage = route.page

  useEffect(() => {
    const handleHashChange = () => setRoute(routeFromLocation())
    window.addEventListener('hashchange', handleHashChange)
    return () => {
      window.removeEventListener('hashchange', handleHashChange)
    }
  }, [])

  // A status about the page being left means nothing on the next one.
  const clearToast = toast.clear
  useEffect(() => { clearToast() }, [route.page, clearToast])

  useEffect(() => {
    const view = pageInfo(route.page).views?.find((v) => v.id === route.view)
    document.title = `${view?.title || pageInfo(route.page).title} · StreamNZB`
  }, [route])

  // For code-driven navigation (Library → Direct Play, dashboard shortcuts, the
  // command palette). Menus are plain links to #page and go through hashchange.
  const handleNavigate = useCallback((hash) => {
    const target = resolveRoute(hash)
    const canonical = routeHash(target)
    setRoute(target)
    if (window.location.hash.replace(/^#\/?/, '') !== canonical) {
      window.location.hash = canonical
    }
  }, [])
  const [availNZBStatus, setAvailNZBStatus] = useState(null)
  // Library item handed to Direct Play when the user hits Play in the Library.
  const [directPlayLibraryItem, setDirectPlayLibraryItem] = useState(null)
  const [availNZBStatusLoading, setAvailNZBStatusLoading] = useState(false)
  const [availNZBStatusError, setAvailNZBStatusError] = useState('')
  const availNZBStatusLoadedRef = useRef(false)
  const availNZBStatusLoadingRef = useRef(false)

  const {
    stats,
    config,
    applyStreams,
    saveStatus,
    isSaving,
    isRestarting,
    error,
    history,
    connHistory,
    streamHistory,
    wsStatus,
    ws,
    version,
    ssoUrl,
    logs,
    componentHealth,
    refreshComponentHealth,
    nzbAttemptsRefreshTrigger,
    sendCommand,
  } = useAdminRuntime({
    authenticated,
    hasLoggedOutRef,
    setAuthenticated,
    setCurrentUser,
    setMustChangePassword,
  })

  const chartData = useMemo(() => {
    const totalPoints = 20
    const points = []
    const count = history.length
    const missing = Math.max(0, totalPoints - count)

    for (let i = 0; i < missing; i++) {
      const secAgo = totalPoints - i - 1
      points.push({
        time: `-${secAgo}s`,
        speed: 0,
        conns: 0,
      })
    }

    for (let i = 0; i < count; i++) {
      const secAgo = count - i - 1
      const label = secAgo === 0 ? 'now' : `-${secAgo}s`
      // Per-stream speeds ride along under their stream name so the chart can pick
      // out any subset of streams without a second data pass.
      points.push({
        time: history[i]?.time || label,
        speed: history[i]?.speed ?? 0,
        conns: connHistory[i]?.conns ?? 0,
        ...streamSeries(streamHistory[i]?.speeds),
      })
    }

    return points
  }, [history, connHistory, streamHistory])

  // Dropped from the address bar so a reload or bookmark does not repeat it.
  useEffect(() => {
    const url = new URL(window.location.href)
    if (!url.searchParams.has('sso_error')) return
    url.searchParams.delete('sso_error')
    window.history.replaceState(null, '', url)
  }, [])

  // Signed in, by whatever way: a failure from before is history, and must not
  // be waiting on the login screen after a logout.
  useEffect(() => {
    if (authenticated) setSsoFailed(false)
  }, [authenticated])

  useEffect(() => {
    const pathParts = window.location.pathname.split('/').filter(p => p !== '')
    const isLegacyPath = pathParts.length > 0 && pathParts[0] !== 'api'

    // Not authenticated as the admin. Under a path prefix that is the Stremio
    // token-in-URL case: the token in the path is the credential and there is
    // no admin session to establish. Anywhere else it means the login screen.
    //
    // This used to be decided up front from a token in localStorage, which had
    // it backwards — an admin reaching the UI through a reverse-proxy sub-path
    // was read as a stream client whenever that copy was missing. Asking the
    // server first answers it for both.
    // A failed single sign-on lands here under a prefix too, and only the login
    // screen reports it.
    const applyUnauthenticated = () => {
      if (isLegacyPath && !openedWithSsoError) {
        hasLoggedOutRef.current = false
        setAuthenticated(true)
        setCurrentUser('legacy')
        return
      }
      setAuthenticated(false)
    }

    // Ask the server before showing anything: a container restart generates a
    // new admin token, which leaves the browser holding a cookie that no longer
    // authenticates.
    apiFetch('/api/auth/check', { skipAuthNotify: true })
      .then(data => {
        if (data && data.authenticated) {
          hasLoggedOutRef.current = false
          setAuthenticated(true)
          setCurrentUser(data.username)
          setMustChangePassword(data.must_change_password || false)
          return
        }
        applyUnauthenticated()
      })
      // Also the 401 path: apiFetch rejects on a non-OK response.
      .catch(applyUnauthenticated)
      .finally(() => {
        setAuthChecked(true)
      })
  }, [openedWithSsoError])

  const handleLogin = (username, mustChange) => {
    hasLoggedOutRef.current = false
    setAuthenticated(true)
    setCurrentUser(username)
    setMustChangePassword(mustChange)
  }

  const clearAuthState = useCallback(() => {
    hasLoggedOutRef.current = true
    setAuthenticated(false)
    setCurrentUser(null)
    setMustChangePassword(false)
    if (ws) {
      ws.close()
    }
    window.ws = null
  }, [ws])

  const handleLogout = useCallback(() => {
    hasLoggedOutRef.current = true
    apiFetch('/api/auth/logout', { method: 'POST', skipAuthNotify: true }).catch(() => {})
    clearAuthState()
  }, [clearAuthState])

  useEffect(() => {
    const handleUnauthorized = () => {
      if (!authenticated || hasLoggedOutRef.current) return
      clearAuthState()
    }

    window.addEventListener(UNAUTHORIZED_EVENT, handleUnauthorized)
    return () => {
      window.removeEventListener(UNAUTHORIZED_EVENT, handleUnauthorized)
    }
  }, [authenticated, clearAuthState])

  useEffect(() => {
    const root = window.document.documentElement;
    const prefersDark = window.matchMedia("(prefers-color-scheme: dark)").matches;
    const { mode, preset } = resolveTheme(theme, prefersDark);
    root.classList.remove("light", "dark");
    root.classList.add(mode);
    if (preset) {
      root.dataset.theme = preset;
    } else {
      delete root.dataset.theme;
    }
    localStorage.setItem('theme', theme);
  }, [theme]);

  const availNZBEnabled = isAvailNZBEnabled(config?.availnzb_mode)

  const fetchAvailNZBStatus = useCallback(async (force = false) => {
    if (!authenticated || !config || !availNZBEnabled) return
    if (availNZBStatusLoadingRef.current) return
    if (!force && availNZBStatusLoadedRef.current) return

    availNZBStatusLoadingRef.current = true
    setAvailNZBStatusLoading(true)
    setAvailNZBStatusError('')
    try {
      const data = await apiFetch('/api/availnzb/status')
      setAvailNZBStatus(data || null)
      availNZBStatusLoadedRef.current = true
    } catch (error) {
      setAvailNZBStatus(null)
      setAvailNZBStatusError(error.message || 'Failed to load AvailNZB status.')
      availNZBStatusLoadedRef.current = true
    } finally {
      availNZBStatusLoadingRef.current = false
      setAvailNZBStatusLoading(false)
    }
  }, [authenticated, config, availNZBEnabled])

  useEffect(() => {
    if (!authenticated || !config || !availNZBEnabled) {
      availNZBStatusLoadedRef.current = false
      availNZBStatusLoadingRef.current = false
      setAvailNZBStatus(null)
      setAvailNZBStatusError('')
      setAvailNZBStatusLoading(false)
      return
    }
    void fetchAvailNZBStatus(false)
  }, [authenticated, config, availNZBEnabled, fetchAvailNZBStatus])

  if (!authChecked) {
    return (
      <div className="fixed inset-0 z-50 flex flex-col items-center justify-center bg-background/80 backdrop-blur-xs gap-4">
        <Loader2 className="h-12 w-12 text-primary animate-spin" />
        <div className="text-xl font-semibold tracking-tight">Verifying session...</div>
      </div>
    )
  }

  if (!authenticated) {
    return <Login onLogin={handleLogin} version={version} ssoUrl={ssoUrl} ssoFailed={ssoFailed} />
  }

  if (mustChangePassword && currentUser) {
    return <ChangePassword username={currentUser} onPasswordChanged={() => {
      setMustChangePassword(false)
    }} requireCurrentPassword={false} />
  }

  if (error && wsStatus === 'disconnected') {
      return (
        <div className="flex flex-col h-screen items-center justify-center gap-4">
            <AlertCircle className="h-12 w-12 text-destructive animate-pulse" />
            <div className="text-xl font-semibold text-destructive">{error}</div>
            <p className="text-muted-foreground">Retrying connection...</p>
        </div>
      )
  }

  if (!stats || isRestarting) return (
    <div className="fixed inset-0 z-50 flex flex-col items-center justify-center bg-background/80 backdrop-blur-xs gap-4">
        <Loader2 className="h-12 w-12 text-primary animate-spin" />
        <div className="text-xl font-semibold tracking-tight">
            {isRestarting ? "Restarting StreamNZB..." : "Initializing StreamNZB Dashboard..."}
        </div>
        {isRestarting && <p className="text-muted-foreground animate-pulse">Redirecting to home shortly...</p>}
    </div>
  )

  const hasAccount = Boolean(currentUser && currentUser !== 'legacy')
  const accountMenuProps = {
    currentUser,
    hasAccount,
    version,
    forcePasswordResetEnabled: Boolean(config?.env_overrides?.includes('admin_must_change_password')),
    theme,
    onThemeChange: setTheme,
    onNavigate: handleNavigate,
    onLogout: handleLogout,
  }

  return (
    <div className="flex min-h-svh w-full bg-background">
      <AppRail activePage={activePage} activeHash={routeHash(route)} hasAccount={hasAccount} accountMenuProps={accountMenuProps} />
      <main className="flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden pb-(--mobile-nav-offset)">
        <SiteHeader
          activePage={activePage}
          hasAccount={hasAccount}
          onOpenPalette={() => setPaletteOpen(true)}
        />
        <CommandPalette
          open={paletteOpen}
          onOpenChange={setPaletteOpen}
          hasAccount={hasAccount}
          onNavigate={handleNavigate}
          onThemeChange={setTheme}
          onLogout={hasAccount ? handleLogout : undefined}
        />
        {/* Keyed on the page so navigating away clears a crashed one: React
            never resets a boundary on its own, and without the key the fallback
            would follow the user to every other page. */}
        <ErrorBoundary key={activePage} label={pageInfo(activePage).title}>
          {/* The one page frame: every page gets the same padding and rhythm and
              brings no outer padding of its own (see components/ui/page.jsx). */}
          <div className="flex min-w-0 flex-1 min-h-0 flex-col gap-4 overflow-x-hidden px-4 py-4 md:gap-6 md:py-6 lg:px-6">
            {activePage === 'dashboard' && (
              <DashboardPage
                stats={stats}
                chartData={chartData}
                sendCommand={sendCommand}
                config={config}
                onNavigate={handleNavigate}
                availNZBStatus={availNZBStatus}
                availNZBStatusLoading={availNZBStatusLoading}
                availNZBStatusError={availNZBStatusError}
                componentHealth={componentHealth}
                onRefreshComponentHealth={refreshComponentHealth}
              />
            )}
            {activePage === 'statistics' && (
              <StatisticsPage view={route.view} />
            )}
            {activePage === 'activity' && (
              route.view === 'logs'
                ? <LogsPage logs={logs} views={<PageViews page="activity" view="logs" />} />
                : <NZBHistoryPage refreshTrigger={nzbAttemptsRefreshTrigger} views={<PageViews page="activity" view="history" />} />
            )}
            {activePage === 'library' && (
              <LibraryPage
                onPlay={(item) => {
                  setDirectPlayLibraryItem(item)
                  handleNavigate('direct-play')
                }}
              />
            )}
            {activePage === 'direct-play' && (
              <DirectPlayPage
                libraryItem={directPlayLibraryItem}
                onLibraryItemConsumed={() => setDirectPlayLibraryItem(null)}
              />
            )}
            {activePage === 'streams' && (
                <StreamManagement
                  globalConfig={config}
                  movieSearchQueries={config?.movie_search_queries || []}
                  seriesSearchQueries={config?.series_search_queries || []}
                  initialStreamsByName={config?.streams || {}}
                  // Stream saves go through /api/streams/*, not the config
                  // endpoint, so the fresh bindings are folded into the shared
                  // config here — the "In use" hints on the Filters,
                  // Formatting and Metadata pages read config.streams.
                  onStreamsChange={applyStreams}
                />
            )}
            {activePage === 'filters' && (
                <FiltersPage
                  config={config}
                  onSave={(filterProfiles) => sendCommand('save_config', { filter_profiles: filterProfiles })}
                  onSaveLibraries={(defineLibraries) => sendCommand('save_config', { define_libraries: defineLibraries })}
                  isSaving={isSaving}
                  saveStatus={saveStatus}
                />
            )}
            {activePage === 'search' && (
              <SearchPlansPage
                key={route.view}
                config={config}
                kind={route.view}
                onPersist={(patch) => sendCommand('save_config', patch)}
                isSaving={isSaving}
                saveStatus={saveStatus}
                views={<PageViews page="search" view={route.view} />}
              />
            )}
            {activePage === 'metadata' && (
                <MetadataPage
                  config={config}
                  onPersist={(patch) => sendCommand('save_config', patch)}
                  isSaving={isSaving}
                  saveStatus={saveStatus}
                />
            )}
            {activePage === 'subtitles' && (
              <SubtitlesPage config={config} sendCommand={sendCommand} toast={toast} />
            )}
            {activePage === 'formatting' && (
                <FormattingPage
                  config={config}
                  onPersist={(patch) => sendCommand('save_config', patch)}
                  isSaving={isSaving}
                  saveStatus={saveStatus}
                />
            )}
            {activePage === 'account' && (
                <ProfilePage
                  currentUser={currentUser}
                  hasAccount={hasAccount}
                  version={version}
                  theme={theme}
                  onThemeChange={setTheme}
                  onLogout={handleLogout}
                  config={config}
                  sendCommand={sendCommand}
                  ws={ws}
                  onUsernameChanged={setCurrentUser}
                />
            )}
            {activePage === 'providers' && (
              <ProvidersPage config={config} sendCommand={sendCommand} componentHealth={componentHealth} toast={toast} />
            )}
            {activePage === 'indexers' && (
              <IndexersPage config={config} sendCommand={sendCommand} componentHealth={componentHealth} toast={toast} />
            )}
            {(activePage === 'general' || activePage === 'integrations' || activePage === 'advanced') && (
              <SystemPage page={activePage} config={config} sendCommand={sendCommand} saveStatus={saveStatus} toast={toast} />
            )}
          </div>
        </ErrorBoundary>
        <StatusToast status={toast.status} visible={toast.visible} onDismiss={toast.clear} />
      </main>
    </div>
  )
}

export default App
