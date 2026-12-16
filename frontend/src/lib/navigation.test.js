import { describe, expect, it } from 'vitest'
import { DEFAULT_PAGE, LEGACY_PAGE_IDS, SECTIONS, pageInfo, paletteEntries, resolveRoute, routeHash, visiblePages } from './navigation'
import { filterItems } from './entityList'

describe('navigation', () => {
  it('gives every page a unique id', () => {
    const ids = SECTIONS.flatMap((s) => s.pages.map((p) => p.id))
    expect(new Set(ids).size).toBe(ids.length)
  })

  it('resolves current ids with or without the hash prefix', () => {
    expect(resolveRoute('#indexers')).toEqual({ page: 'indexers', view: null })
    expect(resolveRoute('#/filters')).toEqual({ page: 'filters', view: null })
    expect(resolveRoute('streams')).toEqual({ page: 'streams', view: null })
  })

  it('resolves views, defaulting to the first one', () => {
    expect(resolveRoute('#activity/logs')).toEqual({ page: 'activity', view: 'logs' })
    expect(resolveRoute('#activity')).toEqual({ page: 'activity', view: 'history' })
    expect(resolveRoute('#activity/nope')).toEqual({ page: 'activity', view: 'history' })
  })

  it('keeps the default view out of the canonical hash', () => {
    expect(routeHash({ page: 'activity', view: 'history' })).toBe('activity')
    expect(routeHash({ page: 'activity', view: 'logs' })).toBe('activity/logs')
    expect(routeHash({ page: 'indexers', view: null })).toBe('indexers')
  })

  it('maps every legacy id onto an existing route', () => {
    for (const [legacy, current] of Object.entries(LEGACY_PAGE_IDS)) {
      const route = resolveRoute(`#${legacy}`)
      expect(routeHash(route)).toBe(current)
      expect(pageInfo(route.page).id).toBe(route.page)
    }
  })

  it('falls back to the dashboard for empty or unknown hashes', () => {
    expect(resolveRoute('').page).toBe(DEFAULT_PAGE)
    expect(resolveRoute('#nope').page).toBe(DEFAULT_PAGE)
    expect(resolveRoute(undefined).page).toBe(DEFAULT_PAGE)
  })

  it('reports the section a page belongs to', () => {
    expect(pageInfo('indexers').section.id).toBe('sources')
    expect(pageInfo('metadata').section.id).toBe('streams')
  })

  // Account carries the theme and logout that phones can't reach any other
  // way, so it is listed whether or not there is a named admin.
  it('always lists the Account page', () => {
    const system = SECTIONS.find((s) => s.id === 'system')
    expect(visiblePages(system).map((p) => p.id)).toContain('account')
    expect(visiblePages(system, { hasAccount: true }).map((p) => p.id)).toContain('account')
  })

  it('lets the palette find pages and views by keyword', () => {
    const entries = paletteEntries()
    const find = (query) => filterItems(entries, query).map((entry) => entry.hash)
    expect(find('tmdb')).toEqual(['metadata'])
    expect(find('logs')).toContain('activity/logs')
    expect(find('sabnzbd')).toEqual(['integrations'])
    expect(entries.every((entry) => resolveRoute(entry.hash).page !== DEFAULT_PAGE || entry.hash === DEFAULT_PAGE)).toBe(true)
  })
})
