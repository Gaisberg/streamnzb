# StreamNZB design system

How the web UI should look and feel. Read it before adding or restyling a
component. Code conventions (where files go, how settings save) are in the
`streamnzb-dev` skill; this file covers only appearance.

The system is **Obsidian**: a near-black, dense operator console with one
coral accent. It borrows its discipline from mature product UIs (Linear,
Raycast, Vercel): a strict 4px grid, a short type scale, depth from a surface
ladder and hairlines rather than shadows, and colour spent only where it means
something.

Tokens live in `frontend/src/index.css`; presets in `frontend/src/lib/themes.js`.

---

## 1. Principles

1. **Density with rhythm.** This is a tool people scan, not a landing page.
   Keep it compact, but every gap comes from the scale in §3, so dense still reads
   as ordered.
2. **One accent, spent deliberately.** Coral (`primary`) marks the one primary
   action in a view, the focus ring, the active nav item and the first chart
   series. It is never decoration.
3. **Depth from surfaces, not shadows.** Background → card → popover gets
   lighter one step at a time, with a 1px `border` hairline. Shadows only lift
   things that float above the page (§6).
4. **Colour carries state, and state has one colour.** Green/amber/red mean
   ok/degraded/blocked everywhere, from one source (§5).
5. **Tokens, never literals.** No hex values, no `text-[11px]`, no
   `rounded-[4px]`. If the scale lacks a value, the design is wrong, or the
   scale needs a deliberate addition here.

## 2. Colour

Always use semantic tokens (`bg-card`, `text-muted-foreground`, `border`,
`ring`), never palette classes like `bg-zinc-900`, so every preset works
unchanged.

| Token | Role |
|---|---|
| `background` | page canvas (level 0) |
| `card` | cards, panels, list containers (level 1) |
| `secondary` / `accent` | hover rows, selected segments, inputs on cards (level 2) |
| `popover` | menus, popovers, dialogs (level 3, floats) |
| `border` / `input` | hairlines and control outlines |
| `foreground` | primary text |
| `muted-foreground` | secondary text, labels, hints, units |
| `primary` | the accent (§1.2) |
| `destructive` | destructive actions, errors, blocked state |
| `success` / `warning` / `info` | state only (§5) |
| `chart-1…5` | data series, in order; never chrome |

**Text contrast:** body text is `foreground`; anything supporting is
`muted-foreground`. Don't invent mid-greys with opacity (`text-foreground/70`);
there are two text levels.

**Presets** (OLED, Nord, Dracula, …) override tokens only. A component that
looks right only in Obsidian is using a literal somewhere.

## 3. Spacing

4px base unit. Layout uses **only** these Tailwind steps:

| Step | px | Use |
|---|---|---|
| `1` | 4 | icon ↔ text inside a chip or badge |
| `2` | 8 | between inline siblings: buttons in a row, icon ↔ label |
| `3` | 12 | dense row padding (list rows, table cells); small card grids |
| `4` | 16 | card padding (mobile); between fields in a form; card-grid gutter |
| `6` | 24 | card padding (`sm:` and up); between sections / cards on a page |
| `8` | 32 | empty-state and onboarding padding only |

Half steps (`0.5`, `1.5`, `2.5`, `3.5`) are allowed **only inside a control's
own anatomy**: a button's padding, a badge, a field's label → input gap (the
shadcn `space-y-1.5` in a form item). They never appear in page or card layout.

**Vertical rhythm, from big to small:**

- Page: `App.jsx` owns outer padding and the page gap (`gap-4`, `md:gap-6`). A
  page adds none of its own.
- Between sections/cards: `space-y-6` (that's what `SettingsColumn` does).
- Between fields or rows inside a card: `space-y-4`.
- Inside one field (label, control, hint): `space-y-1.5`.

Use `gap-*` on flex/grid, `space-y-*` for simple stacks. Don't fix spacing with
`mt-*` on one child; fix the parent's gap.

## 4. Typography

Inter for everything. The header has no visible title: the rail marks the
section and the tabs mark the page.

| Role | Classes | px |
|---|---|---|
| Card title | `text-base font-semibold tracking-tight` | 16 |
| Body, controls | `text-sm` | 14 |
| Supporting, hints, table meta | `text-xs text-muted-foreground` | 12 |
| Eyebrow / stat label | `eyebrow` (utility in `index.css`) | 12 |
| Stat value | `text-2xl font-semibold tabular-nums` | 24 |
| Code, ids, paths | `font-mono text-xs` | 12 |

- **12px is the floor.** Nothing in the UI is smaller. Where space is short,
  cut words, not font size.
- **Weights: 400, 500, 600.** `font-medium` for labels and emphasis,
  `font-semibold` for titles and values. No `font-bold`.
- **Numbers that change or line up** (speeds, counts, sizes, durations) use
  `tabular-nums`, so values don't jitter while updating.
- Sentence case everywhere except the eyebrow style. No title case in buttons.

## 5. Status and state

State has its own tokens, retuned by every preset (darker in light mode for
contrast, lighter on dark themes):

| Tone | Token | Text | Tint (callouts, chips) | Solid (badges) |
|---|---|---|---|---|
| ok | `success` | `text-success` | `border-success/30 bg-success/10` | `bg-success text-success-foreground` |
| degraded / warning | `warning` | `text-warning` | `border-warning/30 bg-warning/10` | `bg-warning text-warning-foreground` |
| informational | `info` | `text-info` | `border-info/30 bg-info/10` | `bg-info text-info-foreground` |
| blocked / error | `destructive` | `text-destructive` | `border-destructive/30 bg-destructive/10` | `bg-destructive text-destructive-foreground` |
| disabled / unknown | — | `text-muted-foreground` | `bg-muted` | `bg-muted-foreground/40` |

Indexer and provider dots get their tone from `componentStatus`
(`lib/health`) → `StatusDot`. No palette classes (`text-green-500`,
`bg-amber-50`) and no `dark:` colour pairs: the token already adapts.

The one categorical exception is the per-source catalog badge
(`sourceBadgeClass` in `MetadataPage.jsx`), which gives each source an
identity hue; it isn't state.

Colour is never the only cue: pair it with a word or an icon.

## 6. Shape and depth

**Radius** (`--radius` = 8px):

| Class | px | Use |
|---|---|---|
| `rounded-sm` | 4 | badges, keycaps, small chips |
| `rounded-md` | 6 | buttons, inputs, selects, menu items, list rows |
| `rounded-lg` | 8 | cards, panels, dialogs, popovers |
| `rounded-full` | — | status dots, avatars, toggles, pill filters |

Nothing else: no `rounded-xl`/`2xl`, no arbitrary radii. Nested shapes step
down (a `rounded-md` row inside a `rounded-lg` card).

**Elevation:**

| Level | Surface | Edge | Shadow |
|---|---|---|---|
| 0 page | `background` | — | none |
| 1 card | `card` | `border` | none |
| 2 inset / hover | `secondary` or `accent` | `border` if separate | none |
| 3 floating (menu, popover, toast) | `popover` | `border` | `shadow-md` |
| 4 modal | `popover` | `border` | `shadow-lg` + backdrop |

Cards don't cast shadows: on a dark canvas they read as smudges. Hover changes
surface (`hover:bg-accent`), not shadow.

## 7. Controls

One height scale, so controls on the same row line up:

| Size | Height | Use |
|---|---|---|
| default | `h-9` (36) | forms, toolbars, dialogs |
| `sm` | `h-8` (32) | dense rows, table actions, inline filters |

Don't pass `h-*`/`w-*` to a `Button`, `Input` or `Select` to resize it; pick
the size. Inputs that carry an icon add only padding (`pl-8`, `pr-10`).
| `icon` / `icon-sm` | `size-9` / `size-8` | matches its row |

Buttons, inputs and selects in one row all use the same size. Per view, at
most **one** `default`-variant (coral) button; the rest are `outline`,
`secondary` or `ghost`. Destructive actions use `destructive` and sit
apart from the primary action.

Icons: Lucide, `size-4` in controls and text, `size-3.5` in `sm` controls and
badges, `size-5` only for empty-state or page-level glyphs. Icons inherit text
colour.

## 8. Patterns

- **Card**: `Card` / `CardHeader` / `CardContent`; don't restyle its padding.
  Want something denser? That's a list, not a card.
- **List of rows**: one `card` container, rows `px-3 py-2.5` (control
  anatomy) divided by `divide-y divide-border`, hover `bg-accent/50`. Not a
  stack of separate mini-cards.
- **Stat tile**: eyebrow label above value, value in the stat style, optional
  `text-xs` delta or unit after it. Tiles in a grid share `gap-4`.
- **Settings row**: `SettingRow` / `FormSettingRow`, or `SETTING_ROW_GRID`
  (`lib/settingsLayout.js`) for a hand-built row. Label and description on the
  left, the control filling a fixed 18rem column on the right, centred on
  them; stacked on phones. Controls take the column's width rather than
  sizing themselves. Settings pages sit in a centred `max-w-3xl` column.
- **Dashboard**: fits one screen from `lg` up (`lg:h-[calc(100svh-5.875rem)]`:
  header plus page padding): KPI row, Network activity across the full width,
  then providers, indexers and download client side by side. The two rows
  share the height and long lists scroll inside their own card; phones stack
  and scroll the page.
- **Empty state**: centred in its container, `py-8`, one muted `size-5`
  icon, one `text-sm` sentence, optionally one action.
- **Loading**: `Skeleton` with the shape of the content it replaces; no
  spinners inside cards.
- **Toasts**: the shared `useStatusToast`; anchored with `bottom-toast`.

## 9. Motion

`transition-colors` on interactive surfaces, 150ms. Popovers and dialogs use
the Radix/`tailwindcss-animate` fades already in `ui/`. No movement on hover
(no `scale`, no `translate`). Respect `motion-reduce:`.

## 10. Known drift

The pass on 2026-12-16 brought the UI in line with this file: one control
height scale, no text under 12px, the `eyebrow` utility, state tokens instead
of palette colours, four radii, no card shadows, no `font-bold`, spacing
snapped to the grid. Left as is, on purpose:

| Where | Why |
|---|---|
| `SiteHeader` `lg:px-5` | the header's inner items carry their own padding; together they line up with the page's `lg:px-6` |
| `gap-1.5`, `space-y-1.5`, `space-y-0.5` | inside a field, a title + subtitle pair or icon + label: control anatomy (§3) |
| hand-rolled bordered panels at `p-3` | dense rows and inline panels (§3 step 3), not cards |

Add a row here when a new exception is deliberate, so the next reader doesn't
"fix" it.
