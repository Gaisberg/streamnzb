import { describe, expect, it } from 'vitest'
import {
  activeProviderNames,
  applyFilterSortingMode,
  buildIndexerOverrides,
  buildStreamStateFromDraft,
  defaultAddonName,
  getInitialStreamDraft,
  mapStreamsByUsername,
  nextStreamName,
  streamFieldErrors,
  streamsFromMap,
  tabHasError,
  variantAttemptsLabel,
} from '@/lib/streams'

describe('activeProviderNames', () => {
  it('counts what the stream actually uses, not what is merely listed', () => {
    const stream = {
      provider_selections: ['Eweka', 'Newshosting', 'Frugal'],
      disabled_providers: ['Newshosting'],
    }
    expect(activeProviderNames(stream)).toEqual(['Eweka', 'Frugal'])
  })

  it('is empty for a stream with no selections', () => {
    expect(activeProviderNames({})).toEqual([])
    expect(activeProviderNames(undefined)).toEqual([])
  })
})

describe('defaultAddonName', () => {
  it('names the stream, falling back to the service on its own', () => {
    expect(defaultAddonName('Living Room')).toBe('StreamNZB · Living Room')
    expect(defaultAddonName('   ')).toBe('StreamNZB')
    expect(defaultAddonName()).toBe('StreamNZB')
  })
})

describe('nextStreamName', () => {
  it('picks the first free slot, comparing case-insensitively', () => {
    expect(nextStreamName([])).toBe('Stream01')
    expect(nextStreamName([{ username: 'Stream01' }])).toBe('Stream02')
    // Backend names are case-insensitive, so "stream01" already takes the slot.
    expect(nextStreamName([{ username: 'stream01' }, { username: 'STREAM02' }])).toBe('Stream03')
  })

  it('fills a gap rather than always appending', () => {
    expect(nextStreamName([{ username: 'Stream01' }, { username: 'Stream03' }])).toBe('Stream02')
  })
})

describe('mapStreamsByUsername / streamsFromMap', () => {
  it('round-trips', () => {
    const streams = [{ username: 'a', token: '1' }, { username: 'b', token: '2' }]
    expect(streamsFromMap(mapStreamsByUsername(streams))).toEqual(streams)
  })
})

describe('applyFilterSortingMode', () => {
  it('forces display_all when switching to aiostreams, and drops the profile', () => {
    const next = applyFilterSortingMode(
      { filter_profile_name: '4k', results_mode: 'single' },
      'aiostreams',
    )
    expect(next.filter_sorting_mode).toBe('aiostreams')
    expect(next.filter_profile_name).toBe('')
    expect(next.results_mode).toBe('display_all')
  })

  it('restores the named profile when switching back', () => {
    const next = applyFilterSortingMode({ filter_sorting_mode: 'aiostreams' }, 'none', '4k')
    expect(next.filter_sorting_mode).toBe('none')
    expect(next.filter_profile_name).toBe('4k')
  })

  it('treats anything unrecognised as none', () => {
    expect(applyFilterSortingMode({}, 'something-else').filter_sorting_mode).toBe('none')
  })
})

describe('buildIndexerOverrides', () => {
  it('keeps existing overrides for indexers that are still selected', () => {
    const overrides = buildIndexerOverrides(['A', 'B'], { A: { limit: 5 }, C: { limit: 9 } })
    expect(overrides.A).toEqual({ limit: 5 })
    expect(overrides).toHaveProperty('B')
    // A dropped indexer must not keep a setting that would reapply if re-added.
    expect(overrides).not.toHaveProperty('C')
  })
})

describe('tabHasError', () => {
  it('maps a field error onto the tab that owns the field', () => {
    expect(tabHasError('search', { movie_search_queries: 'required' })).toBe(true)
    expect(tabHasError('search', { providers: 'required' })).toBe(false)
    expect(tabHasError('providers', { providers: 'required' })).toBe(true)
    // A tab with no fields of its own can never be the one at fault.
    expect(tabHasError('general', { providers: 'required' })).toBe(false)
  })
})

describe('variantAttemptsLabel', () => {
  it('reads an unset value as the backend default, which is merge only', () => {
    expect(variantAttemptsLabel(undefined)).toBe('Merge only')
    expect(variantAttemptsLabel(0)).toBe('Merge only')
    expect(variantAttemptsLabel(1)).toBe('Merge only')
  })

  it('names the walking modes', () => {
    expect(variantAttemptsLabel(3)).toBe('3 copies')
    expect(variantAttemptsLabel(-1)).toBe('All copies')
  })
})

describe('getInitialStreamDraft', () => {
  it('starts a new stream with every configured search request selected', () => {
    const draft = getInitialStreamDraft(null, false, ['P1'], ['I1'], ['DefaultMovie', 'MovieBroad'], ['DefaultTV'])
    expect(draft.movie_search_queries).toEqual(['DefaultMovie', 'MovieBroad'])
    expect(draft.series_search_queries).toEqual(['DefaultTV'])
    expect(draft.providers).toEqual(['P1'])
    expect(draft.indexers).toEqual(['I1'])
  })

  it('keeps the selection a clone was made from', () => {
    const clone = { username: 'Stream02', movie_search_queries: ['MovieBroad'], series_search_queries: ['DefaultTV'] }
    const draft = getInitialStreamDraft(clone, false, [], [], ['DefaultMovie', 'MovieBroad'], ['DefaultTV', 'TVBroad'])
    expect(draft.movie_search_queries).toEqual(['MovieBroad'])
    expect(draft.series_search_queries).toEqual(['DefaultTV'])
  })

  it('leaves an edited stream alone', () => {
    const draft = getInitialStreamDraft({ username: 'Stream01' }, true, ['P1'], ['I1'], ['DefaultMovie'], ['DefaultTV'])
    expect(draft.movie_search_queries).toEqual([])
    expect(draft.series_search_queries).toEqual([])
  })
})

// The editor writes a draft, the page mirrors it back onto the stream list,
// and useStreamDraft reseeds from that mirror. A field the mirror drops is a
// setting that silently reverts a moment after it is changed, so the round
// trip has to be lossless for every field the editor owns.
describe('draft round-trips through the stream state', () => {
  it('keeps every editable field', () => {
    const draft = {
      ...getInitialStreamDraft({ username: 'alice' }, true, ['p1'], ['i1'], ['m1'], ['s1']),
      simkl_scrobble: true,
      mdblist_scrobble: true,
      results_mode: 'display_all',
      metadata_profile_name: 'Kids',
      addon_name: 'Alice',
    }
    const mirrored = buildStreamStateFromDraft('alice', 'tok', draft, {})
    const reseeded = getInitialStreamDraft(mirrored, true, ['p1'], ['i1'], ['m1'], ['s1'])
    expect(reseeded).toEqual(draft)
  })
})

describe('streamFieldErrors', () => {
  it("keeps one stream's refusals, keyed by field, so its tabs can be marked", () => {
    const errors = {
      'streams.alice.movie_search_queries': 'Movie search plan "Gone" does not exist',
      'streams.alice.format_profile_name': 'Format profile "Nope" does not exist',
      'streams.bob.providers': 'other stream',
    }
    const mine = streamFieldErrors(errors, 'alice')
    expect(mine).toEqual({
      movie_search_queries: 'Movie search plan "Gone" does not exist',
      format_profile_name: 'Format profile "Nope" does not exist',
    })
    expect(tabHasError('search', mine)).toBe(true)
    expect(tabHasError('general', mine)).toBe(true)
    expect(tabHasError('providers', mine)).toBe(false)
  })
})
