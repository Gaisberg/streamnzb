import { describe, expect, it } from 'vitest'
import { HISTORY_PAGE_SIZE, attemptsPath, mergeAttempts, pageHasMore, timeframeStart, withinTimeframe, diagnosticsPath, mergeDiagnostics } from './historyPaging'

describe('history paging', () => {
  const now = new Date('2026-12-01T12:00:00Z')

  it('sends since for a bounded timeframe and none for all time', () => {
    const week = new URLSearchParams(attemptsPath('7d', 0, now).split('?')[1])
    expect(week.get('since')).toBe('2026-11-24T12:00:00.000Z')
    expect(week.get('offset')).toBe('0')
    expect(week.get('limit')).toBe(String(HISTORY_PAGE_SIZE))

    const all = new URLSearchParams(attemptsPath('all', 400, now).split('?')[1])
    expect(all.has('since')).toBe(false)
    expect(all.get('offset')).toBe('400')
  })

  it('starts today at local midnight', () => {
    const start = new Date(timeframeStart('today', now))
    expect([start.getHours(), start.getMinutes(), start.getSeconds()]).toEqual([0, 0, 0])
    expect(timeframeStart('all', now)).toBeNull()
  })

  it('keeps every event for all time', () => {
    expect(withinTimeframe({ tried_at: '2001-01-01T00:00:00Z' }, 'all')).toBe(true)
    expect(withinTimeframe({ tried_at: '2001-01-01T00:00:00Z' }, '30d')).toBe(false)
  })

  it('merges a page over loaded rows by id, newest first', () => {
    const loaded = [
      { id: 2, tried_at: '2026-11-30T00:00:00Z', preload: true },
      { id: 1, tried_at: '2026-11-29T00:00:00Z' },
    ]
    const page = [
      { id: 3, tried_at: '2026-12-01T00:00:00Z' },
      { id: 2, tried_at: '2026-11-30T00:00:00Z', preload: false },
    ]
    const merged = mergeAttempts(loaded, page)
    expect(merged.map((a) => a.id)).toEqual([3, 2, 1])
    expect(merged[1].preload).toBe(false)
  })

  it('treats only a full page as having more', () => {
    expect(pageHasMore(new Array(HISTORY_PAGE_SIZE).fill({}))).toBe(true)
    expect(pageHasMore([{}])).toBe(false)
    expect(pageHasMore(null)).toBe(false)
  })
})

describe('diagnostics paging', () => {
  it('pages search diagnostics like attempts', () => {
    const now = new Date('2026-12-01T12:00:00Z')
    const path = diagnosticsPath('30d', 200, now)
    expect(path.startsWith('/api/search-diagnostics?')).toBe(true)
    const params = new URLSearchParams(path.split('?')[1])
    expect(params.get('offset')).toBe('200')
    expect(params.get('since')).toBe('2026-11-01T12:00:00.000Z')
    expect(new URLSearchParams(diagnosticsPath('all', 0, now).split('?')[1]).get('since')).toBeNull()
  })

  it('merges diagnostics by id, newest first', () => {
    const merged = mergeDiagnostics(
      [{ id: 1, created_at: '2026-12-01T10:00:00Z' }],
      [{ id: 2, created_at: '2026-12-01T11:00:00Z' }, { id: 1, created_at: '2026-12-01T10:00:00Z', changed: true }],
    )
    expect(merged.map((d) => d.id)).toEqual([2, 1])
    expect(merged[1].changed).toBe(true)
  })
})
