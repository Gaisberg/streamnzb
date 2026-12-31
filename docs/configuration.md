# Configuration: startup, flags & environment variables

Most settings are configured in the web UI and stored in `config.json` in the data directory. Environment variables exist for deployments (Docker, NAS, provisioning) where you want configuration to live outside the app — anything set via env **overrides and owns** the corresponding setting: the value from the environment wins on every load, so changing that field in the UI will not stick while the variable is set.

## Starting StreamNZB

```
streamnzb [-config <path>] [-log-file <path>]
```

| Flag | Meaning |
|---|---|
| `-config <path>`, `-c <path>` | Path to `config.json`, or a directory to use as the data directory. |
| `-log-file <path>` | Path to the log file, or a directory to write `streamnzb.log` into. Outranks `LOG_PATH`. |

A `.env` file in the working directory is loaded automatically at startup, so you can keep env-based config next to the binary instead of exporting variables. In Docker, use the `environment:` block of your compose file instead.

### Data directory

The data directory holds `config.json`, `streamnzb.db`, logs, and runtime state. It is resolved in this order:

1. The `-config` flag (a file pins its parent directory; a directory is used as-is)
2. The `CONFIG_PATH` environment variable (same file/directory rule)
3. `/app/data` when running inside Docker
4. The working directory, if it already contains a `config.json`
5. On Windows: `%LOCALAPPDATA%\streamnzb`
6. Otherwise the working directory

## Environment variable reference

Booleans accept `1`, `true`, `yes` or `on`, and `0`, `false`, `no` or `off`, case-insensitively and ignoring surrounding whitespace. Anything else is treated as unset rather than flipping a default, and is reported at startup as a warning naming the variable and the value — so a typo leaves the setting alone instead of silently doing the opposite.

> Before 5.9.0 the numbered `PROVIDER_<n>_*` and `INDEXER_<n>_*` switches, along with `METADATA_ENABLED`, `NNTP_PROXY_ENABLED`, `NEWZNAB_ENABLED` and `ADMIN_FORCE_PASSWORD_RESET`, accepted only `true` and `1` and read everything else as **false**. In a compose file that meant `PROVIDER_1_ENABLED: yes` disabled the provider and `PROVIDER_1_SSL: on` turned TLS off, both of which are ordinary YAML for true. If you worked around that by writing `no` or `off` where you meant it, nothing changes; if you wrote `yes` or `on` and got the opposite, those settings now do what they say.

Variables listed as `STREAMNZB_*` with a legacy alias accept either name, with the `STREAMNZB_`-prefixed one winning.

### Core

| Variable | Meaning |
|---|---|
| `ADDON_PORT` | HTTP port for the addon UI and streams (default 7000) |
| `ADDON_BASE_URL` | Public base URL clients use to reach this instance |
| `CONFIG_PATH` | Data directory (or path to `config.json`) — see above |
| `LOG_LEVEL` | Log level (default `INFO`) |
| `STREAMNZB_LOG_PATH` (legacy `LOG_PATH`) | Log file path, or a directory for `streamnzb.log`. Deployment-only: not in `config.json` or the UI |
| `KEEP_LOG_FILES` | How many rotated log files to keep (minimum 1) |
| `TZ` | Time zone |

### Admin account

| Variable | Meaning |
|---|---|
| `ADMIN_USERNAME` | Admin login name |
| `ADMIN_FORCE_PASSWORD_RESET` | `true` forces the password-change screen on next startup — see [Troubleshooting](troubleshooting.md#force-password-reset-on-next-startup). Remove it once the password is changed |
| `TRUSTED_PROXY_AUTH_HEADER` | Header a reverse-proxy login writes the user name into (for example `Remote-User`). With `TRUSTED_PROXIES` set, a request from a trusted address carrying it is the admin — no dashboard login. See [Remote access](remote-access.md#behind-a-reverse-proxy-login-authelia-authentik) |
| `TRUSTED_PROXIES` | Comma-separated addresses or CIDRs the proxy connects from (for example `172.18.0.0/16`). Both must be set for the feature to be on |
| `OIDC_ENABLED`, `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_REDIRECT_URI`, `OIDC_ADMIN_GROUP` | Single sign-on for the dashboard through an OpenID Connect provider. Environment only: not in `config.json` or the UI. See [Remote access](remote-access.md#single-sign-on-with-openid-connect) |
| `CATALOG_SOURCE_NETWORKS` | Comma-separated addresses or CIDRs an external catalog source may live on (for example `192.168.1.0/24`). Needed only to reach a self-hosted addon on your own LAN — see [Metadata & catalogs](metadata.md#self-hosted-catalog-sources) |

### Database

See [Database backends](database.md) for how switching and migration work.

| Variable | Meaning |
|---|---|
| `STREAMNZB_DATABASE_DRIVER` (legacy `DATABASE_DRIVER`) | `sqlite` (default) or `postgres` |
| `STREAMNZB_DATABASE_URL` (legacy `DATABASE_URL`) | Postgres connection string; [percent encode URL credentials](database.md#passwords-with-special-characters) containing special characters |

### Metadata & AvailNZB

| Variable | Meaning |
|---|---|
| `METADATA_ENABLED` | Master switch for the built-in metadata provider — see [Metadata & Catalogs](metadata.md) |
| `TMDB_API_KEY` | Your own TMDB key (otherwise the built-in fallback key is used) |
| `TVDB_API_KEY` | Your own TVDB key (otherwise the built-in fallback key is used) |
| `AVAILNZB_URL` | AvailNZB server URL — see [AvailNZB](availnzb.md) |
| `AVAILNZB_API_KEY` | AvailNZB API key |

### NNTP proxy

| Variable | Meaning |
|---|---|
| `NNTP_PROXY_ENABLED` | Enable/disable the built-in NNTP proxy (default off) |
| `NNTP_PROXY_HOST` | Listen host |
| `NNTP_PROXY_PORT` | Listen port (default 1119 — unprivileged, so it binds without root) |
| `NNTP_PROXY_AUTH_USER` | Username downstream clients (SABnzbd, NZBGet) authenticate with |
| `NNTP_PROXY_AUTH_PASS` | Password for the same |

### Newznab endpoint

| Variable | Meaning |
|---|---|
| `NEWZNAB_ENABLED` | Enable/disable the Newznab endpoint (default off) — see [Newznab endpoint](newznab.md) |
| `NEWZNAB_API_KEY` | The key clients authenticate with (one is generated on first start) |

### Jellyfin endpoint

The endpoint is always served; see [Jellyfin endpoint](jellyfin.md).

| Variable | Meaning |
|---|---|
| `JELLYFIN_MAX_PLAYBACK_SOURCES` | Cap on media sources offered per play, 1-200 (default 20) |
| `JELLYFIN_RESOLVE_ON_OPEN` | Search when a title page opens rather than waiting for play (default **on**) — set `false` to trade the version picker for fewer searches |
| `NFS_ENABLED` | Serve the release library as an NFSv3 export for Plex, Radarr, Sonarr and other file-based media servers (default off) — see [NFS export](nfs.md) |
| `NFS_HOST` | Listen address for the export (default all interfaces; a LAN or VPN address is the sensible choice) |
| `NFS_PORT` | TCP port for the export (default 2049; Linux and macOS clients name it in the mount options, Windows asks port 111, which is answered alongside when it can be bound) |
| `SABNZBD_ENABLED` | Serve a SABnzbd-compatible download-client API for Radarr and Sonarr (default off) — see [Download client API](sabnzbd.md) |
| `SABNZBD_COMPLETE_DIR` | Where the *arr host has the NFS export mounted; completed downloads are reported under it (default `/mnt/streamnzb`) |
| `METRICS_RETENTION_DAYS` | Days of dashboard metric samples (provider, indexer, performance) to keep; pruned at startup and hourly. Default: the NZB history retention (90 days) |
| `ARR_NOTIFY` | Radarr/Sonarr instances to ask for a rescan when a release they imported goes bad (optional, see [Sonarr and Radarr](sonarr-radarr.md#having-the-arr-notice-sooner)): `url|apikey` entries, comma-separated (`http://sonarr:8989|KEY,http://radarr:7878|KEY`) |
| `SABNZBD_CATEGORIES` | Extra download-client category names to advertise, comma-separated, beyond `tv`, `movies`, `anime`, `sonarr`, `radarr` and any a job has used |

### Outbound User-Agent headers

| Variable | Meaning |
|---|---|
| `STREAMNZB_INDEXER_QUERY_HEADER` (legacy `INDEXER_QUERY_HEADER`) | User-Agent sent on indexer search requests |
| `STREAMNZB_INDEXER_GRAB_HEADER` (legacy `INDEXER_GRAB_HEADER`) | User-Agent sent on NZB downloads |
| `STREAMNZB_PROVIDER_HEADER` (legacy `PROVIDER_HEADER`) | Identification sent to Usenet providers |

Indexers increasingly gate content on the client version, so a header pinned to
whatever was current when it was typed eventually starts being rejected.
**Update to latest** on the System → General User-Agent card looks up what
each of these tools is on today and lifts the headers to it:

| Tool | Version source |
|---|---|
| Prowlarr, Sonarr, Radarr | Latest stable GitHub release (develop builds are published as prereleases and are skipped) |
| SABnzbd, NZBGet | Latest stable GitHub release |
| VLC | VideoLAN updater manifest — VLC publishes no GitHub releases |

Whichever tool a header already names is kept, only its version moves; an empty
header is seeded with the default for its slot (Prowlarr for queries, SABnzbd
for grabs, VLC for providers), and a header naming a tool that is not in that
list is left untouched. Headers set from the environment are never rewritten —
the process value wins over config regardless. Results are cached for an hour,
since GitHub allows 60 unauthenticated requests per hour per IP.

### Indexer list and proxies

In Sources → Indexers, drag rows by their handle to change the configured order, or view the list by **Name A–Z** or **Name Z–A** (dragging is off while a name order is shown). The browser remembers your display order, with a search box for filtering by name or address. Sources → Providers has the same controls, with **Priority** in place of configured order (see [Providers](providers.md#priority)). Expand a row to view its settings, stream assignments, and management actions.

The **Proxy** column shows **Default** for an inherited HTTP(S) proxy, **Custom** for an indexer override, and **Direct** when both fields are empty. Edit the shared default above the list or change an override inside the expanded row. Both proxy fields save when you leave the field.

### Bootstrapping providers and indexers

For provisioned deployments, up to 10 providers and 10 indexers can be defined entirely from the environment, numbered `1`–`10`. A provider is picked up when its `HOST` is set; an indexer when its `URL` is set.

| Variable | Meaning |
|---|---|
| `PROVIDER_<n>_HOST` | Provider hostname (required) |
| `PROVIDER_<n>_PORT` | Port (default 563) |
| `PROVIDER_<n>_USERNAME`, `PROVIDER_<n>_PASSWORD` | Credentials |
| `PROVIDER_<n>_CONNECTIONS` | Connection count (default 10) |
| `PROVIDER_<n>_SSL` | Use SSL (default true) |
| `PROVIDER_<n>_BACKUP` | Hold this provider back for failover only (default false). See [Providers](providers.md#backup-only) |
| `PROVIDER_<n>_PIPELINE_DEPTH` | Articles per request for this provider; unset inherits the default, `1` switches pipelining off. See [Article pipelining](speed-test.md#article-pipelining) |
| `PROVIDER_<n>_SUBSCRIPTION_EXPIRES_AT` | Optional `YYYY-MM-DD` reminder date shown on the provider card. See [Providers](providers.md#subscription-expiry) |
| `PROVIDER_<n>_NAME`, `PROVIDER_<n>_PRIORITY`, `PROVIDER_<n>_ENABLED` | Optional display name, priority (default `<n>`), enabled flag |
| `INDEXER_<n>_URL` | Newznab indexer URL (required) |
| `INDEXER_<n>_API_KEY` | API key |
| `INDEXER_<n>_NAME`, `INDEXER_<n>_ENABLED` | Optional display name and enabled flag |

### Feature-specific (deployment-only)

These are deliberately env-only escape hatches, documented on their feature's page:

- `STREAMNZB_SPEEDTEST_NZB_URL`, `STREAMNZB_SPEEDTEST_MAX_BYTES`, `STREAMNZB_SPEEDTEST_MAX_SECONDS`, `STREAMNZB_SPEEDTEST_STEP_SECONDS` — [Provider speed test](speed-test.md)
- `STREAMNZB_EASYNEWS_ADVANCED_SEARCH`, `STREAMNZB_EASYNEWS_SPAM_FILTER`, `STREAMNZB_EASYNEWS_FILE_EXTENSIONS` — [Easynews advanced search](easynews.md)
