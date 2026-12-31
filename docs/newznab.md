# Newznab endpoint

StreamNZB re-serves every indexer you have configured as a single Newznab API, so any Newznab-compatible application can search the whole set through one URL and one API key. It is the search-side counterpart to the [NNTP proxy](nntp-proxy.md): the proxy hands other apps your provider pool, this hands them your indexer pool.

## Settings

Configured in **Integrations** (under Settings) → **Newznab Endpoint**, or via the `NEWZNAB_*` environment variables (see [Configuration](configuration.md#newznab-endpoint)). Changes apply live, without a restart.

| Setting | Default | Meaning |
|---|---|---|
| Enable Newznab Endpoint | off | Turn the endpoint on or off |
| API Key | generated | The only credential the endpoint accepts |

Notes on the settings:

- **Off means gone, not refusing.** A disabled endpoint answers 404 to everything, the same as if the feature had never been built.
- **A key is generated on first start**, so the endpoint is never accidentally open. The button beside the field rolls a new one (after a confirmation), and you can paste your own instead. Either way the old key stops working immediately, wherever it has been pasted — clients keep it until you update them.
- **Clearing the field generates a key rather than removing it.** An endpoint with no credential would be one anybody who reaches the port could search, so blank is never a saved state; if it somehow is, every request is refused.
- **The key is the whole credential.** Unlike the rest of StreamNZB, this endpoint is not addressed by stream token — Newznab clients can only send an `apikey` parameter, so that is what it checks. Anyone holding it can search every enabled indexer, so treat it like a password.
- The endpoint rides on the addon's own listener, so there is no separate host or port to set. If the addon is reachable from the internet, so is this — see [Remote access](remote-access.md).

## Client configuration

The **Endpoint URL** is shown at the top of the card, ready to copy:

```
http://<host>:<port>/newznab/api?apikey=<your key>
```

In your client, add an indexer of type **Newznab** and fill in:

| Field | Value |
|---|---|
| URL | `http://<host>:<port>/newznab` |
| API Path | `/api` (the default) |
| API Key | the key from the settings card |
| Categories | whatever you want, from the categories the caps report |

Hit **Test**: the client fetches `t=caps`, which is where the categories and search functions below come from.

Every enabled indexer answers. Per-stream indexer selections do not apply here — the endpoint has one credential, not one per stream, so it searches the whole set.

## Capabilities

`t=caps` is assembled from the capabilities StreamNZB fetched from each configured indexer, not from a fixed list:

- **Categories** are the union of every indexer's categories. Ids that belong to the Newznab standard tree are named from it, so a merged tree reads the same regardless of which indexers are configured; non-standard ids an indexer publishes are carried through under their own names. A subcategory published without its parent is filed under the parent it belongs to.
- **Search functions** (`search`, `tv-search`, `movie-search`, `audio-search`, `book-search`) are available when any indexer offers them, and their `supportedParams` are the union of what the indexers accept — minus the few this endpoint answers for itself (credentials, output format, paging).
- **Limits** take the smallest maximum page size among the indexers, so that all of them can fill a page, and **retention** the longest.
- When no indexer published caps at all — none configured, or none that answered `t=caps` — the full Newznab standard category tree is advertised so clients still have something to map categories against.

Refreshing capabilities in **Sources → Indexers** also refreshes what this endpoint reports.

## Supported functions

| `t=` | Notes |
|---|---|
| `caps` | Merged capabilities, always XML |
| `search` | Text or plain listing (no query = the indexers' latest) |
| `tvsearch` | `q`, `season`, `ep`, and any id parameter |
| `movie` | `q`, `imdbid`, `tmdbid` |
| `music`, `book` | Forwarded as-is; useful only if an indexer serves those categories |
| `get` | Downloads the NZB behind a result |
| `details` | One release with everything its indexer knows about it, languages and subtitles included where the indexer lists them |
| `getnfo` | The release's NFO; `raw=1` returns the bare text. `nfo` and `info` are accepted too |
| `comments` | The release's comments |

The last three take an `id`: either the one in a result's download link, or the indexer's own guid. A guid does not say whose it is, so that form asks every indexer and costs each of them an API hit. Whether they work at all is up to the indexer; one without the function answers "Function not supported by the indexer". Easynews has none of them.

`o=json` is honoured for search results and `details`, and passed on to the indexer for `getnfo` and `comments`. Capabilities are always XML — no client reads them any other way.

## Behavior

- **Queries are forwarded verbatim.** The function and parameters a client sends reach each indexer unchanged, except for surplus ids (see below), including `season`/`ep` on a text `tvsearch` and parameters StreamNZB has never heard of (`language`, `sort`, …). Only credentials and output format are replaced, and parameters fixed in an indexer's configured URL cannot be overridden, categories aside. Whether an indexer honours a parameter is up to it: one that ignores `language` answers unfiltered. This is deliberately different from how the stream pipeline builds indexer queries: a Newznab client parses release titles itself and expects to see what it asked for.
- **Results are merged and deduped, not ranked.** Nothing here filters by quality, validates articles or scores releases — that machinery serves playback. The feed is what the indexers returned, merged newest first, or in the indexers' own order when the client sent `sort`. Results are deduped by guid, so the same release listed by two indexers under different guids appears twice.
- **Results keep what the indexer said about them:** every attribute, all categories, languages, author, source and guid. A guid that is a link containing the account's API key is replaced by a stable id, so clients still recognize a release they have seen. Your API keys are also cut out of descriptions and other text.
- **Listings can be up to 10 minutes old.** Identical queries within that time are answered from the same cache searches use, RSS polling included.
- **Ids are forwarded, never translated.** The caps advertise whichever id parameters your indexers publish, so an indexer claiming `rid` (TVRage) or `tvmazeid` makes that id appear on the endpoint too — StreamNZB itself only models IMDb, TVDB and TMDB and cannot convert one id into another. When a `tvsearch` or `movie` query carries several ids, as Sonarr's do, each indexer is sent only one: the first its caps claim, TVDB before the others for series and IMDb for movies. Some indexers find nothing at all when a query also names an id they do not support. A query with ids and no text skips an indexer that claims none of them, because an indexer can also ignore an id it does not understand and answer with its latest listing, which would reach you as results you never asked for. A query that also carries text is always forwarded, without the ids the indexer does not claim, since the text search still means what it says.
- **Per-indexer switches still apply.** An indexer with id search disabled is not asked an id search, one with text search disabled is not asked a text search, and content scope (anime / non-anime) is honoured — a query naming category 5070 counts as anime. A query with neither text nor ids is a listing and goes to every indexer.
- **Download links point back at StreamNZB.** Each result's `link` and `enclosure` are rewritten to a `t=get` URL on this endpoint, with the origin sealed inside an encrypted id. Your indexers' own API keys are never handed to the client. Grabs are fetched through the indexer that published the release, so its daily download budget and grab User-Agent still apply. The indexer's file name and `X-DNZB-*` headers are passed on, except links containing its credentials.
- **Rotating the admin token invalidates outstanding download links.** The sealing key is derived from it. Clients simply re-search; nothing else is affected.
- **`limit` and `offset` apply to each indexer.** Every indexer is asked for the same page and everything it answers is returned, so with three indexers `limit=100` can bring 300 results. Nothing is cut, since the next page would not bring it back. A page costs each indexer one API hit. Clients should move `offset` by the limit they asked for, not by the number of results they got. Order is newest first within a page, not across pages. Easynews has no pages here: all of its results come with the first one.
- **`total` is an estimate.** It adds up what the indexers report, duplicates included.
- **Failures are reported, not hidden.** When every indexer asked fails, the client gets an error instead of an empty feed: 429 with `Retry-After` when they are rate limited or out of quota, 400 when none of them has the function, 503 when they are down for maintenance, 502 otherwise. If at least one answers, its results are served and the failures are only logged. A failed grab likewise answers 404 or 410 when the release is gone and 429 when the download limit is reached.
- **Usage is reported** in the feed's `newznab:apilimits` element, summed over the indexers. A maximum is only given when every indexer has a limit.

## Limits

- The endpoint searches; it does not download media. A client that grabs a release still needs a download client of its own — point it at [SABnzbd or NZBGet backed by the NNTP proxy](nntp-proxy.md) to keep everything in one place.
- Indexer API-hit and download budgets are shared with the addon. A client that searches aggressively spends the same quota playback does; the **Indexers** card on the dashboard shows what is left.
