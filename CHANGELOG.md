# Changelog

## [6.7.0](https://github.com/Gaisberg/streamnzb/compare/v6.6.0...v6.7.0) (2026-12-31)


### Features

* **auth:** add native OIDC support for the admin dashboard ([#475](https://github.com/Gaisberg/streamnzb/issues/475)) ([3dcd80f](https://github.com/Gaisberg/streamnzb/commit/3dcd80f129ced0e74ebad41d57d57964b3ca1da8))
* **indexer:** add NzbNest to the premade indexer list ([b1a80d8](https://github.com/Gaisberg/streamnzb/commit/b1a80d8266e35afa2ad79543c763e6036a650285)), refs [#476](https://github.com/Gaisberg/streamnzb/issues/476)
* **jellyfin:** add Quick Connect support ([#465](https://github.com/Gaisberg/streamnzb/issues/465)) ([1c15ead](https://github.com/Gaisberg/streamnzb/commit/1c15ead3a235112d36c3aa2c3aa97a0512edcc70)), refs [#464](https://github.com/Gaisberg/streamnzb/issues/464)
* **jellyfin:** list a person's filmography on their detail page ([#463](https://github.com/Gaisberg/streamnzb/issues/463)) ([64c2e10](https://github.com/Gaisberg/streamnzb/commit/64c2e109761b30aa17e97bb825a62b2ce8af11ce)), refs [#454](https://github.com/Gaisberg/streamnzb/issues/454)
* **jellyfin:** resolve TMDB-backed person detail pages ([#461](https://github.com/Gaisberg/streamnzb/issues/461)) ([478285c](https://github.com/Gaisberg/streamnzb/commit/478285cb3337062a45a6fbc3818ab4db03842139)), refs [#454](https://github.com/Gaisberg/streamnzb/issues/454)
* **jellyfin:** support MDBList scrobbling v2 ([#467](https://github.com/Gaisberg/streamnzb/issues/467)) ([b8da858](https://github.com/Gaisberg/streamnzb/commit/b8da8585d97291cad4b948e76daea31390213657))
* **metadata:** group catalogs into collections with their own artwork ([#472](https://github.com/Gaisberg/streamnzb/issues/472)) ([2910ecb](https://github.com/Gaisberg/streamnzb/commit/2910ecb7945c510dfda853442931437db0615fc6)), refs [#452](https://github.com/Gaisberg/streamnzb/issues/452)
* **metadata:** support custom catalog display names ([#469](https://github.com/Gaisberg/streamnzb/issues/469)) ([cf4455e](https://github.com/Gaisberg/streamnzb/commit/cf4455eea47052406d86bc5739179cfb4d5d1a63)), refs [#468](https://github.com/Gaisberg/streamnzb/issues/468)
* **stremio:** support configurable external subtitle providers ([#460](https://github.com/Gaisberg/streamnzb/issues/460)) ([1288e31](https://github.com/Gaisberg/streamnzb/commit/1288e31c353afb7057712c5b5fdf32fd0680ba16)), refs [#455](https://github.com/Gaisberg/streamnzb/issues/455)
* **ui:** tidy the web UI's spacing, type, colours and layouts ([eeed674](https://github.com/Gaisberg/streamnzb/commit/eeed67465c6e8c12d95f2667f6fd4d1af0800c5b))


### Bug Fixes

* **catalog:** read TMDB public list items when href precedes title ([a55b59f](https://github.com/Gaisberg/streamnzb/commit/a55b59fde8c3f34dcacf186b5386b2efefce5766))
* **ffprobe:** stop rejecting releases with many audio tracks as audio-only ([b48d0a4](https://github.com/Gaisberg/streamnzb/commit/b48d0a44601df012f8ab411e03665b72740fb51b))
* **indexer:** read languages from plain language elements ([c5518a9](https://github.com/Gaisberg/streamnzb/commit/c5518a97eb91a382f4b0b853b5616b3ad79531dd))
* **jellyfin:** answer person and studio filters with an empty result ([#453](https://github.com/Gaisberg/streamnzb/issues/453)) ([e317c78](https://github.com/Gaisberg/streamnzb/commit/e317c78cc539750df7cadc5675988b19da87b183)), refs [#450](https://github.com/Gaisberg/streamnzb/issues/450)
* **library:** confirm takedowns before removing a release ([b6bb33d](https://github.com/Gaisberg/streamnzb/commit/b6bb33d6f095e55257543606cd241ee790487a03))
* **library:** open renamed files by the name the release has for them ([22d073e](https://github.com/Gaisberg/streamnzb/commit/22d073e91c5842d8fcc5a0b621cdf1cd37d24f92))
* **library:** stop imported releases from blocking new ones ([23532a1](https://github.com/Gaisberg/streamnzb/commit/23532a12d851ff5c5825e71dda480a392e2b5fad))
* **metadata:** keep hidden Simkl rows when the catalog list is edited ([97e32aa](https://github.com/Gaisberg/streamnzb/commit/97e32aa9c50977e504a09e5f03bb5fd4c94bc2f3)), refs [#471](https://github.com/Gaisberg/streamnzb/issues/471)
* **newznab:** relay everything the indexers answer ([a659cc0](https://github.com/Gaisberg/streamnzb/commit/a659cc0752346608b54fcb8700a031cc51c119af))
* **newznab:** send each indexer only one id it supports ([6100a03](https://github.com/Gaisberg/streamnzb/commit/6100a036cb9efc1def97a777cae86a1d0f3c6c71))
* **playback:** open MP4 files whose index is at the end ([99ad160](https://github.com/Gaisberg/streamnzb/commit/99ad16007de13873db7bdd4e66e723f64082dba4))
* **playback:** stop logging interrupted preloads as rejected releases ([c5bc20d](https://github.com/Gaisberg/streamnzb/commit/c5bc20debe0afadbf30223aef67b115b0631b226))
* **release:** stop inferring Belarusian from BENELUX ([#448](https://github.com/Gaisberg/streamnzb/issues/448)) ([ea3427f](https://github.com/Gaisberg/streamnzb/commit/ea3427f7dba7e8a9fc449199f4eadb16551c457b))
* **sabnzbd:** remove library rows that earlier ingests left unvalidated ([3802d2e](https://github.com/Gaisberg/streamnzb/commit/3802d2eea572452a959b8ba40e76c3080f3a590c))
* **stremio:** send episode runtime as a string ([#470](https://github.com/Gaisberg/streamnzb/issues/470)) ([cced704](https://github.com/Gaisberg/streamnzb/commit/cced704d80dea4e7fda6306b3d8bdf4994671eec))
* **unpack:** find a video that starts in a later RAR volume ([51b9aca](https://github.com/Gaisberg/streamnzb/commit/51b9acaf4cc0eefaedd6836f25dc87200c9f12e9))
* **unpack:** keep multi-volume RARs playing past the first volume ([#473](https://github.com/Gaisberg/streamnzb/issues/473)) ([4999453](https://github.com/Gaisberg/streamnzb/commit/4999453f5e260795b83cc96005b2e2777b2bc358))
* **unpack:** let the article census read deobfuscated releases ([143b2cb](https://github.com/Gaisberg/streamnzb/commit/143b2cbd3a096d6c8b2dff8f4810d835a5564ad7))
* **unpack:** prevent caching incomplete pinned archive listings ([#447](https://github.com/Gaisberg/streamnzb/issues/447)) ([1d8f9e5](https://github.com/Gaisberg/streamnzb/commit/1d8f9e508abe5b72f5cb97ded0a076cc7a83febf)), refs [#446](https://github.com/Gaisberg/streamnzb/issues/446)
* **unpack:** refuse releases whose NZB lacks RAR volumes ([52b1c6d](https://github.com/Gaisberg/streamnzb/commit/52b1c6d1aa403ac11ead09f8790413d98e8db1f6))
* **unpack:** stop scanning titles like "Birthday.Party" as RAR archives ([77a27fc](https://github.com/Gaisberg/streamnzb/commit/77a27fc131ab35383616f30d6ed518cf760dff99))

## [6.6.0](https://github.com/Gaisberg/streamnzb/compare/v6.5.0...v6.6.0) (2026-12-07)


### Features

* **catalogs:** offer a genre filter on TMDB and Kitsu catalog rows ([a90860e](https://github.com/Gaisberg/streamnzb/commit/a90860ea52eb5bef84c0494163b6c16b8caab015)), closes [#437](https://github.com/Gaisberg/streamnzb/issues/437)
* **jellyfin:** support full custom result formatting ([#445](https://github.com/Gaisberg/streamnzb/issues/445)) ([b75bb39](https://github.com/Gaisberg/streamnzb/commit/b75bb3950113cbed22be90656f0def54419de1cf))
* **jellyfin:** support user item ratings ([#425](https://github.com/Gaisberg/streamnzb/issues/425)) ([13e0906](https://github.com/Gaisberg/streamnzb/commit/13e0906a363dec1940c17345076b3ad7e2fec10b))
* **nfs:** export the library and support SABnzbd-compatible imports ([035985d](https://github.com/Gaisberg/streamnzb/commit/035985da54e460a5862ed5271364be1c152c7a5b))
* **providers:** add subscription expiry reminders ([09b3417](https://github.com/Gaisberg/streamnzb/commit/09b3417a6b7fff531d38bac77d08471a3f9170e3))
* **sabnzbd:** advertise configured and learned categories ([3c5c404](https://github.com/Gaisberg/streamnzb/commit/3c5c40472cf8b775d0a413029e8ab9d976e8a1b8))
* **sabnzbd:** census every article of an ingested file before calling it complete ([f3ddc7c](https://github.com/Gaisberg/streamnzb/commit/f3ddc7cc9633e6a1cec147905f927e4ef615b31a))
* **sabnzbd:** import multi-video season packs and track download jobs ([d9b7719](https://github.com/Gaisberg/streamnzb/commit/d9b771901036d3af466ae9ec3e64676bc5681a2c))
* **sabnzbd:** report census progress to the download client as the bar ([137ed85](https://github.com/Gaisberg/streamnzb/commit/137ed85c1edc3dbe1064976d1fecd913d5d38553))
* **search:** ask daily shows by air date ([#439](https://github.com/Gaisberg/streamnzb/issues/439)) ([31a014b](https://github.com/Gaisberg/streamnzb/commit/31a014bf839b4ec74213513b1b3bcf6b1ee9a048)), closes [#438](https://github.com/Gaisberg/streamnzb/issues/438)
* **ui:** regroup navigation into sections and unify page layouts (Refs [#432](https://github.com/Gaisberg/streamnzb/issues/432)) ([59f070e](https://github.com/Gaisberg/streamnzb/commit/59f070e931c78f59f9225c3475e61fd51f504803))


### Bug Fixes

* **api:** validate config writes and harden auth, sessions, downloads and library deletes ([1c46f17](https://github.com/Gaisberg/streamnzb/commit/1c46f1793289975b434e79e021beafd47ce4de6e))
* **ebml:** preserve first-pass consistency across repaired holes ([#412](https://github.com/Gaisberg/streamnzb/issues/412)) ([43b2def](https://github.com/Gaisberg/streamnzb/commit/43b2defc99b38b62200bc2af6d05c1248d8471c9)), closes [#411](https://github.com/Gaisberg/streamnzb/issues/411)
* **ebml:** serve a Void header that runs past a hole the same from every range ([7574236](https://github.com/Gaisberg/streamnzb/commit/75742368db2c731801435dd93fecc160db8ed1fb)), closes [#421](https://github.com/Gaisberg/streamnzb/issues/421)
* **ffprobe:** serve open-ended probe ranges to the end of the stream ([2eef96a](https://github.com/Gaisberg/streamnzb/commit/2eef96aad9e0251e360e4b2c63ef7c730d02b01c))
* **health:** stop re-probing disabled indexers and providers ([22c2501](https://github.com/Gaisberg/streamnzb/commit/22c250197eabf1b574b304198d4ef3df08099941))
* **jellyfin:** handle CORS preflight and cross-origin requests (Refs [#431](https://github.com/Gaisberg/streamnzb/issues/431)) ([#433](https://github.com/Gaisberg/streamnzb/issues/433)) ([3cda353](https://github.com/Gaisberg/streamnzb/commit/3cda35369d8fa85ac25d5364d6a45e403d83dff1))
* **library:** apply sweep results only to the verified snapshot ([#430](https://github.com/Gaisberg/streamnzb/issues/430)) ([efce8fd](https://github.com/Gaisberg/streamnzb/commit/efce8fd0b82cbc8b278fb0fbca98b254d03d2fad))
* **library:** never evict a row a download-client folder still exports ([cd28ac4](https://github.com/Gaisberg/streamnzb/commit/cd28ac46569f295286401d963ba5e9266e5b609f))
* **metrics:** prune dashboard samples by the NZB history retention ([1cc8622](https://github.com/Gaisberg/streamnzb/commit/1cc862262fd25f9c202fc5d18e95c35d05785478))
* **par2:** initialize GF16 once on cold reconstruction ([#429](https://github.com/Gaisberg/streamnzb/issues/429)) ([1574a4d](https://github.com/Gaisberg/streamnzb/commit/1574a4da3845e26ecca4d68075629a33a73ab135))
* **playback:** census split 7z volumes and skip PAR2-rebuilt ones ([483930a](https://github.com/Gaisberg/streamnzb/commit/483930adfcf02a0d6130c65bdea71d43a97aedd8))
* **playback:** count total served time toward the good threshold ([283fa37](https://github.com/Gaisberg/streamnzb/commit/283fa373be1dd8c0a8f172fa0becec974a130e3d)), closes [#422](https://github.com/Gaisberg/streamnzb/issues/422)
* **playback:** keep the next-release stream on the release being played ([9882e52](https://github.com/Gaisberg/streamnzb/commit/9882e52696effa9162ebf1d77c599aec066bda54)), closes [#424](https://github.com/Gaisberg/streamnzb/issues/424)
* **playback:** recover an evicted slot to the one the user picked (Refs [#413](https://github.com/Gaisberg/streamnzb/issues/413)) ([e56d6b7](https://github.com/Gaisberg/streamnzb/commit/e56d6b7ce6b62ac7aac063027418ef0669a760a1))
* **release:** treat dotless and non-public hosts as private release URLs ([#415](https://github.com/Gaisberg/streamnzb/issues/415)) ([5186291](https://github.com/Gaisberg/streamnzb/commit/5186291df825c4e9e1f3e417b118352697d6bb58))
* **sabnzbd:** ingest air-dated releases as series and resolve the episode ([c2e0481](https://github.com/Gaisberg/streamnzb/commit/c2e0481175f17efacc293522c8671733eac88ca5))
* **sabnzbd:** reject an inconclusive probe for download-client ingests ([04fbea6](https://github.com/Gaisberg/streamnzb/commit/04fbea64c18f906aa5ec742bf333af3818cb4f76))
* **sabnzbd:** retry jobs that could not be verified instead of failing them ([043ed5a](https://github.com/Gaisberg/streamnzb/commit/043ed5acec01a7839d9e17b5a897d2a5d9195107))
* **session:** count a play as an active stream only once it has read 8 MiB ([9a2dfee](https://github.com/Gaisberg/streamnzb/commit/9a2dfeefa7f9361884facf59711196ece491fa18))
* **session:** keep paused streams in live stats while their serve is open ([e4ad400](https://github.com/Gaisberg/streamnzb/commit/e4ad4006cd0edc8eb43d0a2e867b55e65fe32a80)), closes [#423](https://github.com/Gaisberg/streamnzb/issues/423)
* **stremio:** apply poster overlays to MDBList catalogs ([#416](https://github.com/Gaisberg/streamnzb/issues/416)) ([2f4bce4](https://github.com/Gaisberg/streamnzb/commit/2f4bce4feec886a94f1a02c19384a1aa6d43e71f)), closes [#414](https://github.com/Gaisberg/streamnzb/issues/414)
* **ui:** tighten mobile spacing and header ([a8c6e32](https://github.com/Gaisberg/streamnzb/commit/a8c6e326d4c5652daa6d7c464db341de48b8cf07))
* **unpack:** prevent caching interrupted preparation failures (Refs [#424](https://github.com/Gaisberg/streamnzb/issues/424)) ([#440](https://github.com/Gaisberg/streamnzb/issues/440)) ([50592a4](https://github.com/Gaisberg/streamnzb/commit/50592a441fd96b3d7b0e1acb9b70eb6a7a946b99))
* **usenet:** expose definitive article-missing evidence ([#428](https://github.com/Gaisberg/streamnzb/issues/428)) ([68dfc3c](https://github.com/Gaisberg/streamnzb/commit/68dfc3c25a61f6435dfd488ffb7209fba4bb0447)), closes [#411](https://github.com/Gaisberg/streamnzb/issues/411)


### Performance Improvements

* **library:** cover the listing with an index; publish without rebuilding the export tree ([96142c8](https://github.com/Gaisberg/streamnzb/commit/96142c892a4688214bd0d58e563cb7008de5b0f1))

## [6.5.0](https://github.com/Gaisberg/streamnzb/compare/v6.4.0...v6.5.0) (2026-11-14)


### Features

* **api:** expose live indexer and provider stats ([a81dafb](https://github.com/Gaisberg/streamnzb/commit/a81dafbd2a9f392174d1d9e8751836ea8321e1dc)), closes [#405](https://github.com/Gaisberg/streamnzb/issues/405)


### Bug Fixes

* **decode:** validate CRC before accepting rounded yEnc sizes ([61fe3a3](https://github.com/Gaisberg/streamnzb/commit/61fe3a38fc0e164d8d024ce527daffe6b1b09d90))
* **jellyfin:** persist audio/subtitle language preferences per stream ([#404](https://github.com/Gaisberg/streamnzb/issues/404)) ([7965410](https://github.com/Gaisberg/streamnzb/commit/79654102210d4ab4d702931845f632e1ce1d687f))
* **loader:** release abandoned pipelined read-ahead connections ([7e3b4ca](https://github.com/Gaisberg/streamnzb/commit/7e3b4ca1787474d25778bd6bc084cd4fbb9d0f40))
* **loader:** release abandoned prefetches before waiting for seek bytes ([541bfcc](https://github.com/Gaisberg/streamnzb/commit/541bfcc5971d4a2db477933ea337109f8a9f48bb))
* **nntp-proxy:** close interrupted bodies without injecting status lines ([e863378](https://github.com/Gaisberg/streamnzb/commit/e8633784c099f7529a7ed8ff60012e9bec50bc76))
* **nntp-proxy:** keep inconclusive article failures retryable ([dc6944b](https://github.com/Gaisberg/streamnzb/commit/dc6944bcb5c62d66c78d7be70dc4a761dfe010f5))
* **nntp:** wake connection waiters when provider settings change ([bb76a5d](https://github.com/Gaisberg/streamnzb/commit/bb76a5dd4e57e66d51962456c8eb9089a18d87da))
* **playback:** make copy failover and failed startups safe for concurrent requests ([#406](https://github.com/Gaisberg/streamnzb/issues/406)) ([7dc79d6](https://github.com/Gaisberg/streamnzb/commit/7dc79d69077541718011f8d662e659e16b2dc253))
* **search:** validate anime episodes and keep their absolute number through playback ([#394](https://github.com/Gaisberg/streamnzb/issues/394)) ([845f550](https://github.com/Gaisberg/streamnzb/commit/845f5503efcb596c5c4885c820130ecf638a8f86))
* **session:** bind playback accounting to the serving session, not its slot id ([#407](https://github.com/Gaisberg/streamnzb/issues/407)) ([4dfcadb](https://github.com/Gaisberg/streamnzb/commit/4dfcadb677d94915e3968b989dde613781b1e126))


### Performance Improvements

* **decode:** avoid oversized growth for near-sized yEnc hints ([6171e73](https://github.com/Gaisberg/streamnzb/commit/6171e73cb1098015813f6f848ec7e7dc78960a16))
* **loader:** publish pipelined segments as they complete ([04f2062](https://github.com/Gaisberg/streamnzb/commit/04f20626cb97e6374623386bf9234fb406392ccf))
* **loader:** return available playback bytes before fetching another article ([3cada7b](https://github.com/Gaisberg/streamnzb/commit/3cada7bf3c095a7cd9e477f9a130239c64166b01))
* **nntp:** forward proxy article bodies in bulk ([aca1f1b](https://github.com/Gaisberg/streamnzb/commit/aca1f1bb7778dcbef6589094e509cd11903d48b4))
* **nntp:** tune receive buffers for TCP and TLS decoding ([9af126f](https://github.com/Gaisberg/streamnzb/commit/9af126fbeb2388db72c32bbfddb675214fa4f380))

## [6.4.0](https://github.com/Gaisberg/streamnzb/compare/v6.3.0...v6.4.0) (2026-11-04)


### Features

* **formatter:** expose resolution-independent scores ([#373](https://github.com/Gaisberg/streamnzb/issues/373)) ([bc66edc](https://github.com/Gaisberg/streamnzb/commit/bc66edc2cc8545e91590796d19fc2b0c5ed7756f)), closes [#343](https://github.com/Gaisberg/streamnzb/issues/343)
* **jellyfin:** list each watched series' next episode under Next Up ([#384](https://github.com/Gaisberg/streamnzb/issues/384)) ([dbe340d](https://github.com/Gaisberg/streamnzb/commit/dbe340d49f24e1fe0209c0310d20519478bfdbc4))
* **jellyfin:** list followed series' upcoming episodes ([#386](https://github.com/Gaisberg/streamnzb/issues/386)) ([ebadda3](https://github.com/Gaisberg/streamnzb/commit/ebadda383bbd5330dabdc66ab0939bec386528d1))
* **jellyfin:** remember favourites and list them under Filters=IsFavorite ([#381](https://github.com/Gaisberg/streamnzb/issues/381)) ([bd2b0cc](https://github.com/Gaisberg/streamnzb/commit/bd2b0ccc65023f5ed71969950389e5cec8d71e63)), closes [#346](https://github.com/Gaisberg/streamnzb/issues/346)
* **stats:** split the statistics page into overview, indexer and provider tabs ([da94884](https://github.com/Gaisberg/streamnzb/commit/da948842524686791de25e7652e76bc244ee3a21)), closes [#333](https://github.com/Gaisberg/streamnzb/issues/333)
* **ui:** add OLED, Nord, Dracula and Gruvbox theme presets ([96a6c55](https://github.com/Gaisberg/streamnzb/commit/96a6c556d89282c7fa946b212fbb3e97ca8d1fc6)), closes [#335](https://github.com/Gaisberg/streamnzb/issues/335)


### Bug Fixes

* **api:** delete a stream's Jellyfin play state along with the stream ([#380](https://github.com/Gaisberg/streamnzb/issues/380)) ([47e8561](https://github.com/Gaisberg/streamnzb/commit/47e8561d4c6f7ec7847c1c8ac3f6da0677b8f7ee)), closes [#379](https://github.com/Gaisberg/streamnzb/issues/379)
* **failover:** follow AIOStreams order after purging a failed slot ([783713a](https://github.com/Gaisberg/streamnzb/commit/783713ad80fc2d8593102c7eda2999fa99058a0a)), closes [#392](https://github.com/Gaisberg/streamnzb/issues/392)
* **jellyfin:** mark seasons and series watched through episodes ([#387](https://github.com/Gaisberg/streamnzb/issues/387)) ([55e6487](https://github.com/Gaisberg/streamnzb/commit/55e648781cc7703b0563d4eca0954dda188f2da1))
* **jellyfin:** scrobble client stops for Matroska files without a metadata runtime ([#393](https://github.com/Gaisberg/streamnzb/issues/393)) ([fa3589d](https://github.com/Gaisberg/streamnzb/commit/fa3589dd6ac7c3b93ce3ba23de5fc9f7ba8e6aa3))
* **jellyfin:** scrobble from client-reported playback positions ([#388](https://github.com/Gaisberg/streamnzb/issues/388)) ([0822ede](https://github.com/Gaisberg/streamnzb/commit/0822ede7665baa6a9b24cc069acacbcfa4535dc7))
* **pool:** keep fetching by message-id when a provider refuses GROUP ([5dbd2e0](https://github.com/Gaisberg/streamnzb/commit/5dbd2e0f53e67e0757bf80875534c181a473216e)), closes [#389](https://github.com/Gaisberg/streamnzb/issues/389)
* **pool:** update the usenet pool in place on provider reloads ([cca5a16](https://github.com/Gaisberg/streamnzb/commit/cca5a16464cd2afad6719d7fd45caf8297fdafe1))
* **search:** match daily-show releases to episodes by air date ([#385](https://github.com/Gaisberg/streamnzb/issues/385)) ([3a1fc93](https://github.com/Gaisberg/streamnzb/commit/3a1fc934e60c7e75a888c3b9edc90b00baf864e9)), closes [#382](https://github.com/Gaisberg/streamnzb/issues/382)


### Performance Improvements

* **easynews:** fetch result pages with bounded concurrency ([#383](https://github.com/Gaisberg/streamnzb/issues/383)) ([3ed8f9a](https://github.com/Gaisberg/streamnzb/commit/3ed8f9a6eba16ffb82e594ce69c07ca3446af285)), closes [#199](https://github.com/Gaisberg/streamnzb/issues/199)

## [6.3.0](https://github.com/Gaisberg/streamnzb/compare/v6.2.0...v6.3.0) (2026-10-23)


### Features

* **indexer:** show when an indexer subscription expires ([#363](https://github.com/Gaisberg/streamnzb/issues/363)) ([3e7f824](https://github.com/Gaisberg/streamnzb/commit/3e7f8240124470d311d940bb9671da52c265433c)), closes [#332](https://github.com/Gaisberg/streamnzb/issues/332)
* **jellyfin:** genres for TMDB libraries, and log request queries ([#372](https://github.com/Gaisberg/streamnzb/issues/372)) ([9a6f620](https://github.com/Gaisberg/streamnzb/commit/9a6f62023da8210fd228b607d81e1f06d3943c1b)), closes [#352](https://github.com/Gaisberg/streamnzb/issues/352)


### Bug Fixes

* **anime:** take a Kitsu entry's episode offset from the same provider as its season ([#360](https://github.com/Gaisberg/streamnzb/issues/360)) ([06dec6c](https://github.com/Gaisberg/streamnzb/commit/06dec6cf3c210b3e127eb33d3814fd457708a9c5)), closes [#351](https://github.com/Gaisberg/streamnzb/issues/351)
* **api:** stop sending logs and other streams' sessions to stream-token sockets ([#366](https://github.com/Gaisberg/streamnzb/issues/366)) ([a20b4ca](https://github.com/Gaisberg/streamnzb/commit/a20b4ca614852b0d3e96a05c19c61a3a42b5ea3d))
* **indexer:** support AnimeTosho's keyless public API ([#361](https://github.com/Gaisberg/streamnzb/issues/361)) ([0261337](https://github.com/Gaisberg/streamnzb/commit/0261337a16b320c8c5c20966dc5319cdda507943)), closes [#349](https://github.com/Gaisberg/streamnzb/issues/349)
* **jellyfin:** end a library at 500 rows so syncing clients finish ([#370](https://github.com/Gaisberg/streamnzb/issues/370)) ([da7a676](https://github.com/Gaisberg/streamnzb/commit/da7a676b335cbc8d6bb5651c71b25fea12360dcb)), closes [#352](https://github.com/Gaisberg/streamnzb/issues/352)
* **jellyfin:** list libraries at the root and in VirtualFolders ([#371](https://github.com/Gaisberg/streamnzb/issues/371)) ([ea2d7bb](https://github.com/Gaisberg/streamnzb/commit/ea2d7bb43dee2ac0f66efae11119a9058e57b403)), closes [#352](https://github.com/Gaisberg/streamnzb/issues/352)
* **sharing:** relay share-code URLs the browser cannot fetch ([#369](https://github.com/Gaisberg/streamnzb/issues/369)) ([c561962](https://github.com/Gaisberg/streamnzb/commit/c5619620ff572ec4afc2b8c8669d8609f391ab40)), closes [#368](https://github.com/Gaisberg/streamnzb/issues/368)
* **stremio:** credit watched progress by playback time, not bytes served ([db548b7](https://github.com/Gaisberg/streamnzb/commit/db548b7e1fd318bbfed4e6dc1463f235986c74f0)), closes [#341](https://github.com/Gaisberg/streamnzb/issues/341)
* **stremio:** say what was found when a missing-article release is marked bad ([#364](https://github.com/Gaisberg/streamnzb/issues/364)) ([e38371f](https://github.com/Gaisberg/streamnzb/commit/e38371f8741a62d08b4724d4b126122054f65530)), closes [#350](https://github.com/Gaisberg/streamnzb/issues/350)
* **tmdb:** end a catalog at TMDB's last page instead of failing it ([#362](https://github.com/Gaisberg/streamnzb/issues/362)) ([5febce6](https://github.com/Gaisberg/streamnzb/commit/5febce663786df741c1c78e5965669776cd3e7d7)), closes [#352](https://github.com/Gaisberg/streamnzb/issues/352)
* **unpack:** carry the ciphertext tail across unaligned encrypted reads ([242a9c5](https://github.com/Gaisberg/streamnzb/commit/242a9c5dd5a411ab8bec76418b0b52e1a0ca07f4))
* **unpack:** keep the volume reader across a range request's seek probes ([aea97dc](https://github.com/Gaisberg/streamnzb/commit/aea97dc676d790a57b77cba14904c2fb9d9c6ed0)), closes [#340](https://github.com/Gaisberg/streamnzb/issues/340)

## [6.2.0](https://github.com/Gaisberg/streamnzb/compare/v6.1.0...v6.2.0) (2026-09-16)


### Features

* expose what the engine understands and why it dropped each release ([#326](https://github.com/Gaisberg/streamnzb/issues/326)) ([41e015b](https://github.com/Gaisberg/streamnzb/commit/41e015b0c7ab99f284d3991e6780c80893c9688a)), closes [#175](https://github.com/Gaisberg/streamnzb/issues/175)
* **formatter:** add union and without list helpers ([53802eb](https://github.com/Gaisberg/streamnzb/commit/53802eb26c1c2f14ef688b8af2883da220c013de))
* **rules:** add matchesExcept for lookaround-equivalent matching ([#324](https://github.com/Gaisberg/streamnzb/issues/324)) ([d2df02e](https://github.com/Gaisberg/streamnzb/commit/d2df02e8bff1b065833ec487d1686864d9d0b0ce)), closes [#281](https://github.com/Gaisberg/streamnzb/issues/281)
* **rules:** take jhin 0.8.0, where a rule is skipped only if the gap mattered ([9fae48a](https://github.com/Gaisberg/streamnzb/commit/9fae48af833a39be924095b04674433cffd7ffd3))
* **scrobble:** add MDBList scrobbling and link accounts per stream ([10f6218](https://github.com/Gaisberg/streamnzb/commit/10f6218ccf67f3ce37f05720082207c5013711d2))


### Bug Fixes

* **ffprobe:** bundle ffprobe 6.1 so profile 8 Dolby Vision is detected ([9876143](https://github.com/Gaisberg/streamnzb/commit/987614374f1ff020c43325f18838fcfe0f772c61))
* **indexer:** only reject releases whose password status asserts a password ([a9296a2](https://github.com/Gaisberg/streamnzb/commit/a9296a2b73665877c8c59e391e7d80b5dbf79c6f)), closes [#331](https://github.com/Gaisberg/streamnzb/issues/331)
* **language:** resolve every ISO 639-1 language, not just the filterable ones ([53802eb](https://github.com/Gaisberg/streamnzb/commit/53802eb26c1c2f14ef688b8af2883da220c013de))
* **ui:** reseed the rules text box when the profile changes ([5259767](https://github.com/Gaisberg/streamnzb/commit/52597672fdf5222e57ec0ec93d13048ecbe23762))
* **ui:** show linked format template updates as a line diff instead of two full copies ([a337f20](https://github.com/Gaisberg/streamnzb/commit/a337f202cbe639fbc902836237c5751f957413de))

## [6.1.0](https://github.com/Gaisberg/streamnzb/compare/v6.0.0...v6.1.0) (2026-09-14)


### Features

* **availnzb:** report poster and usenet date for Warden verdicts ([c3f02b6](https://github.com/Gaisberg/streamnzb/commit/c3f02b69964c796b658b274694b085b24e97f685)), closes [#264](https://github.com/Gaisberg/streamnzb/issues/264)


### Bug Fixes

* **playback:** stop nilling stream after Close in servePlaybackStream ([#322](https://github.com/Gaisberg/streamnzb/issues/322)) ([61b825d](https://github.com/Gaisberg/streamnzb/commit/61b825dabea7b8913cf286bc02b5defc4e5d7e85))

## [6.0.0](https://github.com/Gaisberg/streamnzb/compare/v5.18.0...v6.0.0) (2026-09-14)


### Features

* implement jellyfin api translation layer ([396a965](https://github.com/Gaisberg/streamnzb/commit/396a965d48f33a312b85848a3be63922a298e5aa))
* **metadata:** multiple providers and priority, 3rd party catalog sources, some toggles and sliders etc. ([1b1235b](https://github.com/Gaisberg/streamnzb/commit/1b1235bd145b6e9a032c1f7cf58cdf96f0c7b99f))


### Bug Fixes

* **ffprobe:** consecutive ffprobing sometimes resulted in false negative probing results ([396a965](https://github.com/Gaisberg/streamnzb/commit/396a965d48f33a312b85848a3be63922a298e5aa))
* **loader:** scope the segment size estimator to one release ([#285](https://github.com/Gaisberg/streamnzb/issues/285)) ([007e6b5](https://github.com/Gaisberg/streamnzb/commit/007e6b5cd6582edcc3cdbb3ce6b61603b6a66cbc))
* **newznab:** request the extended attribute set on searches ([399e0d1](https://github.com/Gaisberg/streamnzb/commit/399e0d15de7efd05c580d34bebd72bcb653df3b6))
* **search:** stop the attempt editor from deleting rows it was asked to edit ([#319](https://github.com/Gaisberg/streamnzb/issues/319)) ([4443b00](https://github.com/Gaisberg/streamnzb/commit/4443b00ca6f2e1d2c21fbe0e53fad8cf465127ce)), closes [#292](https://github.com/Gaisberg/streamnzb/issues/292)
* **search:** treat season 0 as Specials and stop ignoring short sequel suffixes ([3c69f1e](https://github.com/Gaisberg/streamnzb/commit/3c69f1e846db46009361a123bfb0a2ea0fca8982)), closes [#275](https://github.com/Gaisberg/streamnzb/issues/275) [#276](https://github.com/Gaisberg/streamnzb/issues/276)
* **stremio:** surface indexer-reported languages so AIOStreams can filter on them ([#286](https://github.com/Gaisberg/streamnzb/issues/286)) ([2b44e49](https://github.com/Gaisberg/streamnzb/commit/2b44e49cf12b3bd149b8128669d55b64138c2871))


### Miscellaneous Chores

* cut 6.0.0 for the jellyfin and metadata work ([bef0e93](https://github.com/Gaisberg/streamnzb/commit/bef0e93536c650933527711661babe90ac017116))

## [5.18.0](https://github.com/Gaisberg/streamnzb/compare/v5.17.0...v5.18.0) (2026-09-07)


### Features

* **auth:** trust a reverse proxy's login for the dashboard (Authelia, Authentik) ([#265](https://github.com/Gaisberg/streamnzb/issues/265)) ([b469770](https://github.com/Gaisberg/streamnzb/commit/b469770ee642344f0292006036bb88b9a77efd99))
* **filters:** carry attribute scoring in profile share codes ([1da3a85](https://github.com/Gaisberg/streamnzb/commit/1da3a85572a75bbcdda81fb9f9b48de8c859f6da)), closes [#267](https://github.com/Gaisberg/streamnzb/issues/267)


### Bug Fixes

* **health:** read a provider's 502 by its words, not its code ([7c0aea5](https://github.com/Gaisberg/streamnzb/commit/7c0aea50caeb436ca26321a6a6e9bd70d54f0e37))

## [5.17.0](https://github.com/Gaisberg/streamnzb/compare/v5.16.1...v5.17.0) (2026-09-04)


### Features

* **playback:** opt-in article census of the selected file when preloading ([1375a68](https://github.com/Gaisberg/streamnzb/commit/1375a68d964e9d699a5dbfa707f27ff33d46e346))
* **playback:** rewrite zero-filled Matroska holes as void elements ([9f86ceb](https://github.com/Gaisberg/streamnzb/commit/9f86cebb702d19994099d690aab7fedc7bb49b11))
* **probe:** expose per-file audio and subtitle track languages and counts to rules and formats ([10a26e8](https://github.com/Gaisberg/streamnzb/commit/10a26e89921f20d039b553d1f37dbbae46431e47))
* **rules:** put the requested title's original language on the request, with a has helper for format lists ([ef1e811](https://github.com/Gaisberg/streamnzb/commit/ef1e8115c0d6f43b13c5509de3b11fbc66e1a3e1))
* **seadex:** expose the dual-audio flag as seadex.dualAudio ([56889ab](https://github.com/Gaisberg/streamnzb/commit/56889ab8f822552e6943d9e3fa08d03c2a98fa96))
* **search:** replace search modes and scopes with attempt-list search plans ([c360108](https://github.com/Gaisberg/streamnzb/commit/c360108068b49ea6a37694279900c21d373dcce7)), closes [#252](https://github.com/Gaisberg/streamnzb/issues/252)
* **search:** stop a search plan after enough distinct hits ([ea74011](https://github.com/Gaisberg/streamnzb/commit/ea74011fa30d80ca76a52426b837d71178e72ac2)), closes [#256](https://github.com/Gaisberg/streamnzb/issues/256)
* **stats:** track per-indexer grab success rate, NZB fetch time and exclusive plays ([39d4d1d](https://github.com/Gaisberg/streamnzb/commit/39d4d1deea587b34e411c4d51b38a3bf46dbcf68))


### Bug Fixes

* **loader:** fail a run of more than four missing segments instead of padding it ([7b1a9c5](https://github.com/Gaisberg/streamnzb/commit/7b1a9c5dd4683ec2fa1f923cccea69e0e4f5a502))
* **stats:** count unique indexer hits per deduplicated release ([25bda56](https://github.com/Gaisberg/streamnzb/commit/25bda56d7212ce3b6e8eb64ddaf3f62b168f1b20))

## [5.16.1](https://github.com/Gaisberg/streamnzb/compare/v5.16.0...v5.16.1) (2026-09-02)


### Bug Fixes

* **nntp:** enforce the provider connection cap per account across every pool ([e41d970](https://github.com/Gaisberg/streamnzb/commit/e41d970368ed313abe72a89c85c0529bac28d067))
* **rules:** answer library for every release instead of skipping it with the indexer tier ([eee7811](https://github.com/Gaisberg/streamnzb/commit/eee7811f725b30602250b2a9bb3d934a618fceb9))
* **rules:** stop rejecting IMAX Enhanced releases as upscaled ([1c1db3f](https://github.com/Gaisberg/streamnzb/commit/1c1db3ff81f897ab7adb8664f42c8b524d272a80)), closes [#251](https://github.com/Gaisberg/streamnzb/issues/251)

## [5.16.0](https://github.com/Gaisberg/streamnzb/compare/v5.15.0...v5.16.0) (2026-09-01)


### Features

* **frontend:** let a refresh apply only the changes you tick ([7fb7485](https://github.com/Gaisberg/streamnzb/commit/7fb7485482256f0ee8c45eb3323e92f508684d20))
* **frontend:** offer curated community templates in the import dialogs ([ea71af3](https://github.com/Gaisberg/streamnzb/commit/ea71af31cd00e61466e067d37002f416b401e748))
* **rules:** add a prune action that filters on final score and rank ([4afd62e](https://github.com/Gaisberg/streamnzb/commit/4afd62ee1c4f8f30680e9bee957f3a8fb72e5c49)), closes [#247](https://github.com/Gaisberg/streamnzb/issues/247)
* **rules:** compare a prune aggregate against the release being judged ([7fb7485](https://github.com/Gaisberg/streamnzb/commit/7fb7485482256f0ee8c45eb3323e92f508684d20))
* **rules:** run profile rules on jhin's engine instead of the homegrown expr compiler ([f1d55a2](https://github.com/Gaisberg/streamnzb/commit/f1d55a294b98f4ae7c685ea17cec230b1d12a2bc))


### Bug Fixes

* **indexer:** meter daily budgets over a trailing 24h window governed by server usage headers ([05ffb08](https://github.com/Gaisberg/streamnzb/commit/05ffb0894f2153e998545bcbd86bc76e004ea546))
* **stremio:** resolve preload sessions from the play list and move preloading to per-stream settings ([d910128](https://github.com/Gaisberg/streamnzb/commit/d91012807a8d1337e944256c781844e6eff45417))


### Performance Improvements

* **loader:** hand a closed reader's read-ahead window to the next one ([96f0e83](https://github.com/Gaisberg/streamnzb/commit/96f0e83e9c370ac6fbeb9eb1d199a4fe8a9e5fba))
* **loader:** size playback read-ahead against the whole stream, not one volume ([937cbf3](https://github.com/Gaisberg/streamnzb/commit/937cbf33471a44d0b0595aa19ddbf85e1ca38dff))
* **media:** improve the streaming path from article decode to playback ([402b1bb](https://github.com/Gaisberg/streamnzb/commit/402b1bb83bcb7c1479eb4de2012ebbb3df399f05))

## [5.15.0](https://github.com/Gaisberg/streamnzb/compare/v5.14.0...v5.15.0) (2026-08-30)


### Features

* **export:** version share-code payloads explicitly and refuse what a newer StreamNZB wrote ([bd54b03](https://github.com/Gaisberg/streamnzb/commit/bd54b031b2e608586353fd49e33a2c90d03150fd))
* **stremio:** add math, repeat and stars template helpers with .TopScore ([4c0f7b3](https://github.com/Gaisberg/streamnzb/commit/4c0f7b385e5f7bfb514523b908fa04f153dfbbe2))


### Bug Fixes

* **loader:** detect articles missing from the NZB itself and fail over instead of looping ([3206b69](https://github.com/Gaisberg/streamnzb/commit/3206b697d670574128122ae98931c25bd162f494))
* **stremio:** attribute availability stats to every copy of a merged release, Closes [#240](https://github.com/Gaisberg/streamnzb/issues/240) ([abaee98](https://github.com/Gaisberg/streamnzb/commit/abaee986aa29a2fb9165f0fdb0744cbc56e1470c))
* **stremio:** fail a slot over when a player loops on ranges past the served size ([94d3f5c](https://github.com/Gaisberg/streamnzb/commit/94d3f5ce50f3bb050d3c937b0495eb897b953ba6))

## [5.14.0](https://github.com/Gaisberg/streamnzb/compare/v5.13.1...v5.14.0) (2026-08-28)


### Features

* **filters:** add shared define libraries with URL import, refresh diff, and profile shadowing, Closes [#236](https://github.com/Gaisberg/streamnzb/issues/236) ([ffac3b8](https://github.com/Gaisberg/streamnzb/commit/ffac3b88d2c2ca7f5f262927db7d079be8256a43))
* **metadata:** add per-profile poster overlay URL for BetterPosters/RPDB, Closes [#237](https://github.com/Gaisberg/streamnzb/issues/237) ([df3158d](https://github.com/Gaisberg/streamnzb/commit/df3158d5feda1936c9e41cba5c7fbeda6ab58380))
* **simkl:** add Simkl integration with watchlist catalogs and playback scrobbling, Closes [#238](https://github.com/Gaisberg/streamnzb/issues/238) ([8fb1db8](https://github.com/Gaisberg/streamnzb/commit/8fb1db8f79b861340f7b1e0ed0983a310086b5a0))
* **stats:** add Last 24 Hours preset as default and simplify indexer and provider tables, Closes [#234](https://github.com/Gaisberg/streamnzb/issues/234) ([5733a4b](https://github.com/Gaisberg/streamnzb/commit/5733a4becd47a95abecb989b78fcab3117b1ac2c))


### Bug Fixes

* **indexer:** harden API/download limit accounting and cooldowns ([4ebb2c1](https://github.com/Gaisberg/streamnzb/commit/4ebb2c13a551ccada30cdf87aa3b08c167bb2394))
* **playback:** keep proven 430 verdicts that land after the startup deadline ([36053e6](https://github.com/Gaisberg/streamnzb/commit/36053e68972b59df44d137260d70e86a545d43dd))

## [5.13.1](https://github.com/Gaisberg/streamnzb/compare/v5.13.0...v5.13.1) (2026-08-27)


### Bug Fixes

* **profiles:** validate source share codes with their own kind's prefix ([2b7ff70](https://github.com/Gaisberg/streamnzb/commit/2b7ff70db023d69ba16c257037ea7fe564923762))

## [5.13.0](https://github.com/Gaisberg/streamnzb/compare/v5.12.0...v5.13.0) (2026-08-26)


### Features

* **profiles:** import filter and format profiles from a URL with manual refresh and a confirmation diff, Closes [#229](https://github.com/Gaisberg/streamnzb/issues/229) ([92ef646](https://github.com/Gaisberg/streamnzb/commit/92ef646fe450f5a3294d37052705536311a35c8d))
* **rules:** add define action for reference-only rules, show what result-set conditions counted in the preview ([aab9f0f](https://github.com/Gaisberg/streamnzb/commit/aab9f0fdee0fc7fb38428ba4902388fab1935753))

## [5.12.0](https://github.com/Gaisberg/streamnzb/compare/v5.11.0...v5.12.0) (2026-08-26)


### Features

* **health:** detect, surface and recover indexer and provider failures ([5097e2c](https://github.com/Gaisberg/streamnzb/commit/5097e2c1d490dc68d320cd8137334fdd209077ca))


### Bug Fixes

* **stats:** count every established provider connection, including speed tests and probes ([7be8c5a](https://github.com/Gaisberg/streamnzb/commit/7be8c5a8e482dc2c1b124a7efe401e6ffeb264fe))

## [5.11.0](https://github.com/Gaisberg/streamnzb/compare/v5.10.0...v5.11.0) (2026-08-25)


### Features

* **history:** add a button to clear history ([ee8fa8f](https://github.com/Gaisberg/streamnzb/commit/ee8fa8ff686a8ba7b19967ff35af6e761276108f))
* **library:** add a button to clear library ([ee8fa8f](https://github.com/Gaisberg/streamnzb/commit/ee8fa8ff686a8ba7b19967ff35af6e761276108f))


### Bug Fixes

* **formatter:** populate .Bitrate — measured for probed library items, estimated otherwise, Closes [#226](https://github.com/Gaisberg/streamnzb/issues/226) ([ee8fa8f](https://github.com/Gaisberg/streamnzb/commit/ee8fa8ff686a8ba7b19967ff35af6e761276108f))

## [5.10.0](https://github.com/Gaisberg/streamnzb/compare/v5.9.0...v5.10.0) (2026-08-25)


### Features

* **filters:** let a rule reuse another rule with matched() ([0d8b97b](https://github.com/Gaisberg/streamnzb/commit/0d8b97bc2125df8f69f65a5cfe1cb50b4aaaa26f))
* **playback:** keep duplicate copies of a release as failover variants ([aa90a69](https://github.com/Gaisberg/streamnzb/commit/aa90a69a036100eb81d322a47f8cf4c3fa5d07a9)), closes [#223](https://github.com/Gaisberg/streamnzb/issues/223)
* **rules:** let a limit rule keep N per group ([ac511e2](https://github.com/Gaisberg/streamnzb/commit/ac511e23a4178c784f54bb3dd44fb85229c6377c)), closes [#222](https://github.com/Gaisberg/streamnzb/issues/222)
* **rules:** result-set conditions count(), exists() and none() ([d121e5c](https://github.com/Gaisberg/streamnzb/commit/d121e5c77708a563afc44d6d950cc03f44928db5))
* **rules:** SeaDex per-title anime recommendations as rule and format attributes ([68183c4](https://github.com/Gaisberg/streamnzb/commit/68183c4ced71d206d8fbdf3fe8c30796794126f3))


### Bug Fixes

* correctness and startup fixes from the nzb-streaming benchmark ([65717d2](https://github.com/Gaisberg/streamnzb/commit/65717d241bf4642291e0e5eac3d89066b758c7fe))
* **filters:** stop the baseline preferring English ([32c22cd](https://github.com/Gaisberg/streamnzb/commit/32c22cdb594aa40337921140078dceb1b4c35ffd))
* **media:** honor configured ffprobe everywhere and stop wasting probe budget ([8adb63f](https://github.com/Gaisberg/streamnzb/commit/8adb63f32218321d3ee3cd579b984babc6fff5e1))
* **search:** trust the indexer for ID requests instead of enforcing titles ([037b9ed](https://github.com/Gaisberg/streamnzb/commit/037b9edae6cbb89001f6cbb26cabdece44004560))


### Performance Improvements

* **playback:** reuse startup measurements, defer speculative work ([d27d048](https://github.com/Gaisberg/streamnzb/commit/d27d0488167cb1f869ced5d460241a3ac58e626b))

## [5.9.0](https://github.com/Gaisberg/streamnzb/compare/v5.8.0...v5.9.0) (2026-08-22)


### Features

* close device-token holes, fix config-reload races, unify env booleans ([431a8af](https://github.com/Gaisberg/streamnzb/commit/431a8afc89f50f0998e40fbaee578d15ffdd7594))
* harden admin auth, gate releases on CI, and shut down cleanly ([b70af6e](https://github.com/Gaisberg/streamnzb/commit/b70af6edb8127c4dcbe855c11326c6a6246efa68))

## [5.8.0](https://github.com/Gaisberg/streamnzb/compare/v5.7.0...v5.8.0) (2026-08-22)


### Features

* **filters:** one share format, and rules you can write as text ([b961cd4](https://github.com/Gaisberg/streamnzb/commit/b961cd406c64c2b739dff62882bf6d7f01e3646c))

## [5.7.0](https://github.com/Gaisberg/streamnzb/compare/v5.6.0...v5.7.0) (2026-08-22)


### Features

* **availnzb:** make the integration opt-in so a fresh install never phones home ([4de49fc](https://github.com/Gaisberg/streamnzb/commit/4de49fc5caf4760e7d385180dd304e66505c9c48)), closes [#194](https://github.com/Gaisberg/streamnzb/issues/194)
* **newznab:** serve configured indexers as a Newznab API ([446bb6d](https://github.com/Gaisberg/streamnzb/commit/446bb6d3f7d8b0a61366aa3aadb701c78e559fb3))
* **providers:** hold backup-only providers back for failover ([e0d05a8](https://github.com/Gaisberg/streamnzb/commit/e0d05a85202b5732bf72f861fc85454acf107237))


### Bug Fixes

* **formatting:** list the fields the editor stopped advertising and fold them away by default [#205](https://github.com/Gaisberg/streamnzb/issues/205) ([415772f](https://github.com/Gaisberg/streamnzb/commit/415772f33506b6c395d83637c3d4d8e79d116f5e))

## [5.6.0](https://github.com/Gaisberg/streamnzb/compare/v5.5.0...v5.6.0) (2026-08-21)


### Features

* **dashboard:** chart per-stream network activity ([1fcf3a0](https://github.com/Gaisberg/streamnzb/commit/1fcf3a07e16c7df968ae8ddd924d7d9e36dcd679))


### Bug Fixes

* **indexer:** stop offering releases from indexers that cannot grab them ([525f810](https://github.com/Gaisberg/streamnzb/commit/525f810eeb87a8689f67d463735390cfea3ca753))
* **stremio:** gate unaired episodes on the air date, not TVMaze's noon placeholder ([066c8b8](https://github.com/Gaisberg/streamnzb/commit/066c8b88030277585ff7b42120a935bec8e40198))

## [5.5.0](https://github.com/Gaisberg/streamnzb/compare/v5.4.0...v5.5.0) (2026-08-21)


### Features

* **filters:** replace the profile editor with quality presets and rules ([ca412d3](https://github.com/Gaisberg/streamnzb/commit/ca412d39e22c03e4a559cb0010acd727c20b0a8c))
* **settings:** show why an enabled NNTP proxy is not listening ([a913ac3](https://github.com/Gaisberg/streamnzb/commit/a913ac3bde0aeeebc6de67644259dfb8b8a7eae7))


### Bug Fixes

* **nntp:** default fresh installs to port 1119 with the proxy off ([a913ac3](https://github.com/Gaisberg/streamnzb/commit/a913ac3bde0aeeebc6de67644259dfb8b8a7eae7))
* **nntp:** keep serving when the proxy port cannot be bound ([a913ac3](https://github.com/Gaisberg/streamnzb/commit/a913ac3bde0aeeebc6de67644259dfb8b8a7eae7)), closes [#192](https://github.com/Gaisberg/streamnzb/issues/192)
* **settings:** drop the dead global skip-unaired-episodes knob ([14e2574](https://github.com/Gaisberg/streamnzb/commit/14e257493c9880ccaeade5a764826200f3ccb69d))


### Reverts

* **metadata:** drop TVDB subscriber PIN support ([3219d81](https://github.com/Gaisberg/streamnzb/commit/3219d81b68ba1b715255f8839d573b22b4cf190e))

## [5.4.0](https://github.com/Gaisberg/streamnzb/compare/v5.3.0...v5.4.0) (2026-08-20)


### Features

* **metadata:** accept the TVDB subscriber PIN a user-supported key needs to log in ([717604f](https://github.com/Gaisberg/streamnzb/commit/717604f1c8141d0fa24bad485e9f38348e609e2d))
* **settings:** refresh User-Agent headers from upstream releases ([717604f](https://github.com/Gaisberg/streamnzb/commit/717604f1c8141d0fa24bad485e9f38348e609e2d))
* **usenet:** pipeline article requests when read-ahead runs out of connections ([bde5c53](https://github.com/Gaisberg/streamnzb/commit/bde5c53e5c1514c40799e7617436783e5f45ec2a))


### Bug Fixes

* **metadata:** show why an API key was rejected instead of failing silently ([717604f](https://github.com/Gaisberg/streamnzb/commit/717604f1c8141d0fa24bad485e9f38348e609e2d))
* **tvdb:** pin the cached auth token to the credentials that minted it ([717604f](https://github.com/Gaisberg/streamnzb/commit/717604f1c8141d0fa24bad485e9f38348e609e2d))

## [5.3.0](https://github.com/Gaisberg/streamnzb/compare/v5.2.0...v5.3.0) (2026-08-19)


### Features

* **filters:** score releases by NZB size, age and grabs ([f65ff3f](https://github.com/Gaisberg/streamnzb/commit/f65ff3fbd935c0ee6908c53dc79a261b478fd02a))
* **metadata:** full-quality landscape backgrounds on catalogs and metas ([a379767](https://github.com/Gaisberg/streamnzb/commit/a379767e08774be15d84fa61586a7fffc78620ac))
* **stremio:** smarter Because You Watched seeding, paging, and dedup ([7718df3](https://github.com/Gaisberg/streamnzb/commit/7718df33cd99f256c38863bc817fcda00edf0bd5))
* **unpack:** play obfuscated releases by recovering names from PAR2, yEnc and content signatures ([da40796](https://github.com/Gaisberg/streamnzb/commit/da40796adbc788fe53a3029b85d0a114b666fd37))


### Bug Fixes

* **history:** report short-circuited searches instead of a bare no-results ([f65ff3f](https://github.com/Gaisberg/streamnzb/commit/f65ff3fbd935c0ee6908c53dc79a261b478fd02a))
* **indexer:** apply global indexer proxy changes without a restart ([f65ff3f](https://github.com/Gaisberg/streamnzb/commit/f65ff3fbd935c0ee6908c53dc79a261b478fd02a))
* **playback:** tier missing articles instead of stalling a full-length 206 ([64284ba](https://github.com/Gaisberg/streamnzb/commit/64284ba3a9fcca9b9389da9b6c75d41d2315c568))
* **search:** gate unaired episodes on real air times, per stream ([f65ff3f](https://github.com/Gaisberg/streamnzb/commit/f65ff3fbd935c0ee6908c53dc79a261b478fd02a))
* **unpack:** treat a compressed archive as a definitive bad-release verdict ([e63f7e5](https://github.com/Gaisberg/streamnzb/commit/e63f7e545d345b6e7484b272f2ae9d3b11e16e0e))


### Performance Improvements

* **loader:** give direct playback the deep read-ahead window ([eff9c45](https://github.com/Gaisberg/streamnzb/commit/eff9c45d5f6073a033929741804b937dcf9d8931))
* **usenet:** fetch articles in one round trip and decode in one pass ([42792ce](https://github.com/Gaisberg/streamnzb/commit/42792ce2c53e81fe683a84160bdd35d67e154701))

## [5.2.0](https://github.com/Gaisberg/streamnzb/compare/v5.1.0...v5.2.0) (2026-08-18)


### Features

* **filters:** per-kind NZB limits on filter profiles ([2ffc956](https://github.com/Gaisberg/streamnzb/commit/2ffc9566b88b7780e206a5ee43beaca7bb9bd452)), closes [#189](https://github.com/Gaisberg/streamnzb/issues/189)
* **formatting:** reusable format profiles with a shared auto-saving profile manager ([fa97136](https://github.com/Gaisberg/streamnzb/commit/fa97136b99eeac3348347ea62eef430d379a659e))
* **metadata:** per-stream metadata profiles with age-rating limits ([0c5c20d](https://github.com/Gaisberg/streamnzb/commit/0c5c20df3b06ee9e9bd68705ecd6546fba8df78e))
* **metadata:** per-stream metadata profiles with rating limits and kids catalogs ([2ffe552](https://github.com/Gaisberg/streamnzb/commit/2ffe5524f0954b1dbeaa442a812919425c76c864))
* **streams:** reorganize the stream dialog into General, Providers, Indexers, Search and Advanced tabs ([fa97136](https://github.com/Gaisberg/streamnzb/commit/fa97136b99eeac3348347ea62eef430d379a659e))
* **stremio:** expand result template helpers and add AIOStreams format import ([abdcd71](https://github.com/Gaisberg/streamnzb/commit/abdcd71ceff9877297b10a4487b4af1c7da1b6c2)), closes [#188](https://github.com/Gaisberg/streamnzb/issues/188)


### Bug Fixes

* **availnzb:** refresh backbones only when the client is rebuilt, not on every config reload ([fa97136](https://github.com/Gaisberg/streamnzb/commit/fa97136b99eeac3348347ea62eef430d379a659e))
* **ui:** clear the profile saving spinner after renames by comparing the normalized draft ([fa97136](https://github.com/Gaisberg/streamnzb/commit/fa97136b99eeac3348347ea62eef430d379a659e))

## [5.1.0](https://github.com/Gaisberg/streamnzb/compare/v5.0.0...v5.1.0) (2026-08-18)


### Features

* **indexer:** per-indexer content scope for anime routing ([36c4318](https://github.com/Gaisberg/streamnzb/commit/36c431883334c5ffa094e86b26cacfb668a083db))
* **metadata:** score-ranked artwork, source-native logos and cast photos ([f67b106](https://github.com/Gaisberg/streamnzb/commit/f67b106c4dc5b5f46b0cd5d2fb2e54489ace60fd))


### Bug Fixes

* **filters:** align Filters UI with the jhin engine and enforce profile invariants ([879d618](https://github.com/Gaisberg/streamnzb/commit/879d618e18f6715e4ed3b85eb41627fc8c68da26))
* **proxy:** stop advertising unimplemented NNTP capabilities and greet with 201 ([287e047](https://github.com/Gaisberg/streamnzb/commit/287e047edda280daafea1c8eceb7008ad7c27567))
* **search:** resolve anime films as movies and validate their results ([a4e4ecf](https://github.com/Gaisberg/streamnzb/commit/a4e4ecfb3cf2d1cb99dd4b2f42e20ebba071cd5c))
* **stremio:** drop blank lines left by false conditionals in result templates ([1960eed](https://github.com/Gaisberg/streamnzb/commit/1960eedb6d22c26a5d6e5102bdd2fdc62d8134e0)), closes [#187](https://github.com/Gaisberg/streamnzb/issues/187)

## [5.0.0](https://github.com/Gaisberg/streamnzb/compare/v4.17.0...v5.0.0) (2026-08-17)


### Features

* **easynews:** search the 3.0 API with server-side filtering and pagination ([1dd514e](https://github.com/Gaisberg/streamnzb/commit/1dd514e590c26e4b0dd305d3b6e57e49f3f8a37e))
* **metadata:** turn StreamNZB into a full Stremio metadata provider ([3921fe4](https://github.com/Gaisberg/streamnzb/commit/3921fe44cd2cdd821096feba373efb0ffe29d706))
* **streams:** allow renaming stream and overriding the addon name ([7f81701](https://github.com/Gaisberg/streamnzb/commit/7f81701b4f2aa6b73476f4d5b0a5e19383674242))


### Bug Fixes

* **frontend:** make stream settings reordering work on touch devices via shared SortableList ([ca5c45a](https://github.com/Gaisberg/streamnzb/commit/ca5c45ae0a25fadd4bb2ac374cfc0e35fc15bc19))
* **frontend:** use useWatch so React Compiler can memoize general settings ([78a0813](https://github.com/Gaisberg/streamnzb/commit/78a08138f75e8cf0572741905d92c88b67266f6d))
* **providers:** stop the SSL switch overlapping its label and move the port with it ([2d2b870](https://github.com/Gaisberg/streamnzb/commit/2d2b870b0dd9eb60e5ec613398036703c574ba8d))
* **speedtest:** sync the gauge, hide phantom suggestions, and measure gigabit lines ([a55c9d9](https://github.com/Gaisberg/streamnzb/commit/a55c9d91efcbb159d9f19af44c86a1191ee83a4a))

## [4.17.0](https://github.com/Gaisberg/streamnzb/compare/v4.16.0...v4.17.0) (2026-08-14)


### Features

* **dashboard:** show per-session downloaded bytes and keep active list order stable ([8795218](https://github.com/Gaisberg/streamnzb/commit/8795218f0d1711fe94bc3e51f85817a238807a3f))
* **indexer:** support query params in newznab URLs and surface Hydra sub-indexer names ([f3ba4d2](https://github.com/Gaisberg/streamnzb/commit/f3ba4d20ff9ea789507efebfe284d32267b0b7db)), closes [#59](https://github.com/Gaisberg/streamnzb/issues/59)
* **providers:** add connection latency and throughput speed tests ([dc93b62](https://github.com/Gaisberg/streamnzb/commit/dc93b62f555c4bcf534ffad7dc995f904da0c45e))
* **streams:** cap playback connections per provider, per stream ([fede8de](https://github.com/Gaisberg/streamnzb/commit/fede8ded571b3a4fd403c3337d7f7be430a942ab))
* **streams:** enable or disable providers per stream ([28917fb](https://github.com/Gaisberg/streamnzb/commit/28917fba5e659bdecc496ed38e2c80d32e94c8d6))

## [4.16.0](https://github.com/Gaisberg/streamnzb/compare/v4.15.0...v4.16.0) (2026-08-10)


### Features

* **history:** search-centric history with funnel diagnostics, plus optional debug stream row ([1ed3dc9](https://github.com/Gaisberg/streamnzb/commit/1ed3dc979d0d2371f4be5ae86416a50ec08ac0af))
* **logging:** add custom log file path via -log-file flag and LOG_PATH env ([8d7c379](https://github.com/Gaisberg/streamnzb/commit/8d7c379a20d5d41a12727914d65255fb2d8cb582))
* **persistence:** add Postgres support alongside SQLite ([7c952f8](https://github.com/Gaisberg/streamnzb/commit/7c952f8ed7a2e08e2e00fd263d5512f5bc75a2b9)), closes [#169](https://github.com/Gaisberg/streamnzb/issues/169)


### Bug Fixes

* **config:** default series search queries to no year ([bf2274e](https://github.com/Gaisberg/streamnzb/commit/bf2274e722edb7358c894f049f2cc07b3c46c589))
* **playback:** stop indexer rate limits and episode-match misses from blacklisting good releases ([ecaa2fa](https://github.com/Gaisberg/streamnzb/commit/ecaa2fab97fbdf73cb2c446b19e72e18e518b517))
* **playback:** stop transient STAT failures from blacklisting good releases ([d237933](https://github.com/Gaisberg/streamnzb/commit/d237933b9756910490533e4c0be66df094b76fe1))
* **stremio:** map Kitsu ids to aired season/episode via anime-lists ([5549045](https://github.com/Gaisberg/streamnzb/commit/5549045cb148f7e4d3c15925e985a91d1a0f6a27))
* **usenet:** fail fast on mid-body connection stalls via rolling read deadline ([2e12bb4](https://github.com/Gaisberg/streamnzb/commit/2e12bb46fb4f73e1e7ffd705bf010777a7a919fc))

## [4.15.0](https://github.com/Gaisberg/streamnzb/compare/v4.14.1...v4.15.0) (2026-08-08)


### Features

* **search:** fold absolute-episode querying into series searches as a default-on supplement ([31ff5dc](https://github.com/Gaisberg/streamnzb/commit/31ff5dca52f6a35be35e601b8426e2742b3dcdb0))


### Bug Fixes

* architecture pass — concurrency fixes, service extraction, dedupe ([7247e56](https://github.com/Gaisberg/streamnzb/commit/7247e562e9eff597fa5233fec2966ba0e5eaf6ed))
* **ui:** show server error text instead of the bare HTTP status ([3dec915](https://github.com/Gaisberg/streamnzb/commit/3dec915f88fcdbc85e305012785941765a4c4937))
* **unpack:** let a continuation RAR volume be scanned on its own ([f1541a6](https://github.com/Gaisberg/streamnzb/commit/f1541a6eb2ac4537161bc3335d9672de2cdf4a85))
* **unpack:** stop blaming PAR2 for archives the scan could not read ([359540e](https://github.com/Gaisberg/streamnzb/commit/359540e552843cd43ab3131a63b89e9853403d42))


### Performance Improvements

* **search:** run combined search requests concurrently ([61c574e](https://github.com/Gaisberg/streamnzb/commit/61c574e5fa599f7403b6e90bca09a17f30bfc929))
* **unpack:** bound the hunt for a nested set's first volume ([913049f](https://github.com/Gaisberg/streamnzb/commit/913049f7dd7e2ec7c6d00c465c16a18ca2ee2c2d))
* **usenet:** probe sampled segments together and stage provider fan-out ([b96d6ef](https://github.com/Gaisberg/streamnzb/commit/b96d6ef05c106e3f8dd78481cbae5a8cfac9852e))

## [4.14.1](https://github.com/Gaisberg/streamnzb/compare/v4.14.0...v4.14.1) (2026-08-07)


### Bug Fixes

* **stremio:** render template list fields without brackets, tolerant helpers ([c4ac3e6](https://github.com/Gaisberg/streamnzb/commit/c4ac3e6293426832963a4842fb9cf18b20e089f0))

## [4.14.0](https://github.com/Gaisberg/streamnzb/compare/v4.13.0...v4.14.0) (2026-08-06)


### Features

* **filters:** per-profile library hit bonus and profile share codes ([11c564a](https://github.com/Gaisberg/streamnzb/commit/11c564aedcee2c890766190168eaac494c1f3a4d))
* **library:** default library search priority to combine library + indexers ([85ec020](https://github.com/Gaisberg/streamnzb/commit/85ec0208b5b981da91c86f6965d31594d81e3cac))
* **search:** absolute-episode series search scope for anime ([354a35c](https://github.com/Gaisberg/streamnzb/commit/354a35c036ca047feee15cad7d09c507fc1c2eb6))
* **settings:** auto-save on change ([b57861f](https://github.com/Gaisberg/streamnzb/commit/b57861fc8c8eda3031d0689f745ca3a7f8b80f1a))
* **stremio:** per-stream result format templates with live preview ([caa7fb5](https://github.com/Gaisberg/streamnzb/commit/caa7fb52b4c8b5dd1e642b377e0c793a70a3662b))
* **stremio:** show stream config name in results and manifest ([e5775a9](https://github.com/Gaisberg/streamnzb/commit/e5775a9373ae0a17659a48077cdf0a8e0231359c))


### Bug Fixes

* **persistence:** eliminate SQLITE_BUSY bursts during playback ([11215ca](https://github.com/Gaisberg/streamnzb/commit/11215ca8d9be8528cbbc7cff27412ee5e7ffd954))
* **streams:** seed indexer overrides for auto-added indexers so they are actually queried ([3681e75](https://github.com/Gaisberg/streamnzb/commit/3681e75a213b31d8e5a275c5f1f8159729b9f31d))
* **stremio:** tie playlist/raw-search cache TTL to session TTL settings ([24a466a](https://github.com/Gaisberg/streamnzb/commit/24a466ab54cff03bfcfb92a94f21bea2a2597a91))

## [4.13.0](https://github.com/Gaisberg/streamnzb/compare/v4.12.0...v4.13.0) (2026-08-04)


### Features

* embedded ffprobe, deep release validation, and self-healing release library ([66a3792](https://github.com/Gaisberg/streamnzb/commit/66a37920ace2b10829d0cb84b3953aadf209929a))
* **stremio:** implement sequential pre-probing failover and fix Kitsu anime episode searches ([d62a466](https://github.com/Gaisberg/streamnzb/commit/d62a466dbf8441de14f3156ad545042fedfe5adb))

## [4.12.0](https://github.com/Gaisberg/streamnzb/compare/v4.11.1...v4.12.0) (2026-08-03)


### Features

* **config:** support custom config path via --config / -c CLI flags and CONFIG_PATH env var ([3f732c1](https://github.com/Gaisberg/streamnzb/commit/3f732c14d0c7ea9447dc2dda9edb779ec3131afd))
* **frontend:** overhaul stats page date range filter with radix popover ([07843df](https://github.com/Gaisberg/streamnzb/commit/07843df298fbaab467bb62c2633d03a98a666292))
* **settings:** move AvailNZB reported-bad filtering from global setting to per-stream toggle ([b3866fc](https://github.com/Gaisberg/streamnzb/commit/b3866fcbe6bac93a4da19c212db149367b432174))
* **stremio:** include jhin score in stream details description during standalone filtering ([eb916ce](https://github.com/Gaisberg/streamnzb/commit/eb916ce64b41f2ed1a8248b7a792561e73af776d))
* **unpack:** extend multi-volume RAR archive handling ([34bc7aa](https://github.com/Gaisberg/streamnzb/commit/34bc7aa9b95cef1a635008aee1bd695a7731d738))


### Bug Fixes

* **frontend:** restore Direct Play link to sidebar navigation ([bcd78ff](https://github.com/Gaisberg/streamnzb/commit/bcd78ffe53ef0d85b62b89fdeb401ac36dc6d2e6))
* **metrics:** average non-zero indexer response times in range summary query ([3eeb0bc](https://github.com/Gaisberg/streamnzb/commit/3eeb0bc6f0c7db059ab5bf35f70dc9fbd36ae1b8))
* **stats:** preserve non-zero indexer response times and compute relative provider usage ([2ffc55b](https://github.com/Gaisberg/streamnzb/commit/2ffc55b39bef2572490de704effa50674f483772))
* **stremio:** preserve season=0 for movie AvailNZB release queries ([97cdebd](https://github.com/Gaisberg/streamnzb/commit/97cdebd34f7c19265482be14f7a0c33d1e0f0b5c))


### Performance Improvements

* **persistence:** index-filter provider and indexer metrics queries by baseline timestamp to eliminate full table scans ([0811543](https://github.com/Gaisberg/streamnzb/commit/0811543f2e674297ddf17671276d737c988e773a))
* **stremio:** parallelize metadata sub-requests and AvailNZB pre-check ([4330934](https://github.com/Gaisberg/streamnzb/commit/433093416195e20969ea4c43bad77e78e90d4e77))
* **stremio:** reuse probed stream and cache segment stat check on play startup ([74ee853](https://github.com/Gaisberg/streamnzb/commit/74ee8535f0dc2b53af1232c86149f36f5636acf9))
* **unpack:** eliminate multi-volume RAR startup delay and optimize continuation probing ([07ad4fa](https://github.com/Gaisberg/streamnzb/commit/07ad4fa537623abb890ac914d6ce0f32745d4be7))

## [4.11.1](https://github.com/Gaisberg/streamnzb/compare/v4.11.0...v4.11.1) (2026-08-02)


### Bug Fixes

* **filters:** make profiles global and persist attribute resets ([561679a](https://github.com/Gaisberg/streamnzb/commit/561679a780796f6d8fb0de5f643093784aae2669))
* **stremio:** resolve TVDB IDs, add direct TVDB metadata fallback, and update manifest types ([c41a41c](https://github.com/Gaisberg/streamnzb/commit/c41a41cd639528bda06c8cd7655a4189c5e957f8))

## [4.11.0](https://github.com/Gaisberg/streamnzb/compare/v4.10.0...v4.11.0) (2026-07-29)


### Features

* **frontend:** retain active page on browser refresh using URL hash navigation ([84d33f7](https://github.com/Gaisberg/streamnzb/commit/84d33f74f105068befb45386606de042e7c0a848))
* **ui/filters:** add language combobox search, preferred language scoring slider, and clean linting ([eafcca9](https://github.com/Gaisberg/streamnzb/commit/eafcca9b415aacdf8a9f3e3e4d2e51835c2e43e3))

## [4.10.0](https://github.com/Gaisberg/streamnzb/compare/v4.9.0...v4.10.0) (2026-07-28)


### Features

* **api:** explain how a profile scores a release ([3eb27cc](https://github.com/Gaisberg/streamnzb/commit/3eb27cc74584c7192586cdcfad96821f97215d61))
* **config:** store a ranking profile on filter profiles ([1e78763](https://github.com/Gaisberg/streamnzb/commit/1e787636f4d0fb1ba74a10e00cc23fbac652a2a1))
* **filters:** ship a permissive default profile ([1e0ab16](https://github.com/Gaisberg/streamnzb/commit/1e0ab168adff08902ad05f2831d7f154c8890eae))
* **parser:** replace go-ptt with jhin ([84c48d2](https://github.com/Gaisberg/streamnzb/commit/84c48d25aa779fe076d0b63ce24a4c9937c1fca2))
* **ranking:** decide eligibility, score and order in one engine ([900402f](https://github.com/Gaisberg/streamnzb/commit/900402ffaf95bd5bf4f1775bb854b7d2fe1113b5))
* **search/ui:** simplify ranking sorting, restructure sidebar, and improve settings deletion ([a16af18](https://github.com/Gaisberg/streamnzb/commit/a16af18feb20fea98f2fb46851ea759c65459365))
* **stremio:** recognise anime from metadata, not just Kitsu ([6a7093b](https://github.com/Gaisberg/streamnzb/commit/6a7093b8f6a6dddaed3f9880a04e5c7676f1fe30))
* **ui:** give filters their own section ([ba80c19](https://github.com/Gaisberg/streamnzb/commit/ba80c19a31258d4a1d9e77b15a7dc15a8993c124))
* **ui:** let preferences carry their own weight ([11dbe4c](https://github.com/Gaisberg/streamnzb/commit/11dbe4c8ed2a5587f0bb0fa060d93e5512e6b636))


### Bug Fixes

* address review findings on filter profiles ([ce1478b](https://github.com/Gaisberg/streamnzb/commit/ce1478be7be4fb59915e6a6cca57fde3ba60bf25))
* **api:** push the config when streams change ([52e1960](https://github.com/Gaisberg/streamnzb/commit/52e19607ddb5f06573cd47d17480c88e189e0074))
* **api:** return the per-content-type bindings with a stream ([a5665ac](https://github.com/Gaisberg/streamnzb/commit/a5665ac576a9b48deed051481e52960a1205d379))
* **config:** clear deleted filter profiles from the streams using them ([4474d6f](https://github.com/Gaisberg/streamnzb/commit/4474d6fc6ab60cf9da2b4e0386478354316fad93))
* **streams:** follow profile references on rename and validate them ([e82f3d0](https://github.com/Gaisberg/streamnzb/commit/e82f3d05b7c6b30a7c1920f46e1b249de83aa2bc))
* **streams:** persist the per-content-type profile bindings ([23d4a02](https://github.com/Gaisberg/streamnzb/commit/23d4a02b20227ce4862bf8bc25e8b677300e78d5))
* **stremio:** compile filter profiles when the server starts ([07fcb07](https://github.com/Gaisberg/streamnzb/commit/07fcb07ac619c8b4bed96c51b24887e049fa5238))
* **ui:** stop carrying pre-migration fields onto new profiles ([8623860](https://github.com/Gaisberg/streamnzb/commit/8623860235731fe8c760923118b6c22f903e3b63))
* **usenet/nntp:** reset speed baseline on polling gap to prevent initial frontend speed spike ([15657bd](https://github.com/Gaisberg/streamnzb/commit/15657bd205b1f12103a7d55effeb3e7906e07b96))


### Performance Improvements

* **ranking:** parse each release once per playlist ([c7d1013](https://github.com/Gaisberg/streamnzb/commit/c7d10133ba907c9f4aba1dd1cd8f3389193a03b7))

## [4.9.0](https://github.com/Gaisberg/streamnzb/compare/v4.8.0...v4.9.0) (2026-07-22)


### Features

* **filters:** add language filters/sorting with alias expansion and fix 4K resolution matching ([db7ca7d](https://github.com/Gaisberg/streamnzb/commit/db7ca7de35b1505e96af1b76b103acec0e99e6ab))
* **indexer:** add shared indexer query cache and unify filter settings UI ([1af0617](https://github.com/Gaisberg/streamnzb/commit/1af06174d2cc6df598ab395ee476f8234c06a1b0))
* **playback:** add option to mute ´Failed to start video´ playback error stream ([de4e899](https://github.com/Gaisberg/streamnzb/commit/de4e899287c9f0baec63d3ba9f4dcbc8872396bc))
* **playback:** implement speculative pre-probing to reduce cold-start latency ([6aa26bf](https://github.com/Gaisberg/streamnzb/commit/6aa26bf3ad0fee5c49d6ad9200ed15e83b9475b3))
* standalone filtering vol1 ([262b072](https://github.com/Gaisberg/streamnzb/commit/262b072263901025c8a3f2a2e6de73b4abe290bf))
* **stremio:** add Kitsu anime support, streamline search queries, and isolate provider demotions ([d716e24](https://github.com/Gaisberg/streamnzb/commit/d716e24fb1fea9928eb9d2cf4a22ae38c8389220))
* **unpack:** add targeted Volume 1 PAR2 repair and nested RAR outer volume fallback ([d6d9bb5](https://github.com/Gaisberg/streamnzb/commit/d6d9bb5460e43d6fe3211b65d6cb3ce25b129dda))


### Bug Fixes

* **api:** persist and return filter_profile_name for stream configs ([70e3075](https://github.com/Gaisberg/streamnzb/commit/70e30753f3402aa68ec8c4aac79674203cc4c146))
* **session:** prevent premature idle eviction of played sessions ([ef23cc5](https://github.com/Gaisberg/streamnzb/commit/ef23cc597b1744ce087f003142d17a2c0d158bba))
* **unpack:** improve RAR volume scan error diagnostics and missing first-volume detection ([2e7187d](https://github.com/Gaisberg/streamnzb/commit/2e7187dd234565ed78caa3aad6f9242288aeb59e))
* validate metadata tokens on save to avoid bad configuration ([2a937f5](https://github.com/Gaisberg/streamnzb/commit/2a937f53be535d9e31d60e10285ea31af403054e))


### Performance Improvements

* **nzb:** optimize NZB parsing with context support, caching, and partial parser ([cdbd373](https://github.com/Gaisberg/streamnzb/commit/cdbd373e7f1d714b634a9e7572512299bf0c37d3))

## [4.8.0](https://github.com/Gaisberg/streamnzb/compare/v4.7.0...v4.8.0) (2026-06-23)


### Features

* **session:** make session inactive and paused playback TTLs configurable ([d9611fd](https://github.com/Gaisberg/streamnzb/commit/d9611fdfa0858fca4e2c6aac7986d36f5b987bd3))
* **unpack:** implement seekable CBC decryption and fix volume offset… ([#154](https://github.com/Gaisberg/streamnzb/issues/154)) ([1ad148f](https://github.com/Gaisberg/streamnzb/commit/1ad148f0970cfe855ffdbcede6528e2b5e1fa023))
* **usenet:** implement defensive 430 provider backoff and demotion ([6b9ffa0](https://github.com/Gaisberg/streamnzb/commit/6b9ffa077bb8f0e7b53ea6f3d0467b9b34ceafd5))


### Bug Fixes

* **media/unpack:** prevent hang in scanVolumesParallel when context is cancelled ([a24620f](https://github.com/Gaisberg/streamnzb/commit/a24620fe64d96063be550fdfe033c123cacd691a))
* **media:** attempt resolve lock starvation and context-cancel hangs during RAR playback ([df06c8f](https://github.com/Gaisberg/streamnzb/commit/df06c8faec8393d8f159382cf06fc6e15ed8518a))
* **playback:** prevent timeouts and concurrent cancellations from suppressing failover ([bd2d638](https://github.com/Gaisberg/streamnzb/commit/bd2d6388f32abde383f424385f1a6c478b4f115d))
* **search:** filter out unplayable full disc rips and ISO releases ([0541fe6](https://github.com/Gaisberg/streamnzb/commit/0541fe6f05f5750742fb10be50ac4f687f5b891b))


### Performance Improvements

* **loader:** optimize multivolume archive playback priming and prefetch lifecycles ([3719980](https://github.com/Gaisberg/streamnzb/commit/371998063c9e0a17cdeed51fe07468c3a80c741d))

## [4.7.0](https://github.com/Gaisberg/streamnzb/compare/v4.6.0...v4.7.0) (2026-06-01)


### Features

* **settings:** allow renaming configured providers and indexers ([f698a18](https://github.com/Gaisberg/streamnzb/commit/f698a18354c8b6e88198a8a0a6793f2eab5b7a7c))
* **stats:** article and unique indexer hits ([82eefe3](https://github.com/Gaisberg/streamnzb/commit/82eefe3df551dc65ad7fda2f9f2b52689612c483))
* **ui:** add full-screen Plyr overlay for direct NZB playback ([a0d3142](https://github.com/Gaisberg/streamnzb/commit/a0d31423cb517271982d8d5fbe969b32d4fb0553))


### Bug Fixes

* **frontend:** download logs with authenticated fetch ([f5f021d](https://github.com/Gaisberg/streamnzb/commit/f5f021da794d477e80b51de496c6d3a0e7f6f700))

## [4.6.0](https://github.com/Gaisberg/streamnzb/compare/v4.5.0...v4.6.0) (2026-05-22)


### Features

* **playback:** recover play requests after cache/session eviction ([0834fca](https://github.com/Gaisberg/streamnzb/commit/0834fcaca8cbdb93229309487202354ecbdabb1d))


### Bug Fixes

* **ci:** pass release metadata to Discord notify on workflow_run ([aa34865](https://github.com/Gaisberg/streamnzb/commit/aa3486566ae3ebf19e29bd1bbd138a6db5ae7f2e))

## [4.5.0](https://github.com/Gaisberg/streamnzb/compare/v4.4.0...v4.5.0) (2026-05-22)


### Features

* **indexers:** support per-indexer user agents ([#144](https://github.com/Gaisberg/streamnzb/issues/144)) ([167f5fc](https://github.com/Gaisberg/streamnzb/commit/167f5fc66421f922f8549e1de77d3a2937cb2493))
* **streaming:** improve usenet resilience with rar scan fallback, pa… ([#145](https://github.com/Gaisberg/streamnzb/issues/145)) ([605551d](https://github.com/Gaisberg/streamnzb/commit/605551da1b0ea247269b45a4785f21e1313ccd86))
* **streams:** add automatic provider/indexer sync with enabled-only enforcement ([0bfd6b4](https://github.com/Gaisberg/streamnzb/commit/0bfd6b4c2f24680bb3f54ce6a3346c4037735973)), closes [#133](https://github.com/Gaisberg/streamnzb/issues/133)

## [4.4.0](https://github.com/Gaisberg/streamnzb/compare/v4.3.0...v4.4.0) (2026-05-15)


### Features

* indexer proxy ([930e744](https://github.com/Gaisberg/streamnzb/commit/930e744e63a126373c4788a65791e948decb526b))
* **indexers:** add NZBHydra2 search results cachetime setting and API parameter ([0fba48d](https://github.com/Gaisberg/streamnzb/commit/0fba48dac6363395b9c292381516d5fba2a2f20c))


### Bug Fixes

* **availnzb:** make reported-bad filtering configurable ([4867cce](https://github.com/Gaisberg/streamnzb/commit/4867cce5ceef88ef0a61076fde367aad8236c671))
* **stremio:** include indexer name in AIO stream descriptions ([48607d3](https://github.com/Gaisberg/streamnzb/commit/48607d3375a15c7f0de0a013775fe89e262fe8df))
* **validation:** avoid stale proxy fallback and parallelize global proxy probes ([1079fc6](https://github.com/Gaisberg/streamnzb/commit/1079fc646e45fa1b8fe634c971ff4da07d642265))

## [4.3.0](https://github.com/Gaisberg/streamnzb/compare/v4.2.0...v4.3.0) (2026-05-14)


### Features

* **stats:** add persisted history metrics API and interactive statistics dashboard ([8091331](https://github.com/Gaisberg/streamnzb/commit/8091331454620e6044978576e7cbfbc33aeaf19a))


### Bug Fixes

* **availnzb:** report definitive unavailable releases across all providers and fix unavailable discard stats tracking ([d922a9d](https://github.com/Gaisberg/streamnzb/commit/d922a9d6e938a88778a764513c88cc1cc311f251))

## [4.2.0](https://github.com/Gaisberg/streamnzb/compare/v4.1.0...v4.2.0) (2026-04-23)


### Features

* **metadata:** improve anime title resolution and validation ([#124](https://github.com/Gaisberg/streamnzb/issues/124)) ([26f878c](https://github.com/Gaisberg/streamnzb/commit/26f878ccd73427236a26fa0939d1d64ceaa5386b))
* **search:** add multilingual title validation ([#126](https://github.com/Gaisberg/streamnzb/issues/126)) ([06ae4b7](https://github.com/Gaisberg/streamnzb/commit/06ae4b7697ea2b1572542dbdade0023e2843000b))


### Bug Fixes

* **frontend:** logout on expired admin auth ([97dd360](https://github.com/Gaisberg/streamnzb/commit/97dd360d121e2088a77dc27e530fc5cab706a7ea))
* **playback:** refresh deferred sessions and dedupe easynews queries ([1ebc5ea](https://github.com/Gaisberg/streamnzb/commit/1ebc5eac3963df2359a4390378e36a5e5893344a))
* **session:** avoid replacing sessions during startup ([b3190b1](https://github.com/Gaisberg/streamnzb/commit/b3190b19609a8dc04d04b22cb9c22a494f28a640))
* **session:** tighten startup locking and logout path ([51f1347](https://github.com/Gaisberg/streamnzb/commit/51f134770bc39c6ada9cf32c89250a6b31ff43ec))

## [4.1.0](https://github.com/Gaisberg/streamnzb/compare/v4.0.2...v4.1.0) (2026-04-16)


### Features

* **availnzb:** simplify ON/OFF mode and automate recover-first key lifecycle ([ec6fc87](https://github.com/Gaisberg/streamnzb/commit/ec6fc87a18d99b0148a400f72d28feed50690094))


### Bug Fixes

* **playback:** refine failover reporting and startup handling ([#120](https://github.com/Gaisberg/streamnzb/issues/120)) ([52ffa2a](https://github.com/Gaisberg/streamnzb/commit/52ffa2acd96bea7f2ff5ed6bf8ce012523daed42))

## [4.0.2](https://github.com/Gaisberg/streamnzb/compare/v4.0.1...v4.0.2) (2026-04-15)


### Bug Fixes

* address follow-up review feedback ([c70b442](https://github.com/Gaisberg/streamnzb/commit/c70b442d606151879147c8895e361e07d2eba3f4))
* **availnzb:** only latch successful good reports ([230e094](https://github.com/Gaisberg/streamnzb/commit/230e0941146ea7bb48188fb94fa663817b4b2c6f))
* **persistence:** archive recovered misplaced databases ([675e8b0](https://github.com/Gaisberg/streamnzb/commit/675e8b0cb2d62429e3c8c53d0f48d3d172cdb3b8))
* **persistence:** recover nzb history after db path drift ([b963c85](https://github.com/Gaisberg/streamnzb/commit/b963c85a97763c78939b48190b56f8417138339c))
* **ui:** refine avail reporting and mobile admin layouts ([65d2226](https://github.com/Gaisberg/streamnzb/commit/65d2226b0c60334c9157ed8f31aa611277a02193))

## [4.0.1](https://github.com/Gaisberg/streamnzb/compare/v4.0.0...v4.0.1) (2026-04-09)


### ⚠ BREAKING CHANGES

* **streams:** refactor stream architecture and admin workflows ([#111](https://github.com/Gaisberg/streamnzb/issues/111))

### Features

* **streams:** refactor stream architecture and admin workflows ([#111](https://github.com/Gaisberg/streamnzb/issues/111)) ([cc19986](https://github.com/Gaisberg/streamnzb/commit/cc199862b7e3d4326627ad7e863d0a0739c86a83))


### Miscellaneous Chores

* release 4.0.1 ([0a4e5f7](https://github.com/Gaisberg/streamnzb/commit/0a4e5f7d82cbc5c912ff96f8793cc8342ef7ef30))

## [4.0.0](https://github.com/Gaisberg/streamnzb/compare/v3.7.0...v4.0.0) (2026-04-09)


### ⚠ BREAKING CHANGES

* **streams:** refactor stream architecture and admin workflows ([#111](https://github.com/Gaisberg/streamnzb/issues/111))
* **streams:** overhaul stream model and settings ui

### Features

* cleanup ui a bit ([5cd8bf4](https://github.com/Gaisberg/streamnzb/commit/5cd8bf49490874fbe87f0baa58f5915f3ce95c43))
* easynews indexer ([416accf](https://github.com/Gaisberg/streamnzb/commit/416accf1a86359ebd21351ea9451feffa65b0199))
* **streams:** improve search handling, caching, and settings UX ([#107](https://github.com/Gaisberg/streamnzb/issues/107)) ([12d6eb9](https://github.com/Gaisberg/streamnzb/commit/12d6eb961903359f367c4caab90ccee5d0a66894))
* **streams:** overhaul stream model and settings ui ([b760493](https://github.com/Gaisberg/streamnzb/commit/b7604930b90a1c807541f2f75148f5b794acc1d6))
* **streams:** refactor stream architecture and admin workflows ([#111](https://github.com/Gaisberg/streamnzb/issues/111)) ([cc19986](https://github.com/Gaisberg/streamnzb/commit/cc199862b7e3d4326627ad7e863d0a0739c86a83))
* toggle nntp proxy on and off (Fixes [#101](https://github.com/Gaisberg/streamnzb/issues/101)) ([b62657b](https://github.com/Gaisberg/streamnzb/commit/b62657b78870ebaabf72dc7f1eeebac5f13e69a1))


### Bug Fixes

* accept 201 greetings response on NNTP connection (Fixes [#104](https://github.com/Gaisberg/streamnzb/issues/104)) ([5cd8bf4](https://github.com/Gaisberg/streamnzb/commit/5cd8bf49490874fbe87f0baa58f5915f3ce95c43))

## [Unreleased]

### ⚠ BREAKING CHANGES

* legacy device entries are no longer migrated into the new stream model

### Features

* **availnzb:** record successful playback reports only after real serving crosses byte or time thresholds
* **history:** add richer AvailNZB reporting details and pending playback classification to NZB attempt details

### Bug Fixes

* **history:** show only serving providers for successful playback attempts and keep short playback sessions pending instead of failed
* **ui:** improve NZB history readability and mobile layouts across dialogs, dashboard cards, stream management, and settings forms

### Notes

* global configuration, providers, and indexers are kept during upgrade
* legacy `devices` / `users` state is reset intentionally
* streams must be recreated in the UI after upgrading from older device-based versions

## [3.7.0](https://github.com/Gaisberg/streamnzb/compare/v3.6.0...v3.7.0) (2026-03-22)


### Features

* **availnzb:** auto-recover API key when IP already has one registered ([acad7f9](https://github.com/Gaisberg/streamnzb/commit/acad7f931e3387cf5d8708d365dbe6d4287e3eab))
* remove redundant indexer settings ([a7827b1](https://github.com/Gaisberg/streamnzb/commit/a7827b172c7e336132751787f7c4ddd0239ca435))
* **search:** add per-indexer toggle for ID and string search methods ([d320d87](https://github.com/Gaisberg/streamnzb/commit/d320d87e2b0883a176fa5808b935103d06a60fcb))


### Bug Fixes

* **media:** remove m2ts and ts from supported video extensions ([1c0969b](https://github.com/Gaisberg/streamnzb/commit/1c0969ba76b71c06d24d42432278d90e6f85498a))
* **nzb:** null bytes in nzb broke parser ([71cb895](https://github.com/Gaisberg/streamnzb/commit/71cb895041cc7ae8ea825bcf7e42d4eca5c7769a))
* **unpack:** single episode releases with obfuscated name were skipped ([71cb895](https://github.com/Gaisberg/streamnzb/commit/71cb895041cc7ae8ea825bcf7e42d4eca5c7769a))

## [3.6.0](https://github.com/Gaisberg/streamnzb/compare/v3.5.5...v3.6.0) (2026-03-19)


### Features

* use AppData/Local/streamnzb as data dir on Windows ([043509b](https://github.com/Gaisberg/streamnzb/commit/043509b9417ea36ae5fd589859d774f27cd64f79))

## [3.5.5](https://github.com/Gaisberg/streamnzb/compare/v3.5.4...v3.5.5) (2026-03-19)


### Bug Fixes

* matching filter availnzb results (bad data) ([718ffcf](https://github.com/Gaisberg/streamnzb/commit/718ffcf54de0f8359a1f894b87c27130a4d1150e))
* remove hardcoded 5 count limit ([cbc7d9c](https://github.com/Gaisberg/streamnzb/commit/cbc7d9cf1b311e9ef7056cd735b3807cb1af08cf))


### Performance Improvements

* improve playback performance, dramatically simplify prefetching ([00eff86](https://github.com/Gaisberg/streamnzb/commit/00eff8690be71e28e175779231421136a7303e4f))

## [3.5.4](https://github.com/Gaisberg/streamnzb/compare/v3.5.3...v3.5.4) (2026-03-11)


### Bug Fixes

* fail closed when pack playback cannot match requested episode ([01451ce](https://github.com/Gaisberg/streamnzb/commit/01451ce626bb1856c70fd503870c62ff08ed1c0e))
* logging for production ([a41c14d](https://github.com/Gaisberg/streamnzb/commit/a41c14de93496be6bb4f807a6dc28771ca74efaa))
* **search:** matched hyphens better ( gotta catch em all ) ([b15e677](https://github.com/Gaisberg/streamnzb/commit/b15e6778dd80124257615988f4f6e8ca422f82d6))
* serialize db writes through on shared lock ([d35e0f9](https://github.com/Gaisberg/streamnzb/commit/d35e0f94f9da704ffdcd3ee67f187c7c8c283582))

## [3.5.3](https://github.com/Gaisberg/streamnzb/compare/v3.5.2...v3.5.3) (2026-03-10)


### Bug Fixes

* remove save button from devices that would overwrite config ([f83e96f](https://github.com/Gaisberg/streamnzb/commit/f83e96f5b5d17e9f3c95332ae7a52262e387ad6a))

## [3.5.2](https://github.com/Gaisberg/streamnzb/compare/v3.5.1...v3.5.2) (2026-03-10)


### Bug Fixes

* **availnzb:** make API key registration fail-open during startup ([c6dedbc](https://github.com/Gaisberg/streamnzb/commit/c6dedbcd98980d6af869d898ef8c047195348cc9))


### Performance Improvements

* **unpack:** avoid per-volume segment detection for split 7z parts ([c0612b9](https://github.com/Gaisberg/streamnzb/commit/c0612b905dcbcf293119abfeb4f04e8a9e40cfcf))
* **unpack:** avoid per-volume segment detection when aggregating RAR continuations ([578207b](https://github.com/Gaisberg/streamnzb/commit/578207bb2d003a2c5100f9863400c0387fc94757))

## [3.5.1](https://github.com/Gaisberg/streamnzb/compare/v3.5.0...v3.5.1) (2026-03-09)


### Bug Fixes

* availnzb update ([4c35fcf](https://github.com/Gaisberg/streamnzb/commit/4c35fcf5dafe4df17c76a040017f984ce3923fdf))
* **loader:** use actual last segment size for decoded mapping ([e9bc649](https://github.com/Gaisberg/streamnzb/commit/e9bc6494c848130796d7027220ff91e8bae56646))
* **newznab:** authenticate deferred NZB downloads from keyless grab urls ([0bf62d0](https://github.com/Gaisberg/streamnzb/commit/0bf62d01f777434a542f5957d135f611daba6fea))
* reset daily usage correctly ([1a2bf32](https://github.com/Gaisberg/streamnzb/commit/1a2bf323dfd1a196d93005815f96f78582753607))

## [3.5.0](https://github.com/Gaisberg/streamnzb/compare/v3.4.0...v3.5.0) (2026-03-08)


### Features

* **indexers:** add configurable per-indexer request timeouts ([d733fd9](https://github.com/Gaisberg/streamnzb/commit/d733fd9c5aac637439734ee826a001889f541ec9))
* **troubleshooting:** add log download and bad match report actions ([500f32d](https://github.com/Gaisberg/streamnzb/commit/500f32de5252c9f7fe213c75e4b0241d7f54010a))


### Bug Fixes

* **config:** validate unresolved prowlarr indexer placeholder ([8c3cc1f](https://github.com/Gaisberg/streamnzb/commit/8c3cc1f2076311cbe24690ce34565c1dbb91bfd5))

## [3.4.0](https://github.com/Gaisberg/streamnzb/compare/v3.3.0...v3.4.0) (2026-03-07)


### Features

* episode pack support ([89716d0](https://github.com/Gaisberg/streamnzb/commit/89716d0946dd6afdae2b7166d0d6c35a8a43eecf))
* redact sensitive information from logger ([6b2eda1](https://github.com/Gaisberg/streamnzb/commit/6b2eda179af2666bf2604a8bea987ad7cc086d1f))


### Bug Fixes

* improve search matching even more ([11cd359](https://github.com/Gaisberg/streamnzb/commit/11cd3594c35cbe2d59758124ff3020da7140507c))
* improve search performance some more ([b834342](https://github.com/Gaisberg/streamnzb/commit/b8343420377d46b6a85b56f5e05824a22dff4acd))
* **loader:** prevent seek from canceling active segment reads ([5ab93c2](https://github.com/Gaisberg/streamnzb/commit/5ab93c25048786c61ff91a2d5f38778bc9de4562))


### Performance Improvements

* improve playback and seek performance ([2531fad](https://github.com/Gaisberg/streamnzb/commit/2531fadcd1c53e1758148092da82d60dc1f345eb))
* improve series matching ([e8964e1](https://github.com/Gaisberg/streamnzb/commit/e8964e13034bfa3bc1292413701e94b4a7f1dd7b))

## [3.3.0](https://github.com/Gaisberg/streamnzb/compare/v3.2.0...v3.3.0) (2026-03-05)


### Features

* **availnzb:** add configuration option ([72f0bd6](https://github.com/Gaisberg/streamnzb/commit/72f0bd61f2e7963155d4d22aaf50a4071aad0ca0))
* configurable per device streams ([b852f24](https://github.com/Gaisberg/streamnzb/commit/b852f240ed1d1c52b4797e417822f57f2f0b1dc7))
* nzb history, sqlite persistence, failover race condition fix ([0a48c42](https://github.com/Gaisberg/streamnzb/commit/0a48c424731e8704376fc00dc0d913f3401cb510))


### Bug Fixes

* **search:** tighten fuzzy title match so companion titles don't match main title ([0f54b41](https://github.com/Gaisberg/streamnzb/commit/0f54b41f1532daa71b8ba8a90693c754f8bf3326))


### Performance Improvements

* cap stremio prefetchs ([b2ffd43](https://github.com/Gaisberg/streamnzb/commit/b2ffd437440f5a49e875cae2ada198461ac29010))
* improve failover performance ([0f54b41](https://github.com/Gaisberg/streamnzb/commit/0f54b41f1532daa71b8ba8a90693c754f8bf3326))

## [3.2.0](https://github.com/Gaisberg/streamnzb/compare/v3.1.0...v3.2.0) (2026-03-04)


### Features

* **logging:** rotate to streamnzb.log and add keep-log-files setting ([e2f183b](https://github.com/Gaisberg/streamnzb/commit/e2f183b20da9944c7d91bc4ae92bc46335126f6b))


### Bug Fixes

* fix memory leak, configurable memory limit (512mb default) ([eba23d8](https://github.com/Gaisberg/streamnzb/commit/eba23d8fcd9ee80e4654860273f45897ec86bea8))
* improve search matching using fuzzy matching ([304d78f](https://github.com/Gaisberg/streamnzb/commit/304d78f3508f633f187eba03a0c8d08112845af8))
* **memory:** cap segment cache and expire slotFailedDuringPlayback ([3a44fe0](https://github.com/Gaisberg/streamnzb/commit/3a44fe06123bc8f022c81dc47404d68be730a546))
* **memory:** expire failover order (24h TTL), cap segment size estimator ([65cacbc](https://github.com/Gaisberg/streamnzb/commit/65cacbcf476fd29e040d2fe19ee07d5d0462c92a))
* **session:** evict sessions after max playback duration (Phase 2) ([5a79017](https://github.com/Gaisberg/streamnzb/commit/5a79017999b90917faf799208c09abd6c2c5d4c0))

## [3.1.0](https://github.com/Gaisberg/streamnzb/compare/v3.0.0...v3.1.0) (2026-03-03)


### Features

* nzbhydra and prowlarr are back baby ([5ac0d41](https://github.com/Gaisberg/streamnzb/commit/5ac0d41e46ba363f39e2a5dbf5f663a6b09a1eff))
* **stremio:** STAT first segment before play for faster 430 failover ([5d6f455](https://github.com/Gaisberg/streamnzb/commit/5d6f45594e0f9ab36ad678d674f1681681af90ec))


### Bug Fixes

* **7z:** properly sort 7z volumes passing filenames through ExtractFilename ([18ec2c1](https://github.com/Gaisberg/streamnzb/commit/18ec2c158c9dde02d6d6607ff592565c52c80bb9))
* **aiostreams:** handle failoverorder request from aiostreams ([d5ae1f9](https://github.com/Gaisberg/streamnzb/commit/d5ae1f9e8359530dfa4cb96b23a0e236fbc69128))
* **aiostreams:** user failoverId now correctly maps aiostreams results to streamnzb results ([71535d4](https://github.com/Gaisberg/streamnzb/commit/71535d4093e5835ad568a16785a3ec527b586348))
* remove max size from aiostreams config for now ([ddc5462](https://github.com/Gaisberg/streamnzb/commit/ddc54625a22e9b52641604a9ab82d7ddbbc58b4e))
* **stremio:** include device token in redirect path after fallback ([eb24de9](https://github.com/Gaisberg/streamnzb/commit/eb24de99c04cb51cf4fa36d47e163440a96a8973))
* **stremio:** only add in-range slots to session fallback list ([697c2a2](https://github.com/Gaisberg/streamnzb/commit/697c2a2c7719c5102e81df9d2d7d91d72efc6b83))
* **stremio:** use accurate mime types for fallback streams instead of forced mp4 ([1b2c108](https://github.com/Gaisberg/streamnzb/commit/1b2c108b2fdcfb4085dbd966d5156fc348b4c00c))


### Performance Improvements

* improve failover performance ([7ba6137](https://github.com/Gaisberg/streamnzb/commit/7ba613759c7cf4006d9d4359d3c2b595bea4a1a1))
* **streaming:** parallel first-segment probe for segment 0 ([5808ec4](https://github.com/Gaisberg/streamnzb/commit/5808ec4a6931c4ae459131a664c66436fbe1b5e9))
* **stremio:** prefetch next fallback NZB in background during play ([2739d0e](https://github.com/Gaisberg/streamnzb/commit/2739d0ec05a5cc8c17b5b0dc997c79f6a8b0e012))
* **unpack:** avoid pre-calling EnsureSegmentMap for all volumes in full RAR scan ([c86f231](https://github.com/Gaisberg/streamnzb/commit/c86f23120d05ab4fa5b275fe09d17dd2799110ad))

## [3.0.0](https://github.com/Gaisberg/streamnzb/compare/v2.2.0...v3.0.0) (2026-02-27)


### ⚠ BREAKING CHANGES

* Introducing streams, automatic failover dont sweat when choosing over a release

### Features

* aiostreams support ([2417210](https://github.com/Gaisberg/streamnzb/commit/241721039d0e3cefdfae8032d0e20c5eece497dc))
* Introducing streams, automatic failover dont sweat when choosing over a release ([b92b4dc](https://github.com/Gaisberg/streamnzb/commit/b92b4dcd54f6b638ae4f05da6bafd1ceefe2b477))
* **seek:** experimental seek after failover ([4ba6297](https://github.com/Gaisberg/streamnzb/commit/4ba62979956dc8785b8986f0138c0cd217947fc2))
* show all streams mode for streams ([ebeadf6](https://github.com/Gaisberg/streamnzb/commit/ebeadf63986775b5120e99b7fe223be0095e8dc1))
* **ui:** profile page ([6111940](https://github.com/Gaisberg/streamnzb/commit/6111940a79267b3cde10c8a9ef0531cbdbe9c736))
* **ui:** search page, availnzb changes ([af7733b](https://github.com/Gaisberg/streamnzb/commit/af7733be01cbd8679ccbb7e1fe223d14bff658ac))


### Bug Fixes

* **availnzb:** send NNTP hostnames to AvailNZB, not provider display names ([5c02b85](https://github.com/Gaisberg/streamnzb/commit/5c02b85e438620e413c3ed609d64d8ff8c7f3977))
* **frontend:** normalize checkboxes persist when unchecked ([18622ec](https://github.com/Gaisberg/streamnzb/commit/18622ec0d4e13fb313a55dfd6c1b7ca58bbb07a8))
* **media:** wait for prefetch drain in Seek before returning ([b3e0595](https://github.com/Gaisberg/streamnzb/commit/b3e0595bdfab11cf1b5bc1cccf89fd75b69d4e3a))
* priority overrides availnzb ([8adc873](https://github.com/Gaisberg/streamnzb/commit/8adc8737b9b0d56f052a07edc777af6a5d48abba))
* **search:** filter ID search results by content title/year ([2781f84](https://github.com/Gaisberg/streamnzb/commit/2781f8476177f18e2230cc572ebcb8ee8091e7f1))
* **search:** match titles by letters/digits only in FilterResults ([ec2eb12](https://github.com/Gaisberg/streamnzb/commit/ec2eb1234149a563f8407643d9612ef7aaa21058))
* **stremio:** hide stream configs with no candidates after filtering ([3f5cfd1](https://github.com/Gaisberg/streamnzb/commit/3f5cfd1bce2d0b3a01318344643e70585ccab26a))
* **stremio:** set QuerySource=id for AvailNZB releases so triage doesn't push them to bottom ([4586c02](https://github.com/Gaisberg/streamnzb/commit/4586c02d3a4fda061ccee367d0a5b3bf146a8e32))
* string search as t=search instead of tvsearch as per api specs ([a8613d0](https://github.com/Gaisberg/streamnzb/commit/a8613d01b6fea4a7fa7799cd81e25372d086dc48))
* **triage:** whole-word release group match; paste comma list in UI ([de37698](https://github.com/Gaisberg/streamnzb/commit/de376984231bedb31c15b437b6b4dcc52fa05303))


### Performance Improvements

* improve playback with a buffered response ([8578af6](https://github.com/Gaisberg/streamnzb/commit/8578af6d2e6979656924f8e9e18e4cb5ea9db6cf))

## [2.2.0](https://github.com/Gaisberg/streamnzb/compare/v2.1.0...v2.2.0) (2026-02-25)


### Features

* auto failover configuration option ([a9f62f4](https://github.com/Gaisberg/streamnzb/commit/a9f62f4e9fce8b01f7ef13d53b81f9e740ae1283))
* fallback to next possible stream instead of error ([bcec24b](https://github.com/Gaisberg/streamnzb/commit/bcec24b6b101e7b564ab9209ddfff25ff45dc3e7))
* password protected archive support ([ca4a9de](https://github.com/Gaisberg/streamnzb/commit/ca4a9deafe9beb67b59cb2dc8b4c8dfa9d7b8adc))


### Bug Fixes

* **stremio:** set req.IMDbID when resolving IMDb from TMDB for movie requests ([8996409](https://github.com/Gaisberg/streamnzb/commit/8996409bb7837032f4a909aeccb61f20bf1ab831))

## [2.1.0](https://github.com/Gaisberg/streamnzb/compare/v2.0.0...v2.1.0) (2026-02-24)


### Features

* **availnzb:** use backbones API and status/url, status/imdb, status/tvdb ([21462f0](https://github.com/Gaisberg/streamnzb/commit/21462f03ef88a149146902e4cce8902bf6d2e2b2))
* **indexer:** newznab search feedback fixes (t=search, ID-only q, S01E01, season/ep option) ([b92b9cf](https://github.com/Gaisberg/streamnzb/commit/b92b9cf1a57164d3dc98fb14833aa218ff32764f))
* **indexer:** per-indexer and per-device-per-indexer search settings ([4d8fde1](https://github.com/Gaisberg/streamnzb/commit/4d8fde13a5b90a9b8e6a071286c6fee03d764c9a))
* **search:** add Newznab CAPS discovery, per-indexer categories, and search query terms ([1b3cf47](https://github.com/Gaisberg/streamnzb/commit/1b3cf476c689208646c932d22ed43946fc9ad163))


### Bug Fixes

* comma seperated inputs were not working ([2b14276](https://github.com/Gaisberg/streamnzb/commit/2b1427668de8a5144462b280bb9315817c26d516))
* **search:** make allowed_languages filter work with parser and indexer formats ([d91d03d](https://github.com/Gaisberg/streamnzb/commit/d91d03d3c57ffe34704d5fbe4e1addee135b371e))
* **search:** strict series title filter to avoid wrong show matches ([6ef470c](https://github.com/Gaisberg/streamnzb/commit/6ef470c882edcd6a61a59f9150cb0cb804d23f85))
* **search:** stricter movie text filter by phrase and year ([0be7206](https://github.com/Gaisberg/streamnzb/commit/0be720661121c5b6ef9bed632836a6251bf85ae7))

## [2.0.0](https://github.com/Gaisberg/streamnzb/compare/v1.3.0...v2.0.0) (2026-02-20)


### ⚠ BREAKING CHANGES

* remove nzbhydra and prowlarr

### Features

* add extended BODY+yEnc probe to AvailNZB cache warming ([f60a88d](https://github.com/Gaisberg/streamnzb/commit/f60a88da01b3dd1dc7e02f52bc4169e55f8ff28a))
* **env:** default User-Agent StreamNZB/version for indexer requests (nzbfinder ping required user-agent) ([07f7966](https://github.com/Gaisberg/streamnzb/commit/07f79662401757c1fb72b5fb384367a49b9a5810))
* **indexer:** add possibility to disabled indexers ([07f7966](https://github.com/Gaisberg/streamnzb/commit/07f79662401757c1fb72b5fb384367a49b9a5810))
* rar is back, report all providers as bad etc... ([d3eee06](https://github.com/Gaisberg/streamnzb/commit/d3eee063e4b64f84c8f7da05ecfa23f61e2a2bfc))
* remove nzbhydra and prowlarr ([86a5442](https://github.com/Gaisberg/streamnzb/commit/86a5442aa63f3c0dcebd4e7683ce4ef31708b977))


### Bug Fixes

* daily indexer usage reset doubling counts for unlimited accounts ([484aed1](https://github.com/Gaisberg/streamnzb/commit/484aed16e14b299e18d5962e1f5d79556dd2bb5d))
* improve validation scanning, slower streams but better overall quality ([871a0e2](https://github.com/Gaisberg/streamnzb/commit/871a0e2a86e0f15e472112d8f600a180f38970d4))
* **nzb:** fall back to poster when subject is empty for CompressionType ([181e26f](https://github.com/Gaisberg/streamnzb/commit/181e26f4cf671fa54bca5480cda0696aba7eadd1))
* **unpack:** use exact rardecode PackedSize for RAR continuation volumes ([3de3699](https://github.com/Gaisberg/streamnzb/commit/3de3699145d66cabae4766bbd54e591f7d3fa0f8))

## [1.3.0](https://github.com/Gaisberg/streamnzb/compare/v1.2.0...v1.3.0) (2026-02-18)


### Features

* configurable user agents (see .env.example) ([11aac28](https://github.com/Gaisberg/streamnzb/commit/11aac288c7a50c848bdac08eb1f669c829785b01))
* text query support ([d87f19b](https://github.com/Gaisberg/streamnzb/commit/d87f19be20a4d5b198d936fc179853127d71df17))


### Bug Fixes

* device sorting and filtering defaults ([9aa8969](https://github.com/Gaisberg/streamnzb/commit/9aa8969e100f0e1ac77f5602baebc8831a187491))

## [1.2.0](https://github.com/Gaisberg/streamnzb/compare/v1.1.0...v1.2.0) (2026-02-17)


### Features

* max streams per resolution ([5a111d3](https://github.com/Gaisberg/streamnzb/commit/5a111d314af1a227c3728bc396982199a1d1fdba))
* provider priority support ([a2ad009](https://github.com/Gaisberg/streamnzb/commit/a2ad0093e186f2383d20a7d2987abdd94da94101))


### Bug Fixes

* lets not support rar for now ([13ac20f](https://github.com/Gaisberg/streamnzb/commit/13ac20f39e4a0e92695d99b8eef96266e5d1711c))
* preserve ldflags values ([1cc1f8b](https://github.com/Gaisberg/streamnzb/commit/1cc1f8b564a9b2fa18b4cbe891a273c9c90219e8))


### Performance Improvements

* greatly improve seeking performance with binary search instead of linear search with archived releases ([344d2e4](https://github.com/Gaisberg/streamnzb/commit/344d2e48227a5444b611a675925d3c00902a5014))
* overall stream performance improvements, code quality improvements ([d3a6d3e](https://github.com/Gaisberg/streamnzb/commit/d3a6d3e14de0c56ed2b3e0e6bf7389f1b34f816e))

## [1.1.0](https://github.com/Gaisberg/streamnzb/compare/v1.0.3...v1.1.0) (2026-02-16)


### Features

* configurable admin account (may result in broken manifests, so reinstall the addon) ([3b2dbd4](https://github.com/Gaisberg/streamnzb/commit/3b2dbd44593869efc4b09f4eaa2129163eaeac7e))

## [1.0.3](https://github.com/Gaisberg/streamnzb/compare/v1.0.2...v1.0.3) (2026-02-15)


### Bug Fixes

* nzbhydra and prowlarr indexers ([cd34c58](https://github.com/Gaisberg/streamnzb/commit/cd34c586907644b433b59039ebf9890672b66649))

## [1.0.2](https://github.com/Gaisberg/streamnzb/compare/v1.0.1...v1.0.2) (2026-02-15)


### Bug Fixes

* availnzb changes, much faster results for reported releases ([d5fe21f](https://github.com/Gaisberg/streamnzb/commit/d5fe21ffaae89780704b9fa5a9b1ec3c7cf459cd))
* cleanup() deadlock when expiring a session (pkg/session/manager.go) — fixed (likely root cause) ([41a1316](https://github.com/Gaisberg/streamnzb/commit/41a13168ff96b782a009bd5dfe7c902cb4606c33))
* **loader:** add maximum timeout for segment downloads to prevent worker exhaustion ([387bd54](https://github.com/Gaisberg/streamnzb/commit/387bd540f651714db16bc5539232bc9b2e711465))
* **loader:** add timeout wrapper for decode.DecodeToBytes to prevent blocking ([c784b1f](https://github.com/Gaisberg/streamnzb/commit/c784b1fc71f90bdde64fd513bfbea386bf3dd26c))
* **loader:** cancel downloads for cleared segments to release connections promptly ([8d82f82](https://github.com/Gaisberg/streamnzb/commit/8d82f826512999b183b0cde017645bf3aa7a150a))
* **loader:** discard NNTP client on decode timeout to avoid connection reuse panic ([4fc3653](https://github.com/Gaisberg/streamnzb/commit/4fc3653969db3922a246ced12cd33397f31e37e6))
* **loader:** improve condition variable wait with periodic context checks ([38300cb](https://github.com/Gaisberg/streamnzb/commit/38300cbe0e8a3247a2ea1bbc15c41be55bec41b3))
* **loader:** prevent deadlock and memory leak in SmartStream when paused ([aa339de](https://github.com/Gaisberg/streamnzb/commit/aa339de07c8e82da0a8f24480b105c69855efaee))
* more possible hanging fixes ([47e9e8a](https://github.com/Gaisberg/streamnzb/commit/47e9e8a6bcf3cd5189786f1b79c05a92b16ac742))
* **nntp:** add deadline to body reads to prevent indefinite blocking ([69ba448](https://github.com/Gaisberg/streamnzb/commit/69ba4484f07c2cc064dcfa5e78d6cbcb1fee6817))
* persist env vars on ui changes ([6eab92b](https://github.com/Gaisberg/streamnzb/commit/6eab92ba8a177c0e2fb6a28dc92b9dca597bb6d1))
* prevent hangs and resource exhaustion during long runs ([0ab5bfd](https://github.com/Gaisberg/streamnzb/commit/0ab5bfd8cc335f71d866224196df599ec05415d5))
* **session:** prevent cleanup of sessions with active playback ([abf7c61](https://github.com/Gaisberg/streamnzb/commit/abf7c6194c57bbacf8a24ee11e010ceeafb0240c))
* **stremio:** cancel session context when HTTP request is cancelled ([629861e](https://github.com/Gaisberg/streamnzb/commit/629861ed2b72f1673096f79bbe2f612e3b4ea109))
* **stremio:** implement StreamMonitor.Close() to properly close underlying stream ([1ae7722](https://github.com/Gaisberg/streamnzb/commit/1ae77221ab56f404637d208c67afd8ae2cdd9390))
* various stuff ([560aade](https://github.com/Gaisberg/streamnzb/commit/560aadea27358e9a397742e5a9d7705f4cda89aa))

## [1.0.1](https://github.com/Gaisberg/streamnzb/compare/v1.0.0...v1.0.1) (2026-02-13)


### Bug Fixes

* install button after auth changes ([f60510a](https://github.com/Gaisberg/streamnzb/commit/f60510a71da3db58fedb878b98611297b4768e6f))
* serve embedded failure video instead of big buck bunny ([a7ae387](https://github.com/Gaisberg/streamnzb/commit/a7ae3871e6a566323daea602ee87814fe072bac3))
* use tvdb then tmdb as fallback to enhance queries ([dba103f](https://github.com/Gaisberg/streamnzb/commit/dba103f0aae3b7c88f8525ac1f8e7d6bd8f6d517))

## [1.0.0](https://github.com/Gaisberg/streamnzb/compare/v0.7.0...v1.0.0) (2026-02-13)


### ⚠ BREAKING CHANGES

* login auth, device management with seperate filters and sorting

### Features

* add Easynews indexer support (experimental) ([df3c92a](https://github.com/Gaisberg/streamnzb/commit/df3c92a6ed9b60f9e173e952c92c61aba622f9fa))
* add NZBHydra2 indexer discovery ([df3c92a](https://github.com/Gaisberg/streamnzb/commit/df3c92a6ed9b60f9e173e952c92c61aba622f9fa))
* enforce indexer limits and add persistent provider usage tracking ([7bfa5e8](https://github.com/Gaisberg/streamnzb/commit/7bfa5e874399bd6964e5298ce79490c72edebfe1))
* improve visual tagging filtering (3D) ([82a3b44](https://github.com/Gaisberg/streamnzb/commit/82a3b44658809b66e84a017c697d23505afa42f0))
* **indexer:** internal newznab indexers ([aa24293](https://github.com/Gaisberg/streamnzb/commit/aa242936053be2cd7bfaf2552ea1f3c9137eb42d))
* login auth, device management with seperate filters and sorting ([d6666ed](https://github.com/Gaisberg/streamnzb/commit/d6666ed28fba6a8d3a21b6ee159c6b6feb44f243))
* **ui:** seperate indexer tab, tracking, ui improvements for providers ([aa24293](https://github.com/Gaisberg/streamnzb/commit/aa242936053be2cd7bfaf2552ea1f3c9137eb42d))


### Bug Fixes

* **config:** clear legacy indexer fields when migrated indexers are removed ([211dece](https://github.com/Gaisberg/streamnzb/commit/211dece03246f09f1e2f2dfa8d0dd124889b138a))
* disable auto-scroll to logs section on homepage ([df3c92a](https://github.com/Gaisberg/streamnzb/commit/df3c92a6ed9b60f9e173e952c92c61aba622f9fa))
* migrated prowlarr url ([70c6b71](https://github.com/Gaisberg/streamnzb/commit/70c6b71857b67dae0078754d518e4c3ab60002ad))
* pass admin token to created stream url ([0a521af](https://github.com/Gaisberg/streamnzb/commit/0a521aff9ab7723c576a71c6e612e05f4ea13510))
* respect limits for hydra and prowlarr as well ([6361cb0](https://github.com/Gaisberg/streamnzb/commit/6361cb0c01f262004ba9c448cecb19ee4f7a72c2))
* respect TZ env variable ([d6666ed](https://github.com/Gaisberg/streamnzb/commit/d6666ed28fba6a8d3a21b6ee159c6b6feb44f243))
* **session:** pass context around to stop hanging sessions when closing ([aa24293](https://github.com/Gaisberg/streamnzb/commit/aa242936053be2cd7bfaf2552ea1f3c9137eb42d))
* **validation:** add timeouts to prevent instance hangs ([211dece](https://github.com/Gaisberg/streamnzb/commit/211dece03246f09f1e2f2dfa8d0dd124889b138a))

## [0.7.0](https://github.com/Gaisberg/streamnzb/compare/v0.6.2...v0.7.0) (2026-02-09)


### Features

* filtering with ptt attributes ([6319ac4](https://github.com/Gaisberg/streamnzb/commit/6319ac49c2dc6f0355b9683dc896a673fcf9e5c1))
* **triage:** add release deduplication to eliminate duplicate search results ([83bd249](https://github.com/Gaisberg/streamnzb/commit/83bd24951e83db0da22e8d0e45c6d8eff17b6a8b))
* **ui:** reorganize settings page with tabbed interface, add sorting and max streams ([83bd249](https://github.com/Gaisberg/streamnzb/commit/83bd24951e83db0da22e8d0e45c6d8eff17b6a8b))


### Bug Fixes

* max streams ([739321f](https://github.com/Gaisberg/streamnzb/commit/739321f5dc99e832954135f07845f58c70a742bc))
* **nzbhydra:** resolve actual indexer GUID from internal API ([d15e0bb](https://github.com/Gaisberg/streamnzb/commit/d15e0bb604a6079e77278feb8de6fd14a1032a69))
* **stremio:** ensure failed prevalidations don't prevent trying more releases ([83bd249](https://github.com/Gaisberg/streamnzb/commit/83bd24951e83db0da22e8d0e45c6d8eff17b6a8b))
* **stremio:** show 'Size Unknown' for missing indexer file sizes ([da6c87b](https://github.com/Gaisberg/streamnzb/commit/da6c87b82989cf5ff46810439b9864a3db3b2dd6))
* **triage:** reject unknown resolution/codec when filters are configured ([da6c87b](https://github.com/Gaisberg/streamnzb/commit/da6c87b82989cf5ff46810439b9864a3db3b2dd6))

## [0.6.2](https://github.com/Gaisberg/streamnzb/compare/v0.6.1...v0.6.2) (2026-02-07)


### Miscellaneous Chores

* release 0.6.2 ([e20fd8d](https://github.com/Gaisberg/streamnzb/commit/e20fd8d4ee0748b838384f68c97d252922fd0ab8))

## [0.6.1](https://github.com/Gaisberg/streamnzb/compare/v0.6.0...v0.6.1) (2026-02-07)


### Performance Improvements

* various performance improvement and clarifications, prefer most grabbed releases ([52c2d69](https://github.com/Gaisberg/streamnzb/commit/52c2d690ef92f1bf7aa8a0c54ed03522cc118df0))

## [0.6.0](https://github.com/Gaisberg/streamnzb/compare/v0.5.1...v0.6.0) (2026-02-06)


### Features

* **search:** implement tmdb integration and optimize validation ([27453a5](https://github.com/Gaisberg/streamnzb/commit/27453a5ebeaf01b3ea8dc6d17af75c615661a19b))


### Performance Improvements

* optimize 7z streaming ([4cab433](https://github.com/Gaisberg/streamnzb/commit/4cab433d00bf30d5eb80f58dc4e97452ace5962a))

## [0.5.1](https://github.com/Gaisberg/streamnzb/compare/v0.5.0...v0.5.1) (2026-02-06)


### Bug Fixes

* load correct log level after boot from config ([b1fcbab](https://github.com/Gaisberg/streamnzb/commit/b1fcbabb6be3455899cd3080c61755f166458c04))


### Performance Improvements

* **indexer:** optimize availability checks and implement load balancing ([516d688](https://github.com/Gaisberg/streamnzb/commit/516d68869eeab5f7c50826445958a95ba9a47b84))

## [0.5.0](https://github.com/Gaisberg/streamnzb/compare/v0.4.0...v0.5.0) (2026-02-06)


### Features

* console ui component, included more ui configurations, include nntp proxy in metrics ([0b86f67](https://github.com/Gaisberg/streamnzb/commit/0b86f670bd71afa55e3d7ac27aaea3dc68a720a2))

## [0.4.0](https://github.com/Gaisberg/streamnzb/compare/v0.3.0...v0.4.0) (2026-02-05)


### Features

* **ui:** install on stremio button ([f4ea16d](https://github.com/Gaisberg/streamnzb/commit/f4ea16d0ace287c5e06dc7f751d8032f7694e042))


### Bug Fixes

* default config path to /app/data if folder exists ([226bd79](https://github.com/Gaisberg/streamnzb/commit/226bd79b665f6592b65e697107651d85d8336889))

## [0.3.0](https://github.com/Gaisberg/streamnzb/compare/v0.2.0...v0.3.0) (2026-02-05)


### Features

* **frontend:** implement ui ([e8b80d2](https://github.com/Gaisberg/streamnzb/commit/e8b80d2272a9e6d32e2508155a923016649703e5))


### Bug Fixes

* ensure config saves to loaded path and support /app/data ([a62a7b5](https://github.com/Gaisberg/streamnzb/commit/a62a7b52c153d0108c1dd81bd7c4f65133555a75))
* session keep-alive to show active streams correctly ([32b612a](https://github.com/Gaisberg/streamnzb/commit/32b612ab5ff2db75186448b2f0f6f740d58d5156))


### Performance Improvements

* **backend:** actually utilize multiple connections for streaming ([e8b80d2](https://github.com/Gaisberg/streamnzb/commit/e8b80d2272a9e6d32e2508155a923016649703e5))

## [0.2.0](https://github.com/Gaisberg/streamnzb/compare/v0.1.0...v0.2.0) (2026-02-04)


### Features

* **core:** enhance availability checks and archive scanning ([7beb9ca](https://github.com/Gaisberg/streamnzb/commit/7beb9cad52c046651f5f13830f302afd1595e73a))
* prowlarr indexer support ([82a28ef](https://github.com/Gaisberg/streamnzb/commit/82a28eff052c6248fdfdc9f423cc64eed7bb43b6))
* **unpack:** add heuristic support for obfuscated releases ([e0c606d](https://github.com/Gaisberg/streamnzb/commit/e0c606dacb6d51cf8ba86cc865d3ca2e735d576a))
* **unpack:** implement nested archive support with recursive scanning ([31a65b7](https://github.com/Gaisberg/streamnzb/commit/31a65b7b45e59dd239b9983fd5e1ea64300a507c))


### Bug Fixes

* **loader:** relax seek bounds to support scanner behavior ([31a65b7](https://github.com/Gaisberg/streamnzb/commit/31a65b7b45e59dd239b9983fd5e1ea64300a507c))
* **stremio:** improve error handling, ID parsing, and concurrency ([7beb9ca](https://github.com/Gaisberg/streamnzb/commit/7beb9cad52c046651f5f13830f302afd1595e73a))
* **unpack:** improve file detection and extraction ([31a65b7](https://github.com/Gaisberg/streamnzb/commit/31a65b7b45e59dd239b9983fd5e1ea64300a507c))
* **unpack:** smart selection for 7z archives ([7beb9ca](https://github.com/Gaisberg/streamnzb/commit/7beb9cad52c046651f5f13830f302afd1595e73a))


### Performance Improvements

* **loader:** optimize reading with OpenReaderAt ([31a65b7](https://github.com/Gaisberg/streamnzb/commit/31a65b7b45e59dd239b9983fd5e1ea64300a507c))
* **loader:** optimize stream cancellation and connection usage ([31a65b7](https://github.com/Gaisberg/streamnzb/commit/31a65b7b45e59dd239b9983fd5e1ea64300a507c))

## [0.1.0](https://github.com/Gaisberg/streamnzb/compare/v0.0.2...v0.1.0) (2026-02-04)


### Features

* bootstrapper for startup initialization, give javi11 some recognition in readme ([2cb5cdc](https://github.com/Gaisberg/streamnzb/commit/2cb5cdcd8ea896281f14df0b9f86f08eddaf48e4))

## 0.0.2 (2026-02-04)


### Features

* Initial release ([105d94d](https://github.com/Gaisberg/streamnzb/commit/105d94daba23675d467ea641b23f412199c04102))


### Bug Fixes

* use release-type in release workflow ([c5087c7](https://github.com/Gaisberg/streamnzb/commit/c5087c76b2c9197f6f22b7fb1b5e555f3fc59d1c))


### Miscellaneous Chores

* initial release ([a730030](https://github.com/Gaisberg/streamnzb/commit/a7300307876a0a29bfbfb5067fbf3a538bcc7133))
* Release 0.0.2 ([2281714](https://github.com/Gaisberg/streamnzb/commit/228171467da9c7861d6aa93675b8fb405c245078))

## [0.0.2](https://github.com/Gaisberg/streamnzb/compare/streamnzb-v0.0.1...streamnzb-v0.0.2) (2026-02-04)


### Features

* Initial release ([105d94d](https://github.com/Gaisberg/streamnzb/commit/105d94daba23675d467ea641b23f412199c04102))


### Miscellaneous Chores

* Initial release ([a730030](https://github.com/Gaisberg/streamnzb/commit/a7300307876a0a29bfbfb5067fbf3a538bcc7133))
* Release 0.0.2 ([2281714](https://github.com/Gaisberg/streamnzb/commit/228171467da9c7861d6aa93675b8fb405c245078))

## [0.0.1](https://github.com/Gaisberg/streamnzb/compare/streamnzb-v0.0.1...streamnzb-v0.0.1) (2026-02-04)


### Features

* Initial release ([105d94d](https://github.com/Gaisberg/streamnzb/commit/105d94daba23675d467ea641b23f412199c04102))


### Miscellaneous Chores

* Initial release ([a730030](https://github.com/Gaisberg/streamnzb/commit/a7300307876a0a29bfbfb5067fbf3a538bcc7133))

## 0.0.1 (2026-02-04)


### Features

* Initial release ([105d94d](https://github.com/Gaisberg/streamnzb/commit/105d94daba23675d467ea641b23f412199c04102))


### Miscellaneous Chores

* Initial release ([a730030](https://github.com/Gaisberg/streamnzb/commit/a7300307876a0a29bfbfb5067fbf3a538bcc7133))
