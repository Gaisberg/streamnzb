import { useCallback, useEffect, useRef, useState } from 'react'

import { apiFetch, getApiUrl, notifySpeedTestProgress, notifyUnauthorized } from '@/api'

export const DEFAULT_STREAM_NAME = 'default'

const MAX_HISTORY = 20
const MAX_LOGS = 200

export function useAdminRuntime({
  authenticated,
  hasLoggedOutRef,
  setAuthenticated,
  setCurrentUser,
  setMustChangePassword,
}) {
  const [stats, setStats] = useState(null)
  const [config, setConfig] = useState(null)
  const [saveStatus, setSaveStatus] = useState({ type: '', msg: '', errors: null })
  const [isSaving, setIsSaving] = useState(false)
  const [isRestarting, setIsRestarting] = useState(false)
  const isRestartingRef = useRef(false)
  const [error, setError] = useState(null)
  const [history, setHistory] = useState([])
  const [connHistory, setConnHistory] = useState([])
  const [streamHistory, setStreamHistory] = useState([])
  const [wsStatus, setWsStatus] = useState('connecting')
  const [ws, setWs] = useState(null)
  const [version, setVersion] = useState(null)
  const authCheckTimeoutRef = useRef(null)
  const activeSocketRef = useRef(null)
  const reconnectTimeoutRef = useRef(null)
  const [logs, setLogs] = useState([])
  const [indexerCaps, setIndexerCaps] = useState({})
  const [componentHealth, setComponentHealth] = useState([])
  const [nzbAttemptsRefreshTrigger, setNzbAttemptsRefreshTrigger] = useState(0)

  // Bumped whenever the runtime resets (logout, reconnect). Work that began in an
  // earlier session checks it before it publishes anything or starts more.
  const generation = useRef(0)

  // Every fetch that publishes the config takes a ticket when it is sent, and its
  // answer is published only if no later ticket has been published: a slow older
  // answer cannot replace a newer one, whichever path asked. current is the
  // config in force, which a caller whose own answer was too old gets instead.
  const configTickets = useRef({ issued: 0, published: 0, current: null })
  const loadConfig = useCallback((path, stillWanted = () => true, owner) => {
    const session = owner ?? generation.current
    if (session !== generation.current) return Promise.resolve(null) // asked for by a session that has ended
    const tickets = configTickets.current
    const ticket = ++tickets.issued
    return apiFetch(path, { isCurrent: () => session === generation.current }).then((cfg) => {
      if (cfg && stillWanted() && ticket > tickets.published) {
        tickets.published = ticket
        tickets.current = cfg
        setConfig(cfg)
      }
      return cfg ? tickets.current : cfg
    })
  }, [])

  const resetRuntime = useCallback(() => {
    generation.current++
    configTickets.current.published = configTickets.current.issued // answers still on their way are void
    configTickets.current.current = null
    setStats(null)
    setConfig(null)
    setSaveStatus({ type: '', msg: '', errors: null })
    setIsSaving(false)
    setIsRestarting(false)
    isRestartingRef.current = false
    setError(null)
    setHistory([])
    setConnHistory([])
    setStreamHistory([])
    setWsStatus('connecting')
    setWs(null)
    window.ws = null
    setLogs([])
    setIndexerCaps({})
    setComponentHealth([])
    setNzbAttemptsRefreshTrigger(0)
  }, [])

  // applyStreams folds a fresh streams-by-username map into the shared config.
  // Stream saves go through /api/streams/*, not the config endpoint, so the
  // shared config never hears about them — yet the "In use" hints on the
  // Filters, Formatting and Metadata pages read config.streams. The Streams
  // page already holds the post-save truth, so it is adopted as-is rather than
  // refetched: a refetch would also come back in the config's alphabetical
  // map order and visibly reshuffle a custom-ordered stream list.
  const applyStreams = useCallback((streamsByName) => {
    if (!streamsByName) return
    const tickets = configTickets.current
    if (tickets.current) tickets.current = { ...tickets.current, streams: streamsByName }
    setConfig((prev) => (prev ? { ...prev, streams: streamsByName } : prev))
  }, [])

  const refreshComponentHealth = useCallback(async () => {
    const session = generation.current
    try {
      const data = await apiFetch('/api/health/components', { isCurrent: () => session === generation.current })
      if (data && session === generation.current) setComponentHealth(data.components || [])
    } catch (err) {
      console.error('Failed to fetch component health', err)
    }
  }, [])

  const clearSaveStatus = useCallback(() => {
    setSaveStatus({ type: '', msg: '', errors: null })
  }, [])

  useEffect(() => {
    apiFetch('/api/info', { skipAuthNotify: true })
      .then((data) => data?.version && setVersion(data.version))
      .catch(() => {})
  }, [])

  useEffect(() => {
    if (!authenticated || hasLoggedOutRef.current) {
      resetRuntime()
    }
  }, [authenticated, hasLoggedOutRef, resetRuntime])

  useEffect(() => {
    if (!authenticated) return
    if (hasLoggedOutRef.current) return
    let cancelled = false

    const isActiveSocket = (socket) => !cancelled && !hasLoggedOutRef.current && activeSocketRef.current === socket

    // Consecutive closes without a successful open, for the reconnect backoff.
    let failedConnects = 0

    const connect = () => {
      if (cancelled || hasLoggedOutRef.current) return
      if (reconnectTimeoutRef.current) {
        clearTimeout(reconnectTimeoutRef.current)
        reconnectTimeoutRef.current = null
      }
      const existingSocket = activeSocketRef.current
      if (existingSocket && existingSocket.readyState !== WebSocket.CLOSED) {
        return
      }

      const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
      // Same origin as the page, so the session cookie rides along with the
      // handshake. It used to append ?token=, which put a credential in a URL
      // for no gain — after a reload the token was gone anyway and the cookie
      // was doing the work.
      const wsEndpoint = new URL(getApiUrl('/api/ws'), window.location.origin)
      wsEndpoint.protocol = protocol
      const socket = new WebSocket(wsEndpoint.toString())
      activeSocketRef.current = socket

      socket.onopen = () => {
        if (!isActiveSocket(socket)) return
        failedConnects = 0
        if (isRestartingRef.current) {
          window.location.reload()
          return
        }
        if (hasLoggedOutRef.current) {
          socket.close()
          return
        }
        setWsStatus('connected')
        setError(null)
        setWs(socket)
        window.ws = socket
        setLogs([])
      }

      socket.onmessage = (event) => {
        if (!isActiveSocket(socket)) return

        let msg
        try {
          msg = JSON.parse(event.data)
        } catch (err) {
          console.error('Failed to parse websocket message', err)
          return
        }
        switch (msg.type) {
          case 'stats': {
            const data = msg.payload
            setStats(data)
            const timestamp = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })
            setHistory((prev) => [...prev, { time: timestamp, speed: data.total_speed_mbps }].slice(-MAX_HISTORY))
            setConnHistory((prev) => [...prev, { time: timestamp, conns: data.active_connections }].slice(-MAX_HISTORY))
            // Metered server-side alongside total speed; plotted as given, so the
            // two lines never drift apart on websocket jitter.
            setStreamHistory((prev) => [...prev, { time: timestamp, speeds: data.stream_speeds_mbps || {} }].slice(-MAX_HISTORY))
            break
          }
          case 'log_entry':
            setLogs((prev) => [...prev, msg.payload].slice(-MAX_LOGS))
            break
          case 'log_history':
            setLogs(msg.payload.slice(-MAX_LOGS))
            break
          case 'component_health': {
            const record = msg.payload
            if (!record?.kind || !record?.name) break
            setComponentHealth((prev) => {
              const rest = prev.filter((c) => !(c.kind === record.kind && c.name === record.name))
              return record.state === 'ok' ? rest : [...rest, record]
            })
            break
          }
          case 'nzb_attempts_updated':
            setNzbAttemptsRefreshTrigger((value) => value + 1)
            break
          case 'speedtest_progress':
            notifySpeedTestProgress(msg.payload)
            break
          case 'auth_info': {
            if (!isActiveSocket(socket)) return
            if (msg.payload?.version) setVersion(msg.payload.version)
            if (hasLoggedOutRef.current) {
              socket.close()
              return
            }
            if (msg.payload.authenticated) {
              if (authCheckTimeoutRef.current) {
                clearTimeout(authCheckTimeoutRef.current)
                authCheckTimeoutRef.current = null
              }
              setAuthenticated(true)
              setCurrentUser(msg.payload.username)
              setMustChangePassword(msg.payload.must_change_password || false)
              const currentSocket = socket
              loadConfig('/api/config', () => isActiveSocket(currentSocket)).catch(() => {})
              apiFetch('/api/indexer/caps', { isCurrent: () => isActiveSocket(currentSocket) })
                .then((data) => {
                  if (data && isActiveSocket(currentSocket)) setIndexerCaps(data)
                })
                .catch(() => {})
              apiFetch('/api/health/components', { isCurrent: () => isActiveSocket(currentSocket) })
                .then((data) => {
                  if (data && isActiveSocket(currentSocket)) setComponentHealth(data.components || [])
                })
                .catch(() => {})
            } else {
              notifyUnauthorized({ source: 'ws_auth_info' })
              socket.close()
            }
            break
          }
          default:
            break
        }
      }

      socket.onclose = () => {
        if (cancelled || activeSocketRef.current !== socket) return
        activeSocketRef.current = null
        setWsStatus('disconnected')
        setWs(null)
        window.ws = null
        if (!hasLoggedOutRef.current) {
          // A handshake refused with 401 (logged out in another tab, admin
          // token changed) looks like any other close, and retrying it forever
          // left the page on "Retrying connection...". Ask the auth check
          // first: its 401 raises the unauthorized event, which shows the
          // login screen. Back off while the server stays away.
          failedConnects += 1
          apiFetch('/api/auth/check').catch(() => {})
          const delay = Math.min(30000, 1000 * 2 ** Math.min(failedConnects - 1, 5))
          reconnectTimeoutRef.current = setTimeout(() => {
            if (!cancelled && authenticated && !hasLoggedOutRef.current && !activeSocketRef.current) {
              connect()
            }
          }, delay)
        }
      }

      socket.onerror = () => {
        if (!isActiveSocket(socket)) return
        setError('Network Error: Could not connect to API')
        socket.close()
      }
    }

    connect()
    return () => {
      cancelled = true
      if (reconnectTimeoutRef.current) {
        clearTimeout(reconnectTimeoutRef.current)
        reconnectTimeoutRef.current = null
      }
      if (activeSocketRef.current) {
        const socket = activeSocketRef.current
        activeSocketRef.current = null
        resetRuntime()
        setWsStatus('disconnected')
        socket.close()
      }
    }
  }, [authenticated, hasLoggedOutRef, loadConfig, resetRuntime, setAuthenticated, setCurrentUser, setMustChangePassword])

  // getSession names the session now running; work that is queued for later takes
  // it when the intention arises and hands it back, so that it can never be
  // carried out as a different session's.
  const getSession = useCallback(() => generation.current, [])

  const sendCommand = useCallback((type, payload, owner) => {
    if (type === 'save_config') {
      const session = owner ?? generation.current
      if (session !== generation.current) {
        return Promise.reject(Object.assign(new Error('The session ended before this was saved.'), { sessionEnded: true }))
      }
      setSaveStatus({ type: 'normal', msg: 'Validating and saving...', errors: null })
      setIsSaving(true)
      return apiFetch('/api/config', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload || {}),
        isCurrent: () => session === generation.current,
      })
        .then((data) => {
          if (session !== generation.current) return data // the session ended while it saved: refetch nothing, publish nothing
          setSaveStatus({ type: 'success', msg: data.message || 'Saved.', errors: data.errors || null })
          return loadConfig(`/api/config?_=${Date.now()}`, undefined, session)
            .then(() => data)
            .catch(() => data)
        })
        .catch((err) => {
          const msg = err.message || 'Save failed'
          if (session === generation.current) setSaveStatus({ type: 'error', msg, errors: err.fieldErrors || null })
          throw err
        })
        .finally(() => { if (session === generation.current) setIsSaving(false) })
    }

    if (type === 'restart') {
      setIsRestarting(true)
      isRestartingRef.current = true
      apiFetch('/api/restart', { method: 'POST' }).catch(() => {
        setIsRestarting(false)
        isRestartingRef.current = false
      })
      return
    }

    if (type === 'close_session') {
      apiFetch('/api/sessions/close', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: payload?.id || '' }),
      }).catch(() => {})
      return
    }

    if (type === 'update_password') {
      return apiFetch('/api/auth/change-password', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          username: payload?.username,
          password: payload?.password,
          current_password: payload?.currentPassword,
        }),
      })
    }

    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type, payload }))
    }
  }, [ws, loadConfig])

  // refreshConfig fetches the saved configuration again and shares it with every
  // page; a page that needs the current list (a refused stale save) gets back the
  // config in force, which is not this answer if a newer one was published first.
  const refreshConfig = useCallback((session) => loadConfig(`/api/config?_=${Date.now()}`, undefined, session), [loadConfig])

  return {
    stats,
    config,
    applyStreams,
    saveStatus,
    clearSaveStatus,
    isSaving,
    isRestarting,
    error,
    history,
    connHistory,
    streamHistory,
    wsStatus,
    ws,
    version,
    logs,
    indexerCaps,
    componentHealth,
    refreshComponentHealth,
    nzbAttemptsRefreshTrigger,
    sendCommand,
    refreshConfig,
    getSession,
  }
}
