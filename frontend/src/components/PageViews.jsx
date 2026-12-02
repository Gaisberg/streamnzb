import { pageInfo, routeHash } from "@/lib/navigation"
import { cn } from "@/lib/utils"

// PageViews switches between the views of a page that has them (Activity:
// History / Logs). Views are links like the tabs above them, so each one has
// its own URL and survives a reload.
export function PageViews({ page, view, counts = {}, className }) {
  const views = pageInfo(page).views || []
  if (views.length < 2) return null
  return (
    <nav aria-label={`${pageInfo(page).title} views`} className={cn("inline-flex max-w-full overflow-x-auto rounded-lg bg-muted/60 p-1 [scrollbar-width:none]", className)}>
      {views.map((item) => {
        const active = item.id === view
        return (
          <a
            key={item.id}
            href={`#${routeHash({ page, view: item.id })}`}
            aria-current={active ? "page" : undefined}
            className={cn(
              "flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-md px-2.5 py-1 text-sm font-medium sm:px-3 outline-hidden transition-colors focus-visible:ring-2 focus-visible:ring-ring",
              active ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"
            )}
          >
            <item.icon className="hidden size-4 sm:block" />
            {item.title}
            {counts[item.id] != null && <span className="text-xs text-muted-foreground">{counts[item.id]}</span>}
          </a>
        )
      })}
    </nav>
  )
}
