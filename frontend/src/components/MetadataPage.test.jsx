// @vitest-environment jsdom
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { apiFetch } from '@/api'
import { MetadataPage } from '@/components/MetadataPage'

vi.mock('@/api', () => ({ apiFetch: vi.fn() }))

// Dragging needs layout jsdom lacks, so stand in a button that moves row 0 down.
vi.mock('@/components/SortableList', () => ({
  SortableList: ({ onMove, children }) => <><button onClick={() => onMove(0, 1)}>Move first down</button>{children}</>,
  SortableRow: ({ children }) => <div>{children}</div>,
}))

const registry = [
  { id: 'trend', name: 'Trending', type: 'movie', provider: 'tmdb', default_enabled: true },
  { id: 'popular', name: 'Popular', type: 'movie', provider: 'tmdb', default_enabled: true },
  { id: 'top', name: 'Top Rated', type: 'movie', provider: 'tmdb' },
]

const click = (name) => fireEvent.click(screen.getByRole('button', { name }))

async function renderPage(profile) {
  const onPersist = vi.fn()
  render(<MetadataPage config={{ metadata_profiles: [{ name: 'Default', ...profile }] }} onPersist={onPersist} />)
  await act(async () => {})
  // saved runs the auto-save debounce and returns the profile it wrote last.
  const saved = () => {
    act(() => { vi.advanceTimersByTime(1000) })
    return onPersist.mock.lastCall?.[0].metadata_profiles[0]
  }
  return { onPersist, saved }
}

function rename(from, to, key) {
  click(`Rename ${from}`)
  const input = screen.getByRole('textbox', { name: `Rename ${from}` })
  fireEvent.change(input, { target: { value: to } })
  if (key) fireEvent.keyDown(input, { key })
  else click(`Save ${from}`)
}

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.useFakeTimers()
  apiFetch.mockImplementation(async (path) => (path === '/api/metadata/catalogs' ? registry : []))
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe('MetadataPage catalog names', () => {
  it('renames a default-list row, then resets it', async () => {
    const { saved } = await renderPage({ catalogs: null })
    rename('Trending', '  Filmes 映画  ')
    expect(saved().catalogs).toEqual([
      { id: 'trend', enabled: true, name: 'Filmes 映画' },
      { id: 'popular', enabled: true },
    ])
    click('Reset Filmes 映画 to default name')
    expect(saved().catalogs[0].name).toBeUndefined()
    expect(screen.getByText('Trending')).toBeTruthy()
  })

  it('saves nothing on cancel, Escape or an unchanged name', async () => {
    const { onPersist, saved } = await renderPage({ catalogs: null })
    click('Rename Trending')
    click('Cancel rename')
    rename('Trending', 'Other', 'Escape')
    rename('Trending', 'Trending')
    rename('Trending', '   ', 'Enter')
    saved()
    expect(onPersist).not.toHaveBeenCalled()
  })

  it('drops the override when cleared or set to the default', async () => {
    const { saved } = await renderPage({ catalogs: [{ id: 'trend', enabled: true, name: 'Mine' }, { id: 'popular', enabled: true, name: 'Yours' }] })
    rename('Mine', '  ')
    expect(saved().catalogs[0].name).toBeUndefined()
    rename('Yours', 'Popular')
    expect(saved().catalogs[1].name).toBeUndefined()
  })

  it('keeps names across unrelated removal, addition, and a remove then re-add', async () => {
    const { saved } = await renderPage({
      catalogs: [{ id: 'trend', enabled: true, name: 'Mine' }, { id: 'popular', enabled: true }, { id: 'top', enabled: false, name: 'Best' }],
    })
    click('Remove Popular')
    expect(saved().catalogs).toEqual([{ id: 'trend', enabled: true, name: 'Mine' }, { id: 'top', enabled: false, name: 'Best' }])
    click('Remove Mine')
    expect(saved().catalogs).toEqual([{ id: 'trend', enabled: false, name: 'Mine' }, { id: 'top', enabled: false, name: 'Best' }])
    fireEvent.click(screen.getAllByRole('button', { name: 'Add catalog' })[0])
    fireEvent.click(screen.getByText('Mine'))
    expect(saved().catalogs).toEqual([{ id: 'trend', enabled: true, name: 'Mine' }, { id: 'top', enabled: false, name: 'Best' }])
  })

  it('keeps names with their rows when reordered', async () => {
    const { saved } = await renderPage({ catalogs: [{ id: 'trend', enabled: true, name: 'Mine' }, { id: 'popular', enabled: true }] })
    fireEvent.click(screen.getAllByRole('button', { name: 'Move first down' })[0])
    expect(saved().catalogs).toEqual([{ id: 'popular', enabled: true }, { id: 'trend', enabled: true, name: 'Mine' }])
  })

  it('drops an open rename when another profile is selected', async () => {
    const onPersist = vi.fn()
    render(<MetadataPage config={{ metadata_profiles: [{ name: 'Default' }, { name: 'Kids' }] }} onPersist={onPersist} />)
    await act(async () => {})
    click('Rename Trending')
    fireEvent.click(screen.getByText('Kids'))
    expect(screen.queryByRole('textbox', { name: 'Rename Trending' })).toBeNull()
  })

  // Simkl rows leave the registry while no account is linked, but stay saved.
  it('renames and resets without touching saved entries that are not shown', async () => {
    const catalogs = [
      { id: 'simkl.watching', enabled: true, name: 'Queue' },
      { id: 'trend', enabled: true },
      { id: 'simkl.dropped', enabled: false },
      { id: 'popular', enabled: true, name: 'Hits' },
      { id: 'top', enabled: false },
    ]
    const original = structuredClone(catalogs)
    const { saved } = await renderPage({ catalogs })
    const renamed = structuredClone(original)
    renamed[1].name = 'Mine'
    rename('Trending', 'Mine')
    expect(saved().catalogs).toEqual(renamed)
    click('Reset Hits to default name')
    delete renamed[3].name
    expect(saved().catalogs).toEqual(renamed)
    expect(catalogs).toEqual(original)
  })

  describe('with Simkl rows hidden while unlinked', () => {
    const queue = { id: 'simkl.watching.series', enabled: true, name: 'Queue' }
    const dropped = { id: 'simkl.dropped.series', enabled: false, name: 'Gave up' }
    const plan = { id: 'simkl.plantowatch.movie', enabled: true }
    const trend = { id: 'trend', enabled: true }
    const popular = { id: 'popular', enabled: true, name: 'Hits' }
    const top = { id: 'top', enabled: true }
    const add = (name) => {
      fireEvent.click(screen.getAllByRole('button', { name: 'Add catalog' })[0])
      fireEvent.click(screen.getByText(name))
    }

    it.each([
      ['add', [queue, trend, dropped, popular, plan], () => add('Top Rated'), [queue, trend, dropped, popular, plan, top]],
      ['remove', [queue, trend, dropped, popular, plan, top], () => click('Remove Trending'), [queue, dropped, popular, plan, top]],
      ['reorder', [queue, trend, dropped, popular, plan, top], () => fireEvent.click(screen.getAllByRole('button', { name: 'Move first down' })[0]), [queue, dropped, popular, trend, plan, top]],
      ['removal of the last visible row', [queue, trend, dropped], () => click('Remove Trending'), [queue, dropped]],
    ])('keeps them whole and in place on %s', async (_, catalogs, change, expected) => {
      const { saved } = await renderPage({ catalogs })
      expect(screen.queryByText('Queue')).toBeNull()
      change()
      expect(saved().catalogs).toEqual(expected)
    })

    it('keeps them when an imported row is added or removed', async () => {
      const external = { id: 'external.x', name: 'Imported', remote_type: 'movie', remote_id: 'r', manifest_url: 'https://example.com/manifest.json' }
      apiFetch.mockImplementation(async (path) => {
        if (path === '/api/metadata/catalogs') return registry
        if (path === '/api/metadata/sources/inspect') return { name: 'Other', kind: 'manifest', catalogs: [{ name: 'Fresh', remote_type: 'movie', remote_id: 'f' }] }
        return []
      })
      const { saved } = await renderPage({ catalogs: [queue, { id: 'external.x', enabled: true }, dropped, trend], external_catalogs: [external] })
      click('Remove Imported')
      expect(saved().catalogs).toEqual([queue, dropped, trend])
      fireEvent.click(screen.getAllByRole('button', { name: 'Add catalog' })[0])
      const dialog = within(screen.getByRole('dialog'))
      fireEvent.change(dialog.getByRole('textbox'), { target: { value: 'https://example.org/manifest.json' } })
      await act(async () => { fireEvent.click(dialog.getByRole('button', { name: 'Check source' })) })
      fireEvent.click(dialog.getByText('Fresh'))
      expect(saved().catalogs).toEqual([queue, dropped, trend, { id: expect.stringMatching(/^external\./), enabled: true }])
    })

    it('still drops unknown ids that a save would refuse', async () => {
      const { saved } = await renderPage({ catalogs: [queue, { id: 'external.gone', enabled: true }, { id: 'retired', enabled: true, name: 'Old' }, trend, popular] })
      click('Remove Hits')
      expect(saved().catalogs).toEqual([queue, trend, { ...popular, enabled: false }])
    })
  })

  it('drops an unsaved rename when the profile being edited is deleted', async () => {
    const survivor = { name: 'Kids', catalogs: [{ id: 'trend', enabled: true, name: 'Cartoons' }] }
    const onPersist = vi.fn()
    // Feeds the saved list back as the server's config broadcast would.
    function Harness() {
      const [profiles, setProfiles] = useState([{ name: 'Default', catalogs: [{ id: 'trend', enabled: true }] }, survivor])
      const persist = (patch) => { onPersist(patch); setProfiles(patch.metadata_profiles) }
      return <MetadataPage config={{ metadata_profiles: profiles }} onPersist={persist} />
    }
    render(<Harness />)
    await act(async () => {})
    click('Rename Trending')
    fireEvent.change(screen.getByRole('textbox', { name: 'Rename Trending' }), { target: { value: 'Leaked' } })
    click('Delete')
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Delete' }))
    await act(async () => { vi.advanceTimersByTime(1000) })

    expect(screen.queryByRole('textbox', { name: /^Rename / })).toBeNull()
    expect(screen.queryByDisplayValue('Leaked')).toBeNull()
    expect(screen.getByText('Cartoons')).toBeTruthy()
    expect(onPersist.mock.calls).toEqual([[{ metadata_profiles: [survivor] }]])
  })

  it('keeps a saved catalog name when the profile is renamed', async () => {
    const { saved } = await renderPage({ catalogs: null })
    rename('Trending', 'Mine')
    saved()
    fireEvent.change(screen.getByRole('textbox', { name: 'metadata profile name' }), { target: { value: 'Living Room' } })
    expect(saved()).toMatchObject({ name: 'Living Room', catalogs: [{ id: 'trend', name: 'Mine' }, { id: 'popular' }] })
  })

  // The server serves the first enabled entry of an id; later duplicates are noise.
  describe.each([
    ['a later disabled entry without a name', 'Family Picks', { enabled: false }],
    ['a later disabled entry with another name', 'Family Picks', { enabled: false, name: 'Stale' }],
    ['a later enabled entry with another name', 'Family Picks', { enabled: true, name: 'Stale' }],
    ['only a later entry having a name', undefined, { enabled: true, name: 'Stale' }],
  ])('with duplicate ids: %s', (_, name, duplicate) => {
    const first = { id: 'trend', enabled: true, ...(name && { name }) }
    const shows = { id: 'popular', enabled: true, name: 'Shows' }
    it.each([
      ['reorder', () => fireEvent.click(screen.getAllByRole('button', { name: 'Move first down' })[0]), [shows, first]],
      ['add', () => {
        fireEvent.click(screen.getAllByRole('button', { name: 'Add catalog' })[0])
        fireEvent.click(screen.getByText('Top Rated'))
      }, [first, shows, { id: 'top', enabled: true }]],
      ['remove', () => click('Remove Shows'), [first, { ...shows, enabled: false }]],
    ])('shows the served name and keeps it on %s', async (_, change, expected) => {
      const { saved } = await renderPage({ catalogs: [first, shows, { id: 'trend', ...duplicate }] })
      expect(screen.getByRole('button', { name: `Rename ${name ?? 'Trending'}` })).toBeTruthy()
      change()
      expect(saved().catalogs).toEqual(expected)
    })
  })

  it('renames and resets only the entry the server serves', async () => {
    const catalogs = [
      { id: 'simkl.watching', enabled: true, name: 'Queue' },
      { id: 'trend', enabled: true, name: 'First' },
      { id: 'top', enabled: false },
      { id: 'trend', enabled: true, name: 'Second' },
      { id: 'trend', enabled: false, name: 'Third' },
    ]
    const original = structuredClone(catalogs)
    const { saved } = await renderPage({ catalogs })
    const expected = structuredClone(original)
    expected[1].name = 'Mine'
    rename('First', 'Mine')
    expect(saved().catalogs).toEqual(expected)
    click('Reset Mine to default name')
    delete expected[1].name
    expect(saved().catalogs).toEqual(expected)
    expect(screen.getByRole('button', { name: 'Rename Trending' })).toBeTruthy()
    expect(catalogs).toEqual(original)
  })

  it.each([
    ['the served name, not a stale duplicate', 'Family Picks', [
      { id: 'trend', enabled: true, name: 'Family Picks' },
      { id: 'popular', enabled: true },
      { id: 'trend', enabled: false, name: 'Stale' },
    ], () => click('Remove Family Picks')],
    ['the last of several disabled entries', 'Newer', [
      { id: 'popular', enabled: true },
      { id: 'trend', enabled: false, name: 'Older' },
      { id: 'trend', enabled: false, name: 'Newer' },
    ], () => {}],
  ])('re-adds a catalog with %s', async (_, name, catalogs, remove) => {
    const { saved } = await renderPage({ catalogs })
    remove()
    fireEvent.click(screen.getAllByRole('button', { name: 'Add catalog' })[0])
    fireEvent.click(screen.getByText(name))
    expect(saved().catalogs.filter((toggle) => toggle.id === 'trend')).toEqual([{ id: 'trend', enabled: true, name }])
  })

  it.each(['trending', 'mine'])('finds a removed renamed catalog by searching "%s"', async (query) => {
    await renderPage({ catalogs: [{ id: 'trend', enabled: true, name: 'Mine' }, { id: 'popular', enabled: true }] })
    click('Remove Mine')
    fireEvent.click(screen.getAllByRole('button', { name: 'Add catalog' })[0])
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByRole('textbox'), { target: { value: query } })
    expect(dialog.getByText('Mine')).toBeTruthy()
    expect(dialog.getByText('Trending')).toBeTruthy()
    expect(dialog.queryByText('Top Rated')).toBeNull()
  })

  it('keeps imported catalogs when a rename materializes the default list', async () => {
    const source = { remote_type: 'movie', remote_id: 'r', manifest_url: 'https://example.com/manifest.json' }
    const external_catalogs = [{ ...source, id: 'external.a', name: 'First import' }, { ...source, id: 'external.b', name: 'Second import' }]
    const { saved } = await renderPage({ catalogs: null, external_catalogs })
    rename('Trending', 'Mine')
    expect(saved().catalogs).toEqual([
      { id: 'trend', enabled: true, name: 'Mine' },
      { id: 'popular', enabled: true },
      { id: 'external.a', enabled: true },
      { id: 'external.b', enabled: true },
    ])
  })

  it.each([
    ['its own custom name', [{ id: 'trend', enabled: true, name: 'Grown ups' }], [{ id: 'trend', enabled: true, name: 'Cartoons' }], 'Grown ups'],
    ['typed text on a default list', null, null, 'Trending'],
  ])('drops an open rename holding %s when the profile is replaced', async (_, before, after, shown) => {
    const onPersist = vi.fn()
    const page = (name, catalogs) => <MetadataPage config={{ metadata_profiles: [{ name, catalogs }] }} onPersist={onPersist} />
    const view = render(page('Adults', before))
    await act(async () => {})
    click(`Rename ${shown}`)
    fireEvent.change(screen.getByRole('textbox', { name: `Rename ${shown}` }), { target: { value: 'Typed' } })
    view.rerender(page('Kids', after))
    await act(async () => {})
    expect(screen.queryByRole('textbox', { name: /^Rename / })).toBeNull()
    act(() => { vi.advanceTimersByTime(1000) })
    expect(onPersist).not.toHaveBeenCalled()
  })

  it('keeps an open rename while the profile itself is renamed and saved', async () => {
    function Harness() {
      const [config, setConfig] = useState({ metadata_profiles: [{ name: 'Default' }] })
      return <MetadataPage config={config} onPersist={setConfig} />
    }
    render(<Harness />)
    await act(async () => {})
    click('Rename Trending')
    fireEvent.change(screen.getByRole('textbox', { name: 'metadata profile name' }), { target: { value: 'Family' } })
    await act(async () => { vi.advanceTimersByTime(2000) })
    expect(screen.getByRole('textbox', { name: 'Rename Trending' })).toBeTruthy()
  })

  it('renames an imported row on its source entry, not the toggle', async () => {
    const external = { id: 'external.x', name: 'Imported', remote_type: 'movie', manifest_url: 'https://example.com/manifest.json' }
    const { saved } = await renderPage({ catalogs: [{ id: 'external.x', enabled: true }], external_catalogs: [external] })
    rename('Imported', 'Renamed')
    expect(saved().external_catalogs[0].name).toBe('Renamed')
    expect(saved().catalogs).toEqual([{ id: 'external.x', enabled: true }])
    expect(screen.queryByRole('button', { name: /to default name/ })).toBeNull()
  })
})
