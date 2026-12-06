# Search requests

**Streams → Search plans** holds reusable search requests (plans) — one list under **Movies**, one under **TV**. Pick a plan on the left and edit it on the right; changes save as you make them, like filter and format profiles. A request describes *how* to ask your indexers for a title; streams then select which requests they use and in what order. Query strings are built automatically from resolved metadata (title, year, season/episode) — there is nothing to type per search.

## Anatomy of a search request

A request is a plan: an ordered list of **attempts**, one rule for **when to
stop**, and one description of what a matching release **must look like**.

| Field | Meaning |
|---|---|
| **Name** | Unique within its list; streams reference it. Renaming a plan updates every stream that uses it, and a plan in use cannot be deleted. |
| **Attempts** | The questions the request asks indexers, in order — one indexer query per row. Each row has an **Address** and, for TV, a **Target**; Title rows also carry a language and whether to put the year in the query. Presets (*Balanced*, *Precise*, *Broad*) fill in a sensible list; drag rows to reorder. Two rows asking exactly the same question are one wasted round trip rather than a fallback: the repeat is marked *same as #n* and the request will not save until it is changed or removed. Air-date rows with different genres are not repeats: the genres decide which series a row runs for, not what it asks, so two rows whose genres overlap can both send the same date query for one series. |
| **When to stop** | **Stop at first hit** walks the rows in order and stops at the first one that matched anything. **Stop after enough hits** keeps walking until the rows asked so far have matched at least **Minimum hits** distinct releases between them. **Run every attempt** asks every row every time and merges the results. |
| **Minimum hits** | The threshold for *Stop after enough hits* (default 10). Counts releases that passed validation, with the same release listed by several indexers counted once; everything found on the way is kept. |
| **Ordering** *(TV)* | **As listed** runs the rows as written. **Season first once it has aired** moves the Season rows to the front once every episode of the requested season has aired — a finished season is where the season pack lives, an airing one is where the single episode does. |
| **Accepted titles** | The metadata titles a release name may match (English, original, localized, Kitsu…). Separate from what goes out: a Title row queries under one language, this is what may come back. Empty falls back to each row's own query language. |
| **Year must match** | Requires the release year to be within ±1 of the metadata year. Off for TV by default — scene TV releases carry no year. |
| **Season packs** *(TV)* | Whether a season or complete-series pack that contains the requested episode counts as a match. |
| **Limit** | Max results per indexer; 0 = indexer maximum. |
| **Categories** | Usually empty — see [Categories](#categories). A comma-separated Newznab list here is sent to every indexer for this request instead. |

An attempt's **Address** is how it asks:

- **ID** names the content by database id (IMDb/TVDB/TMDB/Kitsu — whichever the
  indexer supports) and trusts the title the indexer answers with.
- **Title** sends the metadata title as a text query under the chosen language
  (*Original* is the original-language title, with Japanese romanized) and
  checks the answer against the accepted titles.

Its **Target** is what it asks for, on TV: **Episode** (`S01E04` /
`season=`+`ep=`), **Season** (`S01` / `season=`), **Series** (the title alone),
or **Absolute** — the anime absolute episode number (`One Piece 63`), for
indexers that number that way. Absolute is a Title-only question — an ID search
has no absolute number to name — so switching an Absolute row to ID moves it to
Episode. Absolute rows are skipped outright for anything that is not anime, and a row whose target the content cannot supply (an Episode
row for a season-only request) drops to the next narrower target rather than
being skipped.

**Air date** asks for the episode by the date it aired, the way Newznab
indexers file daily shows: by ID it sends the year as the season and the month
and day as the episode (`season=2026&ep=01/02` for 2 January 2026 — an indexer
that lists the episode as `S2026E102` answers it), by title it sends the date
(`WWE SmackDown 2026 01 02`). It runs only when the episode has a settled air
date (see [Daily shows](#validation)), and only for series with one of the
row's **TMDB genres** — *Talk*, *News* and *Reality* unless you pick others,
which covers late-night and news shows and wrestling (TMDB files WWE under
Reality). A drama or an anime is numbered, so asking it by date would only
spend a request; tick no genre to run the row for every series. Where the row
goes is a trade: first, a daily show is found by its date at once, while a
numbered reality show (Survivor) pays one request that finds nothing; after
the Episode rows of a *Stop at first hit* plan, the numbered show stops before
it, while a daily show pays the Episode request first. Under *Stop after enough
hits* both run until enough releases are found, wherever the row sits. What it
finds is validated like any other attempt's results (see [Validation](#validation)):
a release named only by a date is checked against the episode's air date, and a
numbered release is judged by its numbers.

Titles are normalized before they go out: accents are transliterated the way release names spell them (`König der Löwen` → `Koenig der Loewen`), apostrophes drop, other punctuation becomes spaces.

Editing, creating or deleting a request clears the search cache, so changes take effect on the next search.

## How requests run

Each stream lists its movie and TV requests (drag to reorder in the stream
editor). Every selected request runs, concurrently, and the results are merged
in configured order and deduplicated. A new stream starts with every configured
request selected.

Sequencing lives *inside* a request. Its attempts and stop rule are the fallback
chain — "ask by id, and only if that finds nothing, ask by title" is one request
with two rows and *Stop at first hit*, not two requests in an order. There is no
stream-level "stop after first request" any more; a stream that selects several
requests gets all of them.

A stream's **Indexer Mode** (in the stream editor) is the same choice one level
down, across indexers rather than across attempts: *Combine* queries them all,
*Failover* walks them in order until one answers.

## How long a search takes

Breadth is paid for in latency. *Run every attempt* and *Combine* indexers run
everything in parallel and then wait for all of it, so a search takes as long as
its **slowest** indexer on its slowest attempt — not the average, and not the
first useful answer. One indexer having a bad minute sets the time Stremio
spends showing a spinner.

A real search from the debug log, four queries wide (two attempts × two
indexers), on a request that ran every attempt:

```
DrunkenSlug  id    149 ms
altHUB       text  289 ms
altHUB       id    320 ms
DrunkenSlug  text  984 ms   ← the whole search waits here
                   ------
/stream total     1066 ms
```

The ID attempt had everything it needed after 320 ms. The remaining 664 ms
bought the text attempt's extra results, and every result in the list —
including the ones already in hand — waited for it.

That is a trade, not a bug: the text query finds releases an ID search misses,
particularly on indexers with thin ID coverage. It is also the trade the stock
requests make for you — *Stop at first hit* runs the ID row and only spends the
remaining 664 ms when that came back empty.

| If you want | Set |
|---|---|
| The most results, whatever it costs in time | The **Broad** preset (*Run every attempt*) + **Combine** indexers |
| A fast list from your best indexer, falling back only when it comes up empty | The **Precise** preset + **Failover** indexers, with your most reliable indexer first |
| Breadth without paying for the broad query every time | The **Balanced** preset + **Combine** indexers (the defaults) |

Two things worth knowing before you narrow anything:

- **Results are cached, so the cost is per unique title, not per request.** A
  second `/stream` for the same content answers from the playlist cache. Slow
  searches hurt on first view; they do not compound while browsing.
- **A skipped attempt skips its releases.** *Stop at first hit* stops at the
  first row that returns *anything* — one marginal result from a precise ID row
  ends the request, and the Title row that would have found ten more never
  runs. Order the rows accordingly, switch to *Stop after enough hits* so a thin
  answer keeps the walk going, or switch to *Run every attempt*.

*Stop after enough hits* is the middle ground. A first row that comes back
with a full list costs one round trip, like *Stop at first hit*; a first row
that comes back with two releases — a niche show, an anime that indexers file
under absolute numbering, a title with thin ID coverage — goes on to the next
row, and the next, until the rows asked so far have found the minimum between
them or the request runs out of rows. The count is of *distinct* releases: the
same NZB from three indexers is one hit, not three, so the threshold measures
choice rather than how many indexers you have.

## Same-release variants

Several indexers carrying the same release used to produce one result and a
pile of discarded duplicates. They still produce one result — but the other
copies ride along on it as *variants*:

```
Movie.2160p.Remux.HDR10-FraMeSToR
  ├─ NZBGeek copy      ← plays first
  ├─ DrunkenSlug copy
  └─ NinjaCentral copy
```

This matters because duplicate indexer entries are not always the same NZB. One
can be short of articles where another is complete, so a duplicate is redundancy
worth keeping rather than clutter worth deleting.

- **Which copy leads** — what is already in your library first, then what the
  availability database reports healthy on a backbone your providers use, then a
  recent availability confirmation, then your indexer order, with grabs and post
  age breaking the rest.
- **What failover does with them** — a copy that will not open, or that dies
  mid-stream, moves the slot to the next copy of the *same* release before the
  failover walk gives up and moves to a different release. The slot id does not
  change, so the client is never redirected: it asked for this release and it
  still gets this release, out of another indexer's NZB. **Same-release
  attempts** caps how many copies one release may spend, and it is `Merge only`
  by default — see below.
- **What a failure condemns** — the NZB that failed, not the release. The
  AvailNZB report and the persistent bad-release record key on that copy's
  details URL, so the copies beside it stay playable and stay offered.
- **What it costs, and the default** — walking copies costs time to first
  frame: a release that is simply gone is gone in all of its copies, and each
  copy playback tries is another startup spent before failover moves to a
  different release. So **Same-release attempts** defaults to `Merge only` —
  the duplicates are still folded into one result, still swapped in at search
  time when a copy is reported bad or its indexer has spent its daily limit,
  but playback never walks them. Raise it to `2 copies` or more if a stalled or
  article-short NZB is the failure you actually hit, and you would rather spend
  a second startup on the same release than move to a worse one.
- **Seeing it** — the History funnel shows **Variants kept** next to the dedup
  count, and result templates can render `{{.Variants}}` — see
  [Custom result formats](result-formatting.md).

Notes on execution:

- An ID attempt is skipped for content with no usable database ID, and a Title attempt is skipped when no title could be prepared — the History view (Overview → Activity) shows what actually ran, attempt by attempt.
- An indexer that cannot answer a kind of attempt sits it out rather than failing it: Easynews is text-only, so it takes Title attempts but never ID ones.
- Episodes that haven't aired yet are answered with no results without touching indexers.
- An indexer that has spent a daily limit sits the request out — see [Daily limits](#daily-limits).

## Daily limits

Each indexer (Sources → Indexers) carries an **API hits** and a **Downloads** daily limit, measured over a **trailing 24 hours** rather than a calendar day — the same rolling window most indexers meter themselves, so a hit stops counting exactly 24 hours after it was made instead of everything resetting at midnight. API hits are spent by searches (and the occasional credential ping or capability fetch, which count too; an Easynews search spends one however many result pages it fetches, see [Easynews result pages](easynews.md#result-pages)), downloads by fetching an NZB when playback starts. Capability documents are cached for a week, so restarts and settings saves reuse them instead of re-asking every indexer — a fresh fetch happens only when the cache is stale or the indexer's URL or API key changed. Live counters are on the Stats page, and the indexer's own `X-RateLimit-*` / `X-DNZBLimit-*` response headers govern them whenever it sends them: the server sees consumption our counter cannot (another app sharing the account, say) and its own resets, so its numbers win in both directions — except that a server advertising a bigger quota than the configured limit never talks StreamNZB out of your cap, so a deliberately conservative limit holds.

Either limit running out takes the indexer out of searches, not just out of grabs: a release that cannot be fetched is a dead result, and offering it would cost you a failover hop per candidate at playback time. Releases already sitting in a cached result list are dropped for the same reason, so streams from a spent indexer stop being offered without waiting for the cache to expire — unless another indexer holds a copy of the same release, in which case that copy takes over and the release stays offered (see [Same-release variants](#same-release-variants)).

Two things keep this from stranding a working indexer:

- Once either limit is spent, one search every 15 minutes is let through anyway. Only the indexer's own headers can tell us the budget came back, and they only arrive on a request — so the probe is what re-opens it after a manual quota raise, or when the indexer meters on a different clock than our trailing window.
- Nothing is discarded. Cached results are filtered, not purged, so when the limit resets the full result set is still there and no re-search (or fresh API hits) is needed.

An indexer that itself answers *request limit reached* (newznab error 201) is paused for 30 minutes rather than the 60-second cooldown a transient 429 gets — a spent daily quota stays spent for hours, and some indexers count the refused retries against it too. A `Retry-After` from the server still wins when it sends one.

Skipped indexers appear in Debug logs as *Indexer skipped: limit reached*. Releases held in the library are unaffected — their NZB is already stored locally, so they play without spending an indexer download at all.

## Per-indexer content scope

Each indexer (Sources → Indexers) carries a **Content** setting that decides which searches it participates in:

- **All content** (default) — the indexer is queried for everything.
- **Anime only** — the indexer is only queried for anime.
- **Everything except anime** — the indexer sits out anime requests.

A request counts as anime when it arrives through a Kitsu catalog, or when TMDB metadata classifies it as animation not originally in English — the same detection the Absolute attempts, anime categories and per-kind filter profiles use (TMDB must be configured for the metadata path). The scope applies wherever the indexer is used, streams and standalone add-ons alike; skipped indexers appear in Debug logs as *Indexer skipped for request*. The AnimeTosho and aniNZB presets default to **Anime only**.

Behind NZBHydra2, this pairs with Hydra's `indexers` API parameter: add the same Hydra twice — for example `http://hydra:5076/api?indexers=General1,General2` scoped to *Everything except anime* and `http://hydra:5076/api?indexers=AnimeIndexer` scoped to *Anime only* — and each request only hits the Hydra indexers that make sense for it. Query parameters on the configured URL or API path ride along on every search.

## Categories

A request does not name Newznab categories; it names a *kind* of content, and
each indexer is asked in the categories that kind means:

| Content | Categories sent |
|---|---|
| Movie | `2000` |
| TV | `5000` |
| Anime TV | `5070,5000` — plus any bucket the indexer's caps name "anime" under an id of its own |

The standard buckets are always sent, whether or not the indexer lists them in
its capabilities: a well-behaved indexer maps its content onto them regardless,
and plenty publish a TV root with no anime subcategory while still filing anime
under 5070. Caps only ever widen the list. A request counts as anime by the
same detection the [per-indexer content scope](#per-indexer-content-scope)
uses.

The **Categories** field on a request, and **Movie/TV categories** on an
indexer, replace this outright for indexers that file things under ids of their
own. A request's list wins over an indexer's.

## Adaptive ordering

Indexers do not catalogue TV consistently: one carries `Show.Name.S03E07`, the
next only has it inside `Show.Name.S03.COMPLETE`. Asking only for the episode
misses the second; asking only for the season broadens every request to find
it. The stock TV request asks for the episode first and falls back to the
season, and its **Ordering** — *Season first once it has aired* — flips that
around by the state of the season: episode first while the season is still
airing, season first once every episode of it has aired.

It reads air dates from TVMaze, TVDB or TMDB — the same sources the unaired gate
uses, and no extra configuration. When none of them can answer, the season
counts as airing and the rows run as listed. An episode with no air date keeps
its season airing, so an announced-but-undated finale does not flip the order.
The reorder is stable: Season rows move to the front together and keep their
relative order, and everything else keeps its.

## Season packs

There is no separate "pack search" — one search's results are validated and packs are accepted alongside single episodes. For an episode request, releases are kept in preference order: exact episode, multi-episode release containing it, season pack for that season, complete-series pack. The History page's search panel shows these acceptance counts per request.

## Validation

Results are checked against the metadata before anything else happens. What is *enforced* depends on how the request asked:

- **Season and episode** are enforced for every attempt. An episode request keeps only releases that can contain that episode; with **Season packs** off, only releases that name the episode. Season 0 is the Specials season and is matched literally: `tt…:0:1` keeps `S00E01` and rejects `S01E01`. An episode request without a season — an anime the Kitsu mapping could not place — accepts a release that names no season or season 1 under the same number.
- **Anime** asked for as anime — the Stremio `anime` type, or a Kitsu id (also when it arrives as `series`) — is checked more leniently, because fansub names do not follow the metadata. A `tt` series whose metadata merely reads as anime is anime to the search plans and absolute numbering, but its releases are validated by the strict series rules above. The year is enforced as for any series when the plan asks (a fansub name carrying no year passes), and so is the title — on **Title** attempts only: it is matched against every title the metadata knows (Kitsu's canonical, English and romaji titles and its synonyms — also for an entry anime-lists has placed, whose queries use the series' own titles — and TMDB's, including the alternatives TMDB types as a short title, the plain name fansubs often use: `Mushoku Tensei` for *Mushoku Tensei: Jobless Reincarnation*; untyped alternatives are not used), so a text search's unrelated show is dropped while a romaji-named release is not. An episode request judges the release *title*: a release is dropped when its title carries a season or episode number that matches neither numbering of the episode — `S01E23` or `- 28` for S01E04 — and playback then validates the files actually inside the releases that remain. Both numberings match: season/episode (`S02E03`, `Show S2 - 03`) and absolute (`- 28`, `S01E28`) — the absolute number on every attempt whatever the plan, since playback matches files by it too. A bare number that matches neither — per-season `- 03` for S02E03, a cour's own `- 01` for S01E14 — is dropped, as playback's file match would read it the same way. A `tt` series that only looks like anime is validated as a series: it carries the absolute number only under a plan with an **Absolute** row (the stock TV plan has one), and under any other plan a bare absolute number is dropped although playback would match it. The absolute number is TMDB's season counts summed before the episode (season 1 is its own numbering); when TVDB numbers that episode differently — the two split seasons differently — it is unknown, and only season/episode numbering matches, at search as at playback. A difference of exactly the season-0 specials TVDB counts into its order ahead of the episode does not count against it (Mushoku Tensei's S02E01 is 26 on TVDB, which counts two specials before it, and 24 summed from TMDB); specials TVDB leaves out of its order shift nothing. This is a conservative reconciliation of two metadata sources, not a promise about how every anime's releases are numbered: TVDB's number never replaces the summed one, and when TVDB's episode list cannot be read or does not settle the count, the number stays unknown. A release named only by an air date is judged by it: another night's is dropped, while a day either side stays, since a late-night broadcast (25:30 JST) is often dated the next calendar day; with the episode's date unknown nothing confirms it, and it is dropped. Playback is stricter: a release holding a single video file plays it whatever its name, but one holding several date-named video files, none named by the exact air date, finds no file for the episode and fails although search kept it. Regular series match the exact date at search and playback alike. Titles that do not confidently name another episode are kept: no episode number the parser reads (`Show (BD 1080p)`, `SP02`, `Special 2`), and every release for a Kitsu entry the mapping could not place that has no absolute number. For a special (season 0), OVA notation without a season (`OVA 2`, `- 23 [OVA]`), which the parser recognises but cannot number against TVDB's specials, is kept too, as is a season pack tagged `OVA` (`Show S01 + OVA`) as possibly bundling it; only the word `OVA` is recognised, so `OVAs` or `Specials` packs are not. For a regular episode a standalone OVA explicitly numbered as one episode with no season is never the episode, whether its number differs or matches (`- 23 [OVA]`, `OVA 2`, `- OVA 5` for S01E05) — unless Kitsu types the requested entry itself as an OVA series, whose OVAs are its season-1 episodes and match by their number (no show type is ever read from a release title). An OVA range (`OVA 01-02`) or a season-tagged OVA (`S01E05 [OVA]`), whose numbering is ambiguous, is judged by its numbers like any release and may stay; an unnumbered bundle (`Show (TV + OVA) [BD]`) names no other episode and is kept, and a numbered batch bundling an OVA (`Show (01-12 + OVA)`) is the episodes it names. Ancillary tags (`Sample`, `Trailer`, `Featurette`, `NCOP`, `NCED`) excuse nothing. A season-only pack naming the requested season or an earlier regular one (`Show S01 [BD]` for S02E01; never a specials pack) — or, for a Kitsu entry spanning the series, which no season places, any regular season's — is kept when the absolute number is known, since anime packs are often numbered absolutely inside; a later season's pack holds only later episodes and is dropped, and without the absolute number only the requested season's pack is kept. A season tag with continuing absolute numbering (`S3 - 38` for S03E01, absolute 38) is dropped, because it reads exactly like that season's own episode 38. With **Season packs** off, every pack the title shows to be one — season-only, or complete-series, including for unmapped Kitsu entries — is dropped, while numbered ranges and batches (`- 01-37`, `S01E01-E37`) name the episode and stay. A season request is held to the season and pack rules above, as a series one is. A show that is not anime keeps the strict rules above.
- **Daily shows** are released under their air date instead of an episode number (`Show.Name.2026.10.26.1080p…`). An episode request accepts such a release when its date is the episode's air date — the same date an **Air date** attempt asks by. It is **TMDB's** date for the requested season and episode, with **TVDB holding a veto**: when TVDB dates the same numbers another night there is no date, and a TVDB that fails to answer could have vetoed, so there is none then either. A TVDB with nothing to say (no TVDB key, no TVDB id, holding no such episode or no date for it) vetoes nothing, and TMDB's date stands. When TMDB numbers the season so differently that the request lies more than a year of nightly episodes past TMDB's last one (Jimmy Kimmel Live's S24E2524 against TMDB's S24E1–157), TVDB's date stands instead. An episode or season TMDB does not list yet is never taken as different numbering: for an episode TVDB dates in the last week — or, with no TVDB date to go by, one within a week of nightly episodes past TMDB's newest, or the start of the season after it — TMDB is asked again past its one-day cache, and if it still does not list the episode there is no date. No single source can be trusted with the numbering: TVMaze numbers some date-named shows differently from Stremio (its WWE Raw S33E43 aired a year after Stremio's) and is never used here, and Stremio's numbering follows TVDB for some daily shows and TMDB for others, so a date from the wrong episode would accept another night's release — which is what the TVDB veto guards against. When TVDB vetoes, when TMDB cannot give a date (a failed request, an undated episode, a series it does not map to the requested TVDB or IMDb id), or when TMDB is not configured, date-named releases are dropped as before. A release that carries a season or episode number is judged by that number alone, whatever date it also carries. Dates are recognised as `2026.10.26`, `2026-10-26`, `2026 10 26`, `20261026`, with a two-digit year as `10.26.26` or `26.10.26`, and with a month name as `26 Oct 2026`. An ambiguous two-digit form is read month first (`10.11.26` is 11 October). A four-digit year at the end (`26.10.2026`, `10.26.2026`) is not read as a date.
- **Year**, when *Year must match* is on, requires the release year to be within ±1.
- **The title** is enforced for **Title attempts only**. A text query is just a keyword, so the indexer has no idea which title you meant and the check against the accepted titles is what makes the answer yours.
- **ID attempts trust the indexer.** The attempt named an IMDb/TVDB/TMDB/Kitsu id and nothing else, so the indexer resolved the title itself. Release names diverge from TMDB/TVDB constantly — `Special.Ops.Lioness.S02E01` for a show TMDB calls *Lioness* — and dropping those meant losing correct results to a naming disagreement.

An ID attempt still runs the title check, it just does not act on it: mismatches are counted and shown as *Title mismatch (kept)* in the History funnel. That number is worth a look. A handful is normal naming drift; an attempt where nearly everything is a mismatch is an indexer answering an ID search with something it was not asked for — typically an aggregator (NZBHydra2, Prowlarr) silently converting an unsupported ID search into a title search.

Where the title *is* enforced, matching tolerates leading articles, the franchise suffixes `SVU` and `CI`, punctuation and `&`/`and`. Any other trailing word is part of the title, however short: *Sword Art Online II*, *Steins;Gate 0* and *Example Movie 2* are different titles from their bases. An attempt that pins a season or episode also accepts a release whose name carries a prefix the metadata title dropped, because the episode number already proves the show. Drops show up as *Title mismatch* / *Year mismatch* in the History funnel. If good releases are being dropped from a Title attempt, adding the other language to **Accepted titles** is usually the fix (results named under an original or localized title), or a second Title row querying under it.

## Defaults

A fresh install ships two requests, both assigned to the default stream, each
the *Balanced* preset for its kind:

**`DefaultMovie`** — *Stop at first hit*; year must match; accepts English and original titles.

| # | Address | Target |
|---|---|---|
| 1 | ID | — |
| 2 | Title (en-US, + year) | — |

**`DefaultTV`** — *Stop at first hit*; *Season first once it has aired*; season packs on; no year; accepts English and original titles.

| # | Address | Target |
|---|---|---|
| 1 | ID | Episode |
| 2 | Title (en-US) | Absolute *(anime only)* |
| 3 | Title (en-US) | Episode |
| 4 | ID | Season |
| 5 | Title (en-US) | Season |

Each starts as the narrowest question that could answer and widens only when it
finds nothing: one ID query for a movie that any indexer carries, up to five
for an anime episode that only exists inside a season pack on an indexer with
no ID coverage. Movie requests carry the year because movie releases are named
with one; TV requests deliberately don't — scene TV releases are named
`Title.S01E01.1080p...`, and a year token would narrow the query to nothing.

Requests from earlier versions are converted in place on first load: the old
*Search Mode*, *Scope*, *Year* and *Anime Absolute* settings become the
attempt list they described (*Dynamic* mode is an ID row then a Title row with
*Stop at first hit*; the adaptive scopes become Episode rows then Season rows),
so an upgraded request asks exactly what it asked before. The old stream-level
*Search requests mode* is gone — every selected request now runs.
