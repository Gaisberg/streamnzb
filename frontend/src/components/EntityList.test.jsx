// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { EntityList } from '@/components/EntityList'

const makeItems = (names, extra = {}) => names.map((name) => ({
  id: name,
  name,
  status: { tone: 'ok', label: 'Active' },
  enabled: true,
  details: <p>details of {name}</p>,
  ...extra,
}))

const rowNames = () => screen.getAllByRole('button', { expanded: false }).map((button) => button.textContent.split('Active')[0])

describe('EntityList', () => {
  beforeEach(() => window.localStorage.clear())
  afterEach(cleanup)

  it('sorts by name and remembers the choice per list', () => {
    render(<EntityList label="Indexers" items={makeItems(['b', 'C', 'a'])} orderStorageKey="test-order" />)
    expect(rowNames()).toEqual(['b', 'C', 'a'])

    fireEvent.change(screen.getByLabelText('Indexers display order'), { target: { value: 'asc' } })
    expect(rowNames()).toEqual(['a', 'b', 'C'])
    expect(window.localStorage.getItem('test-order')).toBe('asc')

    cleanup()
    render(<EntityList label="Indexers" items={makeItems(['b', 'C', 'a'])} orderStorageKey="test-order" />)
    expect(rowNames()).toEqual(['a', 'b', 'C'])
  })

  it('offers drag handles only while showing the configured order', () => {
    render(<EntityList label="Providers" items={makeItems(['b', 'a'])} onMove={() => {}} />)
    expect(screen.getAllByRole('button', { name: 'Reorder' })).toHaveLength(2)

    fireEvent.change(screen.getByLabelText('Providers display order'), { target: { value: 'desc' } })
    expect(screen.queryByRole('button', { name: 'Reorder' })).toBeNull()
  })

  it('shows a search box on any list with more than one row', () => {
    const { rerender } = render(<EntityList label="Indexers" items={makeItems(['a'])} />)
    expect(screen.queryByRole('searchbox')).toBeNull()

    rerender(<EntityList label="Indexers" items={makeItems(['alpha', 'beta', 'gamma', 'delta', 'epsilon', 'zeta'])} />)
    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'ta' } })
    expect(rowNames()).toEqual(['beta', 'delta', 'zeta'])

    fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'nope' } })
    expect(screen.getByText(/No indexers match/)).toBeTruthy()
  })

  it('expands details and forwards the enabled switch', () => {
    const onToggleEnabled = vi.fn()
    render(<EntityList label="Indexers" items={makeItems(['a'], { onToggleEnabled })} />)

    expect(screen.queryByText('details of a')).toBeNull()
    fireEvent.click(screen.getByRole('button', { expanded: false }))
    expect(screen.getByText('details of a')).toBeTruthy()

    fireEvent.click(screen.getByRole('switch', { name: 'a enabled' }))
    expect(onToggleEnabled).toHaveBeenCalledWith(false)
  })
})
