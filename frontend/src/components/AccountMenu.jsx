import { AlertTriangle, LogOut, Palette, User } from "lucide-react"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { cn } from "@/lib/utils"
import { THEME_PRESETS } from "@/lib/themes"
import { BASE_MODES, COMMUNITY_LINKS } from "@/components/accountOptions"

export function ThemeSwatch({ colors, className }) {
  const [bg, accent] = colors
  return (
    <span
      aria-hidden
      className={cn("mr-2 inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-border", className)}
      style={{ backgroundColor: bg }}
    >
      <span className="h-1.5 w-1.5 rounded-full" style={{ backgroundColor: accent }} />
    </span>
  )
}

function openExternal(url) {
  window.open(url, "_blank", "noopener,noreferrer")
}

// AccountMenu holds everything that isn't a page: who is signed in, the theme,
// community links and logout. It replaces the old sidebar footer, which spent
// a quarter of the sidebar on things used once a month.
export function AccountMenu({
  currentUser,
  hasAccount,
  version,
  forcePasswordResetEnabled,
  theme,
  onThemeChange,
  onNavigate,
  onLogout,
  side = "right",
  align = "end",
  className,
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        aria-label="Open account menu"
        className={cn(
          "relative flex size-10 items-center justify-center rounded-full bg-primary text-primary-foreground outline-hidden",
          "transition-opacity hover:opacity-90 focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background",
          className
        )}
      >
        <User className="size-5" />
        {forcePasswordResetEnabled && (
          <span className="absolute -right-0.5 -top-0.5 size-3 rounded-full border-2 border-background bg-warning" aria-hidden />
        )}
      </DropdownMenuTrigger>
      <DropdownMenuContent side={side} align={align} className="w-56">
        <DropdownMenuLabel className="grid gap-0.5">
          <span className="truncate">{hasAccount ? currentUser : "StreamNZB"}</span>
          {version && <span className="text-xs font-normal text-muted-foreground">v{version}</span>}
        </DropdownMenuLabel>
        {forcePasswordResetEnabled && (
          <p className="flex gap-1.5 px-2 pb-1.5 text-xs text-warning">
            <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
            Forced password reset is enabled via env var. Disable it after the password is changed.
          </p>
        )}
        <DropdownMenuSeparator />
        {hasAccount && (
          <DropdownMenuItem onClick={() => onNavigate("account")}>
            <User className="mr-2 size-4" />
            Account
          </DropdownMenuItem>
        )}
        <DropdownMenuSub>
          <DropdownMenuSubTrigger>
            <Palette className="mr-2 size-4" />
            Theme
          </DropdownMenuSubTrigger>
          <DropdownMenuSubContent className="w-44">
            <DropdownMenuRadioGroup value={theme} onValueChange={onThemeChange}>
              {BASE_MODES.map((mode) => (
                <DropdownMenuRadioItem key={mode.id} value={mode.id}>
                  <mode.icon className="mr-2 size-4" />
                  {mode.label}
                </DropdownMenuRadioItem>
              ))}
              <DropdownMenuSeparator />
              {THEME_PRESETS.map((preset) => (
                <DropdownMenuRadioItem key={preset.id} value={preset.id}>
                  <ThemeSwatch colors={preset.swatch} />
                  {preset.label}
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenuSubContent>
        </DropdownMenuSub>
        <DropdownMenuSeparator />
        {COMMUNITY_LINKS.map((link) => (
          <DropdownMenuItem key={link.id} onClick={() => openExternal(link.href)}>
            <link.icon className="mr-2 size-4" />
            {link.label}
          </DropdownMenuItem>
        ))}
        {hasAccount && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onClick={onLogout}>
              <LogOut className="mr-2 size-4" />
              Log out
            </DropdownMenuItem>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
