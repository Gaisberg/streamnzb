---
name: streamnzb-review
description: Review a StreamNZB change — uncommitted diff, branch, or pull request — against the project's architecture, concurrency, failure-policy, reuse, docs and commit rules. Use when asked to review code, a diff, a branch or a PR in this repository, or before proposing a commit for a non-trivial change.
---

# StreamNZB Review

This skill checks a change against the rules in [`streamnzb-dev`](../streamnzb-dev/SKILL.md). It doesn't restate them; it says what to look for and where they usually get broken. Read the dev skill's sections for the areas the diff touches before you judge them.

It complements generic bug hunting, it doesn't replace it. For a large or risky change, also suggest `/code-review` (general correctness) to the user. This skill covers what a generic reviewer can't know about this codebase.

## 1. Scope

Work out what's under review, and don't widen it:

- Nothing specified: the uncommitted changes, `git diff HEAD` plus untracked files from `git status`.
- A branch: `git diff main...<branch>`.
- A PR: `gh pr view <N>` and `gh pr diff <N>`. Read the title and body too, since §3 applies to them.

Read the whole diff first. For each feature the diff touches, also read its `docs/` page (the area → page map is at the top of the dev skill). That page is the spec: behavior that contradicts it is a finding, unless the diff updates the page as well. Then read the surrounding code for every hunk whose correctness depends on context: callers, lock holders, the other side of an interface. Most real findings in this codebase sit in code the diff calls, not in the diff itself.

## 2. Mechanical checks (run them, don't eyeball)

```bash
go vet ./...
go test ./pkg/ -run TestPackageLayering        # layering, new packages, debt ratchet
go test ./<each touched Go package>/...
cd frontend && npm run lint && npx vitest run   # only if frontend/ changed
```

- If the author says `build.sh` passed, trust that, but still run the layering test, because it's cheap.
- If nobody has run `build.sh` and the change is ready to commit, run it.
- Report failures as blocking findings with the output.

## 3. Checklist

Go through only the areas the diff touches. Every item is a rule from `streamnzb-dev`, given with its section:

**Architecture (§2)**
- New package: has it been added to `tiers` in `pkg/architecture_test.go` and to the SKILL.md diagram?
- Raised tier, or a new `debt`/`misplaced` entry: is it justified in the PR? Treat it as a design decision for the user to approve, not a fix.
- A handler that downloads, STATs, decodes, retries or loops over providers is doing another layer's job.
- `media/loader` must not learn about archives. Playback fetches must go through `usenet/pool`, and `search/query` must make no network calls.

**Concurrency (§2)**
- Lock order is `Manager.mu` → `Session.mu`, and no IO happens under a lock.
- Session fields are read through the accessors and snapshotted into a local, never re-fetched after a nil check.
- Per-stream state lives in a lease-keyed registry, not on a `Subset`.
- A pooled NNTP client must never be released with commands still in flight.
- New goroutines: who cancels them, and what happens to them on shutdown?
- CI is the only place `-race` runs, so reason about races explicitly: name the shared variable and its guard.

**Failure policy (§3)**
- 430 is detected with `nntp.IsArticleNotFound`, never by matching the string.
- Only definitive evidence poisons or blacklists. A timeout or cancellation that marks something bad is a blocking bug.
- Parental caps stay fail-closed.
- Teardown errors log at Trace (`IsBenignDisconnect`), real errors at Debug or above.
- Nothing is gated or reordered by client User-Agent.

**Config and settings (§3, `streamnzb-dev/references/recipes.md`)**
- A new field has every recipe step: validation, reload scope, env override (if any), UI with auto-save, docs.
- A display-only field must not trigger a runtime rebuild.
- `nil` vs `[]` fields must not be `omitempty`.
- An ops knob must not have grown a `Config` field or a UI field.

**Persistence (§2)**
- Portable SQL only.
- Schema changes go through `addedColumns`/`migratedIndexes` and are idempotent.
- Postgres tests run when a store changed.

**Reuse (§4)**
- For every new helper, component or hook, grep for an existing one. Flag near-duplicates with the path of the original.
- Raw patterns that the shared-helpers table replaces: hand-set Content-Type, a hand-written admin check, raw `fetch`, a duplicated formatter.

**Tests (§6)**
- A bug fix has a test that would fail without the fix. Check it really exercises the fixed path.
- Behavior changes come with tests at the layer where the behavior lives.
- If `pkg/media/rar` or `unpack` reading changed, was the RAR corpus check run (`streamnzb-dev/references/rar.md`)? If not, say so.

**Docs (§7)**
- A user-visible change updates its `docs/` page.
- A new page is linked from both indexes.
- New env vars are in `docs/configuration.md`.
- No reference material has been added to the README.
- Docs still describe what the code now does. A stale sentence elsewhere on the page counts too.

**Commit / PR (§8)**
- The title is a valid Conventional Commit describing behavior.
- Issues use `Refs #N`, never `Closes`/`Fixes`.
- One change per PR.
- No attribution trailers.
- Nothing staged from the artifact list: binaries, `*.log`, `*.db`, `config.json`, `static/`, stray `*.nzb`.

## 4. Report

**Rank the findings by severity:**
- **Blocking:** wrong behavior, a race, a broken rule with a real consequence, or a failing check.
- **Should fix:** a rule broken without immediate harm, or missing tests or docs.
- **Nit:** only if it's cheap and the user would want it.

**Each finding gives:**
- `file:line`
- what's wrong, in one sentence
- a concrete failure scenario (inputs or state → wrong result), or the rule it breaks with its section reference
- the fix, in a sentence

Leave out anything you couldn't tie to a concrete scenario or a specific rule. A short list of real findings is better than a long list of possibilities.

**End with:**
- what you ran, and the result
- what you didn't check and why (no corpus, frontend not run, …)
- a one-line verdict: ready, ready after the blocking fixes, or needs rework

Don't edit code during a review unless the user asks you to apply the fixes.
