import { useEffect, useMemo, useRef, useState } from "react"
import { CornerDownLeft, LogOut, Monitor, Moon, Palette, Search, Sun } from "lucide-react"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { filterItems } from "@/lib/entityList"
import { paletteEntries } from "@/lib/navigation"

import { THEME_PRESETS } from "@/lib/themes"
import { cn } from "@/lib/utils"

const THEME_ACTIONS = [
  { id: "light", label: "Light", icon: Sun },
  { id: "dark", label: "Dark", icon: Moon },
  { id: "system", label: "System", icon: Monitor },
  ...THEME_PRESETS.map((preset) => ({ id: preset.id, label: preset.label, icon: Palette })),
]

function isPaletteShortcut(event) {
  return (event.ctrlKey || event.metaKey) && !event.altKey && !event.shiftKey && event.key?.toLowerCase() === "k"
}

// CommandPalette (Ctrl/⌘+K) jumps to any page or view, and runs the handful
// of actions that otherwise hide in the account menu. Pages carry keywords in
// lib/navigation, so searching for a setting ("tmdb", "proxy") finds the page
// that holds it.
export function CommandPalette({ open, onOpenChange, hasAccount, onNavigate, onThemeChange, onLogout }) {
  const [query, setQuery] = useState("")
  const [activeIndex, setActiveIndex] = useState(0)
  const listRef = useRef(null)

  useEffect(() => {
    const onKeyDown = (event) => {
      if (!isPaletteShortcut(event)) return
      event.preventDefault()
      onOpenChange(!open)
      setQuery("")
      setActiveIndex(0)
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [open, onOpenChange])

  const entries = useMemo(() => {
    const pages = paletteEntries({ hasAccount }).map((entry) => ({ ...entry, run: () => onNavigate(entry.hash) }))
    const actions = THEME_ACTIONS.map((theme) => ({
      id: `theme-${theme.id}`,
      name: `Theme: ${theme.label}`,
      icon: theme.icon,
      trail: "Action",
      searchText: "theme appearance colour color mode",
      run: () => onThemeChange(theme.id),
    }))
    if (onLogout) {
      actions.push({ id: "logout", name: "Log out", icon: LogOut, trail: "Action", searchText: "sign out logout", run: onLogout })
    }
    return [...pages, ...actions]
  }, [hasAccount, onNavigate, onThemeChange, onLogout])

  // With no query the actions would only bury the pages; they appear once the
  // user types something that matches them.
  const results = query.trim() ? filterItems(entries, query) : entries.filter((entry) => entry.trail !== "Action")
  const active = Math.min(activeIndex, Math.max(results.length - 1, 0))

  const close = () => {
    onOpenChange(false)
    setQuery("")
    setActiveIndex(0)
  }

  const runEntry = (entry) => {
    if (!entry) return
    close()
    entry.run()
  }

  const moveActive = (delta) => {
    if (results.length === 0) return
    const next = (active + delta + results.length) % results.length
    setActiveIndex(next)
    listRef.current?.querySelector(`[data-index="${next}"]`)?.scrollIntoView?.({ block: "nearest" })
  }

  const onKeyDown = (event) => {
    if (event.key === "ArrowDown") {
      event.preventDefault()
      moveActive(1)
    } else if (event.key === "ArrowUp") {
      event.preventDefault()
      moveActive(-1)
    } else if (event.key === "Enter") {
      event.preventDefault()
      runEntry(results[active])
    }
  }

  return (
    <Dialog open={open} onOpenChange={(next) => (next ? onOpenChange(true) : close())}>
      <DialogContent className="top-[12%] max-w-xl translate-y-0 gap-0 p-0 data-[state=closed]:slide-out-to-top-[10%] data-[state=open]:slide-in-from-top-[10%] sm:p-0 [&>[data-dialog-close]]:hidden">
        <DialogTitle className="sr-only">Go to</DialogTitle>
        <DialogDescription className="sr-only">Search pages, settings and actions.</DialogDescription>
        <div className="flex items-center gap-2 border-b px-3">
          <Search className="size-4 shrink-0 text-muted-foreground" />
          <input
            autoFocus
            role="combobox"
            aria-expanded="true"
            aria-controls="command-palette-results"
            aria-activedescendant={results[active] ? `command-palette-${results[active].id}` : undefined}
            aria-label="Search pages, settings and actions"
            placeholder="Go to page or setting…"
            value={query}
            onChange={(event) => {
              setQuery(event.target.value)
              setActiveIndex(0)
            }}
            onKeyDown={onKeyDown}
            className="h-12 min-w-0 flex-1 bg-transparent text-sm outline-hidden placeholder:text-muted-foreground"
          />
          <kbd className="hidden rounded border bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground sm:block">Esc</kbd>
        </div>
        <div ref={listRef} id="command-palette-results" role="listbox" className="max-h-[min(60vh,24rem)] overflow-y-auto p-1.5">
          {results.length === 0 ? (
            <p className="px-3 py-8 text-center text-sm text-muted-foreground">Nothing matches “{query.trim()}”.</p>
          ) : (
            results.map((entry, index) => (
              <div
                key={entry.id}
                id={`command-palette-${entry.id}`}
                data-index={index}
                role="option"
                aria-selected={index === active}
                onMouseMove={() => index !== active && setActiveIndex(index)}
                onClick={() => runEntry(entry)}
                className={cn(
                  "flex cursor-pointer items-center gap-3 rounded-md px-3 py-2 text-sm",
                  index === active ? "bg-accent text-accent-foreground" : "text-foreground"
                )}
              >
                <entry.icon className="size-4 shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1 truncate">{entry.name}</span>
                <span className="shrink-0 text-xs text-muted-foreground">{entry.trail}</span>
                {index === active && <CornerDownLeft className="size-3.5 shrink-0 text-muted-foreground" />}
              </div>
            ))
          )}
        </div>
      </DialogContent>
    </Dialog>
  )
}
