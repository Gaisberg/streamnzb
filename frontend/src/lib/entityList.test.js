import { describe, expect, it } from 'vitest'
import { filterItems, moveItem, normalizeDisplayOrder, orderItems } from './entityList'

const items = [
  { id: 'a', name: 'nzbgeek', searchText: 'https://api.nzbgeek.info' },
  { id: 'b', name: 'Althub', searchText: 'https://api.althub.co.za' },
  { id: 'c', name: 'drunkenslug', searchText: 'https://drunkenslug.com' },
  { id: 'd', name: 'indexer 10' },
  { id: 'e', name: 'indexer 2' },
]
const ids = (list) => list.map((item) => item.id)

describe('orderItems', () => {
  it('keeps the configured order and does not mutate the input', () => {
    const copy = [...items]
    expect(ids(orderItems(items, 'configured'))).toEqual(['a', 'b', 'c', 'd', 'e'])
    orderItems(items, 'asc')
    expect(items).toEqual(copy)
  })

  it('sorts by name case-insensitively with numeric awareness', () => {
    expect(ids(orderItems(items, 'asc'))).toEqual(['b', 'c', 'e', 'd', 'a'])
    expect(ids(orderItems(items, 'desc'))).toEqual(['a', 'd', 'e', 'c', 'b'])
  })

  it('keeps configured order between equal names', () => {
    const twins = [{ id: 1, name: 'x' }, { id: 2, name: 'X' }]
    expect(ids(orderItems(twins, 'asc'))).toEqual([1, 2])
    expect(ids(orderItems(twins, 'desc'))).toEqual([1, 2])
  })
})

describe('filterItems', () => {
  it('matches every word against name and search text', () => {
    expect(ids(filterItems(items, 'GEEK'))).toEqual(['a'])
    expect(ids(filterItems(items, 'co.za'))).toEqual(['b'])
    expect(ids(filterItems(items, 'indexer 1'))).toEqual(['d'])
    expect(ids(filterItems(items, '  '))).toEqual(ids(items))
  })
})

describe('normalizeDisplayOrder', () => {
  it('falls back to configured for unknown values', () => {
    expect(normalizeDisplayOrder('desc')).toBe('desc')
    expect(normalizeDisplayOrder(null)).toBe('configured')
    expect(normalizeDisplayOrder('random')).toBe('configured')
  })
})

describe('moveItem', () => {
  it('moves one item without mutating the input', () => {
    const list = ['a', 'b', 'c', 'd']
    expect(moveItem(list, 0, 2)).toEqual(['b', 'c', 'a', 'd'])
    expect(moveItem(list, 3, 0)).toEqual(['d', 'a', 'b', 'c'])
    expect(list).toEqual(['a', 'b', 'c', 'd'])
  })
})
