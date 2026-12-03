// Display ordering and filtering for EntityList. Both are view-only: they never
// change the configured order, which for providers is their priority.

export const DISPLAY_ORDERS = ["configured", "asc", "desc"]

const collator = new Intl.Collator(undefined, { sensitivity: "base", numeric: true })

export function normalizeDisplayOrder(value) {
  return DISPLAY_ORDERS.includes(value) ? value : "configured"
}

// orderItems returns a new array: the configured order as given, or sorted by
// name. Ties keep their configured order.
export function orderItems(items, order) {
  if (order !== "asc" && order !== "desc") return [...items]
  const sign = order === "asc" ? 1 : -1
  return items
    .map((item, position) => ({ item, position }))
    .sort((a, b) => sign * collator.compare(a.item.name || "", b.item.name || "") || a.position - b.position)
    .map(({ item }) => item)
}

// filterItems keeps items whose name or searchText contains every word of the
// query, case-insensitively.
export function filterItems(items, query) {
  const words = String(query || "").toLowerCase().split(/\s+/).filter(Boolean)
  if (words.length === 0) return items
  return items.filter((item) => {
    const haystack = `${item.name || ""} ${item.searchText || ""}`.toLowerCase()
    return words.every((word) => haystack.includes(word))
  })
}

// moveItem returns a copy of list with the item at from moved to to.
export function moveItem(list, from, to) {
  const next = [...list]
  next.splice(to, 0, ...next.splice(from, 1))
  return next
}
