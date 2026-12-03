import React, { useEffect, useRef, useState } from 'react'

import { Select } from "@/components/ui/select"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

import { normalizeSearchTitleLanguage, normalizeSearchTitleLanguages } from "@/lib/config"
import { ADDRESS_ID, ADDRESS_OPTIONS, ADDRESS_TITLE, ORDER_ADAPTIVE_SEASON, ORDER_OPTIONS, STOP_ALL, STOP_ENOUGH_HITS, STOP_OPTIONS, TARGET_ABSOLUTE, TARGET_AIR_DATE, TARGET_EPISODE, TARGET_OPTIONS, TV_GENRE_OPTIONS, airDateGenres, attemptKey, attemptLabel, attemptsInRunOrder, duplicateAttemptSources, genreLabel, isSeriesKind, nextAttempt, normalizeAddress, normalizeAttempt, normalizeMinHits, normalizeOrder, normalizeStop, normalizeTarget, planPresets, presetPlan, settleAttempts, TITLE_LANGUAGE_OPTIONS, normalizeAccept, titleLanguageLabel } from "@/lib/searchPlan"
import { SortableList, SortableRow } from "@/components/SortableList"
import { moveItem } from "@/lib/lists"

import { ArrowRight, CircleHelp, Plus, Sparkles, Trash2, X } from "lucide-react"

const ATTEMPTS_HINT_ITEMS = [
  {
    label: 'What it is',
    text: 'The questions this request asks indexers, in order. Each row is one query.',
  },
  {
    label: 'Address',
    text: 'ID asks by database id (IMDb/TVDB/TMDB/Kitsu — whichever the indexer supports) and trusts the title it answers with. Title sends a text query and checks the answer.',
  },
  {
    label: 'Target',
    text: 'Episode asks for one episode, Season for the whole season, Series for the title alone, Absolute for the anime absolute episode number. Absolute rows are skipped for anything that is not anime.',
  },
  {
    label: 'Order',
    text: 'Put the narrowest question first. With "Stop at first hit" the later rows are only paid for when the earlier ones matched nothing; with "Stop after enough hits", when they matched too little.',
  },
]

const STOP_HINT_ITEMS = [
  {
    label: 'Stop at first hit',
    text: 'Walk the rows in order and stop at the first one that matched anything. A request that finds what it wanted costs one indexer round trip.',
  },
  {
    label: 'Stop after enough hits',
    text: 'Keep walking the rows until the ones asked so far have matched at least the minimum number of distinct releases between them. A productive first row costs one round trip; a thin one — a niche show, an anime under absolute numbering — goes on to the next.',
  },
  {
    label: 'Run every attempt',
    text: 'Ask every row every time and merge the results. Broader, and always pays for every query.',
  },
]

const MIN_HITS_HINT_ITEMS = [
  {
    label: 'What counts',
    text: 'Releases that passed validation, with the same release listed by several indexers counted once. Everything found on the way is kept, so a row that pushes the count past the minimum does not lose its extra results.',
  },
  {
    label: 'Choosing a number',
    text: 'Ten leaves the quality filters something to rank. A lower number stops sooner; a higher one behaves more like "Run every attempt" for anything but the most common content.',
  },
]

const ORDER_HINT_ITEMS = [
  {
    label: 'As listed',
    text: 'Run the rows exactly as written.',
  },
  {
    label: 'Season first once it has aired',
    text: 'A finished season is where the season pack lives, so the Season rows move to the front once every episode of the requested season has aired. Air dates come from TVMaze, TVDB or TMDB; when none of them can say, the order is left alone.',
  },
]

const ACCEPT_TITLES_HINT_ITEMS = [
  {
    label: 'What it is',
    text: 'The metadata titles a release name may match to prove it is the right content. Separate from what goes out: a Title row queries under one language, and this is what comes back.',
  },
  {
    label: 'ID rows',
    text: 'An ID row names an id, so a title mismatch is counted and kept rather than dropped — the indexer resolved the title itself.',
  },
  {
    label: 'Empty',
    text: 'With no titles listed, an attempt falls back to its own query language.',
  },
]

const ACCEPT_YEAR_HINT_ITEMS = [
  {
    label: 'On',
    text: 'A release year has to be within a year of the metadata year, and Title rows with "+ year" put it in the query too.',
  },
  {
    label: 'TV',
    text: 'Usually off: scene TV releases are named Title.S01E01.1080p... and carry no year at all.',
  },
]

const ACCEPT_PACKS_HINT_ITEMS = [
  {
    label: 'On',
    text: 'A season or complete-series pack that contains the requested episode counts as a match.',
  },
  {
    label: 'Off',
    text: 'Only releases that name the episode are kept, even when a Season row found the pack.',
  },
]

const CATEGORIES_HINT_ITEMS = [
  {
    label: 'Default',
    text: 'Empty. Movies ask for 2000, TV for 5000, and anime for 5070 alongside 5000 — plus any bucket an indexer names "anime" in its own caps under another id.',
  },
  {
    label: 'Override',
    text: 'A comma-separated Newznab category list, sent to every indexer for this request instead of the defaults. Only needed when an indexer files things under ids of its own.',
  },
]

const SEARCH_LIMIT_HINT_ITEMS = [
  {
    label: 'Max',
    text: '0 uses Max.',
  },
  {
    label: 'Newznab',
    text: 'Reads the max from caps. If caps are unavailable, it falls back to 2000.',
  },
  {
    label: 'Explicit',
    text: 'Any explicit value is sent as-is.',
  },
]
function remainingTitleLanguageOptions(selectedLanguages) {
  const selected = new Set(normalizeSearchTitleLanguages(selectedLanguages).map((value) => value.toLowerCase()))
  return TITLE_LANGUAGE_OPTIONS.filter((option) => !selected.has(normalizeSearchTitleLanguage(option.value).toLowerCase()))
}

function LabelWithHelp({ label, items = [] }) {
  const [open, setOpen] = useState(false)
  const containerRef = useRef(null)

  useEffect(() => {
    if (!open) return undefined

    const handlePointerDown = (event) => {
      if (!containerRef.current?.contains(event.target)) {
        setOpen(false)
      }
    }

    const handleEscape = (event) => {
      if (event.key === 'Escape') {
        setOpen(false)
      }
    }

    document.addEventListener('mousedown', handlePointerDown)
    document.addEventListener('touchstart', handlePointerDown)
    document.addEventListener('keydown', handleEscape)

    return () => {
      document.removeEventListener('mousedown', handlePointerDown)
      document.removeEventListener('touchstart', handlePointerDown)
      document.removeEventListener('keydown', handleEscape)
    }
  }, [open])

  if (!Array.isArray(items) || items.length === 0) {
    return <Label className="text-sm font-medium">{label}</Label>
  }

  return (
    <div ref={containerRef} className="relative flex items-center gap-2">
      <Label className="text-sm font-medium">{label}</Label>
      <button
        type="button"
        className="inline-flex h-5 w-5 items-center justify-center rounded-full text-muted-foreground transition hover:text-foreground focus:outline-hidden focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2"
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={`${label} help`}
        onClick={() => setOpen((current) => !current)}
      >
        <CircleHelp className="h-4 w-4" />
      </button>
      {open ? (
        <div className="absolute left-0 top-full z-30 mt-2 w-72 rounded-md border border-border bg-background p-3 text-xs leading-relaxed text-muted-foreground shadow-md">
          <div className="space-y-1.5">
            {items.map((item) => (
              <div key={item.label}>
                <span className="font-medium text-foreground/80">{item.label}:</span>{' '}
                <span>{item.text}</span>
              </div>
            ))}
          </div>
        </div>
      ) : null}
    </div>
  )
}

// Text requests only: an ID request sends no title, so it has no title language
// to pick.
// TitleLanguagesField is the acceptance titles: the metadata titles a release
// name may match. It is a genuine multi-select, because acceptance genuinely
// takes several — the single language a query goes out under lives on the
// attempt that sends it.
function TitleLanguagesField({ languages, onChange, error }) {
  const selected = normalizeSearchTitleLanguages(languages)
  const available = remainingTitleLanguageOptions(selected)

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-3">
        <LabelWithHelp label="Accepted titles" items={ACCEPT_TITLES_HINT_ITEMS} />
        <DropdownMenu>
          <Tooltip>
            <TooltipTrigger asChild>
              <DropdownMenuTrigger asChild>
                <Button
                  type="button"
                  variant="outline"
                  size="icon"
                  className={`h-8 w-8 ${error ? 'border-destructive text-destructive' : ''}`}
                  disabled={available.length === 0}
                >
                  <Plus className="h-4 w-4" />
                </Button>
              </DropdownMenuTrigger>
            </TooltipTrigger>
            <TooltipContent>
              {available.length === 0 ? 'Every language is already accepted' : 'Accept another title'}
            </TooltipContent>
          </Tooltip>
          <DropdownMenuContent align="end" className="max-h-80 w-60 overflow-y-auto">
            {available.map((option) => (
              <DropdownMenuItem key={option.value || 'original'} onClick={() => onChange([...selected, option.value])}>
                {option.label}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <div className={`min-h-12 rounded-md border px-3 py-2 ${error ? 'border-destructive/60 bg-destructive/5' : 'border-border/60'} flex items-center`}>
        <div className="flex w-full flex-wrap items-center gap-2">
          {selected.length === 0 ? (
            <span className="text-xs text-muted-foreground">Falls back to each attempt&apos;s own language</span>
          ) : (
            selected.map((language) => (
              <Badge key={language || 'original'} variant="secondary" className="flex items-center gap-1 rounded-full px-3 py-1">
                <span>{titleLanguageLabel(language)}</span>
                <button
                  type="button"
                  className="text-muted-foreground transition hover:text-foreground"
                  aria-label={`Remove ${titleLanguageLabel(language)}`}
                  onClick={() => onChange(selected.filter((value) => value !== language))}
                >
                  <X className="h-3 w-3" />
                </button>
              </Badge>
            ))
          )}
        </div>
      </div>
      {error ? <p className="text-xs text-destructive">{error}</p> : null}
    </div>
  )
}

// ToggleRow is the two-state switch the Accept section is made of: a label with
// help on the left, an on/off select on the right, matching every other control
// in this dialog.
function ToggleRow({ label, items, value, onChange, onLabel = 'On', offLabel = 'Off', className }) {
  return (
    <div className="flex flex-col gap-3 min-[360px]:flex-row min-[360px]:items-center min-[360px]:gap-4">
      <div className="min-w-0 min-[360px]:flex-1">
        <LabelWithHelp label={label} items={items} />
      </div>
      <div className={className}>
        <Select
          
          value={value ? 'on' : 'off'}
          onChange={(event) => onChange(event.target.value === 'on')}
        >
          <option value="on">{onLabel}</option>
          <option value="off">{offLabel}</option>
        </Select>
      </div>
    </div>
  )
}

// AirDateGenresPicker limits an air-date attempt to series of some TMDB
// genres: daily shows are talk, news and reality, and asking a numbered drama
// or an anime by date only spends a request. No genre ticked runs it for every
// series.
function AirDateGenresPicker({ index, attempt, onChange }) {
  const selected = airDateGenres(attempt)
  const summary = selected.length === 0
    ? 'any genre'
    : selected.length <= 3 ? selected.map(genreLabel).join(', ') : `${selected.length} genres`
  const toggle = (id) => onChange(selected.includes(id) ? selected.filter((value) => value !== id) : [...selected, id])

  return (
    <DropdownMenu>
      <Tooltip>
        <TooltipTrigger asChild>
          <DropdownMenuTrigger asChild>
            <Button type="button" variant="outline" className="h-8 px-2 text-xs font-normal" aria-label={`Attempt ${index + 1} genres`}>
              {summary}
            </Button>
          </DropdownMenuTrigger>
        </TooltipTrigger>
        <TooltipContent>Runs only for dated episodes of series with one of these TMDB genres</TooltipContent>
      </Tooltip>
      <DropdownMenuContent align="start" className="max-h-80 w-60 overflow-y-auto">
        <DropdownMenuLabel>TMDB genres</DropdownMenuLabel>
        <DropdownMenuSeparator />
        {TV_GENRE_OPTIONS.map((option) => (
          <DropdownMenuCheckboxItem
            key={option.value}
            checked={selected.includes(option.value)}
            onCheckedChange={() => toggle(option.value)}
            onSelect={(event) => event.preventDefault()}
          >
            {option.label}
          </DropdownMenuCheckboxItem>
        ))}
        <DropdownMenuSeparator />
        <DropdownMenuItem onClick={() => onChange(undefined)}>Reset to Talk, News, Reality</DropdownMenuItem>
        <DropdownMenuItem onClick={() => onChange([])}>Any genre</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// AttemptRow is one question in the plan. Everything it needs is on the row —
// address, target, and for a title attempt the language it queries under and
// whether the year rides along — because that is exactly what gets dispatched.
function AttemptRow({ kind, index, attempt, onChange, onRemove, canRemove, duplicateOf = -1 }) {
  const address = normalizeAddress(attempt.address)
  const target = normalizeTarget(attempt.target)
  const isTitle = address === ADDRESS_TITLE
  const isSeries = isSeriesKind(kind)
  const update = (patch) => {
    const next = { ...attempt, ...patch }
    // The absolute number is how anime is named, and an id request cannot ask
    // under it — the option is disabled for id, so a row switched to id lands
    // on the episode rather than keeping a target the executor would drop.
    if (normalizeAddress(next.address) === ADDRESS_ID && normalizeTarget(next.target) === TARGET_ABSOLUTE) {
      next.target = TARGET_EPISODE
    }
    onChange(normalizeAttempt(next, kind))
  }

  return (
    <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
      <span className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-muted text-xs font-semibold text-muted-foreground">
        {index + 1}
      </span>
      <Select
        size="sm"
        value={address}
        onChange={(event) => update({ address: event.target.value })}
        aria-label={`Attempt ${index + 1} address`}
      >
        {ADDRESS_OPTIONS.map((option) => (
          <option key={option.value} value={option.value}>{option.label}</option>
        ))}
      </Select>
      {isSeries ? (
        <Select
          size="sm"
          value={target}
          onChange={(event) => update({ target: event.target.value })}
          aria-label={`Attempt ${index + 1} target`}
        >
          {TARGET_OPTIONS.map((option) => (
            <option key={option.value} value={option.value} disabled={option.value === TARGET_ABSOLUTE && !isTitle}>
              {option.label}
            </option>
          ))}
        </Select>
      ) : null}
      {isTitle ? (
        <Select
          size="sm"
          value={normalizeSearchTitleLanguage(attempt.title ?? '')}
          onChange={(event) => update({ title: event.target.value })}
          aria-label={`Attempt ${index + 1} title language`}
        >
          {TITLE_LANGUAGE_OPTIONS.map((option) => (
            <option key={option.value || 'original'} value={option.value}>{option.label}</option>
          ))}
        </Select>
      ) : null}
      {isTitle ? (
        <Button
          type="button"
          variant={attempt.year ? 'secondary' : 'outline'}
          className="h-8 px-2 text-xs font-normal"
          onClick={() => update({ year: !attempt.year })}
        >
          {attempt.year ? '+ year' : 'no year'}
        </Button>
      ) : null}
      {isSeries && target === TARGET_ABSOLUTE ? (
        <Badge variant="outline" className="rounded-full px-2 py-0 text-[11px] font-normal text-muted-foreground">anime only</Badge>
      ) : null}
      {isSeries && target === TARGET_AIR_DATE ? (
        <AirDateGenresPicker index={index} attempt={attempt} onChange={(genres) => update({ genres })} />
      ) : null}
      {duplicateOf >= 0 ? (
        <Tooltip>
          <TooltipTrigger asChild>
            <Badge variant="outline" className="rounded-full border-destructive/50 px-2 py-0 text-[11px] font-normal text-destructive">
              same as #{duplicateOf + 1}
            </Badge>
          </TooltipTrigger>
          <TooltipContent>
            This row asks exactly what attempt {duplicateOf + 1} asks. Change or remove it — the same question twice is a wasted round trip, not a fallback.
          </TooltipContent>
        </Tooltip>
      ) : null}
      <Tooltip>
        <TooltipTrigger asChild>
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="ml-auto h-8 w-8 text-muted-foreground hover:text-destructive"
            onClick={onRemove}
            disabled={!canRemove}
            aria-label={`Remove attempt ${index + 1}`}
          >
            <Trash2 className="h-4 w-4" />
          </Button>
        </TooltipTrigger>
        <TooltipContent>{canRemove ? 'Remove attempt' : 'A request needs at least one attempt'}</TooltipContent>
      </Tooltip>
    </div>
  )
}

// AttemptChain is the plan read back as one line — what the request will
// actually ask, in the order it will ask it. It is the answer to the question
// the old two-dropdown form could not answer: what does this run?
function AttemptChain({ kind, attempts, order, seasonCompleted = false }) {
  const chain = attemptsInRunOrder(attempts, order, kind, seasonCompleted)
  if (chain.length === 0) return null
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
      {chain.map((attempt, index) => (
        <span key={attemptKey(attempt, index)} className="flex items-center gap-1.5">
          {index > 0 ? <ArrowRight className="h-3 w-3 shrink-0 opacity-60" /> : null}
          <span className="rounded-full border border-border px-2 py-0.5">{attemptLabel(attempt, kind)}</span>
        </span>
      ))}
    </div>
  )
}

// Exported for the Search plans page, which edits a plan inline, and for the
// editor tests, which drive the attempt rows directly. showName=false drops the
// Name row for a host that edits the name elsewhere (the page's title input).
export function QueryDraftFields({ kind, draft, setDraft, editing = false, fieldErrors = {}, showName = true }) {
  const isSeries = isSeriesKind(kind)
  const attempts = settleAttempts(draft.attempts, kind)
  const duplicates = duplicateAttemptSources(attempts, kind)
  const accept = normalizeAccept(kind, draft.accept)
  const stop = normalizeStop(draft.stop)
  const order = normalizeOrder(draft.order)
  const minHits = normalizeMinHits(stop, draft.min_hits)

  const update = (patch) => setDraft((current) => ({ ...current, ...patch }))
  const setAttempts = (next) => update({ attempts: next })
  const updateAccept = (patch) => update({ accept: { ...accept, ...patch } })

  const fieldClass = (key) => fieldErrors[key] ? "border-destructive focus-visible:ring-destructive" : ""
  const rowClass = "space-y-3"
  const inlineRowClass = "flex flex-col gap-3 min-[360px]:flex-row min-[360px]:items-center min-[360px]:gap-4"
  const inlineLabelClass = "min-w-0 min-[360px]:flex-1"
  const controlBaseClass = "w-full min-[360px]:ml-auto min-[360px]:shrink-0"
  const controlWideClass = `${controlBaseClass} min-[360px]:w-56`
  const controlMediumClass = `${controlBaseClass} min-[360px]:w-52`
  const controlNarrowClass = `${controlBaseClass} min-[360px]:w-36`
  const sectionCardClass = "rounded-lg border border-border/60 bg-background/80"
  const attemptsError = fieldErrors.attempts

  return (
    <div className="space-y-5">
      {showName ? (
        <div className={`${sectionCardClass} p-3`}>
          <div className={rowClass}>
            <div className={inlineRowClass}>
              <div className={inlineLabelClass}>
                <Label className="text-sm font-medium">Name</Label>
              </div>
              <div className={controlWideClass}>
                <Input className={`h-9 ${fieldClass('name')}`} value={draft.name || ''} onChange={(event) => update({ name: event.target.value })} placeholder={kind === 'movie' ? 'MovieQuery01' : 'TVQuery01'} disabled={editing} />
              </div>
            </div>
          </div>
        </div>
      ) : null}

      <div className={sectionCardClass}>
        <div className="space-y-3 p-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <LabelWithHelp label="Attempts" items={ATTEMPTS_HINT_ITEMS} />
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button type="button" variant="outline" className="h-8 gap-1.5 px-2 text-xs font-normal">
                  <Sparkles className="h-3.5 w-3.5" />
                  Preset
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-72">
                {planPresets(kind).map((preset) => (
                  <DropdownMenuItem
                    key={preset.id}
                    className="flex flex-col items-start gap-0.5"
                    onClick={() => update(presetPlan(kind, preset.id))}
                  >
                    <span className="font-medium">{preset.label}</span>
                    <span className="text-xs text-muted-foreground">{preset.description}</span>
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>

          <div className="space-y-2">
            <SortableList
              ids={attempts.map((attempt, index) => attemptKey(attempt, index))}
              onMove={(from, to) => setAttempts(moveItem(attempts, from, to))}
              disabled={attempts.length < 2}
            >
              {attempts.map((attempt, index) => (
                <SortableRow
                  key={attemptKey(attempt, index)}
                  id={attemptKey(attempt, index)}
                  disabled={attempts.length < 2}
                  className="mb-2 bg-background/60"
                >
                  <AttemptRow
                    kind={kind}
                    index={index}
                    attempt={attempt}
                    duplicateOf={duplicates.has(index) ? duplicates.get(index) : -1}
                    canRemove={attempts.length > 1}
                    onChange={(next) => setAttempts(attempts.map((current, at) => (at === index ? next : current)))}
                    onRemove={() => setAttempts(attempts.filter((_, at) => at !== index))}
                  />
                </SortableRow>
              ))}
            </SortableList>
            {attempts.length === 0 ? (
              <p className={`text-sm ${attemptsError ? 'text-destructive' : 'text-muted-foreground'}`}>
                No attempts yet — this request would ask nothing.
              </p>
            ) : null}
            <Button
              type="button"
              variant="outline"
              className="h-8 w-full gap-1.5 border-dashed text-xs font-normal"
              onClick={() => setAttempts([...attempts, nextAttempt(attempts, kind)])}
            >
              <Plus className="h-3.5 w-3.5" />
              Add attempt
            </Button>
            {attemptsError ? <p className="text-xs text-destructive">{attemptsError}</p> : null}
          </div>
        </div>

        <div className="relative p-3">
          <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
          <div className={rowClass}>
            <div className={inlineRowClass}>
              <div className={inlineLabelClass}>
                <LabelWithHelp label="When to stop" items={STOP_HINT_ITEMS} />
              </div>
              <div className={controlMediumClass}>
                <Select
                  className={fieldClass('stop')}
                  value={stop}
                  onChange={(event) => {
                    // Switching to a threshold rule starts from the default
                    // threshold rather than the zero the other rules carry.
                    const nextStop = event.target.value
                    update({ stop: nextStop, min_hits: normalizeMinHits(nextStop, draft.min_hits) })
                  }}
                >
                  {STOP_OPTIONS.map((option) => (
                    <option key={option.value} value={option.value}>{option.label}</option>
                  ))}
                </Select>
              </div>
            </div>
          </div>
        </div>

        {stop === STOP_ENOUGH_HITS ? (
          <div className="relative p-3">
            <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
            <div className={rowClass}>
              <div className={inlineRowClass}>
                <div className={inlineLabelClass}>
                  <LabelWithHelp label="Minimum hits" items={MIN_HITS_HINT_ITEMS} />
                </div>
                <div className={controlNarrowClass}>
                  <Input
                    type="number"
                    min={1}
                    step={1}
                    className={`h-9 ${fieldClass('min_hits')}`}
                    value={draft.min_hits ?? ''}
                    onChange={(event) => update({ min_hits: event.target.value === '' ? '' : Number(event.target.value) })}
                  />
                </div>
              </div>
              {fieldErrors.min_hits ? <p className="text-xs text-destructive">{fieldErrors.min_hits}</p> : null}
            </div>
          </div>
        ) : null}

        {isSeries ? (
          <div className="relative p-3">
            <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
            <div className={rowClass}>
              <div className={inlineRowClass}>
                <div className={inlineLabelClass}>
                  <LabelWithHelp label="Ordering" items={ORDER_HINT_ITEMS} />
                </div>
                <div className={controlWideClass}>
                  <Select
                    className={fieldClass('order')}
                    value={order}
                    onChange={(event) => update({ order: event.target.value })}
                  >
                    {ORDER_OPTIONS.map((option) => (
                      <option key={option.value} value={option.value}>{option.label}</option>
                    ))}
                  </Select>
                </div>
              </div>
            </div>
          </div>
        ) : null}

        {attempts.length > 0 ? (
          <div className="relative space-y-2 p-3">
            <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
            <p className="text-xs font-medium text-muted-foreground">
              {stop === STOP_ALL
                ? 'This request asks all of'
                : stop === STOP_ENOUGH_HITS
                  ? `This request asks, until ${minHits} distinct releases have answered`
                  : 'This request asks, until something answers'}
            </p>
            <AttemptChain kind={kind} attempts={attempts} order={order} />
            {isSeries && order === ORDER_ADAPTIVE_SEASON ? (
              <div className="space-y-1.5 pt-1">
                <p className="text-xs font-medium text-muted-foreground">Once the season has finished airing</p>
                <AttemptChain kind={kind} attempts={attempts} order={order} seasonCompleted />
              </div>
            ) : null}
          </div>
        ) : null}
      </div>

      <div className={sectionCardClass}>
        <div className="p-3">
          <TitleLanguagesField
            languages={accept.titles}
            onChange={(next) => updateAccept({ titles: normalizeSearchTitleLanguages(next) })}
            error={fieldErrors['accept.titles']}
          />
        </div>
        <div className="relative p-3">
          <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
          <ToggleRow
            label="Year must match"
            items={ACCEPT_YEAR_HINT_ITEMS}
            value={accept.year}
            onChange={(value) => updateAccept({ year: value })}
            onLabel="Must match"
            offLabel="Ignored"
            className={controlMediumClass}
          />
        </div>
        {isSeries ? (
          <div className="relative p-3">
            <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
            <ToggleRow
              label="Season packs"
              items={ACCEPT_PACKS_HINT_ITEMS}
              value={accept.packs}
              onChange={(value) => updateAccept({ packs: value })}
              onLabel="Accepted"
              offLabel="Rejected"
              className={controlMediumClass}
            />
          </div>
        ) : null}
      </div>

      <div className={sectionCardClass}>
        <div className="p-3">
          <div className={rowClass}>
            <div className={inlineRowClass}>
              <div className={inlineLabelClass}>
                <LabelWithHelp label="Limit" items={SEARCH_LIMIT_HINT_ITEMS} />
              </div>
              <div className={controlNarrowClass}>
                <Input
                  type="number"
                  min={0}
                  max={5000}
                  placeholder="Max"
                  className={`h-9 ${fieldClass('search_result_limit')}`}
                  value={Number(draft.search_result_limit || 0) === 0 ? '' : draft.search_result_limit}
                  onChange={(event) => update({ search_result_limit: event.target.value === '' ? 0 : Number(event.target.value) })}
                />
              </div>
            </div>
          </div>
        </div>
        <div className="relative p-3">
          <div className="absolute left-3 right-3 top-0 border-t border-border/60" />
          <div className={rowClass}>
            <div className={inlineRowClass}>
              <div className={inlineLabelClass}>
                <LabelWithHelp label="Categories" items={CATEGORIES_HINT_ITEMS} />
              </div>
              <div className={controlMediumClass}>
                <Input
                  className={`h-9 ${fieldClass('categories')}`}
                  value={draft.categories ?? ''}
                  onChange={(event) => update({ categories: event.target.value })}
                  placeholder="From indexer caps"
                />
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
