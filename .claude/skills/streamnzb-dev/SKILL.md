---
name: streamnzb-dev
description: StreamNZB development workflow — build/verify, package layering, concurrency rules, shared helpers, frontend conventions, docs and commit rules for the Go backend + React frontend. Use when writing, changing, testing, building or debugging code in this repository — adding a setting, env var, API endpoint, DB column, indexer, metadata provider or Settings UI — or preparing a commit or pull request.
---

# StreamNZB Development

Shared with every contributor (human summary: [`CONTRIBUTING.md`](../../../CONTRIBUTING.md)).
Load the reference files only when the task touches them:

| File | Read when |
|---|---|
| [`references/recipes.md`](references/recipes.md) | adding a setting, env-only knob, API endpoint, DB column, or docs page |
| [`references/rar.md`](references/rar.md) | changing `pkg/media/rar`, `pkg/media/unpack`, or the scanner that reads archives |

**Intended behavior is documented in `docs/`, not here.** Before changing a feature, read its page; it's the spec the change must keep (or update in the same diff). This skill only adds what the docs leave out: code structure, invariants and process.

| Area | Docs page | Code |
|---|---|---|
| Stream model, profiles, sessions | `stream-model.md` | `pkg/session`, `pkg/playback`, `pkg/auth` |
| Search requests, query building | `search-queries.md`, `obfuscated-releases.md` | `pkg/search`, `pkg/search/query` |
| Filters, ranking, rules, result formats | `filters.md`, `rules.md`, `result-formatting.md` | `pkg/search/{triage,rules,ranking}`, stremio formatting |
| Providers, health, speed test, NNTP proxy | `providers.md`, `component-health.md`, `speed-test.md`, `nntp-proxy.md` | `pkg/usenet/*` |
| Indexers, Easynews | `component-health.md`, `easynews.md` | `pkg/indexer/*` |
| Metadata, catalogs, parental caps, scrobbling | `metadata.md` | `pkg/services/metadata/*`, `pkg/server/stremio` |
| Config, env vars, flags | `configuration.md` | `pkg/core/{config,env}` |
| Database backends | `database.md` | `pkg/core/persistence` |
| Newznab / Jellyfin / AIOStreams / AvailNZB / HA | `newznab.md`, `jellyfin.md`, `aiostreams.md`, `availnzb.md`, `home-assistant.md`, `integrations.md` | `pkg/server/*`, `pkg/services/availnzb` |

If the docs and the code disagree, say so; don't silently pick one.

Reviewing a change? Use the **`streamnzb-review`** skill (`.claude/skills/streamnzb-review/`), which checks a diff against everything below.

**Stack:** Go 1.26+ (`pkg/`, entrypoint `cmd/streamnzb`) · React + Vite + Tailwind v4 + Radix/shadcn + Lucide (`frontend/`) · frontend build embedded from `pkg/server/web/static` · SQLite (default) or Postgres via `pkg/core/persistence`.

---

## 1. Verify

**The final check is always `bash build.sh`** (`build.bat` on Windows without Bash). It runs: `go fmt` → `go vet` → `go test ./...` → ESLint → Vitest → Vite build → copies the assets → `go build`. A change counts as verified only when it prints `Build Complete!`. CI also runs `go test -race ./...`, and a PR needs every CI job green.

**While iterating**, use the fastest command that covers the change, and save `build.sh` for the end:

- Go-only change: `go vet ./pkg/<area>/... && go test ./pkg/<area>/...` (one test: `-run TestName -v`)
- Frontend-only change: in `frontend/`, `npm run lint && npx vitest run <file>`
- Package or import change: `go test ./pkg/ -run TestPackageLayering` (see §2)
- Postgres persistence: `STREAMNZB_TEST_POSTGRES_DSN=postgres://... go test ./pkg/core/persistence/` (uses SQLite when unset)
- `-race` needs cgo, which the dev machine lacks. Write concurrent code with mutex/atomic discipline and rely on CI; CONTRIBUTING.md has the Docker command for reproducing a CI race locally.

**Verification stops at the build script.** Don't start the server, the Vite dev server or a browser to "check" a change unless the user asks; say what to look for instead. For playback and streaming problems, read `streamnzb.log`.

Dev builds run without an embedded ffprobe and fall back to one on PATH or the auto-downloader. Release builds use `-tags embedffprobe` after `go run ./tools/fetch-ffprobe`, and the binaries in `pkg/media/ffprobe/bin/` are never committed.

---

## 2. Architecture — where code belongs

Packages sit in tiers. **A package may import its own tier or lower, never higher.** `pkg/architecture_test.go` (`TestPackageLayering`) enforces this from a tier table, so the diagram below is the table, drawn:

```
6 cmd/streamnzb                         composition root: flags, config load, wiring, ListenAndServe
5 pkg/server/{api,stremio,jellyfin,newznab,nfs,sabnzbd,web}     HTTP only — parse request, call a service, format response
4 pkg/initialization  pkg/core/app      build services from config; reload scope on config change
3 pkg/session  pkg/playback  pkg/search  pkg/search/query  pkg/auth  pkg/services/availnzb
                                        orchestration + domain logic
2 pkg/media/{loader,unpack}             segment fetching and archive plans over the usenet adapters
  pkg/search/{triage,rules,ranking}     pure release scoring — no IO
1 pkg/usenet/{nntp,nntp/proxy,pool,speedtest,validation}  pkg/indexer{,/newznab,/easynews}
  pkg/services/{metadata/*,subtitles}  pkg/media/ffprobe   one external system each
0 pkg/core/{config,env,health,httpx,language,logger,metrics,paths,persistence}  pkg/release
  pkg/search/{parser,diag}  pkg/media/{decode,ebml,fileutil,nzb,par2,rar,seek}
  pkg/indexer/httpproxy  pkg/services/useragent  pkg/services/metadata/certification
                                        primitives: parsing, formats, config, storage, logging
```

The directory doesn't always match the tier: `search/parser` and `search/diag` are tier-0 utilities that `media` and `indexer` use, and `media/{nzb,decode,rar,par2}` are formats that `usenet` reads.

**How the diagram stays useful.** It describes the code as it is, but it shouldn't just bend to fit whatever gets written:

- **A new package fails the test** until it's given a tier, so every placement is a deliberate decision. Add it to the diagram in the same diff.
- **An upward import fails the test.** Fix it by moving the logic down, or by passing the dependency in as an interface or callback (the way `playback.Service` gets its config). Raising the importing package's tier is a design change: propose it, don't do it quietly.
- **Known compromises are listed in the test's `debt` and `misplaced` tables, and the lists may only shrink.** The test fails once a debt has been paid, so the entry gets removed. Current debt:
  - `search/query → session`: needed only for the `AvailReportMeta` value type
  - `services/availnzb → session`: the reporter takes `*session.Session`
  - `server/{api,jellyfin,sabnzbd} → server/stremio`: catalog, meta, playback and library-ingest logic lives in the Stremio server
  - `pkg/core/app`: it's composition, but it sits under `core`

  Don't add to these lists to get a change through. If paying off a debt is in scope, do it.

**Where new logic goes.** The handler layer isn't the default:

| Adding… | Goes in |
|---|---|
| Opening/probing/validating a playback stream, failover | `pkg/playback` |
| Metadata + season/episode → query strings or validation profiles | `pkg/search/query` (no network calls; may use client DTO types) |
| Running searches, validating results | `pkg/search` |
| Scoring/filtering releases | `pkg/search/{triage,rules,ranking}` |
| Session lifecycle, eviction, stream leases | `pkg/session` |
| Talking to an indexer | `pkg/indexer/<backend>`, embedding `indexer.ClientCore` |
| Talking to a metadata provider | `pkg/services/metadata/<provider>`, caching through `metacache` |
| Looking up external subtitles (Stremio subtitle add-ons) | `pkg/services/subtitles`; the Stremio handler only authorizes and formats |
| Archive plans, stream mapping | `pkg/media/unpack` |
| RAR headers/volumes/stored data | `pkg/media/rar` (ours, BSD from nwaples; it does not decompress and must not learn to) |
| Segment fetching, read-ahead, zero-fill policy | `pkg/media/loader` |
| Provider benchmarking | `pkg/usenet/speedtest` |
| Wiring a service from config, reload scope | `pkg/initialization`, `pkg/core/app` |
| Request parsing, auth, response shaping | `pkg/server/*` |
| A new client-facing protocol | its own `pkg/server/<protocol>`, translating to the same services |

A handler should read as: resolve the inputs → call one service → format the result. A handler that downloads, STATs, decodes or retries is doing another layer's job.

**Deliberate boundaries:**

- `media/loader` never imports `media/unpack`. The loader owns fetch policy (`fetchpolicy.go`: `ErrTooManyZeroFills`, `PlaybackReadAheadSegments`, `WithSkipGapProbing`). Unpack reaches loader files only through the `UnpackableFile` interface it defines, plus optional capability interfaces discovered by type assertion.
- Playback segment fetching goes only through `usenet/pool`. `nntp.ClientPool` is used directly only for wiring (initialization, app, api) and by the NNTP proxy, the validation checker and the speed tester. A benchmark has to bypass caching, singleflight, provider racing and the 430 cooloff, or it ends up measuring those.

**Key abstractions:**

- `indexer.Indexer` (`Search`/`Ping`/`DownloadNZB`/`Name`/`GetUsage`) is composed as client → `CachedIndexer` → `Aggregator`. Per-client bookkeeping lives in `indexer.ClientCore`: embed it, never re-implement it.
- `unpack.Blueprint` is the cached plan for reaching media inside a release (rar, 7z, direct and failed implementations). Never pass one around as `interface{}`.
- `nntp.IsArticleNotFound(err)` is the one way to detect a 430. Never match on the string `"430"`.
- `playback.Service` is driven by the server through narrow callbacks, so config hot-reload and once-guards stay in the server.

**Concurrency:**

- Lock order is always `Manager.mu` → `Session.mu`. Never invert it.
- Never hold a lock across IO. Detach the resource under the lock and act on it outside (see `Session.closeWithLogging`, `acquirePlaybackStream`).
- `Session` state is private. Read it through the locked accessors (`NZB()`, `Files()`, `Blueprint()`, `Release()`), snapshot the value into a local before dereferencing it, and never re-fetch after a nil check.
- State shared by a parent and its derived views gets its own lock inside the shared struct (`articleStatsRegistry`, `leaseRegistry`, shared by `pool.Pool` and every `Subset`). `Subset()` is rebuilt per request, so per-stream state belongs in a registry keyed by lease.
- Never return a pooled NNTP client while goroutines still hold commands on it. Drain it first, or `discard()` it instead of calling `release()`.

**Persistence:** the schema in `schema.go` is dialect-neutral DDL using type tokens (`{ID}`/`{INT}`/`{REAL}`/`{BLOB}`/`{TEXT}`). Changes go through idempotent migrations (`addedColumns`, `migratedIndexes`). Stores hold a `*connRef`, which rebinds `?` per dialect, so write portable SQL only.

---

## 3. Design principles

- **Client codec responsibility:** never reorder, hide or gate streams by client User-Agent to work around codecs (HEVC 10-bit, Dolby Vision, …). Expose capability metadata the same way to every client, and let the device decide what it can play.
- **Validation is layered:** article existence → STAT sweeps; archive structure → RAR scan/blueprint; decodability → ffprobe; sustained playability → playback itself, with failover as the backstop. Use the layer that answers the question; don't probe existence with a decoder.
- **Fail open on inconclusive checks:** only definitive evidence (430 on every provider, corrupt data) may poison a release or slot. Transient errors (timeouts, cancellations) never blacklist anything.
  - **The one deliberate exception is parental rating caps, which fail closed:** an unknown certification is blocked. Don't "fix" that to fail open.
- **Benign-disconnect noise:** intentional teardown errors (`context canceled`, `use of closed network connection`) log at Trace via `nntp.IsBenignDisconnect`. Real failures (430, protocol errors) stay at Debug or above.
- **Settings vs ops knobs:**
  - A deployment or tuning knob (file paths, log aggregation, how the process runs) is a CLI flag plus an env accessor in `pkg/core/env`, with no `Config` field and no UI.
  - An endpoint that another application connects to (Newznab, NNTP proxy, …) gets a card on Settings → Integrations, and env overrides still win.
  - Everything else a regular user would set is a `Config` field with UI. See `references/recipes.md`.
- **Informational config fields** (for example `SubscriptionExpiresAt`) must not trigger a runtime rebuild. Strip them in `config.Runtime*` before the reload comparison in `app.ConfigChanged`.
- **`nil` vs `[]` can be meaningful in config JSON** (`metadata_profiles`, profile/metadata `catalogs`): `nil` means "never configured", `[]` means "the user removed them all". Those fields must not be `omitempty` (`TestEnabledCatalogDefsNilVersusEmpty`).

**Metadata code invariants** (behavior is in `docs/metadata.md`):

- **Catalog ids in `pkg/server/stremio/catalog_registry.go` are stable config keys.** Renaming one orphans users' saved toggles.
- **`/meta/` and `/catalog/` must appear in both** the `isStremioRoute` list and the dispatch chain in `handlers_request.go` (`TestStremioRouteListIncludesMetaAndCatalog`).
- **Anime video ids stay season-less** (`kitsu:<id>:<ep>`); tt/tmdb series use `<id>:<s>:<e>`.
- **Display language is a per-call parameter** on the shared TMDB/TVDB clients; never add a setter, which would be a data race. An empty language stays parameter-free, so default cache keys stay stable.
- **Metadata clients cache through `metacache`** (the `metadata_cache` table, which is excluded from backend-switch imports). Cache keys are request paths relative to BaseURL.
- **Don't add a TVDB subscriber-PIN field without asking.** It shipped once and was reverted as support burden.

---

## 4. Reuse before writing

Generated code tends to add new code rather than find what already exists. Counter that:

1. **Search before writing.** Grep for an existing helper, component, hook or Go function, in this package and its siblings, before adding one.
2. **If something you need is 90% of an existing thing, extract it.** Move it to a shared place (`frontend/src/components/ui/`, `frontend/src/lib/`, a shared Go package) and parameterize the difference; never paste a tweaked copy.
3. **Prefer extending to adding.** An option on an existing function beats a parallel variant. New files and abstractions have to justify themselves.
4. **One source of truth per concept:** formatting, status→color mapping, fetch patterns, empty/loading states. If you find two copies, consolidate them, or flag it if that's out of scope.
5. **A net-negative diff is often the best version of a change.**

**Shared helpers.** These came out of a dedupe pass; going back to the raw pattern undoes it:

| Need | Use |
|---|---|
| JSON response | `writeJSON(w, status, v)`. Each server package has its own copy (api, stremio, jellyfin, newznab), so use your package's. In api, also `writeJSONError`. Never set Content-Type by hand: it must come before `WriteHeader`. |
| Admin / method gate (api) | `s.requireAdmin(w, r, msg, methods...)`, `requireMethod`, and `s.adminUsername()` (takes the read lock) |
| Add a DB column | an entry in `addedColumns` (`persistence/schema.go`) with a type token; dependent indexes go in `migratedIndexes` |
| Transaction | `m.withTx(db, fn)` |
| Delete metric rows | `m.deleteMetricRows(table, nameCol, name, from, to)` |
| TMDB endpoint | `getJSON[T](c, endpoint, params, label)` |
| AvailNZB endpoint | `c.doJSON(ctx, requestOptions{...})` |
| Env override for a config field | one `envFieldCopiers` entry (config) plus one `r.str`/`r.intVal` call (env) |
| Indexer usage, limits, rate limiting | embed `indexer.ClientCore` |
| Mutate a session under lock | `withHeldSession(sess, fn)` on the session the caller holds, never a lookup by id; host sets via `addHostsLocked`/`sortedHostSet` |
| Mutate and persist a stream | `dm.mutate(username, what, fn)`; convert with `streamFromEntry`/`streamToEntry` |
| Proxy article command | `s.forEachProvider(verb, msgID, attempt)` |
| Log a stream name / search mode | `streamLogName(stream)` / `indexer.SearchModeLabel(mode)` |
| First non-empty string | `firstNonEmpty(...)` (cmd and server/newznab each have one) |
| Clear a `sync.Map` | `clearSyncMap(&m)` |
| Frontend API call | `apiFetch(path, options)` from `frontend/src/api.js` |
| Settings field that saves itself | `useFieldAutoSave` (`frontend/src/hooks/`) |

**Finding dead code:** `staticcheck -checks U1000` can't see unused *exported* code, so check exported helpers by reference count. Deleting code exposes more dead code, so re-run it until it comes back clean.

---

## 5. Frontend

- Install with `npm install` (lockfile `package-lock.json`; no pnpm).
- Tailwind v4 is configured in `src/index.css`; there is no `tailwind.config.js`. Design mobile-first.
- Shared primitives go in `src/components/ui/` (shadcn-style), logic in `src/lib/`, and hooks in `src/hooks/`. Check `useEntityDialog`, `useStreamDraft`, `useProfileDrafts` and `useSavedList` before writing your own dialog or draft state. Page components sit directly in `src/components/`.
- **Navigation** is one table, `src/lib/navigation.js`: sections → pages → optional views, each with URL-hash ids and palette keywords. A new page is an entry there plus a render branch in `App.jsx`; a renamed id gets a `LEGACY_PAGE_IDS` entry.
- **Page frame:** `App.jsx` pads every page. A page brings no outer padding and no title of its own (the header tab names it); it may open with one `PageToolbar` (views left, actions right) or a `PageIntro` from `ui/page.jsx`. Settings-style pages sit in `SettingsColumn`.
- **Entity lists** (providers, indexers) use `EntityList`; named profiles (filters, formats, metadata, search plans) use `ProfileManager`. Don't build a third list.
- **Saving config:** settings fields and the provider/indexer lists go through `saveConfigPatch(sendCommand, patch)` (`src/lib/configSave.js`, which trims strings and clamps known numbers); profile lists (filters, formats, metadata, search plans) save their whole array through `ProfileManager`'s `onSave`, untrimmed, since a template's whitespace can matter. Either way the patch holds only the keys being changed: the backend picks what to validate (dial providers, ping indexers, resolve stream bindings) from the keys present, so a wider patch re-validates, and can be refused for, things the user didn't touch. A refusal carries `summary` (named per entry), `fieldErrors` and `status`; show it via the shared toast (`useStatusToast`) or the dialog, and roll back what the page changed optimistically.
- Forms use react-hook-form. **Settings pages save automatically, with no Save button anywhere in the app.**
- Reorderable lists use `SortableList.jsx` (dnd-kit, which works on touch).
- Appearance (spacing, type, colour, radius, controls) follows [`DESIGN.md`](../../../DESIGN.md); new or touched UI meets it, and a deliberate exception is recorded in its §10. Put tests next to the code as `*.test.js(x)`.

---

## 6. Workflow checklist

1. Write the change, following the existing style and §4. **New behavior gets a test, and a bug fix gets a test that fails without the fix.**
2. Iterate with targeted commands (§1), then run `bash build.sh` until it prints `Build Complete!`.
3. If the change is user-facing, update `docs/` in the same diff (§7).
4. Check the staged list for build artifacts (§8).
5. Propose a Conventional Commit message, which also becomes the PR title. The user commits unless they ask you to.

---

## 7. Documentation

- **`README.md` is the landing page only:** pitch, quickstart, setup and a Documentation link list. Never append reference material to it.
- **`docs/`** holds one reference page per feature or Settings area, indexed by `docs/README.md`.
  - A user-facing change (a setting, env var, feature or troubleshooting case) updates its page in the same diff.
  - A new page is linked from **both** `docs/README.md` and the README's Documentation section, with a one-line description.
  - Env-only knobs are documented on their feature's page.
- **`CONTRIBUTING.md`** covers human process: setup and PR requirements. Architecture and conventions live here. When a rule changes, update this file and adjust CONTRIBUTING only if a contributor-facing step changed.

---

## 8. Commits & pull requests

- **Conventional Commits are mandatory**, because release-please derives versions and the changelog from them. PRs are squash-merged with the title as the commit subject.
  - Types: `feat` `fix` `perf` `refactor` `docs` `test` `ci` `chore`, with an optional scope (`fix(loader):`) and `!` for a breaking change.
  - Describe the behavior, not the code: `fix(loader): scope the segment size estimator to one release`, not `fix: update loader.go`.
- **Reference issues with `Refs #N`, never `Closes`/`Fixes`.** A closing keyword closes the issue on merge, while released builds still have the bug. Merging the release PR closes it instead.
- **One change per PR.** A small enabling refactor may ride along if it's mentioned; an unrelated fix may not.
- **No attribution trailers** (`Co-Authored-By`, `Generated-by`, …).
- **Never commit build artifacts or local state:** `streamnzb`, `streamnzb.exe`, `pkg/media/ffprobe/bin/*`, `/ffprobe`, `*.log`, `streamnzb.db*`, `config.json`, `frontend/dist/`, `pkg/server/web/static`, or stray `*.nzb` files.
- **Dependency bumps come from Dependabot.** Don't hand-roll them.
