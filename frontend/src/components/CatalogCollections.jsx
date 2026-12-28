import React, { useState } from "react"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select } from "@/components/ui/select"
import { SelectionSection } from "@/components/ui/selection-section"
import { Switch } from "@/components/ui/switch"
import { ConfirmDialog } from "@/components/ConfirmDialog"
import { EntityDialog } from "@/components/EntityDialog"
import { SortableList, SortableRow } from "@/components/SortableList"
import { useEntityDialog } from "@/hooks/useEntityDialog"
import { moveItem } from "@/lib/lists"
import { cn } from "@/lib/utils"
import { Images, Pencil, Plus, X } from "lucide-react"

// Mirrors config.CollectionShapes; an unset shape is a poster.
const SHAPES = [
  { id: "poster", label: "Poster (2:3)", className: "aspect-[2/3]" },
  { id: "landscape", label: "Landscape (16:9)", className: "aspect-video" },
  { id: "square", label: "Square", className: "aspect-square" },
]

const ARTWORK = [
  { key: "poster", label: "Tile image URL", hint: "What the collection is picked by." },
  { key: "background", label: "Background URL", hint: "Shown behind the opened collection, where the client has room for it." },
  { key: "logo", label: "Logo URL", hint: "Replaces the written name in clients that show title logos." },
]

// crypto.randomUUID only exists on https and localhost, and most installs are
// reached over plain http on the LAN.
const newCollectionID = () => `c${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`

// normalizeCollection is a collection as it is stored: trimmed, with every
// default left out.
function normalizeCollection(collection) {
  const next = { id: collection.id, name: (collection.name || "").trim(), catalogs: collection.catalogs || [] }
  for (const { key } of ARTWORK) {
    const url = (collection[key] || "").trim()
    if (url) next[key] = url
  }
  if (collection.shape && collection.shape !== "poster") next.shape = collection.shape
  if (collection.keep_rows) next.keep_rows = true
  return next
}

function isImageURL(value) {
  try {
    return ["http:", "https:"].includes(new URL(value).protocol)
  } catch {
    return false
  }
}

function validateCollection(collection) {
  const errors = {}
  const value = normalizeCollection(collection)
  if (!value.name) errors.name = "Name is required."
  if (!value.catalogs.length) errors.catalogs = "Pick at least one catalog."
  for (const { key } of ARTWORK) {
    if (value[key] && !isImageURL(value[key])) errors[key] = "Enter an http:// or https:// image URL."
  }
  return errors
}

// CollectionTile previews the artwork in the shape clients are told to draw it
// in. A missing or broken image falls back to an icon.
function CollectionTile({ url, shape, className }) {
  const [failedURL, setFailedURL] = useState("")
  const src = (url || "").trim()
  const ratio = (SHAPES.find((s) => s.id === shape) || SHAPES[0]).className
  return (
    <div className={cn("flex shrink-0 items-center justify-center overflow-hidden rounded-sm border border-border/60 bg-muted", ratio, className)}>
      {isImageURL(src) && failedURL !== src
        ? <img src={src} alt="" className="h-full w-full object-cover" onError={() => setFailedURL(src)} />
        : <Images className="h-4 w-4 text-muted-foreground" />}
    </div>
  )
}

function CollectionDialog({ collection, isNew, catalogs, open, onOpenChange, onSave }) {
  const dialog = useEntityDialog({
    open,
    onOpenChange,
    initialValue: collection,
    makeDraft: () => ({ ...collection }),
    normalize: normalizeCollection,
  })
  const { draft, update, fieldErrors, fieldClass } = dialog
  const byID = new Map(catalogs.map((def) => [def.id, def]))
  const members = draft.catalogs || []
  const visible = members.filter((id) => byID.has(id))
  // Catalogs the profile does not serve right now keep their membership, so
  // adding one back returns it to its collection.
  const hidden = members.filter((id) => !byID.has(id))

  return (
    <EntityDialog
      dialog={dialog}
      open={open}
      onOpenChange={onOpenChange}
      title={isNew ? "Add collection" : "Edit collection"}
      description="One tile that opens the catalogs you put in it."
      saveLabel={isNew ? "Add" : "Save"}
      onSave={() => dialog.runSave({
        validate: () => validateCollection(draft),
        commit: async () => onSave(normalizeCollection(draft)),
      })}
    >
      <div className="space-y-4 p-1">
        <div className="space-y-1.5">
          <Label htmlFor="collection-name" className="text-sm">Name</Label>
          <Input
            id="collection-name"
            value={draft.name || ""}
            onChange={(e) => update("name", e.target.value)}
            className={fieldClass("name")}
            placeholder="Streaming services"
          />
          {fieldErrors.name && <p className="text-xs text-destructive">{fieldErrors.name}</p>}
        </div>

        <SelectionSection
          title="Catalogs"
          addLabel="Add catalog"
          values={catalogs.map((def) => def.id)}
          selected={visible}
          renderLabel={(id) => (
            <>{byID.get(id)?.name || id} <span className="text-xs font-normal capitalize text-muted-foreground">{byID.get(id)?.type}</span></>
          )}
          onToggle={(id, checked) => update("catalogs", checked ? [...members, id] : members.filter((member) => member !== id))}
          onMove={(from, to) => update("catalogs", [...moveItem(visible, from, to), ...hidden])}
          error={fieldErrors.catalogs}
        />

        <div className="flex items-start justify-between gap-4">
          <div className="min-w-0 space-y-1.5">
            <Label htmlFor="collection-keep-rows" className="text-sm">Keep these catalogs on the home screen</Label>
            <p className="text-xs text-muted-foreground">
              Off moves them into the collection. Stremio has no collections, so there they are found under Discover.
            </p>
          </div>
          <Switch
            id="collection-keep-rows"
            className="shrink-0"
            checked={draft.keep_rows === true}
            onCheckedChange={(value) => update("keep_rows", value)}
          />
        </div>

        <div className="flex flex-col gap-4 sm:flex-row">
          <CollectionTile url={draft.poster} shape={draft.shape} className="w-32 self-start" />
          <div className="min-w-0 flex-1 space-y-4">
            <div className="space-y-1.5">
              <Label htmlFor="collection-shape" className="text-sm">Tile shape</Label>
              <Select id="collection-shape" value={draft.shape || "poster"} onChange={(e) => update("shape", e.target.value)}>
                {SHAPES.map((shape) => <option key={shape.id} value={shape.id}>{shape.label}</option>)}
              </Select>
            </div>
            {ARTWORK.map(({ key, label, hint }) => (
              <div key={key} className="space-y-1.5">
                <Label htmlFor={`collection-${key}`} className="text-sm">{label}</Label>
                <Input
                  id={`collection-${key}`}
                  value={draft[key] || ""}
                  onChange={(e) => update(key, e.target.value)}
                  className={cn("font-mono text-xs", fieldClass(key))}
                  placeholder="https://…"
                />
                <p className={cn("text-xs", fieldErrors[key] ? "text-destructive" : "text-muted-foreground")}>{fieldErrors[key] || hint}</p>
              </div>
            ))}
          </div>
        </div>
      </div>
    </EntityDialog>
  )
}

// CatalogCollections is the profile editor's Collections card. `catalogs` are
// the catalog definitions the profile currently serves, in its order.
export function CatalogCollections({ collections, catalogs, onChange }) {
  const rows = collections || []
  // The dialog stays mounted on its last collection while it closes.
  const [editing, setEditing] = useState(null)
  const [dialogOpen, setDialogOpen] = useState(false)
  const [removing, setRemoving] = useState(null)
  const served = new Set(catalogs.map((def) => def.id))
  const isNew = Boolean(editing) && !rows.some((row) => row.id === editing.id)

  const edit = (collection) => {
    setEditing(collection)
    setDialogOpen(true)
  }
  const save = (collection) => {
    onChange(isNew ? [...rows, collection] : rows.map((row) => (row.id === collection.id ? collection : row)))
  }
  const describe = (collection) => {
    const count = (collection.catalogs || []).filter((id) => served.has(id)).length
    if (!count) return "None of its catalogs are on this profile, so clients do not show it"
    return `${count === 1 ? "1 catalog" : `${count} catalogs`}${collection.keep_rows ? " · also on the home screen" : ""}`
  }

  return (
    <Card className="border border-border bg-card">
      <CardHeader className="pb-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0 max-w-prose">
            <CardTitle className="text-base font-semibold">Collections</CardTitle>
            <CardDescription>
              Group catalogs behind one tile with its own artwork. Jellyfin apps show a Collections library;
              Nuvio imports them from the link on the Streams page.
            </CardDescription>
          </div>
          <Button size="sm" variant="outline" disabled={!catalogs.length} onClick={() => edit({ id: newCollectionID(), name: "", catalogs: [] })}>
            <Plus className="mr-2 h-4 w-4" /> Add collection
          </Button>
        </div>
      </CardHeader>
      <CardContent>
        {rows.length === 0 ? (
          <p className="rounded-md border border-dashed border-border/70 px-3 py-6 text-center text-sm text-muted-foreground">
            No collections, so every catalog is its own row.
          </p>
        ) : (
          <SortableList ids={rows.map((row) => row.id)} onMove={(from, to) => onChange(moveItem(rows, from, to))}>
            <div className="space-y-2">
              {rows.map((row) => (
                <SortableRow key={row.id} id={row.id}>
                  <CollectionTile url={row.poster} shape={row.shape} className="w-10" />
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm font-medium">{row.name}</p>
                    <p className="text-xs text-muted-foreground">{describe(row)}</p>
                  </div>
                  <Button type="button" variant="ghost" size="icon-sm" className="shrink-0 text-muted-foreground" onClick={() => edit(row)} aria-label={`Edit ${row.name}`}>
                    <Pencil className="h-4 w-4" />
                  </Button>
                  <Button type="button" variant="ghost" size="icon-sm" className="shrink-0 text-muted-foreground hover:text-destructive" onClick={() => setRemoving(row)} aria-label={`Remove ${row.name}`}>
                    <X className="h-4 w-4" />
                  </Button>
                </SortableRow>
              ))}
            </div>
          </SortableList>
        )}
      </CardContent>

      {editing && (
        <CollectionDialog
          key={editing.id}
          collection={editing}
          isNew={isNew}
          catalogs={catalogs}
          open={dialogOpen}
          onOpenChange={setDialogOpen}
          onSave={save}
        />
      )}
      <ConfirmDialog
        open={Boolean(removing)}
        onOpenChange={(open) => { if (!open) setRemoving(null) }}
        title="Remove collection"
        description={removing ? `Remove “${removing.name}”? Its catalogs stay on the profile and return to the home screen.` : ""}
        confirmLabel="Remove"
        onConfirm={() => { onChange(rows.filter((row) => row.id !== removing.id)); setRemoving(null) }}
      />
    </Card>
  )
}
