import * as React from "react"
import { cn } from "@/lib/utils"

const SIZE_CLASS = {
  default: "h-9 px-3 py-2 text-sm",
  // Dense rows (search-plan attempts, inline filters).
  sm: "h-8 px-2 py-1 text-xs",
}

// Select is the one dropdown style. It stays a native <select>: phones get
// their own picker, keyboards and screen readers work without extra code, and
// every page used one already — only each with its own copy of the classes.
// Pass layout (width) through className; size picks the density.
export const Select = React.forwardRef(({ className, size = "default", ...props }, ref) => (
  <select
    ref={ref}
    className={cn(
      "flex w-full min-w-0 max-w-full rounded-md border border-input bg-background ring-offset-background focus:outline-hidden focus:ring-2 focus:ring-ring focus:ring-offset-2 disabled:cursor-not-allowed disabled:opacity-60",
      SIZE_CLASS[size] || SIZE_CLASS.default,
      className
    )}
    {...props}
  />
))
Select.displayName = "Select"
