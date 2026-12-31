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

StreamNZB can fetch **external subtitles** for the Stremio addon from Stremio-compatible subtitle add-ons that you choose. Add a provider once and every manifest you hand out offers it, instead of installing the subtitle add-on on each device.

It is **off until you add a provider**. None is built in or suggested. While at least one is configured, every stream's manifest gains a `subtitles` resource (and nothing else changes); with none, the manifest is what it was before.

**Setup.** Open **Streams → Subtitles** and add up to five providers: a name, and the add-on's manifest URL.

- The URL must be `https://`, end in `/manifest.json` and carry no username or password. Settings such as the language list and API keys are part of that URL: configure them on the add-on's own page and paste the final URL.
- Saving only checks the URL's shape; nothing is requested until a player asks for subtitles. Changes apply without a restart.
- **Players cache the addon manifest**, so after adding the first provider or removing the last one, refresh or reinstall the StreamNZB addon in the player.
- **Self-hosted providers** (an add-on on your LAN, an IP address or a local name) work once their network is listed in `catalog_source_networks`, the same allowlist [self-hosted catalog sources](metadata.md#self-hosted-catalog-sources) use. Without it, StreamNZB refuses to connect to a non-public address. Changes to the list apply to the next request.
- There is no environment variable for this setting, and the list is global, not per stream. Language preference stays with the player and the provider's own URL settings.

**How it works.** When playback starts, a player asks `/{token}/subtitles/{type}/{id}.json`. StreamNZB asks each provider whose manifest declares `subtitles` for that type and id, in parallel, and returns the combined list: only the language, a generated id and the file URL of each subtitle. A provider that is down, slow, rate-limited or answers badly contributes nothing and never affects playback or the other providers' results. After the first provider returns subtitles, StreamNZB waits up to 2 more seconds for the others (less if they all finish or the request's time runs out first), then answers with what has arrived and cancels the rest, which does not count as a failure or pause them, so a provider that is regularly that far behind the first is left out. Until some provider has returned subtitles, each has up to 8 seconds. Searching, listing streams, validation and playback make no subtitle requests, and looking up subtitles makes no Usenet requests. Subtitle results and manifests are not cached: lookups query providers that are not paused, and the responses are `Cache-Control: no-store`.

**Pauses.** A provider that times out or cannot be connected to is left alone for 30 seconds; one that answers `429 Too Many Requests` for as long as its `Retry-After` asks (one minute if it does not say, 15 minutes at most). Running out of time does not pause a provider if its requests in that lookup had waited more than one second in total for an outbound request slot; a connection failure before then, or a `429` answer, still pauses it. A pause survives configuration changes unless the manifest URL changes, and ends on restart.

**Content types and ids.** A provider is asked only when its manifest declares `subtitles` for the content type and the id's prefix. OpenSubtitles v3, for one, declares `movie` and `series` with IMDb (`tt`) ids only, so it is not asked about titles opened from an `anime` catalog or identified by a `kitsu:` or `tmdb:` id. StreamNZB does not convert ids or types.

**Rating limits.** Subtitles follow the same rating limit as playback: the stream's metadata profile and the title's certification are resolved as the playback gate does, so a title that limit blocks gets no subtitles. Other reasons a title may not play (no release found, say) do not affect subtitles. A stream with no limit costs no metadata lookups. See [Metadata & catalogs](metadata.md).

**Trust and credentials.** Providers are chosen and trusted by you.

- A manifest URL often carries your API key or token. It is stored as a secret, masked in the settings page, blanked for non-admin viewers, and kept out of logs, errors and everything StreamNZB builds. A provider you add still receives that URL and can read it.
- Subtitle links are passed to players as the provider returned them. A provider that puts your key, or anything derived from it, into a link exposes it to every player that asks, so only add providers you trust with that URL.
- Each provider receives the title id and, when the player supplies them, the file name, size and hash of the release being played.

**Direct player retrieval.** StreamNZB does not fetch, proxy or store subtitle files: the player downloads each one straight from the link the provider returned. The player must be able to reach it, and the provider's file host sees the **player's IP address**. A file link on a private address (from a self-hosted provider) is passed on as is: it works only for players on that network.

**Provider terms.** Providers set their own terms, keys, quotas and rate limits, and some forbid aggregation or automated lookups. You are responsible for checking that a provider allows this use; StreamNZB does not certify or endorse any of them.

**Troubleshooting.**

- *No subtitles, and the addon is new or changed:* refresh or reinstall the StreamNZB addon in the player.
- *A provider seems ignored:* its manifest must declare a `subtitles` resource covering the content type and id, and after a failure or rate limit it is paused (see above). Set the log level to Debug to see which provider failed and why (the log names the provider and a fixed reason such as `timed out` or `refused: not a public address`, never the URL).
- *A self-hosted provider is refused:* list its network in `catalog_source_networks`.
- *Subtitles are missing for one profile only:* check the profile's rating limit.
- *Some of a provider's subtitles are missing:* a file link that is not a valid `https://` URL is dropped, repeated links are listed once, and at most 200 are kept per provider. Over that limit, one track of each language is kept first and the rest of the room goes to the provider's earliest tracks; only the first 1000 entries of a response are considered.
- *Saving is refused:* the message names the provider and what is wrong (not https, credentials in the URL, a duplicate, more than five).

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

Turn it on under **Integrations → Download Client API**. The whole path, from search to takedown: [Sonarr and Radarr](sonarr-radarr.md). Full reference: [Download client API](sabnzbd.md).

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
