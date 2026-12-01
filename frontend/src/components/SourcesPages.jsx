import { useMemo, useState } from "react"
import { AlertTriangle, Loader2 } from "lucide-react"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { IndexerSettings } from "@/components/IndexerSettings"
import { ProviderSettings } from "@/components/ProviderSettings"
import { useSavedList } from "@/hooks/useSavedList"
import { saveConfigPatch } from "@/lib/configSave"
import { saveErrorMessage } from "@/lib/config"

// The Sources pages: each holds its list as useSavedList state and saves it as
// a patch of that one key, so the backend validates exactly that list (dials
// changed providers, pings changed indexers) and nothing else.

function EnvOverrideNotice({ children }) {
  return (
    <div className="rounded-lg border border-border bg-muted/50 p-3">
      <p className="flex items-center gap-2 text-sm text-muted-foreground">
        <AlertTriangle className="h-4 w-4 shrink-0" />
        {children}
      </p>
    </div>
  )
}

// Defaults for fields older configs may lack, applied once on load so the
// editors and the saved list agree on the shape.
function loadedProviders(providers) {
  return (providers || []).map((p, index) => ({
    ...p,
    priority: p.priority != null ? p.priority : index + 1,
    enabled: p.enabled != null ? p.enabled : true,
    port: Number(p.port),
    connections: Number(p.connections),
  }))
}

function loadedIndexers(indexers) {
  return (indexers || []).map((idx) => ({
    ...idx,
    enabled: idx.enabled != null ? idx.enabled : true,
    api_path: idx.api_path || "/api",
    api_hits_day: Number(idx.api_hits_day || 0),
    downloads_day: Number(idx.downloads_day || 0),
    rate_limit_rps: Number(idx.rate_limit_rps || 0),
    timeout_seconds: Number(idx.timeout_seconds || 0),
    username: idx.username || "",
    password: idx.password || "",
    disable_id_search: idx.disable_id_search === true,
    disable_string_search: idx.disable_string_search === true,
    content_scope: idx.content_scope === "anime" || idx.content_scope === "non_anime" ? idx.content_scope : "",
  }))
}

export function ProvidersPage({ config, sendCommand, componentHealth, toast }) {
  const saved = useMemo(() => loadedProviders(config?.providers), [config?.providers])
  const [providers, setProviders] = useSavedList(saved)
  return (
    <div className="space-y-4">
      {config?.env_overrides?.includes("providers") && (
        <EnvOverrideNotice>Provider list is overwritten by environment variables (PROVIDER_1_*, etc.) on restart.</EnvOverrideNotice>
      )}
      <ProviderSettings
        fields={providers}
        replace={setProviders}
        componentHealth={componentHealth}
        streamsByName={config?.streams || {}}
        onPersist={(next) => saveConfigPatch(sendCommand, { providers: next })}
        onStatus={toast.show}
        onClearStatus={toast.clear}
      />
    </div>
  )
}

export function IndexersPage({ config, sendCommand, componentHealth, toast }) {
  const saved = useMemo(() => loadedIndexers(config?.indexers), [config?.indexers])
  const [indexers, setIndexers] = useSavedList(saved)
  const savedProxy = config?.indexer_proxy_url || ""
  const [proxy, setProxy] = useState(savedProxy)
  const [proxySeen, setProxySeen] = useState(savedProxy)
  const [savingProxy, setSavingProxy] = useState(false)
  if (savedProxy !== proxySeen) {
    setProxySeen(savedProxy)
    setProxy(savedProxy)
  }

  // The backend verifies the proxy before accepting it; a refusal puts the
  // saved value back rather than leaving an unsaved one on screen.
  const commitProxy = async () => {
    if (proxy.trim() === savedProxy || savingProxy) return
    setSavingProxy(true)
    try {
      await saveConfigPatch(sendCommand, { indexer_proxy_url: proxy })
      toast.show({ type: "success", message: "Default indexer proxy saved. Search cache cleared." })
    } catch (error) {
      toast.show({ type: "error", message: `Couldn't save the default proxy: ${saveErrorMessage(error)}` })
      setProxy(savedProxy)
    } finally {
      setSavingProxy(false)
    }
  }

  return (
    <div className="space-y-4">
      {config?.env_overrides?.includes("indexers") && (
        <EnvOverrideNotice>Indexer list is overwritten by environment variables (INDEXER_1_*, etc.) on restart.</EnvOverrideNotice>
      )}
      <IndexerSettings
        fields={indexers}
        append={(indexer) => setIndexers((list) => [...list, indexer])}
        update={(index, indexer) => setIndexers((list) => list.map((item, i) => (i === index ? indexer : item)))}
        replace={setIndexers}
        defaultProxyURL={savedProxy}
        componentHealth={componentHealth}
        streamsByName={config?.streams || {}}
        onPersist={(next) => saveConfigPatch(sendCommand, { indexers: next })}
        onStatus={toast.show}
        onClearStatus={toast.clear}
      >
        <div className="grid items-center gap-3 rounded-md border bg-muted/30 p-3 sm:grid-cols-2">
          <div>
            <Label htmlFor="indexer-global-proxy">Default HTTP(S) proxy</Label>
            <p className="mt-1 text-xs text-muted-foreground">Used by indexers without a custom proxy. Changes save automatically.</p>
          </div>
          <div className="flex items-center gap-2">
            <Input
              id="indexer-global-proxy"
              value={proxy}
              onChange={(event) => setProxy(event.target.value)}
              onBlur={commitProxy}
              placeholder="http://proxy:8888"
              autoComplete="off"
            />
            {savingProxy && <Loader2 aria-label="Saving proxy" className="size-4 shrink-0 animate-spin" />}
          </div>
        </div>
      </IndexerSettings>
    </div>
  )
}
