# Custom result formats

Result formats are **profiles**: a named pair of templates — the **name
template** (the short label on the left of each result) and the **description
template** (the multi-line detail text) — created on the **Formatting** page
(under Settings) and bound to streams from the Streams page, so one format can
be reused across streams. A stream with no profile bound renders the built-in
format. The editor auto-saves and shows a live preview rendered by the
backend; a template that fails to compile is rejected at save time and can
never break stream responses — the built-in format is the fallback at render
time.

A Jellyfin client gets the same format (see [Jellyfin endpoint](jellyfin.md)):
each release's media-source name — what a version picker shows — is the
rendered name template, then the rendered description template, one after the
other on separate lines. Either half may be left empty and the other still
applies; a stream with no format, or whose templates render nothing, is named
by the release title. Unlike Stremio, Jellyfin never fills in the built-in
description for a half you leave empty. Each template is capped at 1000
characters, as it is for Stremio. Each template is normalized the same way as
for Stremio (blank lines and trailing spaces are dropped), and the remaining
line breaks are kept, so how a client draws a multi-line name is up to the
client.

Upgrading from per-stream inline templates converts them automatically:
streams sharing identical templates collapse onto one shared profile
("Custom", "Custom 2", …) and are bound to it, so nothing changes visually.
Renaming a profile follows into every stream bound to it; deleting one
unbinds its streams, which fall back to the built-in format.

Templates use [Go template syntax](https://pkg.go.dev/text/template) over each
release's parsed data.

## Fields

| Group | Fields |
|---|---|
| Request | `.Service` `.Stream` `.Content` `.Index` `.Count` `.TopScore` `.TopScoreWithoutResolution` `.Kind` `.IsAnime` `.OriginalLanguage` |
| Release | `.ReleaseTitle` `.Size` `.Indexer` `.Variants` `.VariantIndexers` `.Grabs` `.Age` `.Duration` `.Score` `.ScoreWithoutResolution` `.Avail` `.Library` `.Caps` `.MatchedRules` |
| Measured | `.Verified` `.Probed.VideoCodec` `.Probed.AudioCodec` `.Probed.Width` `.Probed.Height` `.Probed.Profile` `.Probed.BitDepth` `.Probed.HDR` `.Probed.DolbyVision` `.Probed.HasHDRFallback` `.Probed.DynamicRange` `.Probed.TracksProbed` `.Probed.AudioLanguages` `.Probed.SubtitleLanguages` `.Probed.AudioStreams` `.Probed.SubtitleStreams` |
| Availability | `.Availability.Status` `.Availability.Known` `.Availability.OnMyBackbone` `.Availability.CheckedDaysAgo` `.Availability.Compression` |
| SeaDex | `.Seadex.Checked` `.Seadex.Known` `.Seadex.Best` `.Seadex.Alternative` `.Seadex.DualAudio` |
| Parsed | `.ParsedTitle` `.Year` `.Date` `.Resolution` `.Quality` `.Codec` `.BitDepth` `.Bitrate` `.Container` `.Extension` `.Group` `.Edition` `.Network` `.Site` `.Country` `.Region` `.Audio` `.Channels` `.HDR` `.Extras` `.ParsedSize` `.Languages` `.LanguageFlags` `.Subtitles` `.LanguageSource` `.ParsedLanguages` `.ParsedSubtitles` |
| Episode | `.Season` `.Episode` `.Seasons` `.Episodes` `.EpisodeCode` `.Volumes` |
| Flags | `.Proper` `.Repack` `.Remastered` `.Upscaled` `.ThreeD` `.Scene` `.Retail` `.Hardcoded` `.Dubbed` `.Subbed` `.DualAudio` `.Commentary` `.Complete` `.Documentary` `.Unrated` `.Uncensored` `.PPV` `.Adult` `.Convert` `.Trash` `.Torrent` |

List fields (`.HDR`, `.Audio`, `.Channels`, `.Extras`, `.Languages`, `.LanguageFlags`, `.Subtitles`, `.ParsedLanguages`, `.ParsedSubtitles`, `.Seasons`,
`.Episodes`, `.Volumes`) render comma-separated by default and work with
`range`, `index`, and the list helpers below. `.Caps` is the ffprobe-verified
media summary, present on library releases only. `.Duration` is the humanized
runtime (`1h 52m`), filled when the indexer reports one (e.g. Easynews — newznab
NZBs don't carry a runtime) or, for probed library releases, from the ffprobe
measurement of the file itself.

The **Flags** group is the release name's own claims about itself, each a
plain yes/no. Four are worth calling out because what they mean is not obvious
from the name: `.DualAudio` marks a release carrying two audio languages,
`.Convert` one re-encoded from another format, `.Trash` one the parser reads as
junk (a cam, a telesync, a re-upload of a re-upload), and `.Torrent` a name
shaped like a torrent release — which says where the name came from, not
anything about the posting. `.Extras` is the extra-content tokens in the name
(`Sample`, `Featurette`), which is how a release that is not the feature
itself announces it.

`.ParsedSize` is the size token the name spells out (`1.4GB`) — the group's
claim, not a measurement. Use `.Size` for the posting's actual size; most
names carry no such token and leave this empty.

`.Bitrate` is the release's average bitrate as text (`21.5 Mbps`). Titles
almost never spell one out, so it is derived instead. For a probed library
release it is measured: the media file's exact size over the container's own
duration. For everything else it is an estimate: release size against the
indexer-reported duration when there is one, else against the title's
metadata runtime (per episode for multi-episode releases). It stays empty when
none of those are known, or for a season pack whose episode count the title
does not reveal — and the estimates are approximate, since release size
includes container and posting overhead.

`.Variants` is how many interchangeable copies of the release the search
merged, counting the one that plays first — `1` means no other indexer listed
it, anything higher is how many NZBs playback can fall back to without leaving
this release (see [Same-release variants](search-queries.md#same-release-variants)).
`.VariantIndexers` names them, the playing copy first.

```
{{if gt .Variants 1}}Variants: {{.Variants}}{{end}}
```

`.Library` is true once the release's NZB is stored locally, and `.Indexer`
then reads `StreamNZB Library - <original indexer>`. A release that was an
indexer hit when the stream list was built flips to both the moment it plays
through and is saved, including on a reload served from cache — from then on it
replays from the stored NZB and spends no indexer download.

### Anime and content kind

`.IsAnime` is the classification StreamNZB already made for this request —
Kitsu when the request came from a Kitsu catalog, TMDB genres otherwise — not a
guess from the release name. `.Kind` is the full content kind: `movie`,
`series`, `anime_movie` or `anime_show`.

```
{{if .IsAnime}}🌸 {{end}}{{.Resolution}}
```

`.OriginalLanguage` is the requested title's original language from metadata
as an ISO 639-1 code, empty when it did not say. `.Languages` holds the same
codes for the release: what the name says, the language the indexer tagged it
with, and — for a probed library release — the audio tracks ffprobe read,
whichever spelling the source used (`Arabic`, `ara` and `ar` all arrive as
`ar`). The indexer's tag is regularly the only place a dub's language appears
at all, so the sources are a union rather than one falling back to the other. Use `has`, which is membership on the list;
`contains` is a substring test over the list's text and would light up `en`
inside `French`. A badge for original-audio releases needs no per-language
line:

```
{{if and .OriginalLanguage (has .OriginalLanguage .Languages)}}🎙 original audio{{end}}
```

`.LanguageFlags` is the same list as flag emojis:

```
{{if .LanguageFlags}}{{join .LanguageFlags " "}}{{end}}
```

It is shorter than `.Languages` more often than not. A flag stands for a
country, not a language, and one that reads back as the wrong language is worse
than none — so Turkish, Persian and the Indian languages other than Hindi have
no flag here and appear in `.Languages` only. See
[Using with AIOStreams](aiostreams.md) for why the distinction matters to an
aggregator reading the description.

`.Subtitles` is the release's subtitle languages, as the same codes: what the
name spells out (`Arabic.Subs`), merged with the indexer's `subs` tag and, for
a probed library release, the subtitle tracks ffprobe found. `flags` renders
any list of codes the way `.LanguageFlags` renders `.Languages`:

```
{{if .Subtitles}}📝 {{join (flags .Subtitles) " "}}{{end}}
```

#### Which source said so

`.Languages` and `.Subtitles` are merges, so neither can answer "did the
*name* claim this, or did it come from the indexer's tag or the file's
tracks?" Three fields separate the sources:

| Field | Answers |
|---|---|
| `.LanguageSource` | which account of `.Languages` answered: `measured` (the file's audio tracks were read), `reported` (the indexer's tag contributed), `inferred` (the name alone), or empty when nothing said anything |
| `.ParsedLanguages` `.ParsedSubtitles` | the release name's own two lists, as the same codes |
| `.Probed.AudioLanguages` `.Probed.SubtitleLanguages` | what ffprobe actually read, for a probed library release |

`.LanguageSource` speaks for the audio languages only. A probe that read no
tracks still measures the video, so `.Verified` can be true while this says
`inferred`.

The parsed lists are what let a badge mark a claim the file does not back:

```
{{if and .Verified .ParsedSubtitles}}{{if not (has (first .ParsedSubtitles) .Probed.SubtitleLanguages)}}⚠ subs claimed, not found{{end}}{{end}}
```

jhin folds the subtitle languages a name spells out into its languages as
well, which is correct — a subtitle track is still one way to watch a release
in that language — but it means `.ParsedLanguages` alone cannot say which of
them is spoken. `without` gives the spoken ones:

```
{{join (without .ParsedSubtitles .ParsedLanguages) " · "}}
```

### Matched rules

`.MatchedRules` lists the profile [rules](rules.md) that paid out on this
release, in the order they are configured. Each entry has `.Name` and `.Score`:

```
{{range .MatchedRules}}[{{.Name}}] {{end}}
{{range .MatchedRules}}{{.Name}} {{score .Score}} · {{end}}
```

It is empty when no profile ran or nothing matched. Rules that *rejected* a
release never reach a template — the release is gone by then.

### Measured properties

`.Probed` is what ffprobe found in the actual file. It is only populated for
library releases, since a fresh indexer hit has never been opened — guard with
`.Verified`:

```
{{if .Verified}}{{.Probed.DynamicRange}} {{.Probed.BitDepth}}-bit{{end}}
```

`.Probed.DolbyVision` and `.Probed.HDR` are independent, so a DV release with
an HDR10 base layer is tellable apart from one without — the difference between
a file that looks right on a non-DV TV and one that does not.
`.Probed.HasHDRFallback` answers that directly, and `.Probed.DynamicRange`
renders it as `DV + HDR10`, `DV only`, `HDR10`, or empty for SDR.

`.Probed.AudioLanguages` and `.Probed.SubtitleLanguages` are the tagged track
languages as ISO 639-1 codes, the same codes `.Languages` holds. Guard on the
list itself rather than on `.Verified`: a library item probed before the
tracks were captured is verified and has none, and a probed file whose muxer
tagged nothing has an empty list — both should fall back to what the name
claims rather than print a bare marker. One line then covers every case:

```
{{if .Probed.AudioLanguages}}⛿ {{join .Probed.AudioLanguages " · " | upper}}{{else if .Languages}}⛿ {{join .Languages " · " | upper}}{{end}}
```

`.Probed.AudioStreams` and `.Probed.SubtitleStreams` count tracks whether or
not they carry a tag.

### Availability

`.Avail` stays the plain "reported available" boolean it has always been.
`.Availability` is the full record: `.Status` is three-valued (`available`,
`unavailable`, `unknown`), `.OnMyBackbone` reports the release healthy on a
backbone this stream's providers use, and `.CheckedDaysAgo` is how stale the
record is (`-1` when it carries no timestamp).

```
{{if .Availability.OnMyBackbone}}✅{{else if eq .Availability.Status "unknown"}}·{{end}}
```

### SeaDex

`.Seadex` is [SeaDex's](https://releases.moe) recommendation for the requested
anime, judged against this release's group — see [SeaDex in
rules](rules.md#community--from-seadex) for how the lookup works. `.Best` and
`.Alternative` are per-title judgments, so a badge built on them marks releases
recommended for *this* anime rather than groups with a good name in general:

```
{{if .Seadex.Best}}🥇 SeaDex best{{else if .Seadex.Alternative}}🥈 SeaDex pick{{end}}{{if .Seadex.DualAudio}} · dual audio{{end}}
```

`.DualAudio` is SeaDex's own flag on the group's recommended release, so it
marks dual audio even when the release name does not say so.

`.Checked` reports a lookup ran at all (only anime requested through Kitsu is
looked up), and `.Known` that SeaDex has an entry for the title. Both are false
for everything else, so the badge above simply renders nothing outside anime.

## Helpers

String helpers accept any field — list fields are coerced to their
comma-separated text.

| Helper | Example | Result |
|---|---|---|
| `size` | `{{size .Size}}` | `1.83 GB` |
| `score` | `{{score .Score}}` | `+2850` |
| `join` | `{{join .HDR "\|"}}` | `DV\|HDR10` |
| `flags` | `{{join (flags .Subtitles) " "}}` | `🇸🇦 🇫🇷` — codes as flag emojis, ambiguous ones skipped |
| `upper` / `lower` | `{{upper .Codec}}` | `H265` |
| `title` | `{{title .ParsedTitle}}` | `Ted Lasso` |
| `smallcaps` | `{{smallcaps .Network}}` | `ɴᴇᴛꜰʟɪx` |
| `trim` | `{{.Group \| trim}}` | |
| `replace` | `{{replace .Resolution "2160p" "4K"}}` | `4K` |
| `remove` | `{{remove "DD" .Audio}}` | drops every `DD` |
| `translate` | `{{translate "0123456789" "₀₁₂₃₄₅₆₇₈₉" .Score}}` | `₂₈₅₀` |
| `truncate` | `{{truncate 24 .ParsedTitle}}` | cut to 24 runes + `…` |
| `default` | `{{.Group \| default "unknown"}}` | fallback when empty |
| `exists` | `{{if exists .HDR}}…{{end}}` | non-empty test |
| `length` | `{{if gt (length .Audio) 1}}…{{end}}` | list size / rune count |
| `sortAsc` / `sortDesc` / `sort` | `{{join (sortAsc .Audio) " · "}}` | sorted copy |
| `first` / `last` | `{{first .Audio}}` | list edge element |
| `union` | `{{join (union .Languages .Subtitles) " · "}}` | both lists, repeats dropped, first-seen order |
| `without` | `{{join (without .Languages .Subtitles) " · "}}` | subtitles not already in languages |
| `without` | `{{join (without .ParsedSubtitles .ParsedLanguages) " · "}}` | the languages the name claims as spoken, not subtitled |
| `contains` | `{{if contains "DV" .HDR}}…{{end}}` | substring test |
| `hasPrefix` / `hasSuffix` | `{{if hasPrefix "2160" .Resolution}}…{{end}}` | prefix/suffix test |
| `add` / `sub` / `mul` / `div` / `mod` | `{{div 100 .Score}}` | integer math on the value |
| `min` / `max` | `{{.Score | div 100 | min 50}}` | smaller / larger of the two |
| `repeat` | `{{repeat "▰" 3}}` | `▰▰▰` |
| `stars` | `{{stars 5 .TopScore .Score}}` | `★★★☆☆` |

Multi-argument helpers take the value last so they chain in pipelines:
`{{.ParsedTitle | title | truncate 24}}`. The exceptions are `replace` and
`join`, which keep their original value-first signatures.

### Math

The math helpers work in whole integers, take the value last like everything
else, and read as "apply N to the value": `{{sub 100 .Score}}` is score minus
100, `{{div 1000 .Size}}` is size divided by 1000. They never error — dividing
by zero yields 0 and a non-numeric value counts as 0 — so a bad expression
shows a wrong number instead of silently reverting the whole template to the
built-in format.

`stars` renders a rating: `{{stars 5 .TopScore .Score}}` scales the score
against a ceiling, rounds to the nearest of 5 stars, and prints `★★★☆☆`. The
ceiling is an argument because `.Score` has no fixed scale — it is whatever
your ranking profile's rules add up to. `.TopScore`, the highest score in the
current result list, is the natural choice: the best result always paints
full and everything else rates relative to it. A fixed ceiling
(`{{stars 5 5000 .Score}}`) works too if you'd rather rate against an
absolute bar. Values clamp into range: a negative score renders all-empty,
one past the ceiling all-filled. For custom glyphs or bars, build the same
thing from math plus `repeat`:

```
{{stars 5 .TopScore .Score}}
{{.Score | min 5000 | max 0 | div 1000 | repeat "▰"}}
```

`.Score` includes the points StreamNZB's built-in resolution ladder pays
(20000 points per tier above 720p, with 720p and unparsed resolutions at 0
and SD tiers negative), so a 4K release outrates most 1080p ones before
anything else is counted. `.ScoreWithoutResolution` is the same final score
with only that built-in ladder taken back out: every rule you wrote stays in
it, including rules that score resolution, as do the profile's quality and
attribute points, the library bonus and the preferred-language bonus.
`.TopScoreWithoutResolution` is the highest of those in the current result
list, and like `.TopScore` it is 0 when none is above zero. Together they
rate a release on everything but its pixels — roughly its relative final
score with the built-in resolution ladder factored out:

```
{{stars 5 .TopScoreWithoutResolution .ScoreWithoutResolution}}
```

These two fields are for display only. Ranking, filtering and ordering still
use `.Score`, and `.Score` and `.TopScore` still include the ladder, so the
top result is not necessarily the one with the highest
`.ScoreWithoutResolution`, and its rating need not be full. On a stream with
no ranking profile nothing pays the ladder, and `.ScoreWithoutResolution`
equals `.Score`.

## Conditionals and composition

Go templates provide conditionals, comparisons, and boolean logic natively:

```
{{if .Avail}}⚡{{end}}
{{if .HDR}}📺 {{join .HDR "|"}}{{else}}SDR{{end}}
{{if eq .Resolution "2160p"}}4K{{end}}
{{if and .Avail .Library}}✅ verified library hit{{end}}
{{if gt (length .Audio) 1}}multi-audio{{end}}
```

`eq`, `ne`, `lt`, `le`, `gt`, `ge`, `and`, `or`, `not`, `len`, `index`,
`slice`, and `printf` are all built in. Helpers compose by nesting
(`{{join (sortAsc .Audio) " · "}}`) or piping
(`{{.ParsedTitle | title | truncate 24}}`).

Lines that render empty are removed from the output, so a false conditional on
its own line never leaves a blank line behind. Output is capped at 1000
characters per template.

## Sharing format profiles

**Export** turns a format profile — name and both templates — into one
`SNZBF1:` string, the same shape filter profiles use. Copy shares it through a
chat window; **Download** writes it to a file for hosting.

**Import** takes a code, or the `https://` URL of a raw file that serves one,
and adds it as a new profile — a name collision gets a numeric suffix. The
dialog also offers a curated **community templates** dropdown; picking one
fills the URL field and imports through the ordinary from-URL path.

A profile imported from a URL stays **linked**: it shows the host it came
from, and a manual **Refresh** button fetches the current code and shows what
would change before anything is applied. Each template that would change has
its own checkbox, so a refresh can take the maintainer's description and leave
your name template alone; the profile's local name is yours and never follows
a rename upstream. **Unlink** keeps the profile as it is and removes the
connection. The trust rules and hosting notes are the same as for filter
profiles — see [Remote profiles](filters.md#remote-profiles).

## Importing an AIOStreams formatter

The format editor has an **Import from AIOStreams** section that converts an
[AIOStreams custom formatter](https://docs.aiostreams.viren070.me/reference/custom-formatter/)
into StreamNZB Go templates: paste the AIOStreams name/description templates,
hit Convert, and the editors above fill with the converted result.

The conversion is best-effort. Fields, modifiers, and conditionals with a
StreamNZB counterpart map across — including `::exists`/`::istrue` checks,
numeric comparisons, `::and`/`::or` chains, `{? … ?}` optional groups, nested
conditionals, and modifier chains like `::lsort::join(' · ')`. Constant fields
resolve at conversion time: `{stream.type::=usenet[…]}` keeps its true branch,
`{stream.proxied::istrue[…]}` drops entirely.

Anything without an equivalent behaves like a missing field rather than
leaking into your results: conditionals fall back to their false/missing
branch, bare expressions drop, and unsupported modifiers (`::date` patterns,
`::star`, …) render their value unformatted. Every removal and approximate
mapping (for example `{service.cached}` → `{{.Avail}}`, `{stream.seeders}` →
`{{.Grabs}}`) is listed as a warning so you can adjust by hand.
