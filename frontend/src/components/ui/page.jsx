import { cn } from "@/lib/utils"

// The page frame every page shares. App gives each page the same padding and
// vertical rhythm; a page then opens with at most one PageToolbar and never
// with a title of its own, because the header tab already names it.

// PageToolbar is the first row of a page: its views or a one-line intro on the
// left, its actions on the right. Every page puts these in the same place, so
// switching pages or views never moves a button.
export function PageToolbar({ children, actions, className }) {
  return (
    <div className={cn("flex min-h-9 flex-wrap items-center gap-x-4 gap-y-2", className)}>
      <div className="flex min-w-0 flex-1 basis-64 flex-wrap items-center gap-2">{children}</div>
      {actions && <div className="ml-auto flex flex-wrap items-center gap-2">{actions}</div>}
    </div>
  )
}

// PageIntro is the one-line explanation a page may open with.
export function PageIntro({ children, className }) {
  return <p className={cn("max-w-prose text-sm text-muted-foreground", className)}>{children}</p>
}

// Settings-style pages (System, Account) read best at a bounded width: label
// and control stay close together, and every card is the same width instead of
// a grid of cards with ragged heights.
export function SettingsColumn({ children, className }) {
  return <div className={cn("w-full max-w-4xl space-y-6", className)}>{children}</div>
}
