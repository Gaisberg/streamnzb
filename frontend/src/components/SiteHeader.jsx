import { useEffect, useRef, useState } from "react"
import { Search, Zap } from "lucide-react"
import { AccountMenu } from "@/components/AccountMenu"
import { pageInfo, visiblePages } from "@/lib/navigation"
import { cn } from "@/lib/utils"

const FADE = "24px"

// useOverflowEdges reports whether a horizontal scroller has hidden content
// past either edge, so the row can fade out there instead of clipping a tab
// mid-word with no hint that more exists.
function useOverflowEdges(ref) {
  const [edges, setEdges] = useState({ start: false, end: false })
  useEffect(() => {
    const el = ref.current
    if (!el) return undefined
    const measure = () => {
      const start = el.scrollLeft > 1
      const end = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
      setEdges((prev) => (prev.start === start && prev.end === end ? prev : { start, end }))
    }
    measure()
    el.addEventListener("scroll", measure, { passive: true })
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure)
    observer?.observe(el)
    return () => {
      el.removeEventListener("scroll", measure)
      observer?.disconnect()
    }
  }, [ref])
  return edges
}

function fadeMask({ start, end }) {
  if (!start && !end) return undefined
  const left = start ? `transparent, black ${FADE}` : "black"
  const right = end ? `black calc(100% - ${FADE}), transparent` : "black"
  const mask = `linear-gradient(to right, ${left}, ${right})`
  return { maskImage: mask, WebkitMaskImage: mask }
}

// SiteHeader is the second level of the navigation: the active section's pages
// as tabs. The tab row scrolls sideways on narrow screens instead of wrapping,
// so the header keeps one height everywhere.
const IS_MAC = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent || "")

export function SiteHeader({ activePage, hasAccount, accountMenuProps, onOpenPalette }) {
  const { section } = pageInfo(activePage)
  const pages = visiblePages(section, { hasAccount })
  const tabsRef = useRef(null)
  const edges = useOverflowEdges(tabsRef)

  // A deep link to the last tab of a long section would otherwise open with
  // the active tab scrolled out of sight.
  useEffect(() => {
    tabsRef.current
      ?.querySelector('[aria-current="page"]')
      ?.scrollIntoView?.({ block: "nearest", inline: "nearest" })
  }, [activePage])

  return (
    <header className="shrink-0 border-b border-border bg-background">
      <div className="flex items-center gap-3 px-4 pt-3 pb-1 md:hidden">
        <a href="#dashboard" aria-label="StreamNZB dashboard" className="flex size-8 items-center justify-center rounded-md bg-primary text-primary-foreground">
          <Zap className="size-5" />
        </a>
        <h1 className="flex-1 font-headline text-base font-semibold tracking-tight">{section.title}</h1>
        {onOpenPalette && (
          <button
            type="button"
            onClick={onOpenPalette}
            aria-label="Search pages and settings"
            className="flex size-8 items-center justify-center rounded-md text-muted-foreground hover:bg-accent hover:text-foreground"
          >
            <Search className="size-4" />
          </button>
        )}
        <AccountMenu {...accountMenuProps} side="bottom" align="end" className="size-8 [&_svg]:size-4" />
      </div>
      <div className="flex items-end gap-6 px-2 md:px-4 lg:px-5">
        <h1 className="hidden py-3 font-headline text-base font-semibold tracking-tight md:block">{section.title}</h1>
        <nav
          ref={tabsRef}
          aria-label={`${section.title} pages`}
          style={fadeMask(edges)}
          className="-mb-px flex min-w-0 flex-1 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden md:gap-1"
        >
          {pages.map((page) => {
            const active = page.id === activePage
            return (
              <a
                key={page.id}
                href={`#${page.id}`}
                aria-current={active ? "page" : undefined}
                className={cn(
                  "flex shrink-0 items-center gap-1.5 whitespace-nowrap border-b-2 px-2 py-2.5 text-sm font-medium outline-hidden transition-colors md:px-2.5 md:py-3",
                  "focus-visible:rounded-sm focus-visible:ring-2 focus-visible:ring-ring",
                  active
                    ? "border-primary text-foreground"
                    : "border-transparent text-muted-foreground hover:text-foreground"
                )}
              >
                <page.icon className="hidden size-4 sm:block" />
                {page.title}
              </a>
            )
          })}
        </nav>
        {onOpenPalette && (
          <button
            type="button"
            onClick={onOpenPalette}
            className="mb-2 hidden shrink-0 items-center gap-2 self-center rounded-md border border-input bg-background px-2.5 py-1.5 text-sm text-muted-foreground transition-colors hover:text-foreground md:flex"
          >
            <Search className="size-4" />
            <span className="hidden lg:inline">Search</span>
            <kbd className="rounded border bg-muted px-1.5 text-[10px]">{IS_MAC ? "⌘" : "Ctrl"} K</kbd>
          </button>
        )}
      </div>
    </header>
  )
}
