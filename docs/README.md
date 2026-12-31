# StreamNZB Documentation

Reference documentation for StreamNZB. For an overview and quickstart, see the [main README](../README.md).

The web UI is grouped into five sections — **Overview**, **Watch**, **Sources**, **Streams** and **System** — and these pages name places as *Section → Page*, for example *Sources → Indexers*. Press **Ctrl+K** (**⌘K** on a Mac), or the search button in the header, to jump to any page; it also matches setting names, so typing `tmdb` or `proxy` finds the page that holds them.

## Setup & configuration

- [Configuration](configuration.md) — startup flags, data directory, and the full environment variable reference
- [Database backends](database.md) — SQLite (default), Postgres, and switching between them
- [Remote access](remote-access.md) — VPN and reverse proxy setups for streaming away from home
- [Providers](providers.md) — priority, failover, and holding a metered account back as a backup
- [Provider speed test](speed-test.md) — measuring provider throughput and finding the right connection count
- [Indexer & provider health](component-health.md) — how a rejected password, spent quota or lapsed subscription is detected, shown and recovered
- [Statistics](statistics.md) — what the indexer and provider counters on the Statistics page measure
- [Easynews advanced search](easynews.md) — server-side filtering options for Easynews indexers

## Features

- [Metadata & catalogs](metadata.md) — StreamNZB as a full Stremio metadata provider
- [Stream model](stream-model.md) — global configuration vs. per-stream behavior
- [Filters & ranking](filters.md) — filter profiles: what gets rejected, how the rest is scored and ordered
- [Rules](rules.md) — named conditions over everything known about a release, including what ffprobe measured and what AvailNZB reports
- [Custom result formats](result-formatting.md) — reusable format profiles, helper reference, and the AIOStreams formatter import
- [Profile & template API](profile-api.md) — the machine-readable vocabulary and evaluation endpoints, for tools that generate or validate profiles
- [Search requests](search-queries.md) — how indexer queries are built, executed and validated
- [Obfuscated releases](obfuscated-releases.md) — how releases with random-hash filenames are identified and played
- [Integrations](integrations.md) — one configuration serving Stremio, Prowlarr/*arr and your download client
- [Home Assistant & live stats](home-assistant.md) — polling active streams, titles and speed from Home Assistant or any script
- [NNTP proxy](nntp-proxy.md) — using StreamNZB as a local news server for SABnzbd/NZBGet
- [Newznab endpoint](newznab.md) — serving your configured indexers to any Newznab-compatible application
- [Jellyfin endpoint](jellyfin.md) — serving your catalogs and playback to Jellyfin clients (Swiftfin, Infuse, Findroid)
- [Sonarr and Radarr](sonarr-radarr.md) — how the pieces fit together, from the search to the day a release is taken down
- [NFS export](nfs.md) — mounting the release library as files for Plex, with Radarr and Sonarr organising it
- [Download client API](sabnzbd.md) — Radarr and Sonarr filling the library through a SABnzbd-compatible endpoint
- [AvailNZB](availnzb.md) — community availability database integration
- [Using with AIOStreams](aiostreams.md) — what StreamNZB adds alongside it, and how to add it as a preset

## Help

- [Troubleshooting](troubleshooting.md) — reporting problems, Cloudflare Tunnel buffering, admin password recovery
- [Backup & updates](backup-and-updates.md) — what to back up and how to update safely
