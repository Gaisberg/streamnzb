// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import { SubtitlesPage } from '@/components/SubtitlesPage'
import { useAdminRuntime } from '@/hooks/useAdminRuntime'

// Everything in the API module is real except apiFetch, which a test scripts or hands back to the real one.
vi.mock('@/api', async () => {
  const actual = await vi.importActual('@/api')
  return { ...actual, apiFetch: vi.fn() }
})
import { apiFetch, UNAUTHORIZED_EVENT } from '@/api'
const realApiFetch = (await vi.importActual('@/api')).apiFetch

const A = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-A/manifest.json' }
const B = { name: 'Beta', url: 'https://b.example.com/apikey=KEY-B/manifest.json' }
const C = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-C/manifest.json' }
const D = { name: 'Alpha', url: 'https://a.example.com/apikey=KEY-D/manifest.json' }

const deferred = () => { let resolve; let reject; const promise = new Promise((res, rej) => { resolve = res; reject = rej }); return { promise, resolve, reject } }
const idle = { authenticated: false, hasLoggedOutRef: { current: false }, setAuthenticated() {}, setCurrentUser() {}, setMustChangePassword() {} }
const conflict = () => Object.assign(new Error('Validation failed'), { fieldErrors: { subtitle_providers: 'The providers changed since this page loaded.' } })

// scriptApi answers every GET of the config with a promise the test settles by
// hand, in the order they were sent, and every PUT with whatever put returns.
function scriptApi(put = () => Promise.resolve({ message: 'Saved.' })) {
  const gets = []
  const puts = []
  apiFetch.mockImplementation((path, options) => {
    if (path.startsWith('/api/info')) return Promise.resolve({})
    if (options?.method === 'PUT') {
      const payload = JSON.parse(options.body)
      puts.push(payload)
      return put(payload)
    }
    const get = deferred()
    gets.push(get)
    return get.promise
  })
  return { gets, puts }
}

describe('useAdminRuntime config responses', () => {
  afterEach(() => { cleanup(); vi.resetAllMocks() })

  it('publishes an answer only if no later request has been published', async () => {
    const { gets } = scriptApi()
    const { result } = renderHook(() => useAdminRuntime(idle))
    let older
    let newer
    act(() => { older = result.current.refreshConfig() })
    act(() => { newer = result.current.refreshConfig() })
    await act(async () => { gets[1].resolve({ subtitle_providers: [D] }); await newer })
    expect(result.current.config.subtitle_providers).toEqual([D])
    let answer
    await act(async () => { gets[0].resolve({ subtitle_providers: [C] }); answer = await older })
    expect(result.current.config.subtitle_providers).toEqual([D]) // the older answer is not published
    expect(answer.subtitle_providers).toEqual([D]) // and its caller is given the config in force
  })

  it('still publishes answers that arrive in the order they were sent', async () => {
    const { gets } = scriptApi()
    const { result } = renderHook(() => useAdminRuntime(idle))
    let first
    let second
    act(() => { first = result.current.refreshConfig() })
    act(() => { second = result.current.refreshConfig() })
    await act(async () => { gets[0].resolve({ subtitle_providers: [C] }); await first })
    expect(result.current.config.subtitle_providers).toEqual([C])
    await act(async () => { gets[1].resolve({ subtitle_providers: [D] }); await second })
    expect(result.current.config.subtitle_providers).toEqual([D])
  })

  it('does not let an older answer replace the config a later save published', async () => {
    const { gets } = scriptApi()
    const { result } = renderHook(() => useAdminRuntime(idle))
    let refresh
    let save
    act(() => { refresh = result.current.refreshConfig() })
    act(() => { save = result.current.sendCommand('save_config', { log_level: 'DEBUG' }) })
    await waitFor(() => expect(gets).toHaveLength(2)) // the save's own fetch of what it stored
    await act(async () => { gets[1].resolve({ subtitle_providers: [D] }); await save })
    await act(async () => { gets[0].resolve({ subtitle_providers: [C] }); await refresh })
    expect(result.current.config.subtitle_providers).toEqual([D])
  })

  it('a failed fetch leaves the published config alone', async () => {
    const { gets } = scriptApi()
    const { result } = renderHook(() => useAdminRuntime(idle))
    let first
    act(() => { first = result.current.refreshConfig() })
    await act(async () => { gets[0].resolve({ subtitle_providers: [C] }); await first })
    let failed
    act(() => { failed = result.current.refreshConfig() })
    await act(async () => { gets[1].reject(new Error('network')); await failed.catch(() => {}) })
    expect(result.current.config.subtitle_providers).toEqual([C])
  })
})

describe('a session that has ended', () => {
  // A logged-in runtime opens a socket; a fake one lets the test log out and back in.
  class FakeSocket {
    static CONNECTING = 0
    static OPEN = 1
    static CLOSING = 2
    static CLOSED = 3
    readyState = 0
    close() { this.readyState = 3 }
    send() {}
  }
  afterEach(() => { cleanup(); vi.resetAllMocks(); vi.unstubAllGlobals() })
  const session = (props) => renderHook((p) => useAdminRuntime({ ...idle, authenticated: p.authenticated }), { initialProps: props })
  const heldPut = () => {
    const put = deferred()
    const api = scriptApi(() => put.promise)
    return { ...api, put }
  }

  it('starts no refetch and publishes nothing when a save that began in it succeeds after the reset', async () => {
    vi.stubGlobal('WebSocket', FakeSocket)
    const { gets, put } = heldPut()
    const { result, rerender } = session({ authenticated: true })
    let save
    act(() => { save = result.current.sendCommand('save_config', { log_level: 'DEBUG' }) })
    rerender({ authenticated: false }) // logged out while it was saving
    await act(async () => { put.resolve({ message: 'Saved.' }); await save })
    expect(gets).toHaveLength(0) // no refetch
    expect(result.current.config).toBeNull()
    expect(result.current.saveStatus.type).toBe('')
    expect(result.current.isSaving).toBe(false)
  })

  it('discards a configuration answer that was on its way when the runtime reset', async () => {
    vi.stubGlobal('WebSocket', FakeSocket)
    const { gets } = scriptApi()
    const { result, rerender } = session({ authenticated: true })
    let refresh
    act(() => { refresh = result.current.refreshConfig() })
    rerender({ authenticated: false })
    let answer
    await act(async () => { gets[0].resolve({ subtitle_providers: [C] }); answer = await refresh })
    expect(result.current.config).toBeNull()
    expect(answer).toBeNull() // and the caller is not handed it either
  })

  it('cannot alter a newer session when the old save finishes', async () => {
    vi.stubGlobal('WebSocket', FakeSocket)
    const { gets, put } = heldPut()
    const { result, rerender } = session({ authenticated: true })
    let save
    act(() => { save = result.current.sendCommand('save_config', { log_level: 'DEBUG' }) })
    rerender({ authenticated: false })
    rerender({ authenticated: true }) // the next session begins before the old save answers
    let refresh
    act(() => { refresh = result.current.refreshConfig() })
    await act(async () => { gets[0].resolve({ subtitle_providers: [D] }); await refresh })
    expect(result.current.config.subtitle_providers).toEqual([D])
    await act(async () => { put.resolve({ message: 'Saved.' }); await save })
    expect(gets).toHaveLength(1) // the old save started no fetch
    expect(result.current.config.subtitle_providers).toEqual([D])
    expect(result.current.saveStatus.type).toBe('')
  })

  it('still refetches and publishes after a save in the current session', async () => {
    vi.stubGlobal('WebSocket', FakeSocket)
    const { gets, put } = heldPut()
    const { result } = session({ authenticated: true })
    let save
    act(() => { save = result.current.sendCommand('save_config', { log_level: 'DEBUG' }) })
    expect(result.current.isSaving).toBe(true)
    put.resolve({ message: 'Saved.' })
    await waitFor(() => expect(gets).toHaveLength(1))
    await act(async () => { gets[0].resolve({ subtitle_providers: [D] }); await save })
    expect(result.current.config.subtitle_providers).toEqual([D])
    expect(result.current.saveStatus.type).toBe('success')
    expect(result.current.isSaving).toBe(false)
  })

  it('does not publish a failed save into a session that ended', async () => {
    vi.stubGlobal('WebSocket', FakeSocket)
    const put = deferred()
    scriptApi(() => put.promise)
    const { result, rerender } = session({ authenticated: true })
    let save
    act(() => { save = result.current.sendCommand('save_config', { log_level: 'DEBUG' }) })
    rerender({ authenticated: false })
    await act(async () => { put.reject(new Error('Validation failed')); await save.catch(() => {}) })
    expect(result.current.saveStatus.type).toBe('')
  })
})

describe('queued writes belong to the session they were intended in', () => {
  class FakeSocket {
    static CONNECTING = 0
    static OPEN = 1
    static CLOSING = 2
    static CLOSED = 3
    readyState = 0
    close() { this.readyState = 3 }
    send() {}
  }
  afterEach(() => { cleanup(); vi.resetAllMocks(); vi.unstubAllGlobals() })
  const urlInput = (index) => screen.getAllByLabelText('Provider manifest URL')[index]
  const nameInput = (index) => screen.getAllByLabelText('Provider name')[index]
  const typeInto = (input, value) => { fireEvent.change(input, { target: { value } }); fireEvent.blur(input) }
  const settle = () => new Promise((r) => setTimeout(r, 50))

  it('sends nothing for a write queued in a session that has ended, and the next session saves normally', async () => {
    vi.stubGlobal('WebSocket', FakeSocket)
    // The in-memory configuration; the first save is held at the server.
    const server = { store: [A, B] }
    const first = deferred()
    let putCount = 0
    const api = scriptApi((payload) => {
      putCount++
      const answer = () => {
        if (JSON.stringify(payload.subtitle_providers_expect) !== JSON.stringify(server.store)) return Promise.reject(conflict())
        server.store = payload.subtitle_providers
        return Promise.resolve({ message: 'Saved.' })
      }
      return putCount === 1 ? first.promise.then(answer) : answer()
    })
    const toast = { show: vi.fn(), clear: vi.fn() }
    let runtime
    function Harness({ signedIn }) {
      runtime = useAdminRuntime({ ...idle, authenticated: signedIn })
      return signedIn ? <SubtitlesPage key="page" config={runtime.config} sendCommand={runtime.sendCommand} toast={toast} refreshConfig={runtime.refreshConfig} getSession={runtime.getSession} /> : null
    }
    const load = async (n) => {
      await act(async () => {
        const loaded = runtime.refreshConfig()
        api.gets[n].resolve({ subtitle_providers: server.store })
        await loaded
      })
      await waitFor(() => expect(urlInput(0).value).toBe(server.store[0].url))
    }
    const { rerender } = render(<Harness signedIn />)
    await load(0)
    typeInto(nameInput(0), 'Alpha 2') // the rename: its save is held
    await waitFor(() => expect(api.puts).toHaveLength(1))
    typeInto(urlInput(0), 'https://a.example.com/apikey=KEY-A-NEW/manifest.json') // queued behind it
    rerender(<Harness signedIn={false} />) // logged out: the page is gone, its queue is not
    rerender(<Harness signedIn />) // and signed in again
    await load(1)
    await act(async () => { first.resolve({}); await settle() }) // the old save completes
    await settle()
    expect(api.puts).toHaveLength(1) // the queued write sent nothing
    expect(server.store).toEqual([{ name: 'Alpha 2', url: A.url }, B]) // the URL intention never reached the server
    expect(api.gets).toHaveLength(2) // and the old save refetched nothing
    await load(2) // the new session sees the rename the old save made
    await waitFor(() => expect(nameInput(0).value).toBe('Alpha 2'))
    typeInto(urlInput(0), 'https://a.example.com/apikey=KEY-A-MINE/manifest.json') // the new session's own edit
    await waitFor(() => expect(api.puts).toHaveLength(2))
    await waitFor(() => expect(server.store[0].url).toBe('https://a.example.com/apikey=KEY-A-MINE/manifest.json'))
  })
})

describe('the 401 of a session that has ended', () => {
  class FakeSocket {
    static CONNECTING = 0
    static OPEN = 1
    static CLOSING = 2
    static CLOSED = 3
    readyState = 0
    close() { this.readyState = 3 }
    send() {}
  }
  const unauthorized = []
  const listener = (e) => unauthorized.push(e.detail)
  const reply = (status, body = {}) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })

  // The real apiFetch over a fetch whose answers the test holds; each call waits in its list.
  function holdFetch() {
    const calls = []
    vi.stubGlobal('fetch', vi.fn((url, options = {}) => {
      if (String(url).includes('/api/info')) return Promise.resolve(reply(200))
      const held = deferred()
      calls.push({ url: String(url), method: options.method || 'GET', answer: (response) => held.resolve(response) })
      return held.promise
    }))
    apiFetch.mockImplementation(realApiFetch)
    return calls
  }
  const session = (props) => renderHook((p) => useAdminRuntime({ ...idle, authenticated: p.authenticated }), { initialProps: props })

  beforeEach(() => { unauthorized.length = 0; window.addEventListener(UNAUTHORIZED_EVENT, listener); vi.stubGlobal('WebSocket', FakeSocket) })
  afterEach(() => { window.removeEventListener(UNAUTHORIZED_EVENT, listener); cleanup(); vi.resetAllMocks(); vi.unstubAllGlobals() })

  it.each([
    ['a save', (rt) => rt.sendCommand('save_config', { log_level: 'DEBUG' }), 'PUT'],
    ['a configuration refresh', (rt) => rt.refreshConfig(), 'GET'],
    ['a component-health refresh', (rt) => rt.refreshComponentHealth(), 'GET'],
  ])('does not log out the new session when %s answers 401 after signing in again', async (_name, start, method) => {
    const calls = holdFetch()
    const { result, rerender } = session({ authenticated: true })
    let started
    act(() => { started = start(result.current) })
    rerender({ authenticated: false })
    rerender({ authenticated: true })
    await act(async () => { calls.at(-1).answer(reply(401, { error: 'Unauthorized' })); await Promise.resolve(started).catch(() => {}) })
    expect(calls.at(-1).method).toBe(method)
    expect(unauthorized).toHaveLength(0)
  })

  it.each([
    ['a save', (rt) => rt.sendCommand('save_config', { log_level: 'DEBUG' })],
    ['a configuration refresh', (rt) => rt.refreshConfig()],
    ['a component-health refresh', (rt) => rt.refreshComponentHealth()],
  ])('still logs out when %s answers 401 in the session that began it', async (_name, start) => {
    const calls = holdFetch()
    const { result } = session({ authenticated: true })
    let started
    act(() => { started = start(result.current) })
    await act(async () => { calls.at(-1).answer(reply(401, { error: 'Unauthorized' })); await Promise.resolve(started).catch(() => {}) })
    expect(unauthorized).toHaveLength(1)
    expect(unauthorized[0].status).toBe(401)
  })
})

describe('a stale conflict on the Subtitles page, with the runtime hook behind it', () => {
  afterEach(() => { cleanup(); vi.resetAllMocks() })

  const draft = 'https://b.example.com/apikey=KEY-B2/manifest.json'
  const urlInput = (index) => screen.getAllByLabelText('Provider manifest URL')[index]
  const typeInto = (input, value) => { fireEvent.change(input, { target: { value } }); fireEvent.blur(input) }

  function mount(api) {
    const toast = { show: vi.fn(), clear: vi.fn() }
    let runtime
    function Harness() {
      runtime = useAdminRuntime(idle)
      return <SubtitlesPage config={runtime.config} sendCommand={runtime.sendCommand} toast={toast} refreshConfig={runtime.refreshConfig} getSession={runtime.getSession} />
    }
    render(<Harness />)
    const load = async () => {
      await act(async () => {
        const first = runtime.refreshConfig()
        api.gets[0].resolve({ subtitle_providers: [A, B] })
        await first
      })
      await waitFor(() => expect(urlInput(0).value).toBe(A.url))
    }
    return { toast, load, runtime: () => runtime }
  }

  // The first save of a list is refused as stale; every other save is accepted.
  const refuseSubtitleSaves = (payload) => ('subtitle_providers' in payload ? Promise.reject(conflict()) : Promise.resolve({ message: 'Saved.' }))

  it('does not go back to the older answer when a later save published a newer config first', async () => {
    const api = scriptApi(refuseSubtitleSaves)
    const { load, runtime } = mount(api)
    await load()
    typeInto(urlInput(1), draft) // refused as stale: the page asks for the current list
    await waitFor(() => expect(api.gets).toHaveLength(2)) // that request captures C, and is slow
    let other
    act(() => { other = runtime().sendCommand('save_config', { log_level: 'DEBUG' }) }) // a save from elsewhere
    await waitFor(() => expect(api.gets).toHaveLength(3))
    await act(async () => { api.gets[2].resolve({ subtitle_providers: [D, B] }); await other })
    await act(async () => { api.gets[1].resolve({ subtitle_providers: [C, B] }) }) // the older answer, late
    await waitFor(() => expect(urlInput(0).value).toBe(D.url))
    expect(runtime().config.subtitle_providers).toEqual([D, B])
    expect(urlInput(1).value).toBe(draft) // what was typed stays
    expect(api.puts.filter((p) => 'subtitle_providers' in p)).toHaveLength(1) // and nothing was replayed
    api.puts.length = 0
    fireEvent.blur(urlInput(1)) // an explicit retry is built on the config in force
    await waitFor(() => expect(api.puts).toHaveLength(1))
    expect(api.puts[0].subtitle_providers_expect).toEqual([D, B])
  })

  it('stays safe while the current list cannot be fetched', async () => {
    const api = scriptApi(refuseSubtitleSaves)
    const { load, toast } = mount(api)
    await load()
    typeInto(urlInput(1), draft)
    await waitFor(() => expect(api.gets).toHaveLength(2))
    await act(async () => { api.gets[1].reject(new Error('network')) })
    fireEvent.blur(urlInput(1)) // tries to fetch again before it would send anything
    await waitFor(() => expect(api.gets).toHaveLength(3))
    await act(async () => { api.gets[2].reject(new Error('network')) })
    await waitFor(() => expect(toast.show).toHaveBeenLastCalledWith(expect.objectContaining({ message: expect.stringContaining('could not be loaded') })))
    expect(api.puts.filter((p) => 'subtitle_providers' in p)).toHaveLength(1) // nothing built on the old list was sent
    for (const [message] of toast.show.mock.calls) expect(JSON.stringify(message)).not.toContain('KEY-')
  })
})
