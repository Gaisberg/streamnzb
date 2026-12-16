import React, { useEffect, useMemo, useState } from 'react'
import { useForm, useWatch } from 'react-hook-form'
import { Loader2, RefreshCw } from "lucide-react"
import { apiFetch } from '@/api'
import { FormSettingRow, SettingsCard, SettingsCardBlock } from "@/components/ui/setting"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

import { Form } from "@/components/ui/form"

import { ConfirmDialog } from "@/components/ConfirmDialog"
import { EnvOverrideIndicator } from "@/components/EnvOverrideIndicator"
import { useFieldAutoSave } from '@/hooks/useFieldAutoSave'
import { cn } from "@/lib/utils"
import { Select } from "@/components/ui/select"

// The TMDB/TVDB API keys live on the Metadata page, next to what they power.
const CARD_FIELDS = {
  addon: ['addon_base_url', 'addon_port'],
  useragent: ['indexer_query_header', 'indexer_grab_header', 'provider_header'],
  database: ['database_driver', 'database_url', 'nzb_history_retention_days'],
}

const FIELD_CARD = Object.fromEntries(
  Object.entries(CARD_FIELDS).flatMap(([card, fields]) => fields.map((field) => [field, card]))
)

// Which slot each header fills, for /api/useragents/latest. The role only
// decides what an empty field is seeded with — a field that already names a
// tool keeps that tool and is only lifted to its current version.
const USER_AGENT_ROLES = {
  indexer_query_header: 'query',
  indexer_grab_header: 'grab',
  provider_header: 'provider',
}

// productToken pulls "Prowlarr" out of "Prowlarr/2.3.0.5236 (windows 10.0)".
const productToken = (value) => String(value || '').trim().split('/')[0].trim()

// Every setting here is applied without a restart, so nothing is gated on one.
// The addon port still warns: rebinding drops the connection this page is
// served over, so the browser has to be reopened on the new port.
const CONFIRM_FIELDS = {
  addon_port: {
    title: 'Reopen the browser after this change',
    description: 'The addon rebinds to the new port immediately, which closes this page’s connection. You will need to reopen StreamNZB on the new port to keep using it. Save the change?',
    confirmLabel: 'Save and rebind',
  },
}

function pickInitialValues(input) {
  // config is null until the first load lands, e.g. on a reload straight onto
  // this page; a default parameter only covers undefined.
  const values = input ?? {}
  const parsedRetentionDays = values.nzb_history_retention_days == null
    ? 90
    : Number(values.nzb_history_retention_days)
  return {
    addon_port: Number(values.addon_port ?? 7000),
    addon_base_url: values.addon_base_url ?? '',
    indexer_query_header: values.indexer_query_header ?? '',
    indexer_grab_header: values.indexer_grab_header ?? '',
    provider_header: values.provider_header ?? '',
    database_driver: values.database_driver || 'sqlite',
    database_url: values.database_url ?? '',
    nzb_history_retention_days: Number.isFinite(parsedRetentionDays) ? parsedRetentionDays : 90,
  }
}

export const GeneralSettingsSection = React.memo(function GeneralSettingsSection({
  initialValues,
  envOverrides,
  onPersist,
  saveStatus,
}) {
  const defaults = useMemo(() => pickInitialValues(initialValues), [initialValues])
  const [confirmField, setConfirmField] = useState('')
  const [agentRefresh, setAgentRefresh] = useState({ busy: false, message: '', error: false })

  const form = useForm({ defaultValues: defaults })
  const { control, reset, setError, clearErrors } = form
  const usingPostgres = useWatch({ control, name: 'database_driver' }) === 'postgres'
  const { saveField, saveFields, savingField, hasFieldChanged, revertField } = useFieldAutoSave({
    form,
    savedValues: defaults,
    onPersist,
  })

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
  // Fields with a confirmation go through the dialog instead of saving
  // straight away. Used by both blur (inputs) and change (selects).
  const commitGated = (name) => {
    if (CONFIRM_FIELDS[name]) {
      if (hasFieldChanged(name)) setConfirmField(name)
      return
    }
    commitField(name)
  }
  const blurCommit = (field, name) => () => {
    field.onBlur()
    commitGated(name)
  }

  // Postgres cannot be opened without a connection string, so selecting it is
  // not saved on its own — the pair is committed once the string is entered.
  // Selecting SQLite needs nothing else and saves straight away.
  const commitDatabaseDriver = () => {
    if (form.getValues('database_driver') === 'postgres') return
    void saveFields(['database_driver'], 'database')
  }
  const commitDatabaseURL = (field) => () => {
    field.onBlur()
    void saveFields(['database_driver', 'database_url'], 'database')
  }

  // Indexers are beginning to reject headers pinned to a version that has long
  // since shipped. Rather than making the user chase release pages, this looks
  // up what each configured tool is on today and lifts the header to it,
  // keeping whichever tool they picked. Env-set headers are left alone: the
  // process value wins regardless, so writing to config would only mislead.
  const refreshUserAgents = async () => {
    setAgentRefresh({ busy: true, message: '', error: false })
    try {
      const { agents = [], errors = [] } = await apiFetch('/api/useragents/latest') || {}
      const applied = []
      const unknown = []
      Object.entries(USER_AGENT_ROLES).forEach(([name, role]) => {
        if (envOverrides.includes(name)) return
        const current = form.getValues(name) || ''
        const token = productToken(current)
        const match = token
          ? agents.find((agent) => agent.product.toLowerCase() === token.toLowerCase())
          : agents.find((agent) => agent.role === role)
        if (!match) {
          if (token) unknown.push(token)
          return
        }
        if (current === match.user_agent) return
        form.setValue(name, match.user_agent, { shouldDirty: true })
        applied.push(match.user_agent)
      })
      if (applied.length) await saveFields(CARD_FIELDS.useragent, 'useragent')
      const notes = [applied.length ? `Updated to ${applied.join(', ')}.` : 'Already on the latest versions.']
      if (unknown.length) notes.push(`No release source for ${[...new Set(unknown)].join(', ')} — left unchanged.`)
      if (errors.length) notes.push(`Could not check ${errors.join('; ')}.`)
      setAgentRefresh({ busy: false, message: notes.join(' '), error: false })
    } catch (err) {
      setAgentRefresh({ busy: false, message: err?.message || 'Could not reach the release APIs.', error: true })
    }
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
          <SettingsCard title="Addon" description={<>Configure how the Stremio addon listens and is accessed. Changes save automatically.</>} actions={renderCardSpinner('addon')}>
            <FormSettingRow control={control} name="addon_base_url" label="Base URL" badge={<EnvOverrideIndicator show={envOverrides.includes('addon_base_url')} />} description={<>The public base URL clients use to reach your StreamNZB addon.</>}>
              {(field) => (
                <Input placeholder="http://localhost:7000" className={`${controlWideClass}`} {...field} onBlur={blurCommit(field, 'addon_base_url')} />
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="addon_port" label="Port" badge={<EnvOverrideIndicator show={envOverrides.includes('addon_port')} />} description={<>The local port where the addon server listens.</>}>
              {(field) => (
                <Input type="number" className={`${controlMediumClass}`} {...field} onChange={e => field.onChange(e.target.valueAsNumber)} onBlur={blurCommit(field, 'addon_port')} />
              )}
            </FormSettingRow>
          </SettingsCard>

          <SettingsCard title="Database" description={<>Where the library, NZB history, and metrics are stored. Changes are applied without a restart.</>} actions={renderCardSpinner('database')} notice={<>
              {(envOverrides.includes('database_driver') || envOverrides.includes('database_url')) && (
                <div className="mt-1">
                  <EnvOverrideIndicator show message="Some settings are overwritten by environment variables (DATABASE_*) on restart." />
                </div>
              )}
            </>}>
            <FormSettingRow control={control} name="database_driver" label="Backend" badge={<EnvOverrideIndicator show={envOverrides.includes('database_driver')} />} description={<>SQLite keeps everything in a local <code>streamnzb.db</code> and needs no setup. Switching to Postgres copies that file across, so your library and history come with you. Selecting Postgres saves once you fill in the connection string below.</>}>
              {(field) => (
                <Select className="overflow-hidden text-ellipsis whitespace-nowrap" {...field} onChange={(e) => { field.onChange(e); commitDatabaseDriver() }}>
                <option value="sqlite">SQLite (default)</option>
                <option value="postgres">Postgres</option>
                </Select>
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="database_url" label="Connection String" badge={<EnvOverrideIndicator show={envOverrides.includes('database_url')} />} description={<>The password is hidden here. Editing this field replaces the whole connection string, so include the password when you change it. Saving verifies the server is reachable, then switches over without a restart.</>}>
              {(field) => (
                <Input placeholder="postgres://user:password@db-host:5432/streamnzb?sslmode=disable" disabled={!usingPostgres} className={`${controlWideClass}`} {...field} value={field.value || ''} onBlur={commitDatabaseURL(field)} />
              )}
            </FormSettingRow>
            <FormSettingRow control={control} name="nzb_history_retention_days" label="NZB history retention (days)" description={<>Delete NZB history entries older than this many days on startup.</>}>
              {(field) => (
                <Input type="number" min={0} max={3650} className={`${controlMediumClass}`} {...field} value={field.value ?? ''} onChange={e => { const v = e.target.value; const next = Number(v); field.onChange(v === '' ? 90 : Math.min(3650, Math.max(0, Number.isNaN(next) ? 90 : next))) }} onBlur={blurCommit(field, 'nzb_history_retention_days')} />
              )}
            </FormSettingRow>
          </SettingsCard>

        </div>

        <SettingsCard title="User-Agent" description={<>Custom User-Agent headers for indexer queries, NZB grabs, and provider-facing requests.</>} actions={<>
            {renderCardSpinner('useragent')}
            <Button type="button" variant="outline" size="sm" disabled={agentRefresh.busy} onClick={() => { void refreshUserAgents() }}>
              {agentRefresh.busy
                ? <Loader2 className="h-4 w-4 animate-spin" />
                : <RefreshCw className="h-4 w-4" />}
              Update to latest
            </Button>
          </>}>
          <SettingsCardBlock>
            {agentRefresh.message ? (
              <p className={cn('mb-3 text-sm', agentRefresh.error ? 'text-destructive' : 'text-muted-foreground')}>{agentRefresh.message}</p>
            ) : null}
          </SettingsCardBlock>
          <FormSettingRow control={control} name="indexer_query_header" label="Indexer Query Header" badge={<EnvOverrideIndicator show={envOverrides.includes('indexer_query_header')} />} description={<>Used for indexer search and capability requests.</>}>
            {(field) => (
              <Input className={`${controlWideClass}`} {...field} value={field.value || ''} placeholder="Prowlarr/2.3.0.5236" onBlur={blurCommit(field, 'indexer_query_header')} />
            )}
          </FormSettingRow>
          <FormSettingRow control={control} name="indexer_grab_header" label="Indexer Grab Header" badge={<EnvOverrideIndicator show={envOverrides.includes('indexer_grab_header')} />} description={<>Used when grabbing NZBs from indexers.</>}>
            {(field) => (
              <Input className={`${controlWideClass}`} {...field} value={field.value || ''} placeholder="SABnzbd/4.5.5" onBlur={blurCommit(field, 'indexer_grab_header')} />
            )}
          </FormSettingRow>
          <FormSettingRow control={control} name="provider_header" label="Provider Header" badge={<EnvOverrideIndicator show={envOverrides.includes('provider_header')} />} description={<>Custom provider-facing User-Agent header.</>}>
            {(field) => (
              <Input className={`${controlWideClass}`} {...field} value={field.value || ''} placeholder="VLC/1.2.3.4" onBlur={blurCommit(field, 'provider_header')} />
            )}
          </FormSettingRow>
        </SettingsCard>

        <ConfirmDialog
          open={!!confirmField}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) {
              if (confirmField) revertField(confirmField)
              setConfirmField('')
            }
          }}
          title={CONFIRM_FIELDS[confirmField]?.title || ''}
          description={CONFIRM_FIELDS[confirmField]?.description || ''}
          confirmLabel={CONFIRM_FIELDS[confirmField]?.confirmLabel || 'Save'}
          confirmVariant="destructive"
          onConfirm={() => {
            const target = confirmField
            setConfirmField('')
            if (target) commitField(target)
          }}
        />
      </form>
    </Form>
  )
})
