import React, { useEffect, useMemo, useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { Check, Clipboard, Loader2, RefreshCw } from "lucide-react"
import { FormSettingRow, SettingsCard, SettingsCardBlock, StatusNote } from "@/components/ui/setting"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

import { Form, FormField, FormItem, FormLabel, FormControl, FormMessage, FormDescription } from "@/components/ui/form"
import { Switch } from "@/components/ui/switch"
import { PasswordInput } from "@/components/ui/password-input"
import { ConfirmDialog } from "@/components/ConfirmDialog"
import { EnvOverrideIndicator } from "@/components/EnvOverrideIndicator"
import { useFieldAutoSave } from '@/hooks/useFieldAutoSave'
import { cn, copyToClipboard } from "@/lib/utils"
import { SETTING_ROW_GRID } from "@/lib/settingsLayout"

// Every card here hands StreamNZB's own resources to another application: the
// proxy shares the provider pool with a download client, the Newznab endpoint
// shares the indexer pool with any Newznab-compatible application, the NFS
// export shares the release library with a media server as files, and the
// download client API lets an *arr fill that library. The Jellyfin endpoint
// is not here: it is a per-stream login, so it lives with the stream's
// manifest URL under Streams — as do the per-stream mount line and API key
// for the two library cards.
const CARD_FIELDS = {
  proxy: ['proxy_enabled', 'proxy_host', 'proxy_port', 'proxy_auth_user', 'proxy_auth_pass'],
  newznab: ['newznab_enabled', 'newznab_api_key'],
  nfs: ['nfs_enabled', 'nfs_host', 'nfs_port'],
  sabnzbd: ['sabnzbd_enabled', 'sabnzbd_complete_dir'],
}

const FIELD_CARD = Object.fromEntries(
  Object.entries(CARD_FIELDS).flatMap(([card, fields]) => fields.map((field) => [field, card]))
)

function pickInitialValues(input) {
  // config is null until the first load lands, e.g. on a reload straight onto
  // this page; a default parameter only covers undefined.
  const values = input ?? {}
  return {
    proxy_enabled: values.proxy_enabled !== false,
    proxy_port: Number(values.proxy_port ?? 1119),
    proxy_host: values.proxy_host ?? '',
    proxy_auth_user: values.proxy_auth_user ?? '',
    proxy_auth_pass: values.proxy_auth_pass ?? '',
    newznab_enabled: values.newznab_enabled === true,
    newznab_api_key: values.newznab_api_key ?? '',
    nfs_enabled: values.nfs_enabled === true,
    nfs_host: values.nfs_host ?? '',
    nfs_port: Number(values.nfs_port ?? 2049),
    sabnzbd_enabled: values.sabnzbd_enabled === true,
    sabnzbd_complete_dir: values.sabnzbd_complete_dir ?? '',
  }
}

// EndpointAddress prints what a client actually connects to, so the settings
// below can be turned into a working client config without working out how
// they combine.
function EndpointAddress({ label, value, hint }) {
  const [copied, setCopied] = useState(false)
  const copy = () => {
    copyToClipboard(value).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    })
  }
  return (
    <SettingsCardBlock>
      <div className="space-y-1">
        <div className="text-sm font-medium">{label}</div>
        {hint ? <p className="max-w-prose text-xs text-muted-foreground">{hint}</p> : null}
      </div>
      <div className="flex items-center gap-2">
        <code className="block min-w-0 flex-1 break-all rounded-sm bg-muted px-2.5 py-1.5 text-xs leading-5">{value}</code>
        <Button type="button" variant="ghost" size="icon-sm" onClick={copy} className="shrink-0" aria-label={`Copy ${label}`}>
          {copied ? <Check className="h-3.5 w-3.5" /> : <Clipboard className="h-3.5 w-3.5" />}
        </Button>
      </div>
    </SettingsCardBlock>
  )
}

export const IntegrationsSettingsSection = React.memo(function IntegrationsSettingsSection({
  initialValues,
  envOverrides,
  proxyStatus,
  nfsStatus,
  addonBaseURL,
  onPersist,
  saveStatus,
}) {
  const defaults = useMemo(() => pickInitialValues(initialValues), [initialValues])
  const [confirmNewznabReroll, setConfirmNewznabReroll] = useState(false)

  const form = useForm({ defaultValues: defaults })
  const { control, reset, setError, clearErrors } = form
  const proxyEnabled = useWatch({ control, name: 'proxy_enabled' }) !== false
  const nfsEnabled = useWatch({ control, name: 'nfs_enabled' }) === true
  const sabnzbdEnabled = useWatch({ control, name: 'sabnzbd_enabled' }) === true
  const { saveField, savingField } = useFieldAutoSave({
    form,
    savedValues: defaults,
    onPersist,
  })

  // Both addresses are built from the live form values, so they track an edit
  // before it is even saved.
  const proxyHost = useWatch({ control, name: 'proxy_host' })
  const proxyPort = useWatch({ control, name: 'proxy_port' })
  const newznabKey = useWatch({ control, name: 'newznab_api_key' })
  // A bind host of 0.0.0.0 (or blank) listens on every interface, which is not
  // an address a client can dial — show the host this page was reached on.
  const proxyReachableHost = !proxyHost || proxyHost === '0.0.0.0' || proxyHost === '::'
    ? window.location.hostname
    : proxyHost
  const proxyAddress = `${proxyReachableHost}:${proxyPort || 1119}`
  const endpointBaseURL = (addonBaseURL || window.location.origin).replace(/\/$/, '')
  const newznabURL = `${endpointBaseURL}/newznab/api?apikey=${newznabKey || ''}`
  const nfsHost = useWatch({ control, name: 'nfs_host' })
  const nfsPort = useWatch({ control, name: 'nfs_port' }) || 2049
  const nfsReachableHost = !nfsHost || nfsHost === '0.0.0.0' || nfsHost === '::'
    ? window.location.hostname
    : nfsHost
  // The token is per stream, so the general form shows a placeholder; the
  // filled-in line for each stream is on its card under Streams.
  const nfsMountCommand = `mount -t nfs -o ro,vers=3,tcp,port=${nfsPort},mountport=${nfsPort},nolock,soft ${nfsReachableHost}:/<stream token> /mnt/streamnzb`
  const windowsMountCommand = `mount -o anon,nolock,mtype=soft,timeout=20,proto=tcp,vers=3 \\\\${nfsReachableHost}\\<stream token> Z:`
  const sabnzbdURL = `${endpointBaseURL}/sabnzbd`

  useEffect(() => {
    if (saveStatus?.type === 'error' && saveStatus.errors) {
      Object.entries(saveStatus.errors).forEach(([key, msg]) => {
        if (Object.values(CARD_FIELDS).flat().includes(key)) {
          setError(key, { type: 'server', message: msg })
        }
      })
    } else {
      clearErrors()
    }
  }, [saveStatus, setError, clearErrors])

  // Sync in fresh config values (post-save refetch, WS reconnect) without
  // clobbering a field the user is currently editing.
  useEffect(() => {
    reset(defaults, { keepDirtyValues: true })
  }, [defaults, reset])

  const commitField = (name) => { void saveField(name, FIELD_CARD[name]) }
  const blurCommit = (field, name) => () => {
    field.onBlur()
    commitField(name)
  }

  // Rerolling the Newznab key is generation plus a normal field save, so it
  // reverts like any other field if the save fails. 32 random bytes as hex is
  // the same shape the server generates when the field is left empty.
  const rerollNewznabKey = () => {
    const bytes = new Uint8Array(32)
    window.crypto.getRandomValues(bytes)
    const key = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
    form.setValue('newznab_api_key', key, { shouldDirty: true })
    void saveField('newznab_api_key', 'newznab')
  }

  const renderCardSpinner = (cardId) => (
    savingField && CARD_FIELDS[cardId].includes(savingField)
      ? <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
      : null
  )

  const controlWideClass = "w-full min-w-0"
  const controlMediumClass = "w-full min-w-0"

  return (
    <Form {...form}>
      <form className="space-y-6">
        <div className="space-y-6">
          <SettingsCard
            title="Newznab Endpoint"
            description="Serve your configured indexers to any Newznab-compatible application as a single indexer."
            actions={renderCardSpinner('newznab')}
            notice={envOverrides.includes('newznab_enabled') && (
              <EnvOverrideIndicator show message="This setting is overwritten by NEWZNAB_ENABLED on restart." />
            )}
          >
            <FormSettingRow control={control} name="newznab_enabled" label="Enable Newznab Endpoint" description="Serve every configured indexer as one Newznab API. While off, the endpoint answers nothing at all.">
              {(field) => (
                <Switch checked={field.value === true} onCheckedChange={(checked) => { field.onChange(checked); commitField('newznab_enabled') }} />
              )}
            </FormSettingRow>
            <EndpointAddress
              label="Endpoint URL"
              value={newznabURL}
              hint="In a Newznab-compatible application, add a Newznab indexer with everything before /api as the URL, /api as the API Path, and the key below as the API Key."
            />
            {/* Hand-built rather than FormSettingRow: the control is an input
                plus a button, and the label must point at the input. */}
            <FormField control={control} name="newznab_api_key" render={({ field }) => (
              <FormItem className={cn('space-y-0 px-4 py-3 sm:px-6 sm:py-4', SETTING_ROW_GRID)}>
                <div className="min-w-0 space-y-1">
                  <FormLabel className="text-sm font-medium">API Key</FormLabel>
                  <FormDescription className="max-w-prose text-xs">The only credential the endpoint accepts, generated on first start. Rerolling takes effect at once — anything still using the old key stops working until it gets the new one.</FormDescription>
                  <FormMessage className="text-xs" />
                </div>
                <div className={cn('flex items-center gap-2', controlWideClass)}>
                  <FormControl><Input className="w-full min-w-0" {...field} onBlur={blurCommit(field, 'newznab_api_key')} /></FormControl>
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    className="shrink-0"
                    disabled={savingField === 'newznab_api_key'}
                    onClick={() => setConfirmNewznabReroll(true)}
                    aria-label="Generate a new Newznab API key"
                  >
                    {savingField === 'newznab_api_key' ? <Loader2 className="h-4 w-4 animate-spin" /> : <RefreshCw className="h-4 w-4" />}
                  </Button>
                </div>
              </FormItem>
            )} />
          </SettingsCard>

          <SettingsCard
            title="NNTP Proxy Server"
            description="Allow other apps (SABnzbd, NZBGet) to use StreamNZB as a localized news server."
            actions={renderCardSpinner('proxy')}
            notice={<>
              {(envOverrides.includes('proxy_port') || envOverrides.includes('proxy_host') || envOverrides.includes('proxy_enabled') || envOverrides.includes('proxy_auth_user') || envOverrides.includes('proxy_auth_pass')) && (
                <EnvOverrideIndicator show message="Some settings are overwritten by environment variables (NNTP_PROXY_*) on restart." />
              )}
              {/* An enabled proxy that never bound looks identical to a working
                  one from here, so say so rather than leaving the user to find
                  it in the log. */}
              {proxyStatus && !proxyStatus.listening && (
                <StatusNote tone="error">
                  The proxy is enabled but not listening{proxyStatus.error ? `: ${proxyStatus.error}` : '.'}
                </StatusNote>
              )}
            </>}
          >
            <FormSettingRow control={control} name="proxy_enabled" label="Enable NNTP Proxy" description="Turn the local NNTP proxy server on or off.">
              {(field) => (
                <Switch checked={field.value !== false} onCheckedChange={(checked) => { field.onChange(checked); commitField('proxy_enabled') }} />
              )}
            </FormSettingRow>
            <EndpointAddress
              label="Server address"
              value={proxyAddress}
              hint="Host and port to enter in your download client, with SSL/TLS off. A bind host of 0.0.0.0 listens on every interface, so this shows the address you reached StreamNZB on."
            />
            <FormSettingRow control={control} name="proxy_host" label="Bind Host" description="Which local address the proxy server should bind to.">
              {(field) => (
                <Input placeholder="0.0.0.0" disabled={!proxyEnabled} className={`${controlWideClass}`} {...field} onBlur={blurCommit(field, 'proxy_host')} />
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="proxy_port" label="Port" description="The port other apps use when connecting to the local NNTP proxy.">
              {(field) => (
                <Input type="number" disabled={!proxyEnabled} className={`${controlMediumClass}`} {...field} onChange={e => field.onChange(e.target.valueAsNumber)} onBlur={blurCommit(field, 'proxy_port')} />
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="proxy_auth_user" label="Proxy Username" description="Optional username clients must provide when using the proxy.">
              {(field) => (
                <Input disabled={!proxyEnabled} className={`${controlWideClass}`} {...field} onBlur={blurCommit(field, 'proxy_auth_user')} />
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="proxy_auth_pass" label="Proxy Password" description="Optional password clients must provide when using the proxy.">
              {(field) => (
                <PasswordInput disabled={!proxyEnabled} className={`h-9 ${controlWideClass}`} {...field} onBlur={blurCommit(field, 'proxy_auth_pass')} />
              )}
            </FormSettingRow>
          </SettingsCard>

          <SettingsCard
            title="NFS Export"
            description="Serve the release library as an NFS share. Radarr and Sonarr import into it by renaming; Plex, Emby or Kodi scan and play from it."
            actions={renderCardSpinner('nfs')}
            notice={<>
              {(envOverrides.includes('nfs_enabled') || envOverrides.includes('nfs_host') || envOverrides.includes('nfs_port')) && (
                <EnvOverrideIndicator show message="Some settings are overwritten by environment variables (NFS_*) on restart." />
              )}
              {nfsStatus && !nfsStatus.listening && (
                <StatusNote tone="error">
                  The export is enabled but not listening{nfsStatus.error ? `: ${nfsStatus.error}` : '.'}
                </StatusNote>
              )}
              {/* Windows clients ask port 111 where the export lives; Linux and
                  macOS are told in the mount options. A failed 111 bind is
                  therefore a note, not an error. */}
              {nfsStatus?.listening && nfsStatus.portmapper && !nfsStatus.portmapper.listening && (
                <StatusNote>
                  Port 111 could not be bound{nfsStatus.portmapper.error ? ` (${nfsStatus.portmapper.error})` : ''}, so Windows clients cannot mount this export. Linux and macOS clients are unaffected. On Linux, port 111 needs root or CAP_NET_BIND_SERVICE; in Docker, publish 111/tcp and 111/udp.
                </StatusNote>
              )}
            </>}
          >
            <FormSettingRow control={control} name="nfs_enabled" label="Enable NFS Export" description="Opens a port of its own. Finished download-client jobs appear under downloads/, releases you played through Stremio under a read-only library/, and the rest of the share is whatever folders your *arr creates and organises. Reads go through the mounting stream's providers and connection caps.">
              {(field) => (
                <Switch checked={field.value === true} onCheckedChange={(checked) => { field.onChange(checked); commitField('nfs_enabled') }} />
              )}
            </FormSettingRow>
            <EndpointAddress
              label="Mount command (Linux, macOS)"
              value={nfsMountCommand}
              hint="Run on the Plex host, with a stream's token as the path — each stream card under Streams shows its own ready-made line. Keep the share on your LAN or VPN: the token is its only credential."
            />
            <EndpointAddress
              label="Mount command (Windows)"
              value={windowsMountCommand}
              hint="Needs the Services for NFS feature (Windows Pro or Enterprise) and port 111 reachable on this host, because the Windows client cannot be told a port."
            />
            <FormSettingRow control={control} name="nfs_host" label="Bind Host" description="Which local address the export binds to. A LAN or VPN address is the sensible choice.">
              {(field) => (
                <Input placeholder="0.0.0.0" disabled={!nfsEnabled} className={`${controlWideClass}`} {...field} onBlur={blurCommit(field, 'nfs_host')} />
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="nfs_port" label="Port" description="TCP port for both the MOUNT and NFS programs. Linux and macOS clients are told it in the mount options; Windows asks port 111, which is answered alongside whenever it can be bound.">
              {(field) => (
                <Input type="number" disabled={!nfsEnabled} className={`${controlMediumClass}`} {...field} onChange={e => field.onChange(e.target.valueAsNumber)} onBlur={blurCommit(field, 'nfs_port')} />
              )}
            </FormSettingRow>
          </SettingsCard>

          <SettingsCard
            title="Download Client API"
            description="Let Radarr and Sonarr hand their grabs to StreamNZB as if it were SABnzbd. Each release is validated, stored in the library and reported complete on the NFS export."
            actions={renderCardSpinner('sabnzbd')}
            notice={(envOverrides.includes('sabnzbd_enabled') || envOverrides.includes('sabnzbd_complete_dir')) && (
              <EnvOverrideIndicator show message="Some settings are overwritten by environment variables (SABNZBD_*) on restart." />
            )}
          >
            <FormSettingRow control={control} name="sabnzbd_enabled" label="Enable Download Client API" description="Rides on the addon port. While off, the endpoint answers nothing at all.">
              {(field) => (
                <Switch checked={field.value === true} onCheckedChange={(checked) => { field.onChange(checked); commitField('sabnzbd_enabled') }} />
              )}
            </FormSettingRow>
            <EndpointAddress
              label="Client settings"
              value={sabnzbdURL}
              hint="Add a SABnzbd download client with this host and port, /sabnzbd as the URL Base, and a stream's token as the API Key — each stream card under Streams has it. Nothing is downloaded to disk."
            />
            <FormSettingRow control={control} name="sabnzbd_complete_dir" label="Complete Directory" description="Where the Radarr or Sonarr host has the NFS export mounted. Completed downloads are reported as paths under it.">
              {(field) => (
                <Input placeholder="/mnt/streamnzb" disabled={!sabnzbdEnabled} className={`${controlWideClass}`} {...field} onBlur={blurCommit(field, 'sabnzbd_complete_dir')} />
              )}
            </FormSettingRow>
          </SettingsCard>
        </div>

        <ConfirmDialog
          open={confirmNewznabReroll}
          onOpenChange={(nextOpen) => { if (!nextOpen) setConfirmNewznabReroll(false) }}
          title="Generate a new Newznab API key?"
          description="The current key stops working immediately. Anything pointed at the endpoint will fail to search until the new key is pasted into it."
          confirmLabel="Generate new key"
          confirmVariant="destructive"
          onConfirm={() => { setConfirmNewznabReroll(false); rerollNewznabKey() }}
        />
      </form>
    </Form>
  )
})
