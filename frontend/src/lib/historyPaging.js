// Play history is paged from the server: the timeframe goes out as `since`
// and older rows come in with `offset`, so "All time" reaches every row
// instead of the newest page filtered in the browser.

export const HISTORY_PAGE_SIZE = 200

const DAY_MS = 24 * 60 * 60 * 1000

// timeframeStart returns the epoch millisecond a timeframe starts at, or null
// for "all" (and anything unknown): no lower bound.
export function timeframeStart(timeframe, now = new Date()) {
  if (timeframe === 'today') {
    const start = new Date(now)
    start.setHours(0, 0, 0, 0)
    return start.getTime()
  }
  if (timeframe === '7d') return now.getTime() - 7 * DAY_MS
  if (timeframe === '30d') return now.getTime() - 30 * DAY_MS
  return null
}

export function withinTimeframe(event, timeframe) {
  const start = timeframeStart(timeframe)
  return start == null || new Date(event.tried_at).getTime() >= start
}

function historyPath(endpoint, timeframe, offset, now) {
  const params = new URLSearchParams({ limit: String(HISTORY_PAGE_SIZE), offset: String(offset) })
  const start = timeframeStart(timeframe, now)
  if (start != null) params.set('since', new Date(start).toISOString())
  return `${endpoint}?${params.toString()}`
}

// attemptsPath builds one page request for the attempts endpoint.
export function attemptsPath(timeframe, offset = 0, now = new Date()) {
  return historyPath('/api/nzb-attempts', timeframe, offset, now)
}

// diagnosticsPath is the same for search diagnostics, which the page shows
// beside the attempts; they page the same way so "All time" covers searches
// that never played anything too.
export function diagnosticsPath(timeframe, offset = 0, now = new Date()) {
  return historyPath('/api/search-diagnostics', timeframe, offset, now)
}

function mergeById(current, incoming, timeKey) {
  const byId = new Map(current.map((row) => [row.id, row]))
  incoming.forEach((row) => byId.set(row.id, row))
  return [...byId.values()].sort((a, b) => new Date(b[timeKey]) - new Date(a[timeKey]))
}

// mergeAttempts lays a fetched page over the loaded rows by id, newest first.
// A refresh re-reads only the newest page, so rows loaded further back stay,
// and a row that changed (a pending preload that finished) is replaced.
export function mergeAttempts(current, incoming) {
  return mergeById(current, incoming, 'tried_at')
}

export function mergeDiagnostics(current, incoming) {
  return mergeById(current, incoming, 'created_at')
}

// A full page means the server may hold more; a short one is the end.
export function pageHasMore(page) {
  return Array.isArray(page) && page.length >= HISTORY_PAGE_SIZE
}
