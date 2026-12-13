# Integrations

Everything StreamNZB knows about Usenet — your providers, your indexers, your filter and ranking rules — is configured once and then re-served to whatever else you run. This page is the whole picture in one place; each surface has its own reference page for the details.

```
                      indexers ──┐               ┌── Stremio          (addon: catalogs + streams)
                                 ├── StreamNZB ──┼── Swiftfin / Infuse (Jellyfin API)
                     providers ──┘               ├── Prowlarr / *arr  (Newznab API)
                                                 ├── Plex / Emby / Kodi (NFS export)
                                                 └── SABnzbd / NZBGet (NNTP)
```

Adding a provider, rotating an indexer key or changing a filter is one edit in one place. Nothing downstream needs reconfiguring, and none of those apps ever holds your indexer API keys or your provider password.

## Stremio

The addon itself. A stream manifest carries whatever providers, indexers, search queries and filter profiles you bound to it, and — if you bind a metadata profile — the catalogs, search, title pages and air dates too, with no Cinemeta and no companion addons.

Multiple manifests run from one instance, each with its own resources, display language and rating cap, so one server can serve a household with different rules per device. See [Stream model](stream-model.md) and [Metadata & catalogs](metadata.md).

### Subtitle providers

Optionally, StreamNZB can fetch **external subtitles** for the Stremio addon from Stremio-compatible subtitle add-ons that you choose. It is configure-once like everything else: add the provider here and every manifest you hand out offers it, instead of installing and configuring the subtitle add-on on each device.

It is **off until you add a provider**. No provider is built in, bundled or suggested by default, and with none configured the manifest is exactly what it was before.

**Trust model.** Providers are chosen and trusted by the administrator. A provider has to receive the manifest URL you give it, which often carries a private key or token, and a provider you add can read it and return it, or links built from it, to players. StreamNZB cannot prevent that. What it does is store the URL as a secret, mask it, keep it out of logs, errors and responses it builds, and drop returned entries that visibly repeat a configured value (see Credentials and privacy). That check is best-effort. Only add providers you trust with that URL. StreamNZB does not claim compatibility with any particular provider; any add-on that serves a standard Stremio manifest and subtitles resource may work.

**Setup.** Open **Streams → Subtitles** and add up to five providers, each a name (how you will recognise it, and what appears in the log) and the add-on's manifest URL:

- The URL must be `https://`, with a public DNS host **name** (IP addresses, even public ones, and local names such as `localhost`, `*.local`, `*.internal` or `*.lan` are refused), no username or password, and must end in `/manifest.json` (an encoded `manifest%2Ejson` is not accepted). It may be up to 2048 characters.
- Settings such as the language list and API keys are part of that URL — configure them on the add-on's own page and paste the final URL. **Any valid manifest URL is accepted**, including ones with `key=value` path segments or query parameters and ones with an opaque token, a base64 string or encoded JSON in the path. The path and query are kept as given when StreamNZB asks the add-on for subtitles. An explicit port must be a number from 1 to 65535.
- Saving only checks the URL's shape. Nothing is requested from the provider until a player asks for subtitles.
- Changes apply immediately on the server, without a restart. **Players cache the addon manifest**, so after adding the first provider or removing the last one, refresh or reinstall the StreamNZB addon in the player; until then it keeps the resource list it saw before.
- Every save of the list carries the list the page last saw, and the server applies it only if that is still the stored list. A page that is out of date, two people editing at once, or a client that does not send the list is refused with a message to reload, and nothing is written; so is a patch that spells either setting name (`subtitle_providers`, `subtitle_providers_expect`) in any other letter case, or twice; the Subtitles page then picks up the latest list and keeps what you typed so you can retry.
- There is no environment variable for this setting, and provider choice is global, not per stream. Language preference stays with the player and the provider's own URL settings.

**How it works.** A player that sees the `subtitles` resource asks `/{token}/subtitles/{type}/{id}.json` once playback starts. `{type}` is `movie`, `series`, `anime`, `other`, `documentary` or `tv`, and `{id}` must match the type: a movie takes `tt0111161` or `tmdb:603`; every other type takes a title or an episode of one (`tt0903747`, `tt0903747:1:2`, `tmdb:1399:1:2`, `tvdb:121361:1:2`, `kitsu:486:3`). Anything else, including a TVDB id for a movie, is answered 404 without contacting anyone. Optional extras are `videoHash`, `videoSize` and `filename`. StreamNZB asks each provider whose manifest declares `subtitles` for that type and id, in parallel, and returns the combined list:

- A provider is asked when its manifest's `subtitles` resource covers the type and id by the Stremio rules: a plain `"subtitles"` entry uses the manifest's `types` and `idPrefixes`; an object entry uses its own `types` and `idPrefixes` only (no `idPrefixes` means every id).
- Only the extras the protocol defines are forwarded, each checked and size-limited. Nothing else from the player's request is sent on — no stream token, headers, cookies or IP address.
- A provider must answer with exactly one JSON object holding a `subtitles` array (an empty array is a valid "nothing found"). A missing or `null` list, an error object, anything after the object, a `subtitles` (or, in a manifest, `resources`) member that appears more than once, or anything else counts as a failed answer and is not used. One malformed entry does not discard the rest. Manifests are read the same way and must hold a `resources` array.
- Each subtitle returned has only `id`, `url` and `lang`. The `lang` is passed through exactly as the provider sent it; the `id` is generated by StreamNZB from the file URL (so it is stable, unique and independent of provider order), and the provider's own id and label are not passed on. Entries missing a field, with an unsafe URL, or beyond the limits (200 kept per provider, 1000 examined) are dropped, and the same file URL is listed once.
- A returned file URL must be `https://` with a public DNS host name (the same rules as above: no IP addresses, no local names, with or without a trailing dot), no username or password, an explicit port (if any) from 1 to 65535, and at most 2048 characters.
- Subtitle files are **not** proxied or stored by StreamNZB: the player downloads each one directly from the provider.
- Provider requests follow redirects only on the same origin (the same host, compared without regard to case, and the same effective port, so an explicit `:443` is the same origin as none), at most three, only to `https://`, never with embedded credentials, and without a `Referer`; any other redirect fails that provider.
- A provider that answers `429` is left alone for the time it asks (`Retry-After` as seconds or an HTTP date, at most 15 minutes; one minute when missing, negative or invalid). A later, shorter answer never shortens a restriction that is still running.

**No server-side caching.** StreamNZB keeps no copy of a provider's manifest or of its subtitle lists: every lookup asks each eligible provider again, one manifest request and one subtitles request per provider per playback start, so a provider sees more requests than a design that cached would send (not measured). Every response from the subtitles endpoint, errors included, carries `Cache-Control: no-store`. Only a small amount of rate-limit state is kept (at most 20 providers, a few kilobytes), and a provider's `Cache-Control`, `Age` and `cacheMaxAge` are ignored. Response sizes are limited to 512 KiB for a manifest and 2 MiB for a subtitle list, at most eight provider responses are read at a time, a manifest is refused, while it is being read, if its `resources` list has more than 64 entries of any kind, if more than 16 of those declare `subtitles` (as the bare string or as an object named `subtitles`; other resources are read past and not kept), or if a `types` or `idPrefixes` list has more than 32 entries or an entry longer than 64 bytes. These are per-response limits, not a ceiling on total memory use. StreamNZB does not claim that any provider's terms allow it to fetch, aggregate or relay its results; see Provider terms.

**Rating limits.** Subtitles follow the stream's metadata profile cap, using a small rating-only check instead of building the title's full metadata. A stream with no rating cap is not restricted and costs no metadata lookups. For a capped stream the profile it is bound to must still exist; a profile that has gone makes the stream get no subtitles. The global metadata switch (`METADATA_ENABLED=false`) blanks metadata but does not lift a cap: a stream bound to a capped profile is still held to it, and one bound to a profile that no longer exists still gets nothing. The title is then identified from the profile's own sources in its own order for that kind of title (the first source that finds it decides, and the same certification gate applies; a Cinemeta source in a profile that does not allow unrated titles settles the verdict without a lookup, as the meta resource does, and a title is never passed on to a later source because an earlier one cannot rate it), and a source is only believed when it returns the same title id that was asked for. A title over the cap gets no subtitles. A title that cannot be identified (an unknown id, a failing metadata source, an id that names a movie when a series was asked for, or the reverse) gets none either, **even when the profile allows unrated content**; "allow unrated" only admits a title that was found and carries no certification. A TVDB-sourced title does not depend on a TMDB lookup being possible; a TVDB id asked of Cinemeta is first placed as a series by TMDB, and Cinemeta must then return the IMDb id TMDB names for it.

**Load.** At most eight subtitle requests are worked on at once and sixteen more wait for a turn; beyond that, StreamNZB answers `503` with `Retry-After` straight away, and a request that is already cancelled takes no capacity. Each request has twelve seconds and is cancelled between steps. At most eight outbound provider requests run at a time overall. A slot stays taken until the work started for it has finished. The TMDB and TVDB rating lookups cannot be interrupted once started (they end at their own ten-second timeouts), so a stalled metadata source can occupy a subtitle slot for that long even after the player has given up, and the later steps of that request are not started; the Kitsu and Cinemeta lookups are interrupted.

**Failure behaviour.** Subtitle lookups never affect playback. A provider that is down, slow (each gets eight seconds), rate-limited or answers badly is skipped, the others' results are still returned, and if every provider fails the player gets an empty list. Search, stream listing, validation and playback make no subtitle requests at all, and no Usenet traffic is involved.

**Credentials and privacy.**

- A manifest URL often carries your API key or token. StreamNZB masks it in the settings page, blanks it for non-admin viewers of the config, never writes it to the log, and never puts it in an error message or in what it builds for players. A subtitle entry a provider returns is passed on as the provider sent it, so a credential the provider itself puts there reaches the player.
- StreamNZB cannot see what a provider does with your key or what it puts in the links it returns. **Residual risk:** a provider you trust today can return your key, or a value derived from it, to any player that asks. What StreamNZB checks, best-effort: every value in the manifest URL (each path segment, each `key=value` value and each query value, read the way a URL is read: percent-decoding applies to the path, with a literal `+` kept, and to query values) is looked for, ignoring case, in each returned file URL's host, path and query as written and once decoded, and in the returned `lang`; the scheme is never searched. A value of six or more characters matches anywhere in those; a shorter one (a language code, say) only matches a whole path segment, query name or query value of the file URL, so a short value never blanks out unrelated entries but a short secret hidden inside a longer segment goes unnoticed. A subtitle that matches is dropped, and the others are kept. A key that is hashed, base64-encoded, split, or encoded twice is not recognised. This is not a guarantee that credentials cannot reach players.
- Each provider receives the title id and, when the player supplies them, the file name, size and hash of the release being played. Choose providers you are comfortable sharing that with.
- Because players fetch subtitle files directly, the provider's file host sees the player's IP address.
- StreamNZB's own requests only reach public addresses (they are refused for private, loopback and link-local destinations, including after redirects), do not use an HTTP proxy, and cannot be pointed at your LAN. The subtitle URLs handed back are checked for shape only, as listed above; StreamNZB makes no request to them. Where a public name resolves, or whether it redirects somewhere else, is decided by the player's own network and trust settings, not by StreamNZB.

**Provider terms.** StreamNZB does not certify or endorse any particular provider, and adding a URL does not mean the provider permits what StreamNZB does with it. Providers set their own terms, keys, quotas and rate limits (free API keys are often shared per user, limited per day or per minute, or restricted to personal use), and some forbid aggregation or automated lookups. Whether any provider's terms allow StreamNZB's requests is unresolved here: read the terms of any add-on before using it, and prefer your own key over a shared one.

**Limitations.**

- Subtitles are matched from the title id and the file name and size the player reports, and are looked up once when playback starts. If StreamNZB fails over to a different release during playback, subtitle timing may no longer match it; the player's own subtitle delay is the fix. StreamNZB neither synchronises nor translates subtitles, and does not read subtitles embedded in or shipped with a Usenet release.
- A player may also query its own installed subtitle add-ons, and an AIOStreams-style aggregator may add its own, so you can see duplicates.
- The `HTTPS_PROXY` setting is not used for provider requests.

**Troubleshooting.**

- *Players show no subtitles, and the addon is new or changed:* refresh or reinstall the StreamNZB addon in the player.
- *A provider seems ignored:* its manifest must declare a `subtitles` resource covering the content type and the id (see above). Add-ons that need extra configuration may answer a 404 or an HTML page until their URL is configured; set the log level to Debug to see which provider failed and why (the log names the provider and gives a fixed reason such as `DNS lookup failed`, `connection failed`, `TLS failure` or `timed out`, never the URL, the host name or the text the network reported). A settings-page error for a provider that has no name calls it `Subtitle provider N`, never by its URL.
- *Subtitles are missing for one profile only:* check the profile's rating limit, and that the title can be identified by that profile's metadata sources.
- *Some subtitles from a provider are missing:* a file URL that visibly repeats part of your provider URL, or that fails the URL rules above, is dropped. A short setting such as a language code in your manifest URL can also drop an entry whose file URL has an identical whole path segment or query value.
- *Saving is refused:* the message names the provider and what is wrong (not https, credentials in the URL, a private or IP host, an invalid port, a duplicate, more than five), or says the list changed since the page loaded; reload and retry.

## Prowlarr, Sonarr, Radarr

StreamNZB re-serves **every indexer you have configured** as a single Newznab API. Instead of adding each indexer to each app, you add StreamNZB once.

Turn it on in **Integrations** (under Settings) → **Newznab Endpoint**, then add it in your client as a **Generic Newznab** indexer:

| Field | Value |
|---|---|
| URL | `http://<host>:<port>/newznab` |
| API Path | `/api` (the default) |
| API Key | the key from the settings card |

Hit **Test**. The client fetches `t=caps`, and the categories and search functions it offers are assembled from what your indexers actually published — not a fixed list.

What this buys you:

- **One indexer entry instead of *n*.** Add or remove an indexer in StreamNZB and every connected app sees the change immediately.
- **Your indexer keys stay here.** Result download links point back at StreamNZB with the origin sealed inside an encrypted id, so grabs are fetched through the indexer that published the release — its budget and grab User-Agent still apply — without that indexer's key ever reaching the client.
- **One place to see the damage.** Indexer API-hit and download budgets are shared with the addon, and the **Indexers** card on the dashboard shows what is left.

Full reference, including the supported functions and what is deliberately *not* done (no ranking, no filtering — that machinery serves playback): [Newznab endpoint](newznab.md).

## Swiftfin, Infuse, Findroid

The same catalogs, metadata and playback the Stremio addon serves, presented as a **Jellyfin server** — for clients that speak Jellyfin rather than Stremio, and for platforms where a Stremio client is not an option.

There is nothing to turn on: every stream card under **Streams** shows the server URL to add in the client next to that stream's login — the stream name as the username and a password you set there (or the stream's token). It rides on the addon listener, so there is no extra port to open.

Each stream is its own Jellyfin user, with its own libraries and its own server-side watch progress. Nothing is transcoded: every release is offered as a direct-play media source, so the client's own decoder decides what it can handle.

Full reference: [Jellyfin endpoint](jellyfin.md).

## Plex, Emby, Kodi

The release library as an **NFS share**: finished download-client jobs appear under `downloads/`, and the rest of the share is whatever folders your Radarr and Sonarr create and organise, exactly as on a local disk — renames and deletes are database updates, nothing is copied. A media server mounts it and plays from it; each read is the playback stream the addon would serve, through the same providers and connection caps as the stream whose token mounted it.

It opens its own port, so it is off by default; turn it on under **Integrations → NFS Export**. Mount it with the stream token as the path and the port named explicitly — there is no portmapper (each stream card shows the line ready to paste):

```
mount -t nfs -o ro,vers=3,tcp,port=2049,mountport=2049,nolock <host>:/<stream token> /mnt/streamnzb
```

Keep it on the LAN or VPN: NFS trusts whatever the client says about itself, and the token in the mount path is the only gate. Plex in particular needs its deep-analysis tasks turned off or a first scan downloads every file — see the reference page.

Full reference, including the layout, Plex settings and what the export deliberately does not do: [NFS export](nfs.md).

### Filling it from Radarr and Sonarr

The export is filled by the **download client API**: add StreamNZB to Radarr or Sonarr as a **SABnzbd** download client (URL base `/sabnzbd`, a stream token as the API key), and every release they grab is handed to StreamNZB, validated the way preloading validates, stored in the library and published under `downloads/` on the export. The *arr imports it into its own folder on the share with its own naming; Plex sees the file on its next scan. Nothing was downloaded to disk anywhere.

Turn it on under **Integrations → Download Client API**. Full reference, including the *arr settings that matter: [Download client API](sabnzbd.md).

## SABnzbd, NZBGet

The download-client half. StreamNZB's NNTP proxy hands other apps **your whole provider pool**, with the same multi-provider failover the addon uses.

Turn it on in **Integrations** → **NNTP Proxy Server**, then point the downloader at it as if it were a provider:

| Field | Value |
|---|---|
| Host | the machine running StreamNZB |
| Port | `1119` (the default; not 119 — see the reference page) |
| SSL/TLS | off — the local hop is plain TCP |
| Username / Password | your proxy credentials, or blank if none are set |
| Connections | below your total provider connections, so downloads leave headroom for streams |

Keep that hop on your LAN or VPN. It is not HTTP, so an HTTP reverse proxy cannot carry it, and it should never be exposed to the internet — see [Remote access](remote-access.md).

Full reference, including failover behaviour and the performance notes that matter for a remote downloader: [NNTP proxy](nntp-proxy.md).

## Home Assistant

The other direction: StreamNZB reporting out. `GET /api/stats/current` returns the active streams, what each one is playing, who is watching and the current speed. An admin token sees everything; a stream's token sees only that stream. Home Assistant reads it with a plain RESTful sensor, and any script can do the same. Ready-to-paste sensors and a "now streaming" card: [Home Assistant & live stats](home-assistant.md).

## AIOStreams

If you already run [AIOStreams](https://github.com/Viren070/AIOStreams), StreamNZB can be added to it as a preset while continuing to serve everything above. See [Using with AIOStreams](aiostreams.md).

## Putting it together

The endpoints are complements: the Newznab endpoint is your indexers, the NNTP proxy is your providers, and the always-on authenticated Jellyfin endpoint is the addon itself wearing another client's clothes. Enable the optional endpoints and an *arr stack runs entirely off one StreamNZB — Prowlarr searches through it, Radarr and Sonarr "download" through it into the library, Plex scans that library off the NFS export, Stremio and Swiftfin stream through it, and the credentials for all of it live in one `config.json` on one host.

The Newznab endpoint and the NNTP proxy are off by default and independent; turn on only what you need. The Jellyfin endpoint, like the Stremio manifest, is simply there — a stream's credentials are the only key to it.
