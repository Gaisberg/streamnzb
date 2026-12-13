// Saving a config patch: the client-side half of validation, shared by every
// page that writes to the config.
//
// The backend validates per patch: it decides what to check (dial providers,
// ping indexers, resolve stream bindings…) from the keys present in the PUT
// body. So a save must send exactly the keys it changes, never a whole config;
// normalizePatch therefore only ever touches keys already in the patch.

// Numeric settings the backend expects in range, clamped here the same way the
// old Settings form did, with the fallback used when the input is not a number.
const NUMERIC_RANGES = {
  keep_log_files: { min: 1, max: 50, fallback: 9 },
  nzb_history_retention_days: { min: 0, max: 3650, fallback: 90 },
  playback_startup_timeout_seconds: { min: 1, max: 60, fallback: 5 },
  session_ttl_minutes: { min: 1, max: 1440, fallback: 30 },
  session_post_playback_ttl_minutes: { min: 1, max: 1440, fallback: 240 },
  library_max_items: { min: 10, fallback: 5000 },
  library_max_size_mb: { min: 10, fallback: 250 },
}

function trimDeep(value) {
  if (typeof value === "string") return value.trim()
  if (Array.isArray(value)) return value.map(trimDeep)
  if (value && typeof value === "object") {
    return Object.fromEntries(Object.entries(value).map(([key, inner]) => [key, trimDeep(inner)]))
  }
  return value
}

// normalizePatch trims every string and clamps known numeric settings. It
// returns a new object with the same keys as the patch — no more, no fewer.
// A precondition is the stored value, compared by the server exactly, so it is
// sent as it is: trimming it would make a hand-edited config conflict forever.
export function normalizePatch(patch) {
  const next = trimDeep(patch || {})
  if (patch && "subtitle_providers_expect" in patch) next.subtitle_providers_expect = patch.subtitle_providers_expect
  for (const [key, range] of Object.entries(NUMERIC_RANGES)) {
    if (!(key in next)) continue
    const number = Number(next[key])
    let value = Number.isNaN(number) ? range.fallback : number
    if (range.min != null) value = Math.max(range.min, value)
    if (range.max != null) value = Math.min(range.max, value)
    next[key] = value
  }
  if ("memory_limit_mb" in next && typeof next.memory_limit_mb !== "number") {
    next.memory_limit_mb = Number(next.memory_limit_mb) || 0
  }
  return next
}

// Lists whose refused entries are named in the summary, and what to call an
// entry that has no name.
const NAMED_LISTS = {
  providers: "Provider",
  indexers: "Indexer",
  movie_search_queries: "Movie plan",
  series_search_queries: "TV plan",
  filter_profiles: "Filter profile",
  metadata_profiles: "Metadata profile",
  format_profiles: "Format profile",
  subtitle_providers: "Subtitle provider",
}

// summarizeSaveErrors turns the backend's field errors into one sentence for
// a toast. Errors on a list entry are named after the entry in the patch that
// was sent ("Eweka: connection refused") — the indexes refer to that list, not
// to whatever the page shows now. At most two are spelled out.
export function summarizeSaveErrors(fieldErrors, patch = {}) {
  const entries = Object.entries(fieldErrors || {}).filter(([, message]) => typeof message === "string" && message.trim())
  if (entries.length === 0) return ""
  const seen = new Set()
  const lines = []
  for (const [path, message] of entries) {
    const match = path.match(/^([a-z_]+)\.(\d+)\./)
    let line = message
    if (match && NAMED_LISTS[match[1]]) {
      const item = Array.isArray(patch[match[1]]) ? patch[match[1]][Number(match[2])] : null
      // A subtitle provider's URL is a secret: a row without a name is numbered, never shown by it.
      const url = match[1] === "subtitle_providers" ? "" : item?.url
      const label = item?.name || item?.host || url || `${NAMED_LISTS[match[1]]} ${Number(match[2]) + 1}`
      line = `${label}: ${message}`
    }
    if (seen.has(line)) continue
    seen.add(line)
    lines.push(line)
  }
  const shown = lines.slice(0, 2).join(" | ")
  return lines.length > 2 ? `${shown} | +${lines.length - 2} more` : shown
}

// saveConfigPatch normalizes and sends a patch through the app's save command.
// A refusal is rethrown as one error carrying the summary for the toast, the
// per-field errors for dialogs and forms, and the HTTP status.
export async function saveConfigPatch(sendCommand, patch) {
  const payload = normalizePatch(patch)
  try {
    return await sendCommand("save_config", payload)
  } catch (error) {
    const failure = new Error(error?.message || "Failed to save configuration.", { cause: error })
    failure.fieldErrors = error?.fieldErrors
    failure.status = error?.status
    failure.summary = summarizeSaveErrors(error?.fieldErrors, payload) || failure.message
    throw failure
  }
}
