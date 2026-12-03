// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { SearchPlansPage } from '@/components/SearchPlansPage'
import { presetPlan } from '@/lib/searchPlan'

const plan = (kind, name) => ({ name, ...presetPlan(kind, 'balanced') })

const config = {
  movie_search_queries: [plan('movie', 'MovieMain'), plan('movie', 'MovieSpare')],
  series_search_queries: [plan('series', 'TVMain'), plan('series', 'TVSpare')],
  streams: {
    Kids: { movie_search_queries: ['MovieMain'], series_search_queries: ['TVMain'] },
  },
}

function renderPage(kind) {
  const onPersist = vi.fn(() => Promise.resolve())
  render(<SearchPlansPage config={config} kind={kind} onPersist={onPersist} isSaving={false} saveStatus={{}} />)
  return onPersist
}

// The list rows are the buttons that carry a plan's name.
const rowNames = () => screen.getAllByRole('button').map((b) => b.querySelector('.font-medium')?.textContent).filter(Boolean)

const openDelete = () => fireEvent.click(screen.getByRole('button', { name: /^Delete$/ }))

describe('SearchPlansPage', () => {
  afterEach(cleanup)

  it('lists the plans of its own kind only, with who uses them', () => {
    renderPage('series')
    expect(rowNames()).toEqual(['TVMain', 'TVSpare'])
    expect(screen.queryByText('MovieMain')).toBeNull()
    expect(screen.getByText('Kids')).toBeTruthy()
    expect(screen.getByText('Not in use')).toBeTruthy()
  })

  // The listed plan and the saved one go through the same normalization; if
  // they drifted (key order, title canonicalization) opening the page would
  // read as an edit and save on its own.
  it('does not save a plan it has only opened', async () => {
    const onPersist = renderPage('series')
    await new Promise((resolve) => setTimeout(resolve, 800))
    expect(onPersist).not.toHaveBeenCalled()
    expect(screen.queryByText('Unsaved changes')).toBeNull()
  })

  it('auto-saves an edit under its own kind', async () => {
    const onPersist = renderPage('series')
    fireEvent.change(screen.getByPlaceholderText('Max'), { target: { value: '50' } })

    await waitFor(() => expect(onPersist).toHaveBeenCalledTimes(1), { timeout: 2000 })
    const payload = onPersist.mock.calls[0][0]
    expect(Object.keys(payload)).toEqual(['series_search_queries'])
    expect(payload.series_search_queries.map((p) => p.name)).toEqual(['TVMain', 'TVSpare'])
    expect(payload.series_search_queries[0].search_result_limit).toBe(50)
    expect(payload.series_search_queries[1].search_result_limit).toBe(0)
  })

  it('refuses to delete a plan a stream uses, and says which', () => {
    const onPersist = renderPage('movie')
    openDelete()

    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/cannot be deleted while assigned to stream\(s\): Kids/)).toBeTruthy()
    expect(within(dialog).queryByRole('button', { name: 'Delete' })).toBeNull()
    // The first Close is the footer button; the corner X is labelled Close too.
    fireEvent.click(within(dialog).getAllByRole('button', { name: 'Close' })[0])
    expect(onPersist).not.toHaveBeenCalled()
  })

  it('deletes an unused plan by saving the shorter list', () => {
    const onPersist = renderPage('movie')
    fireEvent.click(screen.getByText('MovieSpare'))
    openDelete()

    const dialog = screen.getByRole('dialog')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    expect(onPersist).toHaveBeenCalledTimes(1)
    expect(onPersist.mock.calls[0][0].movie_search_queries.map((p) => p.name)).toEqual(['MovieMain'])
  })
})
