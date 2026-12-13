import {
  LayoutDashboard, ChartColumn, History, FileText,
  PlayCircle, Library,
  Globe, Server,
  Zap, Search, SlidersHorizontal, Type, Clapperboard,
  Settings2, Plug, Settings, User,
  Gauge, Tv, Cable, Layers, Cog, Captions,
} from "lucide-react"

// The app's information architecture, in one place: the rail lists the
// sections, the header lists the current section's pages, and the router
// resolves a URL hash to a page. Sections follow the order a release moves
// through StreamNZB: watch what's running, play, where releases come from, how
// a stream searches/filters/presents them, then the system underneath.
//
// A route is a page plus, for pages with views, which view: the hash is
// "#indexers" or "#activity/logs". Hashes are user-visible and bookmarkable:
// rename one only with a LEGACY_PAGE_IDS entry. Keywords feed the command
// palette, so "tmdb" finds Metadata.
export const SECTIONS = [
  {
    id: "overview",
    title: "Overview",
    icon: Gauge,
    pages: [
      { id: "dashboard", title: "Dashboard", icon: LayoutDashboard, keywords: "speed connections sessions health" },
      {
        id: "statistics",
        title: "Statistics",
        icon: ChartColumn,
        views: [
          { id: "overview", title: "Overview", icon: LayoutDashboard, keywords: "usage counters api hits downloads ttff" },
          { id: "indexers", title: "Indexers", icon: Server, keywords: "indexer statistics api hits grabs" },
          { id: "providers", title: "Providers", icon: Globe, keywords: "provider statistics bandwidth articles" },
        ],
      },
      {
        id: "activity",
        title: "Activity",
        icon: History,
        views: [
          { id: "history", title: "History", icon: History, keywords: "nzb attempts failures playback" },
          { id: "logs", title: "Logs", icon: FileText, keywords: "debug download log file" },
        ],
      },
    ],
  },
  {
    id: "watch",
    title: "Watch",
    icon: Tv,
    pages: [
      { id: "direct-play", title: "Direct Play", icon: PlayCircle, keywords: "nzb upload player" },
      { id: "library", title: "Library", icon: Library, keywords: "cached releases quota" },
    ],
  },
  {
    id: "sources",
    title: "Sources",
    icon: Cable,
    pages: [
      { id: "providers", title: "Providers", icon: Globe, keywords: "usenet nntp priority backup connections speed test subscription" },
      { id: "indexers", title: "Indexers", icon: Server, keywords: "newznab prowlarr hydra easynews proxy api limits subscription" },
    ],
  },
  {
    id: "streams",
    title: "Streams",
    icon: Layers,
    pages: [
      { id: "streams", title: "Streams", icon: Zap, keywords: "stremio jellyfin token install addon url download client nfs" },
      {
        id: "search",
        title: "Search plans",
        icon: Search,
        views: [
          { id: "movie", title: "Movies", icon: Clapperboard, keywords: "search plan queries categories attempts movie" },
          { id: "series", title: "TV", icon: Tv, keywords: "search plan queries categories attempts series shows episodes season packs" },
        ],
      },
      { id: "filters", title: "Filters", icon: SlidersHorizontal, keywords: "resolution quality codec hdr language keywords rules ranking define libraries" },
      { id: "formatting", title: "Formatting", icon: Type, keywords: "result format template title description" },
      { id: "metadata", title: "Metadata", icon: Clapperboard, keywords: "tmdb tvdb simkl mdblist catalogs parental rating language posters" },
      { id: "subtitles", title: "Subtitles", icon: Captions, keywords: "subtitle providers opensubtitles subdl subsource stremio addon manifest" },
    ],
  },
  {
    id: "system",
    title: "System",
    icon: Cog,
    pages: [
      { id: "general", title: "General", icon: Settings2, keywords: "addon port database postgres sqlite user-agent" },
      { id: "integrations", title: "Integrations", icon: Plug, keywords: "newznab endpoint nntp proxy sabnzbd download client nfs export radarr sonarr" },
      { id: "advanced", title: "Advanced", icon: Settings, keywords: "logs playback availnzb memory cache library pre-indexer restart" },
      // Always listed: it carries the theme, links and logout that phones
      // otherwise only reach through the account menu, which their header
      // doesn't show. Login settings on it need a named admin.
      { id: "account", title: "Account", icon: User, keywords: "password username profile appearance logout sign out discord" },
    ],
  },
]

export const DEFAULT_PAGE = "dashboard"

// Hashes from the old flat sidebar, so bookmarks and in-app links keep working.
export const LEGACY_PAGE_IDS = {
  "nzb-history": "activity",
  history: "activity",
  logs: "activity/logs",
  install: "streams",
  settings: "general",
  "settings-general": "general",
  "settings-indexers": "indexers",
  "settings-providers": "providers",
  "settings-search": "search",
  "settings-integrations": "integrations",
  "settings-advanced": "advanced",
  profile: "account",
}

const PAGES = new Map(
  SECTIONS.flatMap((section) => section.pages.map((page) => [page.id, { ...page, section }]))
)

// resolveRoute maps a URL hash (with or without the leading "#" or "#/") to
// { page, view }: legacy ids are translated, an unknown page lands on the
// dashboard rather than an empty screen, and an unknown view on the page's
// first view.
export function resolveRoute(hash) {
  const raw = String(hash || "").replace(/^#\/?/, "")
  const [pageId, viewId] = (LEGACY_PAGE_IDS[raw] || raw).split("/")
  const page = PAGES.get(pageId)
  if (!page) return { page: DEFAULT_PAGE, view: null }
  if (!page.views) return { page: page.id, view: null }
  const view = page.views.find((v) => v.id === viewId) || page.views[0]
  return { page: page.id, view: view.id }
}

// routeHash is the canonical hash for a route (without "#"). A page's first
// view is its default and stays out of the URL.
export function routeHash({ page, view }) {
  const views = PAGES.get(page)?.views
  return view && views && view !== views[0].id ? `${page}/${view}` : page
}

export function pageInfo(pageId) {
  return PAGES.get(pageId) || PAGES.get(DEFAULT_PAGE)
}

// visiblePages is a section's pages minus those the current login can't use.
export function visiblePages(section, { hasAccount = false } = {}) {
  return section.pages.filter((page) => !page.requiresAccount || hasAccount)
}

// paletteEntries is every destination the command palette can jump to: each
// page, and each view of a page with views, with the words that find it.
export function paletteEntries({ hasAccount = false } = {}) {
  return SECTIONS.flatMap((section) =>
    visiblePages(section, { hasAccount }).flatMap((page) => {
      const targets = page.views
        ? page.views.map((view) => ({ ...view, hash: routeHash({ page: page.id, view: view.id }), trail: `${section.title} · ${page.title}` }))
        : [{ ...page, hash: page.id, trail: section.title }]
      return targets.map((target) => ({
        id: target.hash,
        hash: target.hash,
        name: target.title,
        icon: target.icon,
        trail: target.trail,
        searchText: `${target.trail} ${target.keywords || ""}`,
      }))
    })
  )
}
