# Sonarr and Radarr

How StreamNZB and an *arr work together, from the search to the day a release
is taken down. Setup details live on the pages linked along the way.

## The short version

| Step | Who does it | Through |
|---|---|---|
| Decide what is wanted, and which release | the *arr | its own monitoring, profiles and custom formats |
| Search the indexers | StreamNZB | [Newznab endpoint](newznab.md) |
| "Download" the release | StreamNZB checks it and stores its NZB | [Download client API](sabnzbd.md) |
| Name and organise the file | the *arr | [NFS export](nfs.md) |
| Serve the file's bytes | StreamNZB, from your providers | NFS export |
| Notice that a release has died, and take its file away | StreamNZB | NFS export |
| Get a replacement | the *arr | RSS sync, or a search you start |

StreamNZB calls neither application: they talk to it the way they talk to any
indexer, to SABnzbd and to a disk. No media is downloaded or copied. A file on
the export is a name that points at a stored NZB, and its bytes are fetched
when somebody reads them.

## Setting it up

1. **Indexer.** Turn on the Newznab endpoint and add it to the *arr as a
   Newznab indexer: [Client configuration](newznab.md#client-configuration).
2. **Export.** Turn on the NFS export and mount it on the *arr's host:
   [Mounting](nfs.md#mounting). The *arr has to rename files, so use `rw`
   where the mount line on the stream card says `ro`. A player such as Plex
   can keep `ro`.
3. **Download client.** Turn on the download client API and add it as SABnzbd:
   [Adding it to Radarr or Sonarr](sabnzbd.md#adding-it-to-radarr-or-sonarr).
   The complete directory must be the path where the *arr sees the mount.
4. **Root folder.** Pick a folder on the mount, for example
   `/mnt/streamnzb/tv` for Sonarr and `/mnt/streamnzb/movies` for Radarr. It
   must be on the same mount as `downloads/`, so that an import is a rename.

Settings in the *arr that matter:

| Setting | Value | Why |
|---|---|---|
| Completed Download Handling | on | It is what imports the file |
| Unmonitor Deleted Episodes / Movies | off | Otherwise an item whose release died is never looked for again |

## From search to import

1. The *arr searches or polls the Newznab endpoint. It gets everything your
   indexers answered, with their categories, languages and other attributes.
   StreamNZB's own filter profiles do not apply; the *arr chooses by its own
   rules.
2. It sends the chosen NZB to the download client API. StreamNZB asks your
   providers for every article and probes the media file. That takes seconds
   to minutes and downloads a few megabytes.
3. A release that passes appears in `downloads/` and is reported completed. One
   that fails is reported failed with the reason, and the *arr blocklists it
   and tries the next. A RAR release whose NZB lacks some of its volumes fails
   this way too. A check without a clear answer is retried later.
4. The *arr renames the file into its root folder. From then on the release is
   **exported**: the library's size limits never evict it, and deleting it on
   the Library page asks first.

The same release is also offered in Stremio for that title.

**Season packs** are published one file per episode, each checked on its own.
Which episode a file is, the *arr decides from the file's name. If the release
numbers its episodes differently from TVDB, as shows with several short
stories per file often do, files are imported under the wrong episode or not
at all. StreamNZB does not correct that. Fix it with the *arr's **Manual
Import**, or pick a release that uses TVDB's numbering.

## Upgrades and deletions

- **The \*arr upgrades or deletes a file:** its name leaves the export. The
  release stays in the StreamNZB library, still playable in Stremio, but the
  size limits may now evict it.
- **You delete an exported release on the Library page:** the file disappears
  from the *arr's folder. See
  [Deleting from the Library page](sabnzbd.md#deleting-from-the-library-page).

## When a release is taken down

Articles can be taken down, or expire, after a release was imported.

**1. StreamNZB notices.** A sweep runs every hour and checks each release about
once a week (`library_verify_ttl_hours` in `config.json`, default `168`),
pinned ones included, with a sample of articles from all its volumes. If a
file on the export cannot be read because its articles are gone, or a play
fails for that reason, the release counts as missing at once. The other files
of the same pack are then checked too.

**2. StreamNZB makes sure.** A missing release stays on the export but is no
longer offered in Stremio. At least six hours later every one of its articles
is checked. If all are there again, the release is back to normal. If any is
missing on every provider, the release is marked bad. A check that gets no
clear answer changes nothing and is repeated.

When five or more releases, and over a fifth of the library, are missing at the
same time, a provider problem is likelier than takedowns. Nothing is removed
then, and the Library page and the log say so until it clears.

**3. The file goes away.** A bad release's file leaves the export within
thirty seconds, and the Library page lists the release as bad. The *arr sees a
missing file instead of one that will not play.

**4. The \*arr notices.** Its scheduled refresh finds the file missing: every 12
hours in Sonarr, every 24 in Radarr. The item then shows as missing.

**5. A replacement.** The *arr does not search for it on its own. It takes one
that turns up as a new post in its RSS sync; for anything older, search from
**Wanted → Missing**.

Two exceptions:

- A release whose data is corrupt, rather than missing, is marked bad on the
  first failed play.
- With the sweep turned off (a negative `library_verify_ttl_hours`), nothing
  can make sure of a loss, so a failed play marks a release bad at once, and
  failed reads on the export are only logged.

### Having the *arr notice sooner

Optional. With `ARR_NOTIFY` set
(`http://sonarr:8989|apikey,http://radarr:7878|apikey`), StreamNZB asks each
instance to rescan as soon as a file is removed. It shortens step 4 only; the
rescan does not start a search.

## Troubleshooting

- **The \*arr rejects the root folder or cannot import** — the export is
  mounted `ro` on its host. Mount it `rw`.
- **Completed, but "path does not exist"** — the *arr sees the mount under
  another path than the complete directory, or it already moved the files and
  still waits for episodes the release does not have. In the second case,
  remove the entry from its queue.
- **A file is listed but will not play** — see step 2 above: a release found
  missing stays listed until the second check.
- **A release found in Stremio is not found by the \*arr** — open the *arr's
  interactive search; it shows the reason next to each rejected release.
- **Anything about a failed job** —
  [Download client API → Troubleshooting](sabnzbd.md#troubleshooting).
