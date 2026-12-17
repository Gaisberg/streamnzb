# Jellyfin endpoint

StreamNZB can present itself as a Jellyfin server. A Jellyfin client — Swiftfin,
Infuse, Findroid, the Android TV app — adds the StreamNZB URL as a server,
signs in, and browses and plays the same catalogs the Stremio addon serves.

It is a translation layer, not a second media server: every library, detail
page and play request maps onto what the addon already answers. Nothing is
scanned, nothing is stored on disk, and no separate library needs setting up.

## Connecting a client

There is no switch. The authenticated endpoint is always available. It rides
on the addon listener, so it needs no port of its own, and — like a manifest
URL — it answers nothing useful without a stream's credentials:

```
https://your-streamnzb-host/jellyfin
```

## Signing in

A login is a stream. Every stream card under **Streams** has a
**Jellyfin** panel next to the Stremio manifest, with the three things a
client asks for:

| Client field | What to enter |
|---|---|
| Server | the URL shown (`/jellyfin` on the addon base URL) |
| Username | the stream name |
| Password | the password set in that panel, or the stream's token |

The password exists because a token is 64 characters and a TV remote is a
poor place to type one. It is stored as an argon2id hash and never leaves the
server, so a forgotten password is replaced rather than recovered.

Setting one is optional: a stream's **token also works as its password**, so a
client configured before passwords existed keeps working, and a stream with no
password still has a way in.

This password is only for signing in to a Jellyfin client. **The dashboard
stays admin-only** — a stream password grants nothing there.

The dashboard **admin cannot sign in** to the Jellyfin endpoint. The admin is an
identity rather than a stream: it has no search queries, indexers or filter
profile bound to it, so it could browse catalogs and then fail at playback, the
one thing a media client is for. It is refused at the door instead.

Each stream is its own Jellyfin user: its own libraries (whatever catalogs its
metadata profile enables), its own filters, and its own watch progress. One
stream never sees another's.

## What a client gets

- **Libraries** — one folder per enabled browse catalog, paged as you scroll.
- **Movies and series** — with seasons, episodes, overviews, years and ratings
  from the same metadata providers the addon uses, with cast and crew, photos
  included.
- **Person pages** — TMDB-backed cast and crew entries carry a stable person id
  (the TMDB person id, so two people with the same name stay apart and an id
  keeps working after a restart). Opening one shows the name, biography and
  photo, read from TMDB in the stream's metadata language; the biography is
  blank when TMDB has none in that language. A person is looked up by
  `GET /Items/{personId}`, and by an authenticated primary-image or thumbnail
  request this server has no cached image for. A bulk `/Items?Ids=...` list
  never looks one up, and nothing starts a search. A person's filmography is
  listed with `PersonIds` (below).
  Name-only credits (TVDB, Cinemeta) keep showing as before, photos included,
  but get no TMDB-backed person page. A title's metadata refresh replaces an
  older name-derived id only where TMDB identifies the person, and a link
  cached from before may keep answering 404 until then.
- **Search** — the client's search box runs the addon's search carriers
  (TMDB movies, TMDB series, Kitsu anime) in parallel.
- **Images** — posters and backdrops are fetched from the provider's CDN and
  relayed by StreamNZB, because some clients (Infuse) do not follow redirects
  for artwork. TMDB images are requested at bounded sizes (backdrops 1280px
  wide, posters 780px) and sent with a one-day cache header. A poster the
  advertised URL cannot supply — a `poster_url_pattern` overlay with no image
  for that title, typically — falls back to Metahub's poster for the IMDb id;
  an image nobody has is a 404, never a redirect.
- **Playback** — pressing play searches, ranks and returns every candidate
  release as a *media source*, best first. The client's media-source picker is
  therefore the stream list, and switching source is switching release. Each
  source is labelled with the stream's own [result format](result-formatting.md)
  when one is set: the rendered name template, then the rendered description
  template, on separate lines. At most 20 sources are offered per play
  (`JELLYFIN_MAX_PLAYBACK_SOURCES`); some clients' pickers break on longer
  lists.
- **The version picker** — Clients build their picker from the item document
  rather than from the play request (Infuse and SenPlayer both do), so opening
  a title runs the search then and there. That is `JELLYFIN_RESOLVE_ON_OPEN`,
  and it is **on by default**: it costs one indexer search per title page
  opened, and the alternative is a picker with nothing real in it. Set it to
  `false` if you would rather not spend the search — a title then offers the
  one best release until you press play.
- **List rows** — Infuse's Direct Mode never asks PlaybackInfo: it plays from
  the row's media sources and reads the version count from the list
  document. Every movie and episode row therefore carries two placeholder
  sources (slots 0 and 1), or the resolved list when it is already cached.
  Nothing is searched to build a row; playing a slot the search did not
  fill falls back to the first playable release.
- **Resume** — position and watched state are kept per stream, server-side,
  because Jellyfin clients expect the server to remember rather than keeping
  it locally the way Stremio clients do. 90% in counts as watched.
- **Scrobbling** — a stream that scrobbles to Simkl or MDBList (see
  [Scrobbling](metadata.md#scrobbling)) reports Jellyfin playback from the
  position the client reports (`/Sessions/Playing`, `…/Progress`,
  `…/Stopped`), not from the bytes served: a player that buffers the whole
  episode in seconds and plays it from memory is still reported where it
  actually is. The client's first report is the start, its stop reports its
  position, and each service then applies its own threshold (80%), separate
  from the 90% above. Each device's play session is reported on its own; a
  device opening a new play session ends its last one, reporting it stopped
  at its last position if it never stopped. A start repeated within a play
  session (after a seek, or coming back from the background) changes
  nothing; playing again after a stop — an app that stops when backgrounded
  and resumes — is reported as a new start and its own stop. Playback keeps
  being reported after the server has evicted the media session, as it can
  be once a player has buffered the whole file. Without a runtime to
  place the position (rare: the file's own duration is normally known) the
  stop is not sent rather than guessed. Pausing reports nothing; a
  playback that reports nothing at all for 30 minutes — an app closed
  mid-play — is reported stopped at the last position the client gave, never
  further, and reporting again starts it anew. A client that sends no
  playback reports is scrobbled from the bytes served — start and stop, as a
  Stremio player is — once it has gone a minute without reporting: its
  start a minute after the transfer proves real, its stop a minute after the
  transfer ends, the start always ahead of the stop. Reports are matched to
  the transfer by the DeviceId its request sends. Failing that, they are
  matched by the DeviceId StreamNZB adds to the stream URL it hands out, but
  only from the transfer's own address, since a cached or shared URL can be
  played by a device other than the one it was handed to. A transfer with no
  DeviceId at all is matched only by reports that carry none either, from
  its address. So another device reporting the same title, even from behind
  the same reverse proxy, does not silence it. Only a report that the client
  is playing counts: one made during the transfer or in the minute after it
  ends, or a start made just before it. A stop never counts, since it may be
  an earlier playback's arriving late, so replaying a title in a player that
  does not report is still scrobbled. HEAD requests, ranges the release
  cannot deliver, and players sampling the end of the file are not playback,
  so they wait for no report. Sends go out in order, one at a time, per
  service, stream and title, so a slow request is never overtaken by the
  next one (for example a resume overtaking the stop before it), and a slow
  or unreachable Simkl holds back nothing sent to MDBList, or the other way
  round. At most 16 wait behind a slow one. Past that, the oldest waiting
  send that a later one makes moot is skipped: a start, then a stop below
  80% followed by a later stop, then a watched stop followed by a later
  watched one. A stop is never skipped for a later start, so its resume
  position stands. On a graceful shutdown, sends already decided get up to
  3 seconds to go out, and a transfer the shutdown cut that is still
  waiting to learn whether its client reports is decided at once. A
  playback still running is not reported stopped: its client keeps playing
  and reports again after the restart. Anything still unsent after those
  3 seconds, or lost in a crash, is not retried. (When a transfer cannot be
  matched to its client, it is taken for a client that does not report, and
  a reporting client among them is reported twice rather than not at all.
  That happens with a player that sends no DeviceId of its own and plays a
  URL handed to another device, a client reporting from a different address
  than it streams from, or two clients with no DeviceId behind one address,
  where one reports. Forwarded headers are not trusted. A client whose first
  report comes more than a minute late is also reported twice, and an
  earlier playback's progress, delivered late after the replay began, can
  still silence the replay.) Stremio playback of the same title on the same
  stream is
  scrobbled from its own transfer as before, whatever a Jellyfin client is
  doing. Marking an item watched or unwatched by hand is not scrobbled.
- **Watched seasons and series** — marking a season or series watched
  (`POST /UserPlayedItems/{id}`, or `/Users/{userId}/PlayedItems/{id}`) marks
  its episodes, as Jellyfin does: every episode that has aired, by the same
  rules Next Up uses, and for a whole series its aired specials too (a special
  counts as aired unless it is dated in the future). Episodes still to air are
  left alone. Episodes already watched keep their date and play count, and
  episodes part-way through are marked watched and leave Continue Watching;
  favourites are kept. Marking unwatched (`DELETE` on the same routes)
  clears every episode in it, progress included. Either way the whole season
  or series is written at once, or not at all. A season or series shows as
  watched once every episode it counts is: its aired episodes, and any other
  already watched, such as one the metadata dates in the future (as Jellyfin
  counts any episode it has a file for, whatever its date). Its unwatched
  count and percentage show on its own page, in its season list and in the
  Favourites row; catalog rows and search results do not count episodes and
  show it unwatched. A season with nothing aired or watched stays unwatched,
  with nothing counted, and marking it changes nothing; Jellyfin calls such a
  season watched, but also hides it, where it is listed here. Marking watched
  needs the title's metadata to know what has aired, so it fails without it:
  502 while the metadata source is unreachable, and 404 while metadata is
  switched off for the stream, as the season's own page is then not found
  either. Marking unwatched does not need it, and neither does a favourite. An unmark that cleared episodes answers at once, the
  season unwatched and uncounted, without waiting on the metadata for the
  counts; its page shows them. While the metadata is unreachable, how many
  episodes a season has is unknown, so a favourite's answer shows the season
  uncounted and unwatched, and a lookup of its UserData answers the same when
  none of its episodes is watched, and otherwise fails (502) rather than
  guess.
  A season the metadata lists no episodes for is not found (404) when
  marking it watched, favouriting it or looking it up, and nothing new is
  stored for it. What a source that has since renumbered left under one can
  still be read and removed: its stored row is answered as stored, unmarking
  clears its stored episodes, and unfavouriting clears its favourite; each
  answers 404 only when nothing was stored. Beyond marking watched with
  metadata switched off, metadata that is unreachable or switched off never
  makes a 404: unmarking and favourites go ahead without it, and a UserData
  lookup answers or fails with 502 as above. Season and episode lists that
  cannot read the stream's play state fail (500) rather than show it wrong.
  `POST /UserItems/{id}/UserData` on a season or series sets its favourite
  and nothing else. Its `Played` is ignored, true or false: clients send
  their whole UserData back with every change, and a stale watched flag would
  otherwise rewrite every episode. So a body with `IsFavorite` succeeds
  (200) and changes only the favourite, even when it also says `Played`; a
  client that means to mark the season watched through this route gets the
  favourite and not the mark, and has to use `/UserPlayedItems`. A body
  without `IsFavorite` is refused (404), as before. (Jellyfin itself never
  marks episodes from this route either.)
- **Next Up** — the episode to watch next in each series the stream has been
  watching, worked out the way Jellyfin works it out: from the furthest
  episode watched, the first one after it that is neither watched nor unaired,
  continuing into the next season. Watching episodes out of order therefore
  goes on from the furthest, not from the gap, and the furthest still counts
  if the metadata no longer lists it. A series with nothing left that has
  aired is not listed. An episode with no air date takes the aired or unaired
  state of the last dated episode before it, so the undated rest of a season
  whose premiere is still to come is not offered. A season that starts undated
  in a series dated elsewhere is the exception, since TMDB and TVDB list an
  announced season before dating it: it counts as unaired unless a later
  episode has aired, so an older undated season stays eligible. A series with
  no air dates at all counts as aired throughout. Series come newest-watched
  first. An episode you are part-way through appears only when it is the one
  to go on with, the first after the furthest watched; a rewatch you left
  half-way is not offered. It carries its position, unless the client asks for
  resumable episodes to be left out (`EnableResumable=false`, which Jellyfin's
  web client sends because it shows those under Continue Watching). Then the
  series is left out rather than skipping ahead. `SeriesId` naming a series
  asks about that one, watched or not — an unwatched one offers its first
  episode — and `ParentId`, `NextUpDateCutoff` and the 100-series limit then
  do not apply. Any other `SeriesId` is ignored, as Jellyfin ignores it.
  `ParentId` naming a library narrows the list to that library's content type,
  since a series does not remember which catalog it was found in. Jellyfin
  narrows Next Up by library only, so any other `ParentId`, a series or season
  included, lists nothing. `NextUpDateCutoff` is honoured, including a time
  with no zone, which is read as UTC. `StartIndex`, `Limit` and
  `EnableTotalRecordCount` are also honoured. Limits:
  - **Specials are never offered.** No metadata source here says where a
    special airs among the regular episodes, which is what Jellyfin places
    them by. A Kitsu film is not offered either: it is shown as a
    one-episode series, but there is nothing to go on to.
  - **Only the 100 most recently watched series are looked at**, since each
    needs its episode list. A series watched less recently than that is not
    listed.
  - **The total can be short of the real count.** Series are looked at only
    until the page is filled, plus one past it, instead of all of them as
    Jellyfin does, so a home-screen row costs about as many episode lists as
    it shows, fetched 8 at a time, rather than a hundred. The total is exact on the last page. Before that,
    it is the episodes found so far, always at least one more than the page,
    and never more than there are. A client paging by it never asks for an
    empty page, but a count shown beside the row can read low.
  - **Rewatching (`EnableRewatching`) is not supported.**
  - **History belongs to the id a series was watched under.** A series
    watched through one metadata source and later browsed through another
    starts over in Next Up. Changing a profile's series source can also
    renumber the episodes behind the same id. A series watched both from an
    anime catalog and a series catalog under the same IMDb id is listed
    twice, once for each.
  - **An anime continues within its Kitsu entry**, since Kitsu lists each
    season or cour as an entry of its own.
- **Upcoming** — the episodes still to air in the series the stream follows,
  soonest first. Jellyfin lists every dated episode in its libraries from
  yesterday on; a catalog here has no end, so Upcoming follows the series the
  stream has watched (an episode watched or part-way through) or marked as a
  favourite — the series itself, not one of its seasons or episodes. Each
  series contributes one episode, the one it is waiting on: the first dated
  episode after the furthest watched that has not aired yet. A series with an
  aired episode still to watch, part-way through included, is Next Up's and
  is not listed, however soon its later episodes air. A favourite never
  watched is listed only while nothing of it has aired, with its premiere.
  Only episodes airing in the next 90 days are listed: a series waiting on
  one further out is left out, and no later episode stands in for it.
  Episodes airing at the same time are ordered by series name. A favourite
  is not history: it does not put a series in Next Up, and unfavouriting a
  series the stream has watched leaves it followed by that history. `ParentId`
  naming a series lists all of its dated episodes still to air in those 90
  days, whether or not the stream follows it, as Jellyfin's series page asks
  for them; a season narrows that to the season. An episode the metadata
  lists twice is listed once. A library narrows the followed series to its
  content type. Any other `ParentId` lists nothing. `StartIndex` and `Limit`
  are honoured. Next to Jellyfin:
  - **The total is exact.** Every followed series is looked at before a page
    is cut, since the list is sorted by air date. Jellyfin reports the size
    of the page it returns, and its clients find the end by a short page,
    which this gives them too.
  - **Each request looks at up to 200 series**: the 100 most recently
    watched, and up to 100 favourites besides, in its own bound so that a
    long history never crowds them out (a favourite watched long ago
    included). Never-watched favourites are taken in a fixed order, the
    favourite itself having no date. A series in both is looked at once, and
    at most 8 episode lists are fetched at a time. Nothing is cached between
    requests beyond what the metadata sources cache themselves, and every
    page asked for looks at them all again.
  - **Undated episodes and specials are never listed**, nor is an episode
    whose date the metadata gives in a form that cannot be read. An episode
    dated without a time counts as airing at midnight UTC that day, so it
    leaves Upcoming (and enters Next Up) from then.
  - **The dates are believed over playback**, as Next Up believes them. A
    series whose watched episode is dated in the future waits on the next
    dated episode, passing undated ones in between; an episode part-way
    through whose date is still to come is listed, with its position.
  - **A request the client abandons part-way answers nothing**, since a
    partial scan cannot say which episodes air soonest.
  - The limits on history and Kitsu under Next Up apply here too.
- **Favourites** — the heart (or watchlist) button on a movie, series, season
  or episode is kept per stream, server-side, alongside the play state, so
  each stream signed in has its own. Favourites follow the stream through a
  rename or a database switch, and are deleted with it. Stream names are
  compared with surrounding spaces trimmed, so a stream named `alice` and one
  named `alice` with a trailing space share one set, play state included.
  Clearing a favourite keeps the item's progress. Both route forms
  (`/UserFavoriteItems/{id}` and `/Users/{id}/FavoriteItems/{id}`) and the
  `IsFavorite` field of `/UserItems/{id}/UserData` are honoured, and the
  item's `UserData` reports `IsFavorite` on its own page and in season and
  episode lists. A `UserData` body applies only the fields that differ from
  what is stored, so a client sending its whole `UserData` back to change the
  favourite leaves the progress and last-played date as they were.
  A Favourites row (`Filters=IsFavorite`, `Filters=IsFavoriteOrLikes` or
  `isFavorite=true`) lists only favourites, filtered by `IncludeItemTypes` and
  paged with `StartIndex`/`Limit`. Under a library's `ParentId` it lists the
  favourites of that library's content type — movie, series or anime — since
  a favourite does not remember which catalog it was found in; an unknown or
  disabled library lists nothing. Under a series' `ParentId` it lists that
  series' favourite seasons and/or episodes as `IncludeItemTypes` names them;
  without it, the seasons, or the episodes with `Recursive=true`. Under a
  season's it lists its favourite episodes. A genre (`GenreIds`, `Genres`, or
  a genre's `ParentId`) keeps the movies and series of that genre, and a
  genre's `ParentId` only those of its content type. Genres are matched by
  their TMDB ids, as a library's genre listing matches them, even when a
  title's metadata comes from TVDB; only a title whose metadata was built
  without TMDB (Cinemeta) is matched by its own genre names. Any other `ParentId`
  lists nothing. The same filters narrow an `Ids` lookup, a `searchTerm` search or
  `Filters=IsResumable` to the favourites among its results that the
  `ParentId` admits, by the same rules; a search only finds movies and series,
  so under a series or season it finds no favourites. An `Ids` lookup with a
  favourites filter returns the Favourites row's own rows, so it never runs
  the search `JELLYFIN_RESOLVE_ON_OPEN` would for a title page. Without a
  favourites filter, `Ids`, `searchTerm` and `IsResumable` ignore `ParentId`
  as before. A favourite whose title no longer
  resolves is left out of both the row and its count, which means every
  favourite's title is looked up (from the metadata cache, for all but new
  titles, and once per series however many of its seasons and episodes are
  favourites) each time the row is listed. The row is in a stable order
  rather than sorted by name, and building it never runs a search. Episodes
  in it carry the same media sources as in their season's list. Catalog grid
  tiles do not carry a favourite flag, so a client that
  marks favourites on its grids shows them only on the title page and in the
  Favourites row.
- **Likes and dislikes** — the thumbs up and down on a movie, series, season
  or episode are kept per stream, server-side, on the same row as the play
  state, so they follow the stream through a rename, and through a database
  switch when the data is migrated (see [database.md](database.md)), and are
  deleted with it. `POST /UserItems/{id}/Rating?likes=true` likes the item
  and `likes=false` dislikes it; `DELETE`, or a `POST` with no `likes` (or a
  blank one), clears it. Any other value, `likes` given more than once, or a
  query string that cannot be decoded is refused (400) and nothing is
  written. The legacy `/Users/{userId}/Items/{id}/Rating` form works too, and
  the user id is ignored: the token names the stream. The answer is the
  item's `UserData`, which reports `Likes` as `true` or `false` and leaves it
  out when the item is unrated; it appears wherever `UserData` is already
  returned, in the lists that include it and from
  `/UserItems/{id}/UserData`. A season or series is rated as it is
  favourited: a season the metadata does not list cannot be given a rating,
  but one stored for it can be cleared, and a rating goes ahead when the
  metadata cannot be reached. A rating never changes progress, watched state,
  favourites or the episodes of a season or series, and it does not put a
  title in Continue Watching, Next Up or Upcoming. Not supported: the numeric
  personal `Rating`, and a `Likes` sent in the body of
  `POST /UserItems/{id}/UserData`, which is ignored as it always was. Likes
  are not filtered on: `Filters=IsFavoriteOrLikes` lists the favourites alone.
- **Language preferences** — the preferred audio language, preferred subtitle
  language, subtitle mode and "play default audio track" set in a client's
  account or user settings are kept per stream, server-side, and returned in
  the user's `Configuration` on every read, so a saved choice no longer
  reverts. A stream that never saved any reads Jellyfin's defaults (no
  language preference, subtitle mode `Default`, default audio track on).
  They follow the stream through a rename or a database switch, and are
  deleted with it. Both `POST /Users/{id}/Configuration` and
  `POST /Users/Configuration` are honoured; the token decides which stream is
  written, not the user id. Unlike Jellyfin, which resets whatever a body
  leaves out, a body may name only the fields it changes and the others keep
  their saved values. `null` or `""` clears a language. A body that is not a
  JSON object, or that carries a subtitle mode other than `Default`,
  `Always`, `OnlyForced`, `None` or `Smart` (by name, or by number 0–4), a
  default-track flag that is not `true`/`false`, or a language longer than
  255 characters, is
  refused with 400 and changes nothing. The rest of `UserConfiguration`
  (remembered track selections, next-episode autoplay, missing episodes, …)
  is accepted but not kept, and reads back at its fixed value.
  StreamNZB only stores these preferences: it picks no audio or subtitle track
  by language, and a media source still names its first audio track as the
  default. A client that applies the preference itself when choosing a track
  (Plezy does) honours it; one that plays the server's default track plays
  the release's default track, as before.

## What it deliberately does not do

- **No transcoding.** Every media source is offered as direct play. The file is
  served as it is, and the client's decoder decides what it can handle — the
  same principle the Stremio side follows. A device that cannot play HEVC
  10-bit will not be rescued here.
- **No server administration.** Nobody is a Jellyfin administrator, the admin
  included, so clients do not render dashboards, user management or library
  scans that would lead nowhere.
- **No live TV, no sync, no downloads, no plugins.** These are answered as
  empty rather than implemented.
- **Person filmography only, no studio filters.** `PersonIds` naming one
  TMDB person (the id a title's cast and crew carry) lists that person's
  movie and series credits, paged by `StartIndex` and `Limit` and narrowed by
  `IncludeItemTypes`. A title is listed under the id the libraries serve it
  with, its IMDb id, so it opens as the same item, with the same watched
  state, favourite and resume position. Adult titles, and credits with no
  IMDb id, are left out (never listed under a TMDB id), as are those TMDB has
  no record of.
  *Anime.* The IMDb id is looked up in the anime lists (the same Fribb list
  the anime search and playback use). When exactly one Kitsu entry carries
  it, the credit is listed as the item the Kitsu anime libraries serve: the
  same GUID, a series (an anime film too, as the libraries show it, with its
  one generated episode), so its watched state, favourite and resume
  position are shared with the anime library's item. Its genres are not
  TMDB's. When two or more entries share the IMDb id the credit is left out:
  none of them is picked, and it is not listed under its IMDb id either.
  When no entry carries it, it is listed under its IMDb id as before; the
  lists are incomplete and keep one IMDb id per entry, so that is not proof
  the title is not anime. Until the lists have been imported (shortly after
  the first start), a filmography that reaches a title answers `502` rather
  than list an anime under an id it may not keep; a database error is a
  `502` as well, never "no entry". `IncludeItemTypes` names the types the
  rows are served as: an anime film is in `Series`, not in `Movie`, so a
  `Series` request looks at the person's movie credits too, after their
  series credits (see "How much is looked at").
  Under a maximum certification such an anime must pass TMDB's rating (read
  first: a title it blocks costs no further lookup) and the rating of the page
  it opens. That page follows the profile's anime sources (Settings →
  Metadata) in their order, and the first that can serve it decides, by its
  own rating, as the page and playback decide (all three also hold the title
  to TMDB's rating of every TMDB record carrying the entry's IMDb id, a film
  and a series alike: those TMDB's find returns and the one the anime lists
  name, checked against the IMDb id; an IMDb id more than two records carry,
  a listed record TMDB gives another IMDb id, or records that do not include
  the credit, keep the title out); when TVDB serves it and the
  profile names Kitsu too, a Kitsu rating over the cap still keeps it out (a
  profile that names TVDB alone does not ask Kitsu). Kitsu cannot serve a title it
  has no record of (`404`); TVDB cannot without a key, without a TVDB series
  the anime lists map the entry to, or when it has no such series (`404`).
  When no source the profile names can serve it, the page cannot be opened
  and the title is not listed; Kitsu is not assumed as a fallback the profile
  does not name. Kitsu's rating is judged as the anime libraries judge it,
  from a record read strictly.
  The record must be one JSON object, with no field twice and well-formed
  Unicode, of the anime asked for (`data.id` the Kitsu id, `type` `anime`),
  with `attributes` carrying `nsfw` as a boolean and `ageRating` as a string
  or `null`. Kitsu sends both on every record, so `null` is the only
  "unrated", and only it follows the profile's "allow unrated"; a label
  outside Kitsu's `G`, `PG`, `R`, `R18` (an empty one included) is an answer
  that cannot be placed, and leaves the title out. A Kitsu read that fails
  (other than its `404`),
  or a record that is missing a field, has `attributes` or `data` null,
  repeats a field, is not valid JSON or answers for another record, ends the
  request (`502`) whatever the profile allows, so an incomplete record can
  never list a title as unrated. Kitsu's answer is cached under a key of its
  own, which the anime pages' reads of the same record never write, so a page
  read that answers late cannot replace the rating; reads of one record's
  rating run one at a time, so neither can another rating read. A cached
  record that fails this check is ignored and read again, and one that fails
  is never cached.
  When TVDB serves the page (TMDB `PG` and Kitsu `G` pass a cap of 13, but
  with TVDB first, TVDB `TV-MA` leaves the title out), its rating is judged
  as the TVDB page judges it, from `/series/{id}/extended` read strictly:
  status `success`, the series asked for, and `contentRatings` present, each rating with a name
  and a country. `contentRatings` empty or `null` is TVDB's "unrated" and
  follows "allow unrated"; a missing or damaged field, another record, or a
  failed read ends the request (`502`). The TVDB rating is cached apart from
  the TVDB pages' reads, under a key that also names the endpoint and API key
  as a digest, and a request that rests on it ends with an error, as for a
  TMDB change, when the TVDB key or endpoint changes while it runs. Waiting
  for TVDB's login, and the login itself, end with the request.
  The stream's maximum certification applies as it does to a library: a
  credit over it is left out, and one TMDB has no certification for is left
  out unless the profile allows unrated titles. A certification that could
  not be read is not "unrated": it ends the request (below), whatever the
  profile allows, and each certification is read before the credit's IMDb id.
  Only an answer that is a complete list of ratings, an empty one included,
  says a title is unrated. `null`, `{}`, a missing or null `results`, an entry
  that is not an object, a country whose `release_dates` (movies) or `rating`
  (series) is missing or null, a `certification` that is not a string, a field
  that appears twice (in any casing, so a later empty rating cannot erase a
  restrictive one), or anything after the JSON value is not an answer. It
  ends the request the way a timeout does and is kept nowhere. Text that is not well-formed Unicode is not an answer either: bytes that
  are not UTF-8, or a `\u` escape of a surrogate that is not half of a pair,
  which a JSON decoder would silently turn into a character no rating table
  knows (so `R` could read as unrecognized); correctly encoded Unicode is kept
  as it is. The genre lists the rows are named from are read strictly too (a
  list of genres with a whole-number id and a name, an empty list included),
  and a malformed one is a `502`; it is never cached, and a copy an earlier
  run cached that is not one is ignored and replaced by the next valid
  answer. So are the person's credits and each title's external ids. The
  credits must be the person's (`id`), with a `cast` and a `crew` list (empty
  is fine, missing or `null` is not) of objects that each have a whole-number
  `id` and a `media_type` string (an `adult` that is there must be a
  boolean; other display fields may be missing or `null`); a credit whose id
  is not positive, or whose type is not a movie or a series, is simply not
  listed. So `{}` is a `502`, never an empty filmography. External ids must
  be the title's (`id`) and carry `imdb_id`: a well-formed IMDb id, or `null`
  or `""`, which is TMDB saying there is none and leaves the title out; a
  missing or malformed `imdb_id` is a `502`, not "no IMDb id". A `404` is
  still "no such record". Only the filmography reads these answers this way: the catalogs and
  the playback gate read a title's certification, and every other Jellyfin
  route (`/Genres`, `/Genres/{name}`, `/Items/Filters`, library listings)
  reads the genre lists, as they always did, through the response cache, so
  an unrelated property that appears twice in TMDB's answer does not make
  them take a restrictive rating for "none", and a list with one entry that
  is not a genre still names the others. The response cache is the one it
  always was: the latest write to a key stands, written to memory first and
  the database second, so a write that is slow in the database cannot put an
  older body over a newer one in memory. It does not make the two layers one
  value: concurrent writers of one key can leave the database holding another
  body than memory until the entry expires, which is why no TMDB
  certification decision reads it. The answers the filmography reads
  strictly (credits, external ids, genre lists) are cached under keys that
  also name their TMDB source, the endpoint and token as a digest (never the
  token itself), so after the token or endpoint changes they are read again
  from the new source and never served from the old one, while a reload that
  keeps both reuses them. Entries cached before this, and the catalogs'
  lenient reads, keep their shared path-only keys. Kitsu and TVDB ratings
  are cached under their own `rating/` keys, as described above.

  *The certification authority.* The filmography does not read a
  certification through the metadata cache at all. A small authority owned by
  the server (memory only, no database, so a failing database cannot change an
  answer) reads it from TMDB with an uncached, strict request and keeps only
  what was learned, the age and whether there is one, never a stream's
  decision about it: each stream applies its own cap and its own "allow
  unrated" setting to the same kept answer, so one read serves them all. An
  entry is kept for 12 hours when TMDB has a rating and for 1 hour when it has
  none (the answer that becomes wrong when a rating is added, and the one that
  lets a title through where unrated ones are allowed), counted from the read,
  on a clock that does not run back. Movies and series are separate titles
  (their numbers overlap) and each belongs to the TMDB source it was read from.
  Rules it keeps:

  - One read per title at a time: requests for a title in flight join it; titles
    are read in parallel, up to 32 reads in the whole process. At that ceiling
    a title not already being read is refused (the request answers `502`, as
    for any failed certification) rather than queued; one already being read
    can still be joined by a request that is still there.
  - A read has its own 15-second deadline and belongs to no request: one
    request leaving does not stop the others waiting for it. A request that
    has ended starts no read and is never answered "unrated": its context is
    checked where the read would be reserved, so one that ends between its
    first check and its admission reserves nothing. A read whose own deadline
    (or the server's shutdown) has passed by the time its answer arrives
    publishes nothing, however valid the answer; its waiters are told the
    deadline passed. Whatever ends a read gives its slot back once.
  - A request that waited for a read uses what the authority holds when it
    wakes, not what that read returned: an entry that expired, was pushed out
    (at most 20,000 are kept; expired ones go first) or was replaced by a newer
    answer meanwhile is not used for a decision, so a request that waited
    never lists a title on an answer the authority no longer stands behind.
    Nothing is answered from an expired entry; it is read again.
  - A failed or invalid read is every waiter's error and is kept by no one; it
    is never "unrated".
  - Nothing is ordered by time: reads of a title never overlap, so none can
    overwrite a newer one, and the clock moving (or two answers carrying the
    same time) changes nothing.
  - Stopping the server cancels every read in progress and admits no new one.

  *When the TMDB source changes.* The authority belongs to the server, not to
  the settings snapshot a reload replaces, so a settings reload that keeps the
  TMDB source keeps what it has learned: editing a metadata profile, changing
  an unrelated setting, or rebuilding the client from the same endpoint and
  token changes nothing. A reload that changes the TMDB token or endpoint, or
  removes TMDB, starts a new epoch: everything read in the old one is dropped,
  a read of it still in progress is cancelled and its result thrown away.
  Two things are kept apart: the source's identity (a digest of the endpoint
  and the token, which reveals neither; neither is logged or used as a key)
  and its epoch, a number that advances at every actual change and is never
  reused. A source that leaves and comes back (A to B to A, A to none to A)
  is a new epoch with an old identity, so a request cannot tell the difference
  by comparing digests; it does not need to.

  A filmography takes its epoch together with its runtime snapshot, in one
  look, and does not exchange it: not for a newer epoch, and not for one with
  the same digest. It requires the epoch to be current when it asks for each
  certification (before reading the cached answer or joining a read), when the
  read it waited for finishes, before applying the profile's certification cap
  to the answer, before and after each identity lookup, after the credits are
  read and as the rows are returned. At each of those a retired epoch is an
  error (`502`), never an empty or an unrated success: a title is not listed
  because a source that has since been retired said it was unrated. The same
  holds for "no such person": TMDB's 404 for the credits is believed only if
  the request is still wanted and its epoch is current, otherwise it is an
  error (a deadline or a cancellation is that error, never "unknown person").
  The Jellyfin layer makes the same check once more just before it writes the
  page, after the rows' genre names are read, for every answer the provider
  had a say in: a list, and equally an empty page for an unknown person or a
  stream without metadata. What that guarantees is precise: a page is written
  only if, at the instant of that last check, the rows' source epoch was
  current. A request the filmography does not support is answered, empty,
  before any backend is asked, and has nothing to check. A page that is
  already being written when the source changes has been committed, and no
  check can recall it; the gap between the last look and the first byte is as
  short as the handler can make it, not zero.

  *What is not guaranteed.* A rating TMDB changes is seen after the entry
  expires, up to 12 hours (1 for an unrated title) later; that staleness is the
  provider's, bounded by those times, and is separate from the authority's own
  guarantee that it never uses an answer it knows was replaced. Several
  StreamNZB processes do not share the authority; each reads its own.

  *One runtime per request.* A filmography reads the credits, every
  certification and every identity from the TMDB client and configuration it
  began with, and a title's certification is never read from a runtime with no
  TMDB (which would look unrated); a missing client is an error. A reload that
  keeps the TMDB source lets the request finish as it was; one that changes it
  ends the request as above.

  *How much is looked at.* A person's eligible credits are their movies and
  series (as `IncludeItemTypes` asks; `Series` alone counts movies too, for
  anime films), each title once, named, not adult. The 60 most popular are the
  candidates, the only ones tried; the rest are never listed. For `Series`
  alone, series credits come first: the most popular series fill the 60, and
  movie credits (which list only when they are anime films) take the places
  left, so popular films cannot push every series out. The rows keep the
  popularity order. `Movie` alone, and `Movie,Series`, choose by popularity
  alone, as before. A candidate
  costs at most two TMDB reads (its certification, only under a cap, then its
  IMDb id), two indexed queries of the local anime lists, and, only under a
  cap and only for a title mapped to one Kitsu entry, the rating of the anime
  sources: one Kitsu and one TVDB read at most (with TVDB first, Kitsu is read
  too when the profile names it, for its restriction), and TMDB's records for
  its IMDb id: one find, then one more read at most, the rating of a second
  record or a check of the record the anime lists name when find does not
  return it (the credit's own rating and ids are already read; a title that
  needs more is left out); at most
  8 candidates (workers) at a time per request. A cold request without a cap
  makes at most 61 provider reads; under a cap at most 241 when the profile
  names one anime source, or Kitsu first serves the title, and no TMDB read
  follows the find (1 for the credits, and 4 for each of the 60, the rating
  reads within the same 8 workers), and 361 at most (6 for each), not
  counting a TVDB login when its token has expired, and it returns at most
  60 rows: the candidates that resolve.
  Naming the rows' genres can add the movie and the series genre lists, 243
  reads in all along the whole Jellyfin path. Those are logical reads:
  answers TMDB and Kitsu have given are served from the response cache, in
  memory or persisted, and cost no request. The request and its rows' genre names run
  under one 20-second deadline (the credit and identity reads within it get
  15); when the client leaves or a deadline passes, nothing further is read,
  including a wait for the cache's database, and the answer is an error.

  *Errors and paging.* A candidate is left out only on a definitive answer
  (no record, no IMDb id, over the certification, an IMDb id several anime
  entries share, or a type the request did not ask for). A timeout, an HTTP error,
  an answer that does not decode, or the request ending, on any read, answers
  `502` and lists nothing: the first failure stops the candidates not yet
  started, nothing is retried within the request, and a failed read is not
  cached, so asking again repeats only what is missing. So does a genre list
  that cannot be read when the rows are named: a row without its genres is
  not the person's filmography. A `200` is therefore never thinned by a
  transient fault, and it is the same on every page while TMDB's cached
  answers are. It is not stable beyond that: when a cached answer expires and
  TMDB's has changed (a popularity, a new credit), when a title TMDB had no
  record or IMDb id for gains one, or when the cache lost an entry, the set
  can differ from one request to the next, and pages requested across that
  change can repeat or skip a title; the server keeps nothing that would hold
  it still. An unknown person, or a stream without metadata, answers an empty
  list.

  *What it is not.* Credits are not checked against a library's rows: the
  server keeps no index of what a library holds. A title can appear here that
  no library of the stream lists, library rows without a poster are hidden
  (the profile's "hide incomplete" setting) but credits without one are not.
  Identity is shared with the anime libraries only for titles the anime lists
  map to exactly one Kitsu entry. An anime the lists do not map by its IMDb
  id is listed under that IMDb id while an anime library serves it under its
  Kitsu id: two items. And the TMDB movie and series libraries do not consult
  the anime lists, so a mapped anime film the TMDB movie library lists under
  its IMDb id (as a movie) is a different item from the filmography's (and
  the anime library's) Kitsu series.

  *Which requests it answers.* The parameters are a closed list: `PersonIds`,
  `IncludeItemTypes`, `StartIndex` and `Limit`, which it implements; `api_key`,
  `apikey`, `UserId`, `Fields`, `EnableUserData`, `EnableImages`,
  `EnableImageTypes`, `ImageTypeLimit`, `EnableTotalRecordCount` and
  `Recursive`, which only shape the answer; `SortBy` and `SortOrder`, which
  are accepted and ignored (the set is returned in popularity order, so a
  client that sorts by name sees it unsorted); and `IsMissing=false`,
  `ExcludeLocationTypes=Virtual` and `CollapseBoxSetItems=false`, whose only
  accepted value is one the credits already satisfy. That is the request
  Swiftfin's person page sends, and its `SortBy=Random&Limit=1` probe; no
  other client's traffic has been looked at. Any other parameter with a value
  (`IsMovie`, `MinWidth`, `AudioLanguages`, `PersonTypes`, `ExcludeItemTypes`,
  `ParentId`, `Ids`, a search, `IsFavorite`, `IsPlayed`, `Filters`, a genre,
  `Years`, an unknown name) is a selector the credits cannot apply, so the
  request answers an empty result with the requested `StartIndex`; so do
  `Person`, `Studios` and `StudioIds` (the metadata carries no studio), a
  `PersonIds` that is malformed, a legacy name-derived id, or names more than
  one person (any or all of them is not something to guess at), and a raw
  query that does not parse and might have dropped one of those. A pair the
  parser refused is judged by its key alone: a key that decodes is a filter
  only if it is one (`Fields=productionstudio%zz` is a `Fields` parameter and
  the listing goes on), and a key that does not decode (`Pers%zzonIds`), or a
  `;`-joined or percent-encoded name that decodes to a filter, is answered
  empty. None of these runs a catalog, metadata or play-state call. Every
  occurrence of a parameter counts, in any casing and spelling, so a blank
  first value hides nothing; a blank or absent parameter changes nothing.
  A parameter name is read for these filters in one place, for choosing the
  listing and for the filmography alike: names are ASCII, in any casing and
  percent-encoding (`%50ersonIds` is `PersonIds`). A name that is not ASCII but
  that case-folds to one of them (`PerſonIds` with the long s) is never taken
  for the filter and never an ordinary listing either: it names a filter this
  server cannot honour, so the answer is empty. Other non-ASCII names are
  ordinary unknown parameters.
  Repeated `StartIndex` or `Limit` values, in any casing, must all say the
  same number (`1`, `01` and ` 1` do); two that differ answer empty from the
  start of the list instead of one of them, which would depend on the order
  the server read them in. Other listings keep their paging as it was. A client that sends a parameter outside
  the list gets an empty page rather than a wider one, and the list grows when
  a client's request shows a parameter that is harmless. Requests that name no
  person are unaffected.

## Failover

When a release stops being playable mid-stream, the endpoint redirects to the
next candidate exactly as the addon does, presenting it as a media-source
switch. The client re-issues its Range request against the new slot rather than
receiving the tail of a different file. The access token is carried in the
redirect URL, since a client that sent it in a header may not replay the header
on a redirect.

## How a player authenticates

The app that fetches the video is not the client that signed in. It is handed a
URL and plays it with no session of its own — no `Authorization` header, no
`api_key` — because neither Jellyfin SDK attaches credentials to a stream URL.

So each media source carries the stream's token in two places, and clients take
whichever they read:

- **`Path`**, the full stream URL, played verbatim by Findroid and by Wholphin.
- **`ETag`**, which Swiftfin and Wholphin copy into the `tag` parameter of a URL
  they build themselves.

Both are accepted on the stream route and nowhere else, so a token lifted off
either one opens a single video and cannot list a library or read progress.

This is why **`addon_base_url` has to be right** for the Jellyfin endpoint, not
just for Stremio: it is the address baked into `Path`. If it points somewhere a
client cannot reach, clients that play `Path` fail while clients that build
their own URL keep working — which looks like "it works on my phone but not on
the TV" rather than like a misconfiguration.

## Browser and desktop clients

A client built on web technology (a browser app, or an Electron or Tauri
desktop app) runs on a different origin from StreamNZB, so the browser applies
CORS. A request that sends a custom header such as `Authorization` first needs
an unauthenticated `OPTIONS` preflight; a simple request does not. The
endpoint answers a preflight with `204`, allowing any origin
(`Access-Control-Allow-Origin: *`), the methods it serves and the request
headers the client asked for. Every other response the Jellyfin handler
produces carries the same origin header, errors included, so the client can
read a `401`. The bare `/jellyfin` redirect that Go's mux issues is not
produced by the handler and does not carry it; use the URL with a trailing
slash or a path beneath it.

The policy is a wildcard and is not configurable. That has consequences:

- A script on any website can read the public responses of an instance it can
  reach, such as the server name, version and id.
- Protected routes still need a valid stream credential, and are refused with
  `401` without one.
- Requests made with credentials mode `include` cannot use a wildcard origin;
  the browser rejects the response. Clients are expected to send the token in
  a header or query parameter, as Jellyfin clients do.

This has not been tested end to end against a specific browser or desktop
client.

If StreamNZB sits behind a reverse proxy, do not make the proxy add its own
`Access-Control-Allow-Origin`. Two values on one response make a browser reject
it; let StreamNZB's header through, or strip it at the proxy and set yours.

## Notes

- **Changing the server id makes every client forget its login.** The id is
  generated once on first start and never rotated; it is what clients key their
  saved server and its state by.
- **Media source ids are GUIDs.** The Jellyfin API types the field as a plain
  string, but enough clients parse it as a GUID — and crash when it is not one —
  that it is not worth being right about.
- Clients that prefix routes with `/emby` are answered too — those are the same
  routes under an older name.
