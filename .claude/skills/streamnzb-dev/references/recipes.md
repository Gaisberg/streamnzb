# Recipes for common changes

Each recipe lists every place a change of that kind has to touch. A missing step usually still compiles, and then fails at runtime or silently loses a value. Before following one, grep for a recent example of the same kind of change (`git log -S<similar field>`) and copy its shape.

## A user-facing config setting

1. **`pkg/core/config/config.go`**: add the field with a json tag.
   - Use `omitempty` only if `nil` and empty mean the same thing (see SKILL.md §3).
   - Set the default where the neighbouring fields get theirs.
2. **Validation** in `pkg/server/api/config_validation.go`. Use the error key format `section.<index>.field` that the UI maps back to the input.
3. **Reload scope** in `pkg/core/app/app.go` (`ConfigChanged`):
   - Decide what a change to the field must rebuild.
   - A display-only field gets cleared in the `config.Runtime*` helper for its list, so editing it doesn't rebuild providers, indexers or pools.
4. **Env override**, only if operators need one:
   - In `pkg/core/env/env.go`: a `Key…` constant, the env-name constant, and a `r.str`/`r.intVal` call in the reader (or the per-item reader for `PROVIDER_<n>_*` / `INDEXER_<n>_*`).
   - In `config.go`: one `envFieldCopiers` entry (or the field copy in `envOverridesAsConfig` for list items).
   - Test it in `env_test.go`.
5. **UI**: add the field to the right Settings section or page. Settings save themselves on blur via `useFieldAutoSave`; don't add a Save button. Show an env-override indicator (`EnvOverrideIndicator`) if step 4 applies.
6. **Docs**: describe the setting on its feature's `docs/` page. A new env var also goes in the env table in `docs/configuration.md`.
7. **Tests**: validation (good and bad values), reload scope (`app_test.go`) if you touched it, and the env reader.

## A deployment / ops knob (no UI)

The rule is in SKILL.md §3. Only for things a regular user would never set:

1. Add an accessor in `pkg/core/env` (pattern: `env.LogPath()`), and a CLI flag in `cmd/streamnzb/main.go` that wins over it (`firstNonEmpty(flag, env.X())`).
2. **Stop there:** no `Config` field, no `envFieldCopiers`, no validation, no UI.
3. Document it on the feature's `docs/` page.

## An admin API endpoint

1. Write the handler in `pkg/server/api/handlers_<area>.go`:
   - Start with `if !s.requireAdmin(w, r, "…", http.MethodGet) { return }` (or `requireMethod` for non-admin routes).
   - Then resolve the inputs → call one service → `writeJSON(w, status, v)` / `writeJSONError`. No IO logic in the handler (SKILL.md §2).
2. Register it in `pkg/server/api/server.go` next to its siblings: `mux.Handle("/api/…", authMiddleware(http.HandlerFunc(s.handle…)))`.
3. Test the method gate and the admin gate (see `admin_gate_test.go`) as well as the happy path.
4. Frontend: call it through `apiFetch` from `src/api.js`; never use raw `fetch`.
5. If it's part of a documented external API (`docs/profile-api.md`, Home Assistant, …), update that page.

## A DB column or table

1. Append the column to `addedColumns` in `pkg/core/persistence/schema.go`, using a type token. Indexes that depend on it go in `migratedIndexes`. New tables go in the dialect-neutral DDL. Migrations must be idempotent.
2. Store code uses portable SQL through `*connRef` (`?` placeholders), and `m.withTx` for multi-statement writes.
3. Run the persistence tests on both backends: `STREAMNZB_TEST_POSTGRES_DSN=… go test ./pkg/core/persistence/` as well as the default SQLite run.
4. Data that shouldn't move with a backend switch (caches) has to be excluded from the import the way `metadata_cache` is.

## A new package

1. Choose its tier (SKILL.md §2) and add it to `tiers` in `pkg/architecture_test.go`.
2. Add it to the diagram in SKILL.md, and to the "where new logic goes" table if it owns a kind of logic.

## A new indexer backend / metadata provider

- **Indexer:** `pkg/indexer/<backend>`, embedding `indexer.ClientCore`, implementing `indexer.Indexer`, and wired in `pkg/initialization`.
- **Metadata provider:** `pkg/services/metadata/<provider>`, caching through `metacache`. Read `docs/metadata.md` and the metadata invariants in SKILL.md §3 first.
- Both are tier 1: they may import only tier-0 packages and each other.

## A docs page

1. Create `docs/<feature>.md`.
2. Link it from **both** `docs/README.md` and the README's Documentation section, with a one-line description.
