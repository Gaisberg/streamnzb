import { Coffee, Monitor, Moon, Sun } from "lucide-react"
import { DiscordIcon } from "@/components/DiscordIcon"

// Choices shared by the account menu (desktop rail) and the Account page,
// which is where phones find them: their header has no account menu.
export const BASE_MODES = [
  { id: "light", label: "Light", icon: Sun },
  { id: "dark", label: "Dark", icon: Moon },
  { id: "system", label: "System", icon: Monitor },
]

export const COMMUNITY_LINKS = [
  { id: "discord", label: "Discord", href: "https://snzb.stream/discord", icon: DiscordIcon },
  { id: "coffee", label: "Buy me a coffee", href: "https://buymeacoffee.com/gaisberg", icon: Coffee },
]
