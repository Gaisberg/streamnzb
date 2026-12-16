import { cn } from "@/lib/utils"

// Tones come from componentStatus (lib/health): one colour per state wherever
// an indexer or provider is shown, so the dashboard and Sources pages can't
// disagree about what a dot means.
const TONE_CLASS = {
  disabled: "bg-muted-foreground/40",
  blocked: "bg-destructive",
  degraded: "bg-warning",
  ok: "bg-success",
}

export function StatusDot({ tone, className }) {
  return <span aria-hidden className={cn("size-2 shrink-0 rounded-full", TONE_CLASS[tone] || TONE_CLASS.ok, className)} />
}
