import React, { useEffect, useMemo, useRef, useState } from "react"
import { Loader2, Plus, Trash2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import { PageIntro, SettingsColumn } from "@/components/ui/page"
import { SettingsCard, SettingsCardBlock, StatusNote } from "@/components/ui/setting"
import { ConfirmDialog } from "@/components/ConfirmDialog"
import { saveConfigPatch } from "@/lib/configSave"

// Matches subtitles.MaxProviders on the backend.
export const MAX_SUBTITLE_PROVIDERS = 5

const without = (row) => { const { id, ...provider } = row; return provider } // eslint-disable-line no-unused-vars
const signature = (list) => JSON.stringify(list)
let lastId = 0
const newId = () => lastId++ // row identity: survives renames, unlike the name

// One provider: a name that identifies it, and its manifest URL, which may hold
// an API key, so it is masked and never part of a message. A row shows what the
// saved config says and keeps only what was typed into it: a field nobody
// touched follows the saved value, and leaving it writes nothing. "Changed" is
// judged against what the row will hold once its saves in flight finish, not only
// against what is saved now: typing the old value back while a change is pending
// is itself a change, and is queued behind it. Leaving a field saves that field
// and nothing else: what was typed in the other one (a draft that failed, say) is
// not authorized by it, and the save applies its field to the provider as the
// server holds it when the save runs, so an unrelated edit can never write an old
// value of the other field back over one that changed since.
function ProviderRow({ provider, isDraft, onSave, onRemove, onCancel }) {
  const [edit, setEdit] = useState({}) // only the fields the user changed
  const [busy, setBusy] = useState(0)
  const inflight = useRef([]) // the fields of this row's saves that have not finished, oldest first
  const revision = useRef({}) // per field: how many times it has been typed in, so a save clears only the edit it was made from
  const name = edit.name ?? provider.name
  const url = edit.url ?? provider.url

  const commit = async (field) => {
    const expected = Object.assign({}, provider, ...inflight.current)
    // A new provider is added by one save of both fields; an existing one, by the field left.
    if ((isDraft ? ["name", "url"] : [field]).every((f) => !(f in edit) || edit[f].trim() === String(expected[f]).trim())) {
      // Nothing to save. A draft that is only the value the row will hold, with no
      // save of its field pending, is redundant, and must go: it would shadow a
      // later change of that field and be sent back by the next blur.
      if (!isDraft && field in edit && !inflight.current.some((entry) => field in entry)) {
        setEdit((current) => Object.fromEntries(Object.entries(current).filter(([f]) => f !== field)))
      }
      return
    }
    if (isDraft ? !name.trim() || !url.trim() : !edit[field].trim()) {
      if (!isDraft) setEdit((current) => Object.fromEntries(Object.entries(current).filter(([f]) => f !== field))) // a saved field left blank is reverted; a draft stays a draft
      return
    }
    const fields = isDraft ? { name, url } : { [field]: edit[field] }
    const owned = Object.fromEntries(Object.keys(fields).map((field) => [field, revision.current[field]]))
    inflight.current = [...inflight.current, fields]
    setBusy((n) => n + 1)
    try {
      await onSave(fields)
      // Keep anything typed while the save ran, even the same text again: a later
      // edit has its own save, and if that one fails it must still be there to retry.
      // Once no save of a field is left, a draft that is only what was just saved
      // (as the server normalized it: trimmed) is redundant, and must go: it would
      // shadow a later change of that field, such as another administrator rotating
      // a key. A draft that differs stays, to be retried on purpose.
      const pending = inflight.current.filter((entry) => entry !== fields)
      setEdit((current) => Object.fromEntries(Object.entries(current).filter(([field, value]) => {
        if (field in fields && value.trim() === fields[field].trim() && !pending.some((entry) => field in entry)) return false
        return !(field in owned) || revision.current[field] !== owned[field]
      })))
    } catch {
      // Reported by the page; keep what was typed so it can be corrected.
    } finally {
      inflight.current = inflight.current.filter((entry) => entry !== fields)
      setBusy((n) => n - 1)
    }
  }
  // A new provider is added by its first save and then replaced by its saved row,
  // so what is typed meanwhile would be lost: the draft waits for the answer.
  const locked = isDraft && busy > 0
  const change = (field) => (e) => {
    revision.current[field] = (revision.current[field] || 0) + 1
    setEdit((current) => ({ ...current, [field]: e.target.value }))
  }

  return (
    <SettingsCardBlock>
      <div className="grid gap-3 sm:grid-cols-[12rem_minmax(0,1fr)_auto] sm:items-end">
        <div className="space-y-1.5">
          <Label className="text-sm">Name</Label>
          <Input
            aria-label="Provider name"
            className="h-9"
            maxLength={40}
            value={name}
            placeholder="e.g. My subtitles"
            disabled={locked}
            onChange={change("name")}
            onBlur={() => commit("name")}
          />
        </div>
        <div className="space-y-1.5">
          <Label className="text-sm">Manifest URL</Label>
          <PasswordInput
            aria-label="Provider manifest URL"
            className="h-9 w-full font-mono text-xs"
            autoComplete="off"
            spellCheck={false}
            value={url}
            placeholder="https://…/manifest.json"
            disabled={locked}
            onChange={change("url")}
            onBlur={() => commit("url")}
          />
        </div>
        <div className="flex items-center gap-2">
          {busy > 0 && <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" aria-label="Saving" />}
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label={isDraft ? "Discard new provider" : `Remove ${provider.name}`}
            disabled={locked}
            onClick={isDraft ? onCancel : onRemove}
          >
            <Trash2 className="h-4 w-4" />
          </Button>
        </div>
      </div>
    </SettingsCardBlock>
  )
}

export function SubtitlesPage({ config, sendCommand, toast, refreshConfig = null, getSession = () => 0 }) {
  const saved = useMemo(() => config?.subtitle_providers || [], [config])
  const [drafts, setDrafts] = useState([])
  const [removing, setRemoving] = useState(null) // { id, name } of the provider to remove

  // One authoritative list of what the server holds, each row with an id that
  // outlives renames, so an edit made to a row goes to that row whatever it is
  // called by the time the edit runs. It changes in two ways only: a save of
  // ours succeeds (it becomes what that save stored), or the config changes while
  // no save of ours is running (another admin's edit, a reload). A save that is
  // refused as stale takes the latest config; what was typed stays in its row.
  const withIds = (list, previous = []) => {
    const free = new Map(previous.map((row) => [row.name, row.id]))
    return list.map((provider) => {
      const id = free.get(provider.name) ?? newId()
      free.delete(provider.name)
      return { ...provider, id }
    })
  }
  const [rows, setRows] = useState(() => withIds(saved))
  const list = useRef(rows)
  const latest = useRef(saved)
  const running = useRef(0)
  const queue = useRef(Promise.resolve())
  const epoch = useRef(0) // bumped when a save is refused as stale: the saves queued before it are void
  const stale = useRef(false) // a refusal as stale whose current list has not been fetched yet
  const commitList = (next) => { list.current = next; setRows(next) }
  const adoptConfig = () => {
    if (signature(list.current.map(without)) !== signature(latest.current)) commitList(withIds(latest.current, list.current))
  }
  // The list the server holds now, fetched after a stale refusal: the page's own
  // config may be as old as the list that was refused. What was typed stays in its
  // row. If the fetch fails the page stays stale and the next save tries it again,
  // so no save is built on the old list. Without a way to fetch (none given), the
  // latest config the page has is all there is.
  const refresh = async (owner) => {
    if (!refreshConfig) { adoptConfig(); return true }
    stale.current = true
    try {
      const fresh = await refreshConfig(owner)
      if (fresh && typeof fresh === "object") {
        latest.current = fresh.subtitle_providers || []
        stale.current = false
      }
    } catch {
      // stays stale; the toast of the refused save already told what happened
    }
    if (!stale.current) adoptConfig()
    return !stale.current
  }
  useEffect(() => {
    latest.current = saved
    if (running.current === 0) adoptConfig()
  }, [saved]) // eslint-disable-line react-hooks/exhaustive-deps

  // Saves run one at a time. Each is built from the list as it is when it starts
  // and sent with that list, exactly as held, as its precondition, so
  // overlapping edits compose, and an edit made from a list that has since
  // changed elsewhere is refused by the server instead of overwriting it.
  // mutate returns null when the provider it was meant for is gone. Errors name
  // the provider and the problem, never the URL: the backend's do not echo it.
  // A save refused as stale voids every save queued behind it: they were meant
  // for the list the page held, which is no longer the server's, and rebasing
  // them on the refreshed list could write an old value over a newer one. What
  // was typed stays in its row, and the next blur is a fresh decision.
  const update = (mutate, doneMessage) => {
    running.current++
    const queuedIn = epoch.current
    // Every write belongs to the session it was intended in. If that session has
    // ended by the time its turn comes (logged out, signed in again), it is void,
    // like one voided by a conflict: it is never carried out as the new session's.
    const owner = getSession()
    const run = async () => {
      if (queuedIn !== epoch.current) throw new Error("save voided by a conflict")
      if (owner !== getSession()) throw new Error("save voided by the end of its session")
      if (stale.current && !(await refresh(owner))) {
        toast.show({ type: "error", message: "Subtitle providers not saved: the current list could not be loaded. Try again." })
        throw new Error("refresh failed")
      }
      const next = mutate(list.current)
      if (!next) {
        toast.show({ type: "error", message: "Subtitle providers not saved: that provider no longer exists." })
        throw new Error("provider gone")
      }
      try {
        await saveConfigPatch((type, payload) => sendCommand(type, payload, owner), { subtitle_providers: next.map(without), subtitle_providers_expect: list.current.map(without) })
        // The server keeps what was sent after trimming, and that is the new baseline.
        commitList(next.map((row) => ({ ...row, name: row.name.trim(), url: row.url.trim() })))
        toast.show({ type: "success", message: doneMessage })
      } catch (error) {
        toast.show({ type: "error", message: `Subtitle providers not saved: ${error.summary || "save failed"}` })
        if (error.fieldErrors?.subtitle_providers) {
          epoch.current++
          await refresh(owner)
        }
        throw error
      }
    }
    const result = queue.current.then(run, run).finally(() => { running.current-- })
    queue.current = result.catch(() => {})
    return result
  }

  // Change only the fields given on one provider, found by id.
  const editProvider = (id, label, fields) => update((rows) => {
    if (!rows.some((row) => row.id === id)) return null
    return rows.map((row) => (row.id === id ? { ...row, ...fields } : row))
  }, `${fields.name?.trim() || label} saved.`)

  const atLimit = rows.length + drafts.length >= MAX_SUBTITLE_PROVIDERS

  return (
    <SettingsColumn>
      <PageIntro>
        Subtitle providers are Stremio-compatible subtitle add-ons. With at least one configured, StreamNZB
        offers a subtitles resource to your players, and they ask for subtitles when playback starts. Nothing is
        looked up while browsing, searching or listing streams. No provider is built in or enabled by default.
      </PageIntro>

      <SettingsCard
        title="Providers"
        description={`Up to ${MAX_SUBTITLE_PROVIDERS} add-ons, in the order players should prefer them.`}
        actions={(
          <Button
            type="button"
            size="sm"
            variant="outline"
            disabled={atLimit}
            onClick={() => setDrafts((current) => [...current, { id: newId() }])}
          >
            <Plus className="mr-1.5 h-4 w-4" /> Add provider
          </Button>
        )}
        notice={(
          <StatusNote>
            Only add providers you trust. A manifest URL may hold a private key or token, so it is stored as a
            secret and masked here; any https:// manifest URL on a public host is accepted. A provider can still
            return links that contain its own credentials. StreamNZB drops entries that visibly repeat a value
            from your URL, but that is a best-effort check, not a guarantee.
          </StatusNote>
        )}
      >
        {rows.length === 0 && drafts.length === 0 && (
          <SettingsCardBlock>
            <p className="text-sm text-muted-foreground">No providers configured, so no subtitles are offered.</p>
          </SettingsCardBlock>
        )}
        {rows.map((row) => (
          <ProviderRow
            key={row.id}
            provider={row}
            onSave={(fields) => editProvider(row.id, row.name, fields)}
            onRemove={() => setRemoving({ id: row.id, name: row.name })}
          />
        ))}
        {drafts.map((draft) => (
          <ProviderRow
            key={`draft-${draft.id}`}
            provider={{ name: "", url: "" }}
            isDraft
            onSave={async (fields) => {
              await update((current) => (current.length < MAX_SUBTITLE_PROVIDERS
                ? [...current, { name: fields.name, url: fields.url, id: newId() }]
                : null), `${fields.name.trim()} added.`)
              setDrafts((current) => current.filter((d) => d.id !== draft.id))
            }}
            onCancel={() => setDrafts((current) => current.filter((d) => d.id !== draft.id))}
          />
        ))}
      </SettingsCard>

      <SettingsCard title="Good to know">
        <SettingsCardBlock>
          <ul className="list-disc space-y-1.5 pl-5 text-xs text-muted-foreground">
            <li>
              Players cache the add-on manifest. After adding the first provider or removing the last one,
              refresh or reinstall the StreamNZB add-on in the player so it learns about the change.
            </li>
            <li>
              Each provider is asked on every playback start; StreamNZB keeps no copy of its answers. It
              receives the title id, and the file name and size when the player supplies them.
            </li>
            <li>
              The player downloads subtitle files straight from the links the provider returns, so the provider
              sees its IP address, and StreamNZB does not proxy or store them.
            </li>
            <li>
              Providers have their own terms, rate limits and keys. Check them before using one; a provider
              that fails or is slow is skipped and never delays playback.
            </li>
            <li>Titles above a profile's rating limit get no subtitles.</li>
          </ul>
        </SettingsCardBlock>
      </SettingsCard>

      <ConfirmDialog
        open={removing !== null}
        onOpenChange={(open) => { if (!open) setRemoving(null) }}
        title="Remove this provider?"
        description={removing !== null
          ? `${removing.name} and its stored manifest URL will be deleted. You will need the URL again to add it back.`
          : ""}
        confirmLabel="Remove"
        onConfirm={async () => {
          const { id } = removing
          setRemoving(null)
          try {
            await update((current) => (current.some((row) => row.id === id) ? current.filter((row) => row.id !== id) : null), "Provider removed.")
          } catch {
            // Reported by update.
          }
        }}
      />
    </SettingsColumn>
  )
}
