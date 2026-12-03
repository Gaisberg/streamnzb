import { X } from "lucide-react"
import { cn } from "@/lib/utils"

// StatusToast renders useStatusToast's message above the mobile section bar
// and clear of the desktop rail.
export function StatusToast({ status, visible, onDismiss }) {
  if (!status?.message) return null
  return (
    <div
      role={status.type === "error" ? "alert" : "status"}
      className={cn(
        "fixed bottom-toast left-4 right-4 z-40 transition-all duration-200 ease-out md:left-24",
        visible ? "translate-y-0 opacity-100" : "translate-y-2 opacity-0"
      )}
    >
      <div
        className={cn(
          "mx-auto flex w-full items-start gap-3 rounded-md border px-4 py-3 text-sm shadow-lg backdrop-blur-sm supports-backdrop-filter:bg-background/90",
          status.type === "error"
            ? "border-destructive/30 bg-destructive/10 text-destructive"
            : status.type === "success"
              ? "border-green-500/30 bg-green-50 text-green-700 dark:bg-green-950/60 dark:text-green-300"
              : "border-border bg-background/95 text-muted-foreground"
        )}
      >
        <span className="min-w-0 flex-1 whitespace-pre-wrap">{status.message}</span>
        {status.type === "error" && (
          <button type="button" onClick={onDismiss} aria-label="Dismiss" className="shrink-0 opacity-70 hover:opacity-100">
            <X className="size-4" />
          </button>
        )}
      </div>
    </div>
  )
}
