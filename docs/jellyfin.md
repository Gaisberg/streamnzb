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

### Quick Connect

A client that offers **Quick Connect**, such as the official Android TV app,
signs in without typing a password:

1. In the client, choose Quick Connect. It shows a six-digit code.
2. In the dashboard, open **Streams**, pick the stream the device should sign
   in as, and enter the code in its **Jellyfin** panel. Press **Look up**.
3. Check the app and device it shows, then press **Authorize for** that stream.
   The client signs in within a few seconds.

What to know:

- **Only the dashboard admin can authorize.** A stream's token or password
  grants nothing there. The admin account itself cannot be authorized, for the
  reason it cannot sign in.
- **The device details are what the client reported**, not something checked.
  Authorize a code you have just seen on a screen you recognise.
- **A request lives ten minutes from the moment the client asked**, whether or
  not it was looked up or approved, and approving does not extend that. The
  client must collect its sign-in within the window, once. After that, or after
  a restart, it asks again for a new code.
- **The client ends up with the stream's token**, the same as signing in with a
  password, so there is no per-device sign-in to revoke. The token is checked
  again when the client collects it: renaming the stream in between is fine,
  but regenerating its token, or deleting it (even to recreate one with the
  same name), makes that sign-in fail. Regenerating a stream's token later
  signs out every client, however it signed in.
- **Limits.** At most 256 requests wait at once, and a client address may ask
  10 times a minute (60 for the server as a whole). The address is the one the
  connection came from; a forwarded header is not trusted, so behind a reverse
  proxy every client shares the proxy's allowance, and using it up stops other
  clients from starting Quick Connect for a while (password sign-in is not
  affected). Entering several codes in the dashboard that match no request makes
  further tries wait a moment; this is separate from the admin login's own delay.
- **The poll puts a secret in the URL.** Clients poll
  `/jellyfin/QuickConnect/Connect?secret=…`, as the Jellyfin protocol has it.
  StreamNZB masks it in its log, but a reverse proxy that records full request
  URLs will keep it. The secret is a bearer credential: once the request is
  approved, whoever presents it can collect the sign-in, the device that asked
  or not, and only once, within the request's ten minutes. Keep the poll out of
  the proxy's access log; [Remote access](remote-access.md#reverse-proxy-with-https)
  has the nginx setting. The code you type into the dashboard is never in a URL.
- **Not supported:** approving from inside a signed-in Jellyfin client
  (`/QuickConnect/Authorize`), and the older `GET /QuickConnect/Initiate`.

Each stream is its own Jellyfin user: its own libraries (whatever catalogs its
metadata profile enables), its own filters, and its own watch progress. One
stream never sees another's.

## What a client gets

- **Libraries** — one folder per enabled browse catalog, paged as you scroll.
- **Collections** — catalogs grouped into [collections](metadata.md#collections)
  on the metadata profile move into one **Collections** library, listed first,
  as a box set each with its own tile, background and logo. A box set lists its
  catalogs' titles together, a page of each in turn, with a title several of
  them carry listed once, and ends at 500 titles as a library does. It cannot
  be favourited or marked watched, and search does not return it.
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
  never looks one up, and nothing starts a search.
  Name-only credits (TVDB, Cinemeta) keep showing as before, photos included,
  but get no TMDB-backed person page. A title's metadata refresh replaces an
  older name-derived id only where TMDB identifies the person, and a link
  cached from before may keep answering 404 until then.
- **Filmography** — a TMDB-backed person page lists the person's movies and
  series (`/Items?PersonIds=<person>`, with `IncludeItemTypes` and paging),
  and the person reports how many of each there are (`MovieCount`,
  `SeriesCount`), which is what makes clients show the sections.
  - The list is the person's 60 most popular TMDB credits of the asked types
    (cast and crew, each title once, adult titles left out), in popularity
    order whatever sort the client asks for.
  - Each title is listed under the id the catalogs serve it with, so it is
    the same item, with the same watched state, favourite and resume
    position: its IMDb id, or `tmdb:<id>` when TMDB knows no IMDb id. An
    anime series the anime lists place by its TVDB id is listed as its Kitsu
    entry, as the anime catalogs, search and TVDB anime search list it; an
    anime film keeps its IMDb id, as the movie catalogs list it.
  - The exception is the TMDB series catalogs, which may list such an anime
    series under a separate IMDb id. The two are different items, so watched
    state and favourites set on one do not show on the other.
  - A title whose ids cannot be read right now is left out rather than listed
    under a second id.
  - Titles pass the stream's certification cap, unreleased window and
    incomplete-metadata setting, and get the profile's poster overlay, as
    catalog rows do.
  - Paging is by position in that list, as catalog pages are: a page is
    identified and filtered on its own, so a title left out shortens its own
    page and never moves a later title onto an earlier page. A page can
    therefore hold fewer titles than asked, or none, while later pages
    still have some.
  - The counts are approximate: they count the credits before any title is
    identified or filtered, so titles the certification cap or the other
    settings leave out still count, and a section can list fewer titles than
    its count. Counting reads the person's credits only. The listing total
    is the same candidate count until a page reaches the end of the list;
    that page reports the titles actually served up to it, as a catalog's
    last page does. The count reveals no title: the person page's
    TMDB biography is shown unfiltered already.
  - Two credits that resolve to the same item (two TMDB entries for one
    Kitsu anime, say) are listed once within a page, but can appear on two
    different pages.
  - A failed lookup lists nothing; the person page itself still opens. The
    15-second deadline limits title identification only: once it passes, no
    further title is identified, but an identification already sent to TMDB
    runs on. The certification check that follows is the catalogs' shared
    one and does not stop at the deadline, so it can still start TMDB
    requests after it. The 10-second timeout bounds each TMDB request, not
    the whole listing, as for every catalog.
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
  stop is not sent rather than guessed. MDBList is reported to through its
  Scrobble v2 API, under the name **StreamNZB (Jellyfin)**: it also hears a
  pause when the client says it paused (once) and a start when it resumes.
  Simkl hears neither. A pause saves a resume position without recording a
  play, with one exception of MDBList's own: starting the next episode of a
  show also records the previous one, at the time it was paused, if it was
  paused past its watched mark and never stopped. A
  playback that reports nothing at all for 30 minutes — an app closed
  mid-play — is reported stopped at the last position the client gave, never
  further, and reporting again starts it anew; one that was paused when it
  went quiet sends MDBList no stop, at any position, but one more pause, in
  case the first never arrived (Simkl still gets its stop). That last pause is
  best effort, may repeat one that did arrive, and is left out if another
  playback of the same title on the stream has since started, paused, resumed
  or stopped, or been scrobbled from the bytes served to a Jellyfin client.
  Going back to an earlier device therefore counts once it pauses, resumes or
  stops there; progress and repeated paused reports alone do not. This goes by
  the order reports arrive in, so with two devices playing the same title at
  once, the one that goes quiet last can still move the resume position back.
  MDBList pauses whatever else the same
  name left playing, so a start on a second device of the stream, or on
  another stream linked to the same MDBList account, shows the first one as
  paused there. A client that sends no
  playback reports is scrobbled from the bytes served — start and stop, as a
  Stremio player is (to MDBList through its original scrobble API, with no
  pause or resume) — once it has gone a minute without reporting: its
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
  so they wait for no report. Sends go out in order, one at a time, so a slow
  request is never overtaken by the next one (for example a resume
  overtaking the stop before it). A stream's Jellyfin sends to MDBList,
  whatever the title or device, take one turn each in a single queue, so one
  episode's pause is not overtaken by the next one's start; a slow request
  delays the rest of that queue for up to 15 seconds. Sends to Simkl are
  queued per stream and title, and a slow or unreachable Simkl holds back
  nothing sent to MDBList, or the other way round. There is no order between
  two streams, even on one account, or between Jellyfin and Stremio playback,
  and after a timeout MDBList may still process the request late. Delivery is
  best effort: at most 16 wait behind a slow one. Past that, the shared
  MDBList queue drops the oldest start or resume, then the oldest pause or
  stop below 80%, then the oldest watched stop, and logs a warning. A
  per-title queue skips the oldest waiting send that a later one makes moot:
  a start, then a stop below 80% followed by a later stop, then a watched
  stop followed by a later watched one; a stop is never skipped for a later
  start, so its resume position stands. On a graceful shutdown, sends already decided get up to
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
- **No studio filters, and person filters only as a filmography.** A listing
  that names a person or a studio (`PersonIds`, `Person`, `Studios` or
  `StudioIds` with any value other than blank) answers an empty result with
  the requested `StartIndex`, instead of the unfiltered library, and runs no
  catalog, metadata or play-state call. The one exception is a single
  TMDB-backed `PersonIds` with nothing else that narrows the listing, which
  is the person's filmography (above). Anything else alongside it (`ParentId`,
  `Ids`, a search, favourites or other `Filters`, genres, years, a
  `PersonTypes` role, a second person, a name-derived person id or a repeated
  `IncludeItemTypes`) keeps the empty answer. A query that does not parse is
  never a filmography. Parameters that only shape the answer (`Fields`,
  `SortBy`, `Recursive`, image options) are fine. The
  metadata carries no studio, so there is nothing to filter on, and an
  unfiltered answer would show unrelated titles. A blank or absent parameter
  changes nothing, and `PersonTypes` alone is not a filter.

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
