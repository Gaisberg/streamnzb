import { useState } from "react"
import { ChevronRight, Search } from "lucide-react"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { StatusDot } from "@/components/ui/status-dot"
import { SortableList, SortableRow } from "@/components/SortableList"
import { filterItems, normalizeDisplayOrder, orderItems } from "@/lib/entityList"
import { cn } from "@/lib/utils"

function readOrder(storageKey) {
  if (!storageKey || typeof window === "undefined") return "configured"
  return normalizeDisplayOrder(window.localStorage.getItem(storageKey))
}

function Columns({ columns, cells = [] }) {
  return columns.map((column, i) => (
    <div key={column.header} className={cn("hidden shrink-0 text-sm sm:block", column.width)}>
      {cells[i]}
    </div>
  ))
}

function EntityRow({ item, columns, expanded, onToggleExpanded }) {
  return (
    <div className="min-w-0 flex-1">
      <div className="flex items-center gap-3 px-3 py-2">
        <button
          type="button"
          aria-expanded={expanded}
          onClick={onToggleExpanded}
          className="flex min-w-0 flex-1 items-center gap-2 rounded-sm py-1 text-left outline-hidden focus-visible:ring-2 focus-visible:ring-ring"
        >
          <ChevronRight className={cn("size-4 shrink-0 text-muted-foreground transition-transform", expanded && "rotate-90")} />
          <span className="min-w-0">
            <span className="block truncate font-medium">{item.name}</span>
            <span className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
              <StatusDot tone={item.status?.tone} />
              <span className="shrink-0">{item.status?.label}</span>
              {item.subtitle && <span className="truncate">· {item.subtitle}</span>}
            </span>
          </span>
        </button>
        <Columns columns={columns} cells={item.cells} />
        <div className="flex w-12 shrink-0 justify-end">
          {item.onToggleEnabled && (
            <Switch
              aria-label={`${item.name} enabled`}
              checked={item.enabled !== false}
              onCheckedChange={(checked) => item.onToggleEnabled(checked === true)}
            />
          )}
        </div>
      </div>
      {expanded && item.details && (
        <div className="space-y-3 border-t border-border/60 bg-muted/30 px-4 py-3">{item.details}</div>
      )}
    </div>
  )
}

// EntityList is the list every configured-entity page shares (indexers,
// providers, and in time streams, filters and formats): an optional search box,
// a display order, one row per entity with its status and an enabled switch,
// and details that expand under the row.
//
// The display order is view-only and remembered per list in localStorage. When
// the configured order means something (provider priority), pass onMove: the
// rows get drag handles, but only while the list shows that order unfiltered,
// since a drag inside a sorted or filtered view has no well-defined target.
//
// items: [{ id, name, subtitle, searchText, status: { tone, label }, enabled,
//           onToggleEnabled, cells, details, highlighted }]
// columns: [{ header, width }] for extra cells, hidden on narrow screens.
export function EntityList({
  label,
  nameHeader = "Name",
  items,
  columns = [],
  orderStorageKey,
  configuredOrderLabel = "Configured order",
  onMove,
  actions,
  emptyText = "Nothing configured yet.",
}) {
  const [order, setOrder] = useState(() => readOrder(orderStorageKey))
  const [query, setQuery] = useState("")
  const [expandedId, setExpandedId] = useState(null)

  const changeOrder = (next) => {
    setOrder(next)
    if (orderStorageKey) window.localStorage.setItem(orderStorageKey, next)
  }

  const visible = filterItems(orderItems(items, order), query)
  const draggable = Boolean(onMove) && order === "configured" && !query.trim()
  // Search and order appear together, on any list with more than one row, so
  // every list page has the same toolbar.
  const showTools = items.length > 1

  const renderRow = (item) => (
    <EntityRow
      item={item}
      columns={columns}
      expanded={expandedId === item.id}
      onToggleExpanded={() => setExpandedId(expandedId === item.id ? null : item.id)}
    />
  )

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        {showTools && (
          <div className="relative min-w-0 flex-1 basis-48">
            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              type="search"
              aria-label={`Search ${label.toLowerCase()}`}
              placeholder={`Search ${label.toLowerCase()}`}
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              className="h-9 pl-8"
            />
          </div>
        )}
        {showTools && (
          <select
            aria-label={`${label} display order`}
            className="h-9 rounded-md border border-input bg-background px-3 text-sm"
            value={order}
            onChange={(event) => changeOrder(event.target.value)}
          >
            <option value="configured">{configuredOrderLabel}</option>
            <option value="asc">Name A–Z</option>
            <option value="desc">Name Z–A</option>
          </select>
        )}
        <div className="ml-auto flex flex-wrap gap-2">{actions}</div>
      </div>

      {items.length === 0 ? (
        <p className="rounded-md border border-dashed px-3 py-8 text-center text-sm text-muted-foreground">{emptyText}</p>
      ) : (
        <div className="divide-y overflow-hidden rounded-md border">
          <div className="flex items-center gap-3 bg-muted/50 px-3 py-2 text-xs font-medium text-muted-foreground">
            {draggable && <span className="w-7 shrink-0" aria-hidden />}
            <span className="flex-1 pl-6">{nameHeader}</span>
            {columns.map((column) => (
              <span key={column.header} className={cn("hidden shrink-0 sm:block", column.width)}>{column.header}</span>
            ))}
            <span className="w-12 shrink-0 text-right">Enabled</span>
          </div>
          {visible.length === 0 ? (
            <p className="px-3 py-6 text-center text-sm text-muted-foreground">No {label.toLowerCase()} match “{query.trim()}”.</p>
          ) : draggable ? (
            <SortableList ids={items.map((item) => item.id)} onMove={onMove}>
              {visible.map((item) => (
                <SortableRow
                  key={item.id}
                  id={item.id}
                  className={cn(
                    "items-start gap-0 rounded-none border-0 py-0 pl-2 pr-0 sm:gap-0 sm:px-0 sm:pl-2",
                    item.highlighted && "ring-1 ring-inset ring-destructive"
                  )}
                  handleClassName="mt-2.5 size-8 border-0 bg-transparent"
                >
                  {renderRow(item)}
                </SortableRow>
              ))}
            </SortableList>
          ) : (
            visible.map((item) => (
              <div key={item.id} className={cn(item.highlighted && "ring-1 ring-inset ring-destructive")}>
                {renderRow(item)}
              </div>
            ))
          )}
        </div>
      )}
    </div>
  )
}
