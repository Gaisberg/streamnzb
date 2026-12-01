import { GeneralSettingsSection } from "@/components/GeneralSettingsSection"
import { IntegrationsSettingsSection } from "@/components/IntegrationsSettingsSection"
import { AdvancedSettingsSection } from "@/components/AdvancedSettingsSection"
import { SettingsColumn } from "@/components/ui/page"
import { apiFetch } from "@/api"
import { saveConfigPatch } from "@/lib/configSave"
import { saveErrorMessage } from "@/lib/config"

// What each card is called in a save toast ("Addon saved.").
const CARD_TITLES = {
  general: "General",
  integrations: "Integrations",
  advanced: "Advanced",
  addon: "Addon",
  proxy: "NNTP Proxy Server",
  newznab: "Newznab Endpoint",
  nfs: "NFS Export",
  sabnzbd: "Download Client API",
  useragent: "User-Agent",
  database: "Database",
  admin: "Logs",
  memory: "Memory & Cache",
  playback: "Playback",
  availnzb: "AvailNZB",
  library: "Library",
  metadata: "Metadata APIs",
}

const SECTIONS = {
  general: GeneralSettingsSection,
  integrations: IntegrationsSettingsSection,
  advanced: AdvancedSettingsSection,
}

// SystemPage renders one System page. Its sections auto-save one card's fields
// at a time through onPersist; the server's per-field errors reach them through
// saveStatus, which they map onto their own inputs, and a refused field is
// reverted by useFieldAutoSave because onPersist rethrows.
export function SystemPage({ page, config, sendCommand, saveStatus, toast }) {
  const Section = SECTIONS[page]
  if (!Section) return null

  const onPersist = async (payload, cardId = page) => {
    const title = CARD_TITLES[cardId] || "Settings"
    toast.show({ type: "normal", message: `Saving ${title}…` })
    try {
      const result = await saveConfigPatch(sendCommand, payload)
      const cacheNote = String(result?.message || "").includes("Search cache cleared") ? " Search cache cleared." : ""
      toast.show({ type: "success", message: `${title} saved.${cacheNote}` })
      return result
    } catch (error) {
      toast.show({ type: "error", message: `${title} not saved: ${saveErrorMessage(error)}` })
      throw error
    }
  }

  const clearCache = async () => {
    toast.show({ type: "normal", message: "Clearing search cache…" })
    try {
      const data = await apiFetch("/api/cache/clear", { method: "POST" })
      toast.show({ type: "success", message: data?.message || "Search cache cleared." })
    } catch (error) {
      toast.show({ type: "error", message: error?.message || "Failed to clear search cache." })
    }
  }

  return (
    <SettingsColumn>
      <Section
        initialValues={config}
        envOverrides={config?.env_overrides ?? []}
        onPersist={onPersist}
        saveStatus={saveStatus}
        proxyStatus={config?.proxy_status}
        nfsStatus={config?.nfs_status}
        addonBaseURL={config?.addon_base_url}
        onClearCache={clearCache}
      />
    </SettingsColumn>
  )
}
