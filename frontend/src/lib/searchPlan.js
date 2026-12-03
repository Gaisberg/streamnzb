import { normalizeSearchTitleLanguage, normalizeSearchTitleLanguages } from '@/lib/config'

// The search-plan vocabulary, mirroring pkg/core/config/searchplan.go.
//
// A search request is a plan: an ordered list of attempts, one rule for when to
// stop, and one statement of what counts as a match. An attempt says how to
// address the content and what granularity to ask for — nothing else has to be
// inferred from it.

export const ADDRESS_ID = 'id'
export const ADDRESS_TITLE = 'title'

export const TARGET_EPISODE = 'episode'
export const TARGET_SEASON = 'season'
export const TARGET_SERIES = 'series'
export const TARGET_ABSOLUTE = 'absolute'
// The episode's air date, the way indexers file daily shows (season=2026,
// ep=01/02); it runs only when TMDB has dated the episode, and only for series
// of the attempt's TMDB genres.
export const TARGET_AIR_DATE = 'air_date'

// TMDB's TV genres by id, which an air-date attempt is limited to. Ids, not
// names: TMDB translates the names, the ids are what the series carries.
export const TV_GENRE_OPTIONS = [
  { value: 10759, label: 'Action & Adventure' },
  { value: 16, label: 'Animation' },
  { value: 35, label: 'Comedy' },
  { value: 80, label: 'Crime' },
  { value: 99, label: 'Documentary' },
  { value: 18, label: 'Drama' },
  { value: 10751, label: 'Family' },
  { value: 10762, label: 'Kids' },
  { value: 9648, label: 'Mystery' },
  { value: 10763, label: 'News' },
  { value: 10764, label: 'Reality' },
  { value: 10765, label: 'Sci-Fi & Fantasy' },
  { value: 10766, label: 'Soap' },
  { value: 10767, label: 'Talk' },
  { value: 10768, label: 'War & Politics' },
  { value: 37, label: 'Western' },
]

// The genres an air-date attempt that names none runs for, mirroring
// config.DefaultAirDateGenres: talk, news and reality — wrestling among it —
// are the shows released under their air date.
export const DEFAULT_AIR_DATE_GENRES = [10767, 10763, 10764]

export const STOP_FIRST_HIT = 'first_hit'
export const STOP_ENOUGH_HITS = 'enough_hits'
export const STOP_ALL = 'all'

// The threshold an enough_hits plan stops at when it names none, mirroring
// config.DefaultSearchMinHits.
export const DEFAULT_MIN_HITS = 10

export const ORDER_AS_LISTED = 'as_listed'
export const ORDER_ADAPTIVE_SEASON = 'adaptive_season'

export const ADDRESS_OPTIONS = [
  { value: ADDRESS_ID, label: 'ID' },
  { value: ADDRESS_TITLE, label: 'Title' },
]

export const TARGET_OPTIONS = [
  { value: TARGET_EPISODE, label: 'Episode' },
  { value: TARGET_SEASON, label: 'Season' },
  { value: TARGET_SERIES, label: 'Series' },
  { value: TARGET_ABSOLUTE, label: 'Absolute' },
  { value: TARGET_AIR_DATE, label: 'Air date' },
]

export const STOP_OPTIONS = [
  { value: STOP_FIRST_HIT, label: 'Stop at first hit' },
  { value: STOP_ENOUGH_HITS, label: 'Stop after enough hits' },
  { value: STOP_ALL, label: 'Run every attempt' },
]

export const ORDER_OPTIONS = [
  { value: ORDER_AS_LISTED, label: 'As listed' },
  { value: ORDER_ADAPTIVE_SEASON, label: 'Season first once it has aired' },
]

const lower = (value) => String(value ?? '').trim().toLowerCase()

export function normalizeAddress(address) {
  return lower(address) === ADDRESS_ID ? ADDRESS_ID : ADDRESS_TITLE
}

export function normalizeTarget(target) {
  switch (lower(target)) {
    case TARGET_SEASON:
      return TARGET_SEASON
    case TARGET_SERIES:
      return TARGET_SERIES
    case TARGET_ABSOLUTE:
      return TARGET_ABSOLUTE
    case TARGET_AIR_DATE:
      return TARGET_AIR_DATE
    default:
      return TARGET_EPISODE
  }
}

export function normalizeStop(stop) {
  switch (lower(stop)) {
    case STOP_ALL:
      return STOP_ALL
    case STOP_ENOUGH_HITS:
      return STOP_ENOUGH_HITS
    default:
      return STOP_FIRST_HIT
  }
}

// normalizeMinHits settles the enough_hits threshold: a whole number of at
// least one, the default when the plan names none, and zero — omitted — for
// the stop rules that have no threshold to keep.
export function normalizeMinHits(stop, minHits) {
  if (normalizeStop(stop) !== STOP_ENOUGH_HITS) return 0
  const value = Math.floor(Number(minHits))
  return Number.isFinite(value) && value >= 1 ? value : DEFAULT_MIN_HITS
}

export function normalizeOrder(order) {
  return lower(order) === ORDER_ADAPTIVE_SEASON ? ORDER_ADAPTIVE_SEASON : ORDER_AS_LISTED
}

export function isSeriesKind(kind) {
  return kind === 'series'
}

// normalizeAttempt settles every field, so an attempt in a draft is always the
// attempt that would be dispatched: a movie attempt has no target, and an id
// attempt has no query language and no year token.
export function normalizeAttempt(attempt, kind) {
  const address = normalizeAddress(attempt?.address)
  const next = { address }
  if (isSeriesKind(kind)) {
    next.target = normalizeTarget(attempt?.target)
    // Absent is the default genres, an empty list every series.
    if (next.target === TARGET_AIR_DATE && Array.isArray(attempt?.genres)) {
      next.genres = normalizeGenres(attempt.genres)
    }
  }
  if (address === ADDRESS_TITLE) {
    next.title = String(attempt?.title ?? '')
    next.year = attempt?.year === true
  }
  return next
}

// settleAttempts settles every attempt and keeps every row. The editor works
// on this: a row stays where the user put it even when it momentarily asks
// what another row already asks, so an edit is never answered by the row
// silently disappearing.
export function settleAttempts(attempts, kind) {
  const list = Array.isArray(attempts) ? attempts : []
  return list.map((attempt) => normalizeAttempt(attempt, kind))
}

// attemptSignature is the question an attempt asks. Two rows sharing one are
// one wasted indexer round trip, never a fallback — the same identity
// config.NormalizeSearchAttempts dedupes on. An air-date row's effective
// genres are part of it, sorted: they decide which series the row runs for,
// not what it asks, and a row for other genres runs where the first does not.
export function attemptSignature(attempt, kind) {
  const question = normalizeAttempt(attempt, kind)
  if (question.target === TARGET_AIR_DATE) {
    question.genres = [...airDateGenres(question)].sort((a, b) => a - b)
  }
  return JSON.stringify(question)
}

// normalizeGenres keeps the positive whole ids, each once, in order.
export function normalizeGenres(genres) {
  const out = []
  for (const value of Array.isArray(genres) ? genres : []) {
    const id = Number(value)
    if (Number.isInteger(id) && id > 0 && !out.includes(id)) out.push(id)
  }
  return out
}

// airDateGenres is the genres an air-date attempt runs for; empty is every
// series.
export function airDateGenres(attempt) {
  return Array.isArray(attempt?.genres) ? normalizeGenres(attempt.genres) : DEFAULT_AIR_DATE_GENRES
}

const GENRE_LABELS = new Map(TV_GENRE_OPTIONS.map((option) => [option.value, option.label]))

export function genreLabel(id) {
  return GENRE_LABELS.get(id) ?? `Genre ${id}`
}

export function normalizeAttempts(attempts, kind) {
  const seen = new Set()
  const out = []
  for (const attempt of settleAttempts(attempts, kind)) {
    const key = attemptSignature(attempt, kind)
    if (seen.has(key)) continue
    seen.add(key)
    out.push(attempt)
  }
  return out
}

// duplicateAttemptSources maps each row that repeats an earlier question to
// the row it repeats, for the editor to mark. These are exactly the rows
// normalizeAttempts drops on the way out.
export function duplicateAttemptSources(attempts, kind) {
  const firstSeen = new Map()
  const duplicates = new Map()
  settleAttempts(attempts, kind).forEach((attempt, index) => {
    const key = attemptSignature(attempt, kind)
    if (firstSeen.has(key)) {
      duplicates.set(index, firstSeen.get(key))
      return
    }
    firstSeen.set(key, index)
  })
  return duplicates
}

// attemptKey identifies a row for drag reordering. Attempts have no id of
// their own, and two rows can be identical only until the next normalize pass,
// so the index rides along.
export function attemptKey(attempt, index) {
  return `${index}:${normalizeAddress(attempt?.address)}:${normalizeTarget(attempt?.target)}`
}

const ADDRESS_LABELS = { [ADDRESS_ID]: 'ID', [ADDRESS_TITLE]: 'Title' }
const TARGET_LABELS = {
  [TARGET_EPISODE]: 'Episode',
  [TARGET_SEASON]: 'Season',
  [TARGET_SERIES]: 'Series',
  [TARGET_ABSOLUTE]: 'Absolute',
  [TARGET_AIR_DATE]: 'Air date',
}

export function attemptLabel(attempt, kind) {
  const address = ADDRESS_LABELS[normalizeAddress(attempt?.address)]
  if (!isSeriesKind(kind)) return address
  return `${address} · ${TARGET_LABELS[normalizeTarget(attempt?.target)]}`
}

export function defaultAttempt(kind) {
  return normalizeAttempt({ address: ADDRESS_ID, target: TARGET_EPISODE }, kind)
}

// The title language a new attempt queries under, matching the presets.
const DEFAULT_TITLE_LANGUAGE = 'en-US'

// nextAttempt is the attempt "Add attempt" adds: the first question the plan
// does not already ask, so the new row is one the user sees and the plan runs.
// A plan that already asks every combination gets the default back — a row the
// editor marks as a duplicate rather than one that never appears.
export function nextAttempt(attempts, kind) {
  const asked = new Set(settleAttempts(attempts, kind).map((attempt) => attemptSignature(attempt, kind)))
  const targets = isSeriesKind(kind) ? TARGET_OPTIONS.map((option) => option.value) : [undefined]
  for (const target of targets) {
    for (const address of [ADDRESS_ID, ADDRESS_TITLE]) {
      // The absolute number is how anime is named, and an id request cannot
      // ask under it — the executor drops that pairing.
      if (address === ADDRESS_ID && target === TARGET_ABSOLUTE) continue
      const candidate = normalizeAttempt({ address, target, title: DEFAULT_TITLE_LANGUAGE }, kind)
      if (!asked.has(attemptSignature(candidate, kind))) return candidate
    }
  }
  return defaultAttempt(kind)
}

// The presets are the stock plans, and the same lists pkg/core/config seeds a
// fresh install with. Each is ordered narrowest-first: a plan costs one indexer
// round trip when its precise question answers, and widens only when it does
// not.
export function planPresets(kind) {
  if (!isSeriesKind(kind)) {
    return [
      {
        id: 'balanced',
        label: 'Balanced',
        description: 'Ask by id, fall back to the title.',
        plan: {
          attempts: [
            { address: ADDRESS_ID },
            { address: ADDRESS_TITLE, title: 'en-US', year: true },
          ],
          stop: STOP_FIRST_HIT,
          order: ORDER_AS_LISTED,
          accept: { titles: ['en-US', ''], year: true },
        },
      },
      {
        id: 'precise',
        label: 'Precise',
        description: 'One id request, nothing else.',
        plan: {
          attempts: [{ address: ADDRESS_ID }],
          stop: STOP_FIRST_HIT,
          order: ORDER_AS_LISTED,
          accept: { titles: ['en-US', ''], year: true },
        },
      },
      {
        id: 'broad',
        label: 'Broad',
        description: 'Run both every time and merge the results.',
        plan: {
          attempts: [
            { address: ADDRESS_ID },
            { address: ADDRESS_TITLE, title: 'en-US', year: true },
          ],
          stop: STOP_ALL,
          order: ORDER_AS_LISTED,
          accept: { titles: ['en-US', ''], year: true },
        },
      },
    ]
  }
  return [
    {
      id: 'balanced',
      label: 'Balanced',
      description: 'Ask for the episode both ways before settling for a pack.',
      plan: {
        attempts: [
          { address: ADDRESS_ID, target: TARGET_EPISODE },
          { address: ADDRESS_TITLE, target: TARGET_ABSOLUTE, title: 'en-US' },
          { address: ADDRESS_TITLE, target: TARGET_EPISODE, title: 'en-US' },
          { address: ADDRESS_ID, target: TARGET_SEASON },
          { address: ADDRESS_TITLE, target: TARGET_SEASON, title: 'en-US' },
        ],
        stop: STOP_FIRST_HIT,
        order: ORDER_ADAPTIVE_SEASON,
        accept: { titles: ['en-US', ''], year: false, packs: true },
      },
    },
    {
      id: 'precise',
      label: 'Precise',
      description: 'One id request for the episode, no packs.',
      plan: {
        attempts: [{ address: ADDRESS_ID, target: TARGET_EPISODE }],
        stop: STOP_FIRST_HIT,
        order: ORDER_AS_LISTED,
        accept: { titles: ['en-US', ''], year: false, packs: false },
      },
    },
    {
      id: 'broad',
      label: 'Broad',
      description: 'Run every attempt every time and merge the results.',
      plan: {
        attempts: [
          { address: ADDRESS_ID, target: TARGET_EPISODE },
          { address: ADDRESS_TITLE, target: TARGET_EPISODE, title: 'en-US' },
          { address: ADDRESS_TITLE, target: TARGET_ABSOLUTE, title: 'en-US' },
          { address: ADDRESS_ID, target: TARGET_SEASON },
          { address: ADDRESS_TITLE, target: TARGET_SEASON, title: 'en-US' },
        ],
        stop: STOP_ALL,
        order: ORDER_AS_LISTED,
        accept: { titles: ['en-US', ''], year: false, packs: true },
      },
    },
  ]
}

export function presetPlan(kind, id) {
  const preset = planPresets(kind).find((entry) => entry.id === id)
  return preset ? preset.plan : planPresets(kind)[0].plan
}

// A plan reordered by the adaptive ordering, for the preview the dialog shows:
// a finished season leads with the season attempts, and the listed order holds
// within each group.
export function attemptsInRunOrder(attempts, order, kind, seasonCompleted) {
  const list = normalizeAttempts(attempts, kind)
  if (!isSeriesKind(kind) || normalizeOrder(order) !== ORDER_ADAPTIVE_SEASON || !seasonCompleted) {
    return list
  }
  const rank = (attempt) => (normalizeTarget(attempt.target) === TARGET_SEASON ? 0 : 1)
  return list
    .map((attempt, index) => ({ attempt, index }))
    .sort((a, b) => rank(a.attempt) - rank(b.attempt) || a.index - b.index)
    .map((entry) => entry.attempt)
}

// normalizeSearchPlan settles a whole plan: the shape the editor works on and
// the shape saved back. The backend migrates the pre-plan schema on load, so
// there is nothing legacy to read here.
export function normalizeSearchPlan(kind, plan) {
  const value = plan || {}
  const accept = value.accept || {}
  const next = {
    name: String(value.name ?? '').trim(),
    attempts: normalizeAttempts(value.attempts, kind),
    stop: normalizeStop(value.stop),
    min_hits: normalizeMinHits(value.stop, value.min_hits),
    accept: {
      titles: Array.isArray(accept.titles) ? accept.titles.filter((title) => typeof title === 'string') : [],
      year: accept.year === true,
    },
    search_result_limit: Number(value.search_result_limit || 0),
    categories: String(value.categories ?? '').trim(),
  }
  if (isSeriesKind(kind)) {
    next.order = normalizeOrder(value.order)
    next.accept.packs = accept.packs !== false
  }
  return next
}

// The editor's side of a plan: the shapes the plan editor works on, the summary
// a plan's list row shows, and the per-field errors of a refused save. Shared
// by the Search plans page and the editor fields it renders.

export const TITLE_LANGUAGE_OPTIONS = [
  { value: '', label: 'Original' },
  { value: 'en-US', label: 'English' },
  { value: 'de-DE', label: 'German' },
  { value: 'fr-FR', label: 'French' },
  { value: 'es-ES', label: 'Spanish' },
  { value: 'it-IT', label: 'Italian' },
  { value: 'nl-NL', label: 'Dutch' },
  { value: 'pl-PL', label: 'Polish' },
  { value: 'pt-BR', label: 'Portuguese (Brazil)' },
  { value: 'pt-PT', label: 'Portuguese (Portugal)' },
  { value: 'sv-SE', label: 'Swedish' },
  { value: 'no-NO', label: 'Norwegian' },
  { value: 'da-DK', label: 'Danish' },
  { value: 'fi-FI', label: 'Finnish' },
  { value: 'cs-CZ', label: 'Czech' },
  { value: 'sk-SK', label: 'Slovak' },
  { value: 'hu-HU', label: 'Hungarian' },
  { value: 'ro-RO', label: 'Romanian' },
  { value: 'tr-TR', label: 'Turkish' },
  { value: 'ru-RU', label: 'Russian' },
  { value: 'uk-UA', label: 'Ukrainian' },
  { value: 'ja-JP', label: 'Japanese' },
  { value: 'ko-KR', label: 'Korean' },
  { value: 'zh-CN', label: 'Chinese (Simplified)' },
  { value: 'zh-TW', label: 'Chinese (Traditional)' },
]

export function titleLanguageLabel(value) {
  return TITLE_LANGUAGE_OPTIONS.find((option) => option.value === normalizeSearchTitleLanguage(value))?.label || 'Original'
}

export function emptyDraft(kind) {
  return { name: kind === 'movie' ? 'MovieQuery01' : 'TVQuery01', ...presetPlan(kind, 'balanced'), search_result_limit: 0, categories: '' }
}

export function normalizeAccept(kind, accept) {
  const value = accept || {}
  const next = {
    titles: normalizeSearchTitleLanguages(value.titles),
    year: value.year === true,
  }
  if (isSeriesKind(kind)) {
    next.packs = value.packs !== false
  }
  return next
}

export function normalizeDraft(kind, draft) {
  const value = draft || {}
  return {
    name: (value.name || '').trim(),
    // Settled but not deduped: the editor has to be able to show a row that
    // repeats another one, or an edit that produces one looks like the row
    // being deleted.
    attempts: settleAttempts(value.attempts, kind),
    stop: normalizeStop(value.stop),
    min_hits: normalizeMinHits(value.stop, value.min_hits),
    order: isSeriesKind(kind) ? normalizeOrder(value.order) : undefined,
    accept: normalizeAccept(kind, value.accept),
    search_result_limit: value.search_result_limit ?? 0,
    categories: String(value.categories ?? '').trim(),
  }
}

export function persistableDraft(kind, draft) {
  const next = normalizeDraft(kind, draft)
  // Two attempts asking the same question are one wasted round trip; saving
  // one of each matches what the backend would keep anyway.
  next.attempts = normalizeAttempts(next.attempts, kind)
  return next
}

export function extractScopedQueryFieldErrors(fieldErrors, kind, index) {
  if (!fieldErrors || typeof fieldErrors !== 'object') return {}
  const prefix = `${kind === 'movie' ? 'movie_search_queries' : 'series_search_queries'}.${index}.`
  return Object.entries(fieldErrors).reduce((acc, [path, message]) => {
    if (!path.startsWith(prefix) || typeof message !== 'string' || message.trim() === '') {
      return acc
    }
    const field = path.slice(prefix.length)
    if (field) {
      acc[field] = message
    }
    return acc
  }, {})
}

export function summarizeQuery(query, kind) {
  const value = normalizeDraft(kind, query)
  const primary = value.attempts.map((attempt) => attemptLabel(attempt, kind))
  const validation = []
  if (value.stop === STOP_ALL) {
    validation.push('Runs every attempt')
  } else if (value.stop === STOP_ENOUGH_HITS) {
    validation.push(`Stops after ${value.min_hits} hits`)
  } else {
    validation.push('Stops at first hit')
  }
  if (value.order === ORDER_ADAPTIVE_SEASON) validation.push('Season first once aired')
  validation.push(`Titles: ${value.accept.titles.length === 0 ? 'attempt language' : value.accept.titles.map(titleLanguageLabel).join(', ')}`)
  validation.push(`Year: ${value.accept.year ? 'Must match' : 'Ignored'}`)
  if (isSeriesKind(kind)) validation.push(`Packs: ${value.accept.packs ? 'Accepted' : 'Rejected'}`)

  const extra = []
  extra.push(`Limit: ${Number(value.search_result_limit || 0) === 0 ? 'Max' : value.search_result_limit}`)
  if (value.categories) extra.push(`Categories: ${value.categories}`)

  return { primary, validation, extra }
}

export function defaultQueryName(kind, index) {
  return kind === 'movie' ? `MovieQuery${String(index + 1).padStart(2, '0')}` : `TVQuery${String(index + 1).padStart(2, '0')}`
}
