// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { CatalogCollections } from '@/components/CatalogCollections'
import { MetadataPage } from '@/components/MetadataPage'

vi.mock('@/api', () => ({ apiFetch: vi.fn(() => Promise.resolve([])) }))
// jsdom has none, and the metadata page's slider measures itself with it.
vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })

const catalogs = [
  { id: 'tmdb.trending.movie', name: 'Trending Movies', type: 'movie' },
  { id: 'tmdb.trending.series', name: 'Trending Series', type: 'series' },
]
// "external.gone" is a member whose catalog is off the profile right now.
const saved = { id: 'a', name: 'Trending', catalogs: ['tmdb.trending.movie', 'external.gone'], poster: 'https://img.test/p.png' }

function renderCard(props = {}) {
  const onChange = vi.fn()
  const { container } = render(<CatalogCollections catalogs={catalogs} collections={[saved]} onChange={onChange} {...props} />)
  return { onChange, container }
}

function addCatalog(name) {
  fireEvent.keyDown(screen.getByRole('button', { name: 'Add catalog' }), { key: 'Enter' })
  fireEvent.click(screen.getByRole('menuitem', { name }))
}

const submit = (name) => fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name }))

describe('CatalogCollections', () => {
  afterEach(cleanup)

  it('adds a collection holding only what differs from the defaults', async () => {
    const { onChange } = renderCard({ collections: undefined })
    expect(screen.getByText(/every catalog is its own row/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Add collection' }))
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: ' Series ' } })
    addCatalog(/Trending Series/)
    submit('Add')
    await waitFor(() => expect(onChange).toHaveBeenCalledTimes(1))
    const [[next]] = onChange.mock.calls
    expect(next).toEqual([{ id: expect.stringMatching(/^c\w+$/), name: 'Series', catalogs: ['tmdb.trending.series'] }])
  })

  it('names what is missing instead of saving', () => {
    const { onChange } = renderCard({ collections: [] })
    fireEvent.click(screen.getByRole('button', { name: 'Add collection' }))
    fireEvent.change(screen.getByLabelText('Logo URL'), { target: { value: 'logo.png' } })
    submit('Add')
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getAllByText('Name is required.').length).toBeGreaterThan(0)
    expect(dialog.getByText('Pick at least one catalog.')).toBeTruthy()
    expect(dialog.getByText('Enter an http:// or https:// image URL.')).toBeTruthy()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('edits artwork and rows, and keeps members the profile does not serve now', async () => {
    const { onChange } = renderCard()
    fireEvent.click(screen.getByRole('button', { name: 'Edit Trending' }))
    addCatalog(/Trending Series/)
    fireEvent.change(screen.getByLabelText('Tile shape'), { target: { value: 'landscape' } })
    fireEvent.change(screen.getByLabelText('Tile image URL'), { target: { value: '' } })
    fireEvent.click(screen.getByLabelText('Keep these catalogs on the home screen'))
    submit('Save')
    await waitFor(() => expect(onChange).toHaveBeenCalledWith([
      { id: 'a', name: 'Trending', catalogs: ['tmdb.trending.movie', 'external.gone', 'tmdb.trending.series'], shape: 'landscape', keep_rows: true },
    ]))
  })

  it('counts only served catalogs and says when a collection is hidden', () => {
    renderCard({ collections: [saved, { id: 'b', name: 'Old', catalogs: ['external.gone'] }] })
    expect(screen.getByText('1 catalog')).toBeTruthy()
    expect(screen.getByText(/clients do not show it/)).toBeTruthy()
  })

  it('falls back to an icon when the artwork does not load', () => {
    const { container } = renderCard()
    fireEvent.error(container.querySelector('img'))
    expect(container.querySelector('img')).toBeNull()
  })

  it('removes a collection after confirming', () => {
    const { onChange } = renderCard()
    fireEvent.click(screen.getByRole('button', { name: 'Remove Trending' }))
    submit('Remove')
    expect(onChange).toHaveBeenCalledWith([])
  })
})

describe('duplicating a metadata profile', () => {
  afterEach(cleanup)

  // The id is what Jellyfin clients fetch artwork by, on every stream alike:
  // two profiles sharing one would show each other's tiles.
  it('gives the copied collections ids of their own', () => {
    const onPersist = vi.fn(() => Promise.resolve())
    const profile = { name: 'Main', catalogs: [], collections: [saved] }
    render(<MetadataPage config={{ metadata_profiles: [profile, { name: 'Bare', catalogs: [] }] }} onPersist={onPersist} />)
    fireEvent.click(screen.getByRole('button', { name: 'Duplicate' }))
    const [{ metadata_profiles: [original, , copy] }] = onPersist.mock.calls[0]
    expect(original.collections).toEqual([saved])
    expect(copy.collections).toEqual([{ ...saved, id: expect.stringMatching(/^c\w+$/) }])
  })
})
