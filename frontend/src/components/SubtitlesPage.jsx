import { useMemo, useState } from "react"
import { Plus, Settings, Trash2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import { PageIntro } from "@/components/ui/page"
import { ConfirmDialog } from "@/components/ConfirmDialog"
import { EntityDialog } from "@/components/EntityDialog"
import { EntityList } from "@/components/EntityList"
import { useEntityDialog, entryFieldErrors } from "@/hooks/useEntityDialog"
import { useSavedList } from "@/hooks/useSavedList"
import { saveConfigPatch } from "@/lib/configSave"
import { saveErrorMessage } from "@/lib/config"

// Matches subtitles.MaxProviders on the backend.
export const MAX_SUBTITLE_PROVIDERS = 5

const normalizeProvider = (draft) => ({ name: (draft?.name || "").trim(), url: (draft?.url || "").trim() })
const sameName = (a, b) => a.trim().toLowerCase() === b.trim().toLowerCase()

// Shown, with no URL, when the provider an open dialog was for is gone or now holds another URL.
const changedMessage = "The provider changed or was removed since this was opened. Open it again from the list."

// The manifest URL may hold an API key: it is masked in the dialog and never
// part of a toast. The backend's refusals do not echo it either.
function SubtitleProviderDialog({ open, onOpenChange, initialValue, existingNames, entryIndex, onSave, onClearStatus, title, description }) {
  const dialog = useEntityDialog({
    open,
    onOpenChange,
    initialValue,
    makeDraft: () => normalizeProvider(initialValue),
    normalize: normalizeProvider,
    onClearStatus,
  })
  const { draft, update, fieldClass, fieldErrors } = dialog

  const handleSave = () => dialog.runSave({
    validate: () => {
      const errors = {}
      if (!draft.name.trim()) errors.name = "Name is required"
      else if (existingNames.some((name) => sameName(name, draft.name))) errors.name = "Name is already used by another provider"
      if (!draft.url.trim()) errors.url = "URL is required"
      return errors
    },
    commit: () => onSave(normalizeProvider(draft)),
    mapError: (error) => entryFieldErrors(error?.fieldErrors, "subtitle_providers", entryIndex),
  })

  return (
    <EntityDialog
      dialog={dialog}
      open={open}
      onOpenChange={onOpenChange}
      title={title}
      description={description}
      onSave={handleSave}
      discardDescription="Your unsaved provider changes will be lost."
    >
      <div className="space-y-4">
        <div className="space-y-1.5">
          <Label htmlFor="subtitle-provider-name">Name</Label>
          <Input
            id="subtitle-provider-name"
            className={fieldClass("name")}
            maxLength={40}
            value={draft.name}
            placeholder="e.g. My subtitles"
            onChange={(event) => update("name", event.target.value)}
          />
          {fieldErrors.name && <p className="text-xs text-destructive">{fieldErrors.name}</p>}
        </div>
        <div className="space-y-1.5">
          <Label htmlFor="subtitle-provider-url">Manifest URL</Label>
          <PasswordInput
            id="subtitle-provider-url"
            className={`font-mono text-xs ${fieldClass("url")}`}
            autoComplete="off"
            spellCheck={false}
            value={draft.url}
            placeholder="https://…/manifest.json"
            onChange={(event) => update("url", event.target.value)}
          />
          {fieldErrors.url && <p className="text-xs text-destructive">{fieldErrors.url}</p>}
        </div>
      </div>
    </EntityDialog>
  )
}

export function SubtitlesPage({ config, sendCommand, toast }) {
  const saved = useMemo(() => config?.subtitle_providers || [], [config?.subtitle_providers])
  const [providers, setProviders] = useSavedList(saved)
  // An open Edit or Remove dialog is for the provider (name and URL) it opened on, not for a
  // position or a name: the list can be refreshed under it, and the same name can come to mean
  // another provider. The pair is looked up again in the latest list when the action is confirmed.
  const [editing, setEditing] = useState(null)
  const [showAddDialog, setShowAddDialog] = useState(false)
  const [deleteTarget, setDeleteTarget] = useState(null)
  const locate = (target) => {
    const hits = providers.reduce((found, provider, i) => (provider.name === target.name && provider.url === target.url ? [...found, i] : found), [])
    return hits.length === 1 ? hits[0] : -1
  }
  const editingIndex = editing ? locate(editing) : -1

  // The whole list is saved as a patch of this one key, like the Sources pages.
  const persist = async (next) => {
    await saveConfigPatch(sendCommand, { subtitle_providers: next })
    setProviders(next)
  }

  const handleCreate = async (draft) => {
    await persist([...providers, draft])
    toast.show({ type: "success", message: `Subtitle provider "${draft.name}" added.` })
  }

  const handleEdit = async (draft) => {
    const index = editing ? locate(editing) : -1
    if (index < 0) throw new Error(changedMessage)
    await persist(providers.map((provider, i) => (i === index ? draft : provider)))
    toast.show({ type: "success", message: `Subtitle provider "${draft.name}" saved.` })
  }

  const handleDelete = async (target) => {
    const { name } = target
    try {
      const index = locate(target)
      if (index < 0) throw new Error(changedMessage)
      await persist(providers.filter((_, i) => i !== index))
      toast.show({ type: "success", message: `Subtitle provider "${name}" removed.` })
    } catch (error) {
      toast.show({ type: "error", message: `Couldn't remove "${name}": ${saveErrorMessage(error)}` })
    }
  }

  const items = providers.map((provider) => ({
    id: provider.name,
    name: provider.name,
    status: { tone: "disabled", label: "Configured" }, // neutral: nothing checks the provider's health
    details: (
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" size="sm" onClick={() => { toast.clear(); setEditing({ name: provider.name, url: provider.url }) }}><Settings /> Edit provider</Button>
        <Button type="button" variant="ghost" size="sm" onClick={() => setDeleteTarget({ name: provider.name, url: provider.url })}><Trash2 /> Remove</Button>
      </div>
    ),
  }))

  return (
    <div className="space-y-4">
      <PageIntro>
        Stremio-compatible subtitle add-ons, asked when playback starts; nothing is looked up while browsing.
        Only add providers you trust: a manifest URL may hold a private key, so it is stored as a secret and
        masked, and a provider sees the title you play and the player&apos;s address when it fetches a subtitle.
        After adding the first provider or removing the last one, reinstall the StreamNZB add-on in your player.
      </PageIntro>
      <EntityList
        label="Subtitle providers"
        nameHeader="Provider"
        items={items}
        actions={(
          <Button type="button" disabled={providers.length >= MAX_SUBTITLE_PROVIDERS} onClick={() => { toast.clear(); setShowAddDialog(true) }}>
            <Plus /> Add provider
          </Button>
        )}
        emptyText="No providers configured, so no subtitles are offered."
      />

      <SubtitleProviderDialog
        open={editing !== null}
        entryIndex={editingIndex}
        onOpenChange={(open) => { if (!open) setEditing(null) }}
        initialValue={editing ?? {}}
        existingNames={editingIndex < 0 ? [] : providers.filter((_, i) => i !== editingIndex).map((provider) => provider.name)}
        onSave={handleEdit}
        onClearStatus={toast.clear}
        title="Change subtitle provider"
        description="Edit the provider's name or manifest URL."
      />
      <SubtitleProviderDialog
        open={showAddDialog}
        entryIndex={providers.length}
        onOpenChange={setShowAddDialog}
        initialValue={{}}
        existingNames={providers.map((provider) => provider.name)}
        onSave={handleCreate}
        onClearStatus={toast.clear}
        title="Add subtitle provider"
        description="Add a Stremio-compatible subtitle add-on."
      />
      <ConfirmDialog
        open={deleteTarget !== null}
        onOpenChange={(open) => { if (!open) setDeleteTarget(null) }}
        title="Remove this provider?"
        description={deleteTarget !== null
          ? `${deleteTarget.name} and its stored manifest URL will be deleted. You will need the URL again to add it back.`
          : ""}
        confirmLabel="Remove"
        onConfirm={() => {
          const target = deleteTarget
          setDeleteTarget(null)
          void handleDelete(target)
        }}
      />
    </div>
  )
}
