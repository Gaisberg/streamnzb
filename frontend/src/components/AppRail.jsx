import { useState } from "react"
import { Zap } from "lucide-react"
import { AccountMenu } from "@/components/AccountMenu"
import { SECTIONS, pageInfo, resolveRoute, visiblePages } from "@/lib/navigation"
import { cn } from "@/lib/utils"

// sectionHref sends a section click back to the route last open in it, view
// included, so hopping Streams → Overview → Streams lands on Filters again
// rather than the section's first page.
function useSectionTargets(activePage, activeHash, hasAccount) {
  const [lastHashBySection, setLastHashBySection] = useState({})
  const activeSection = pageInfo(activePage).section.id
  const current = activeHash || activePage
  if (lastHashBySection[activeSection] !== current) {
    setLastHashBySection({ ...lastHashBySection, [activeSection]: current })
  }
  return (section) => {
    const pages = visiblePages(section, { hasAccount })
    const remembered = lastHashBySection[section.id]
    const usable = remembered && pages.some((page) => page.id === resolveRoute(remembered).page)
    return `#${usable ? remembered : pages[0]?.id}`
  }
}

function SectionLink({ section, href, active, className, compact = false }) {
  return (
    <a
      href={href}
      aria-current={active ? "page" : undefined}
      className={cn(
        "group flex flex-col items-center rounded-lg font-medium outline-hidden transition-colors",
        compact ? "gap-0.5 text-[10px]" : "gap-1 text-[11px]",
        "focus-visible:ring-2 focus-visible:ring-ring",
        active ? "text-sidebar-accent-foreground" : "text-sidebar-foreground hover:text-foreground",
        className
      )}
    >
      <span
        className={cn(
          "flex items-center justify-center rounded-full transition-colors",
          compact ? "h-7 w-10" : "h-8 w-12",
          active ? "bg-sidebar-accent" : "group-hover:bg-sidebar-accent/60"
        )}
      >
        <section.icon className={compact ? "size-[18px]" : "size-5"} />
      </span>
      {section.title}
    </a>
  )
}

// AppRail is the top level of the navigation: one entry per section. On md and
// up it's a slim left rail with the account menu at the bottom; below that it
// becomes a bottom tab bar and the account menu moves to the header.
export function AppRail({ activePage, activeHash, hasAccount, accountMenuProps }) {
  const activeSection = pageInfo(activePage).section.id
  const sectionHref = useSectionTargets(activePage, activeHash, hasAccount)

  return (
    <>
      <nav
        aria-label="Sections"
        className="sticky top-0 hidden h-svh w-20 shrink-0 flex-col items-center gap-2 border-r border-sidebar-border bg-sidebar py-3 md:flex"
      >
        <a
          href="#dashboard"
          aria-label="StreamNZB dashboard"
          className="mb-3 flex size-10 items-center justify-center rounded-lg bg-primary text-primary-foreground outline-hidden focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-sidebar"
        >
          <Zap className="size-6" />
        </a>
        {SECTIONS.map((section) => (
          <SectionLink
            key={section.id}
            section={section}
            href={sectionHref(section)}
            active={section.id === activeSection}
            className="w-full py-1"
          />
        ))}
        <div className="mt-auto">
          <AccountMenu {...accountMenuProps} side="right" align="end" />
        </div>
      </nav>

      <nav
        aria-label="Sections"
        className="fixed inset-x-0 bottom-0 z-30 flex border-t border-sidebar-border bg-sidebar/95 pb-[env(safe-area-inset-bottom)] backdrop-blur-xs md:hidden"
      >
        {SECTIONS.map((section) => (
          <SectionLink
            key={section.id}
            section={section}
            href={sectionHref(section)}
            active={section.id === activeSection}
            className="flex-1 py-1.5"
            compact
          />
        ))}
      </nav>
    </>
  )
}
