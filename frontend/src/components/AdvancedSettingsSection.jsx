import React, { useCallback, useEffect, useMemo, useState } from 'react'
import { useForm } from 'react-hook-form'
import { Loader2, Paintbrush, Copy, Check } from "lucide-react"
import { FormSettingRow, SettingsCard, SettingsCardBlock } from "@/components/ui/setting"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"

import { Form } from "@/components/ui/form"
import { PasswordInput } from "@/components/ui/password-input"
import { ConfirmDialog } from "@/components/ConfirmDialog"
import { EnvOverrideIndicator } from "@/components/EnvOverrideIndicator"
import { apiFetch } from '@/api'
import { useFieldAutoSave } from '@/hooks/useFieldAutoSave'
import { normalizeAvailNZBMode } from "@/lib/availnzb"

import { Select } from "@/components/ui/select"

const CARD_FIELDS = {
  admin: ['log_level', 'verbose_nntp_logging', 'search_debug_stream', 'keep_log_files'],
  memory: ['memory_limit_mb'],
  playback: ['playback_startup_timeout_seconds', 'session_ttl_minutes', 'session_post_playback_ttl_minutes', 'mute_error_video', 'preload_article_census'],
  library: ['library_search_mode', 'library_max_items', 'library_max_size_mb', 'library_auto_save'],
  availnzb: ['availnzb_mode'],
}

const FIELD_CARD = Object.fromEntries(
  Object.entries(CARD_FIELDS).flatMap(([card, fields]) => fields.map((field) => [field, card]))
)

function pickInitialValues(input) {
  // config is null until the first load lands, e.g. on a reload straight onto
  // this page; a default parameter only covers undefined.
  const values = input ?? {}
  const parsedPlaybackStartupTimeout = values.playback_startup_timeout_seconds == null
    ? 5
    : Number(values.playback_startup_timeout_seconds)
  const parsedSessionTtl = values.session_ttl_minutes == null
    ? 30
    : Number(values.session_ttl_minutes)
  const parsedSessionPostPlaybackTtl = values.session_post_playback_ttl_minutes == null
    ? 240
    : Number(values.session_post_playback_ttl_minutes)
  return {
    log_level: values.log_level ?? 'INFO',
    verbose_nntp_logging: values.verbose_nntp_logging === true,
    search_debug_stream: values.search_debug_stream === true,
    keep_log_files: Number(values.keep_log_files ?? 9) || 9,
    memory_limit_mb: Number(values.memory_limit_mb ?? 512),
    playback_startup_timeout_seconds: Number.isFinite(parsedPlaybackStartupTimeout) ? parsedPlaybackStartupTimeout : 5,
    session_ttl_minutes: Number.isFinite(parsedSessionTtl) ? parsedSessionTtl : 30,
    session_post_playback_ttl_minutes: Number.isFinite(parsedSessionPostPlaybackTtl) ? parsedSessionPostPlaybackTtl : 240,
    mute_error_video: values.mute_error_video === true,
    preload_article_census: values.preload_article_census === true,
    library_search_mode: values.library_search_mode ?? 'combine',
    library_max_items: Number(values.library_max_items ?? 5000) || 5000,
    library_max_size_mb: Number(values.library_max_size_mb ?? 250) || 250,
    library_auto_save: values.library_auto_save !== false,
    availnzb_mode: normalizeAvailNZBMode(values.availnzb_mode),
  }
}

export const AdvancedSettingsSection = React.memo(function AdvancedSettingsSection({
  initialValues,
  envOverrides,
  onPersist,
  onClearCache,
  saveStatus,
}) {
  const defaults = useMemo(() => pickInitialValues(initialValues), [initialValues])
  const [clearingCache, setClearingCache] = useState(false)
  const [showClearCacheConfirm, setShowClearCacheConfirm] = useState(false)
  const [showRestartConfirm, setShowRestartConfirm] = useState(false)
  const [availKeyInfo, setAvailKeyInfo] = useState({ key: '', url: '', status: null, loading: true })
  const [copiedKey, setCopiedKey] = useState(false)

  const form = useForm({ defaultValues: defaults })
  const { control, reset, setError, clearErrors } = form
  const { saveField, savingField, hasFieldChanged, revertField } = useFieldAutoSave({
    form,
    savedValues: defaults,
    onPersist,
  })

  const fetchAvailKeyInfo = useCallback(() => {
    apiFetch('/api/availnzb/status')
      .then((res) => {
        if (res) {
          setAvailKeyInfo({
            key: res.api_key || '',
            url: res.url || '',
            status: res.status || null,
            statusError: res.status_error || null,
            loading: false,
          })
        }
      })
      .catch(() => {
        setAvailKeyInfo((prev) => ({ ...prev, loading: false }))
      })
  }, [])

  useEffect(() => {
    fetchAvailKeyInfo()
  }, [fetchAvailKeyInfo])

  const handleCopyKey = () => {
    if (!availKeyInfo.key) return
    navigator.clipboard.writeText(availKeyInfo.key)
    setCopiedKey(true)
    setTimeout(() => setCopiedKey(false), 2000)
  }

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

  // Change-committing wrappers: switches and selects persist immediately,
  // text/number inputs persist on blur when their value actually changed.
  const commitField = (name) => { void saveField(name, FIELD_CARD[name]) }
  const blurCommit = (field, name) => () => { field.onBlur(); commitField(name) }

  const handleMemoryLimitBlur = (field) => () => {
    field.onBlur()
    if (hasFieldChanged('memory_limit_mb')) setShowRestartConfirm(true)
  }

  const handleClearCacheClick = async () => {
    if (clearingCache) return
    setClearingCache(true)
    try {
      await onClearCache()
    } finally {
      setClearingCache(false)
    }
  }

  const renderCardSpinner = (cardId) => (
    savingField && CARD_FIELDS[cardId].includes(savingField)
      ? <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />
      : null
  )

  const controlMediumClass = "w-full min-w-0"
  const labelClass = "min-w-0 text-sm font-medium"

  return (
    <Form {...form}>
      <form className="space-y-6">
        <div className="space-y-6">
          <div className="space-y-6">
            <SettingsCard title="Logs" description={<>Log level and file retention. Changes save automatically.</>} actions={renderCardSpinner('admin')}>
              <FormSettingRow control={control} name="log_level" label="Log Level" badge={<EnvOverrideIndicator show={envOverrides.includes('log_level')} />} description={<>Controls how verbose StreamNZB logging should be.</>}>
                {(field) => (
                  <Select className="overflow-hidden text-ellipsis whitespace-nowrap" {...field} onChange={(e) => { field.onChange(e); commitField('log_level') }}>
                  <option value="DEBUG">DEBUG</option>
                  <option value="INFO">INFO</option>
                  <option value="WARN">WARN</option>
                  <option value="ERROR">ERROR</option>
                  </Select>
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="verbose_nntp_logging" label="Verbose NNTP logging" description={<>Include low-level NNTP connection and pool logs in DEBUG output.</>}>
                {(field) => (
                  <Switch
                  checked={field.value === true}
                  onCheckedChange={(checked) => { field.onChange(checked); commitField('verbose_nntp_logging') }}
                  />
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="search_debug_stream" label="Search debug stream" description={<>Prepend a debug result to stream responses showing indexer timings and what filtering dropped. Selecting it plays the top real result.</>}>
                {(field) => (
                  <Switch
                  checked={field.value === true}
                  onCheckedChange={(checked) => { field.onChange(checked); commitField('search_debug_stream') }}
                  />
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="keep_log_files" label="Keep log files" badge={<EnvOverrideIndicator show={envOverrides.includes('keep_log_files')} />} description={<>Number of log files to keep. Oldest rotated logs are purged on restart.</>}>
                {(field) => (
                  <Input type="number" min={1} max={50} className={`${controlMediumClass}`} {...field} value={field.value ?? ''} onChange={e => { const v = e.target.value; field.onChange(v === '' ? 9 : Math.min(50, Math.max(1, Number(v) || 9))) }} onBlur={blurCommit(field, 'keep_log_files')} />
                )}
              </FormSettingRow>
            </SettingsCard>

            <SettingsCard title="Playback" description={<>Startup behavior before the first playable response is sent.</>} actions={renderCardSpinner('playback')}>
              <FormSettingRow control={control} name="playback_startup_timeout_seconds" label="Playback startup timeout (s)" description={<>How long StreamNZB waits for the initial playback probe/open before failing over to the next release. Higher values reduce false startup timeouts but delay failover.</>}>
                {(field) => (
                  <Input type="number" min={1} max={60} className={`${controlMediumClass}`} {...field} value={field.value ?? ''} onChange={e => { const v = e.target.value; const next = Number(v); field.onChange(v === '' ? 5 : Math.min(60, Math.max(1, Number.isNaN(next) ? 5 : next))) }} onBlur={blurCommit(field, 'playback_startup_timeout_seconds')} />
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="session_ttl_minutes" label="Session inactive TTL (m)" description={<>How long inactive or deferred catalog sessions stay in memory before being evicted.</>}>
                {(field) => (
                  <Input
                  type="number"
                  min={1}
                  max={1440}
                  className={`${controlMediumClass}`}
                  {...field}
                  value={field.value ?? ''}
                  onChange={e => {
                  const v = e.target.value;
                  const next = Number(v);
                  field.onChange(v === '' ? 30 : Math.min(1440, Math.max(1, Number.isNaN(next) ? 30 : next)))
                  }}
                  onBlur={blurCommit(field, 'session_ttl_minutes')}
                  />
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="session_post_playback_ttl_minutes" label="Paused playback TTL (m)" description={<>How long a session stays in memory after active playback ends (e.g. when paused). Keeping this long prevents needing to reload the catalog to resume.</>}>
                {(field) => (
                  <Input
                  type="number"
                  min={1}
                  max={1440}
                  className={`${controlMediumClass}`}
                  {...field}
                  value={field.value ?? ''}
                  onChange={e => {
                  const v = e.target.value;
                  const next = Number(v);
                  field.onChange(v === '' ? 240 : Math.min(1440, Math.max(1, Number.isNaN(next) ? 240 : next)))
                  }}
                  onBlur={blurCommit(field, 'session_post_playback_ttl_minutes')}
                  />
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="mute_error_video" label="Mute error video" description={<>Mutes the audio of the "Failed to start video" playback stream played when all releases fail.</>}>
                {(field) => (
                  <Switch
                  checked={field.value === true}
                  onCheckedChange={(checked) => { field.onChange(checked === true); commitField('mute_error_video') }}
                  />
                )}
              </FormSettingRow>
              <FormSettingRow control={control} name="preload_article_census" label="Check every article when preloading" description={<>Preloading normally checks a sample of a release's articles. On, it asks about every one — in an order that keeps any part it reaches representative of the whole file — so a hole in the middle sends the player to the next release instead of ending playback on the first seek into it. Applies to RAR archive releases, which is where the check has volumes to walk; direct and 7z releases are checked as before. Costs STAT connections and a few more seconds per preloaded candidate.</>}>
                {(field) => (
                  <Switch
                  checked={field.value === true}
                  onCheckedChange={(checked) => { field.onChange(checked === true); commitField('preload_article_census') }}
                  />
                )}
              </FormSettingRow>
            </SettingsCard>

          </div>

          <div className="space-y-6">
            <SettingsCard title="AvailNZB" description={<>Configure how StreamNZB interacts with AvailNZB.</>} actions={renderCardSpinner('availnzb')}>
              <FormSettingRow control={control} name="availnzb_mode" label="AvailNZB mode" description={<>Off by default. Turning this on contacts <span className="font-mono">check.snzb.stream</span> to register an anonymous API key, then shares playback success and failure so the community database stays current. While it is off StreamNZB never contacts AvailNZB.</>}>
                {(field) => (
                  <Switch
                  checked={normalizeAvailNZBMode(field.value) === 'on'}
                  onCheckedChange={(checked) => { field.onChange(checked ? 'on' : 'off'); commitField('availnzb_mode') }}
                  />
                )}
              </FormSettingRow>
              <SettingsCardBlock>
                <div className="flex items-center justify-between gap-2">
                  <label className={labelClass}>AvailNZB API Key</label>
                  {availKeyInfo.status?.trust_level && (
                    <span className="text-xs text-muted-foreground">
                      Trust level: <strong className="capitalize text-foreground">{availKeyInfo.status.trust_level}</strong>
                    </span>
                  )}
                </div>
                <div className="flex items-center gap-2">
                  <div className="flex-1">
                    <PasswordInput
                      readOnly
                      value={availKeyInfo.key || (availKeyInfo.loading ? 'Loading key...' : 'Generated when AvailNZB is enabled')}
                      className="h-9 w-full font-mono text-xs"
                    />
                  </div>
                  <Button
                    type="button"
                    variant="outline"
                    disabled={!availKeyInfo.key}
                    onClick={handleCopyKey}
                    className="shrink-0 gap-1.5 px-3"
                  >
                    {copiedKey ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />}
                    {copiedKey ? 'Copied' : 'Copy'}
                  </Button>
                </div>
                <p className="max-w-prose text-xs text-muted-foreground">
                  Your unique AvailNZB client API key. Used to contribute to and query the community availability database.
                </p>
              </SettingsCardBlock>
            </SettingsCard>

            <SettingsCard title="Memory & Cache" description={<>Runtime memory limits and search cache maintenance.</>} actions={renderCardSpinner('memory')}>
              <FormSettingRow control={control} name="memory_limit_mb" label="Memory limit (MB)" description={<>Soft limit on total process memory (0 = no limit). Segment cache uses 80% of this. Restart required.</>}>
                {(field) => (
                  <Input type="number" min={0} className={`${controlMediumClass}`} {...field} value={field.value ?? ''} onChange={e => { const v = e.target.value; field.onChange(v === '' ? 0 : Number(v) || 0) }} onBlur={handleMemoryLimitBlur(field)} />
                )}
              </FormSettingRow>
              <SettingsCardBlock className="flex items-center justify-between gap-4 space-y-0">
                <div className="min-w-0 space-y-1">
                  <div className="text-sm font-medium">Clear cache</div>
                  <p className="max-w-prose text-xs text-muted-foreground">Clears the in-memory playlist and raw search caches immediately.</p>
                </div>
                <Button type="button" variant="destructive" size="sm" onClick={() => setShowClearCacheConfirm(true)} disabled={clearingCache} className="shrink-0">
                  {clearingCache ? <Loader2 className="h-4 w-4 animate-spin" /> : <Paintbrush className="h-4 w-4" />}
                  Clear
                </Button>
              </SettingsCardBlock>
            </SettingsCard>
          </div>
        </div>

        {/* Full width rather than a grid column: every row here puts its
            control far right of a long label, which a half-width column
            squeezed into wrapped copy and a cramped row on wide screens. */}
        <SettingsCard title="Library & Pre-Indexer Engine" description={<>Cache NZBs and probed archive blueprints locally to serve repeated requests in &lt; 5ms with 0 indexer API calls.</>} actions={renderCardSpinner('library')}>
          <FormSettingRow control={control} name="library_search_mode" label="Library Search Priority" description={<>Controls whether StreamNZB searches the local library database before making Newznab HTTP API calls.</>}>
            {(field) => (
              <Select className="overflow-hidden text-ellipsis whitespace-nowrap" {...field} onChange={(e) => { field.onChange(e); commitField('library_search_mode') }}>
              <option value="library_first">Library First (Fastest)</option>
              <option value="combine">Combine Library + Indexers</option>
              <option value="fallback_only">Fallback to Library</option>
              <option value="disabled">Disabled</option>
              </Select>
            )}
          </FormSettingRow>
          <FormSettingRow control={control} name="library_auto_save" label="Auto-Cache Playback Releases" description={<>Automatically store NZB files and probed RAR/7z blueprints in the library when playback completes.</>}>
            {(field) => (
              <Switch
              checked={field.value !== false}
              onCheckedChange={(checked) => { field.onChange(checked); commitField('library_auto_save') }}
              />
            )}
          </FormSettingRow>
          <FormSettingRow control={control} name="library_max_items" label="Max Cached Items" description={<>Most releases to keep. Past this or the storage limit below, whichever is reached first, the least recently used are deleted. Pinned releases and those Radarr or Sonarr imported are never deleted and do not count. Default 5000.</>}>
            {(field) => (
              <Input type="number" min={10} max={100000} {...field} onChange={e => field.onChange(Number(e.target.value))} onBlur={blurCommit(field, 'library_max_items')} className={`h-9 font-mono text-xs ${controlMediumClass}`} />
            )}
          </FormSettingRow>
          <FormSettingRow control={control} name="library_max_size_mb" label="Max NZB Storage (MB)" description={<>Most database space the stored NZB files may take, compressed. This is not the size of the media, which is never stored. The same releases are exempt. Default 250.</>}>
            {(field) => (
              <Input type="number" min={10} {...field} onChange={e => field.onChange(Number(e.target.value))} onBlur={blurCommit(field, 'library_max_size_mb')} className={`h-9 font-mono text-xs ${controlMediumClass}`} />
            )}
          </FormSettingRow>
        </SettingsCard>

        <ConfirmDialog
          open={showRestartConfirm}
          onOpenChange={(nextOpen) => {
            setShowRestartConfirm(nextOpen)
            if (!nextOpen) revertField('memory_limit_mb')
          }}
          title="Restart required"
          description="Changing the memory limit requires a StreamNZB restart. Do you want to save this change now?"
          confirmLabel="Save"
          confirmVariant="destructive"
          onConfirm={() => {
            setShowRestartConfirm(false)
            commitField('memory_limit_mb')
          }}
        />
        <ConfirmDialog
          open={showClearCacheConfirm}
          onOpenChange={setShowClearCacheConfirm}
          title="Clear search cache?"
          description="This clears the in-memory playlist and raw search caches immediately."
          confirmLabel="Clear"
          onConfirm={() => {
            setShowClearCacheConfirm(false)
            void handleClearCacheClick()
          }}
        />
      </form>
    </Form>
  )
})
