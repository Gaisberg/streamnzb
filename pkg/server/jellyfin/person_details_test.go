package jellyfin

import (
	"encoding/hex"
	"math"
	"net/http"
	"strings"
	"testing"

	"streamnzb/pkg/server/stremio"
)

const (
	evansA = 16828 // two different TMDB people named Chris Evans
	evansB = 51329
)

// creditedFixture is a server whose movie credits Chris Evans twice (two TMDB
// people), a TMDB-credited director, and one name-only writer.
func creditedFixture(cdn string) *fixture {
	f := newFixture()
	f.catalog.metas["movie/tt0111161"].AppExtras = &stremio.MetaAppExtras{Cast: []stremio.MetaCastMember{
		{Name: "Chris Evans", Character: "Steve", Photo: cdn + "/evans-a.jpg", TMDBID: evansA},
		{Name: "Chris Evans", Character: "Other", TMDBID: evansB},
		{Name: "Tim Robbins", Character: "Andy", Photo: cdn + "/tim-robbins.jpg"},
	}}
	f.catalog.metas["movie/tt0111161"].Director = []string{"Frank Darabont"}
	f.catalog.metas["movie/tt0111161"].DirectorIDs = []int{4027}
	f.catalog.metas["movie/tt0111161"].Writer = []string{"Name Only"}
	f.catalog.people = map[int]*stremio.PersonDetails{
		evansA: {Name: "Chris Evans", Biography: "Born in Boston.", Photo: cdn + "/evans-a.jpg"},
		evansB: {Name: "Chris Evans"},
		4027:   {Name: "Frank Darabont", Biography: "Director."},
	}
	return f
}

func titlePeople(t *testing.T, f *fixture) []person {
	t.Helper()
	var item baseItem
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items/"+mustMovie().encode(), ""), &item)
	return item.People
}

func mustMovie() itemID {
	id, _ := itemIDFor("movie", "tt0111161")
	return id
}

// The id a client takes from a title's People array opens the person on a
// server that has never rendered that title, and never starts a search.
func TestPersonIDFromTitleResolvesOnFreshServer(t *testing.T) {
	cdn := testCDNServer().URL
	people := titlePeople(t, creditedFixture(cdn))

	fresh := creditedFixture(cdn)
	fresh.resolveOnOpen = true
	var item baseItem
	decodeInto(t, fresh.do(http.MethodGet, "/jellyfin/Users/u/Items/"+people[0].ID+"?Fields=MediaSources,Overview", ""), &item)
	if item.Type != "Person" || item.Name != "Chris Evans" || item.Overview != "Born in Boston." || item.ID != people[0].ID {
		t.Fatalf("person: %+v", item)
	}
	if item.ProviderIDs["Tmdb"] != "16828" || item.MediaSources != nil || item.MediaType != "" {
		t.Fatalf("person carries identity or playback: %+v", item)
	}
	if item.ImageTags["Primary"] == "" || item.ImageTags["Primary"] != people[0].PrimaryImageTag {
		t.Fatalf("primary image tag %q, title's %q", item.ImageTags["Primary"], people[0].PrimaryImageTag)
	}
	if c := fresh.catalog; c.playlistCalls != 0 || len(c.searchSet()) != 0 || c.metaCalls != 0 || c.personCalls != 1 {
		t.Fatalf("playlist %d, searches %v, metas %d, persons %d", c.playlistCalls, c.searchSet(), c.metaCalls, c.personCalls)
	}
}

func TestSameNamePeopleGetDistinctIDs(t *testing.T) {
	people := titlePeople(t, creditedFixture(testCDNServer().URL))
	if people[0].Name != people[1].Name || people[0].ID == people[1].ID {
		t.Fatalf("same-name people: %+v %+v", people[0], people[1])
	}
	if people[0].ID != personID(evansA) || !isGUIDShaped(people[0].ID) {
		t.Fatalf("id %q", people[0].ID)
	}
	if got := titlePeople(t, creditedFixture(testCDNServer().URL))[0].ID; got != people[0].ID {
		t.Fatalf("id not stable across instances: %q vs %q", got, people[0].ID)
	}
}

// Credits without a TMDB id keep their name-keyed id and photograph, and
// every credit stays visible.
func TestNameOnlyCreditsStayVisible(t *testing.T) {
	cdn := testCDNServer().URL
	f := creditedFixture(cdn)
	people := titlePeople(t, f)
	if len(people) != 5 {
		t.Fatalf("people: %+v", people)
	}
	tim, writer := people[2], people[4]
	if tim.Name != "Tim Robbins" || tim.ID != userID("person:Tim Robbins") || tim.PrimaryImageTag == "" {
		t.Fatalf("name-only cast: %+v", tim)
	}
	if writer.Type != "Writer" || writer.ID != userID("person:Name Only") {
		t.Fatalf("name-only crew: %+v", writer)
	}
	if people[3].Type != "Director" || people[3].ID != personID(4027) {
		t.Fatalf("tmdb crew: %+v", people[3])
	}
	// Existing tagged cast images keep relaying, TMDB-keyed or not.
	for _, p := range []person{tim, people[0]} {
		rec := f.do(http.MethodGet, "/jellyfin/Items/"+p.ID+"/Images/Primary?tag="+p.PrimaryImageTag, "")
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("%s photo: %d", p.Name, rec.Code)
		}
	}
	// A name-keyed id has no page: it stays a 404, as before.
	if rec := f.do(http.MethodGet, "/jellyfin/Items/"+tim.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("name-keyed id: %d", rec.Code)
	}
}

func TestPersonWithoutBiographyOrImage(t *testing.T) {
	f := creditedFixture(testCDNServer().URL)
	var item baseItem
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items/"+personID(evansB), ""), &item)
	if item.Name != "Chris Evans" || item.Overview != "" || len(item.ImageTags) != 0 {
		t.Fatalf("bare person: %+v", item)
	}
	if rec := f.do(http.MethodGet, "/jellyfin/Items/"+personID(evansB)+"/Images/Primary", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("image of a person with none: %d", rec.Code)
	}
}

func TestInvalidPersonIDsFailSafely(t *testing.T) {
	f := creditedFixture(testCDNServer().URL)
	// Checksum-valid but not a person: wrong scheme, zero number, junk in the
	// bytes a person leaves empty.
	forged := func(mutate func(b []byte)) string {
		b := make([]byte, 16)
		b[0], b[2], b[8] = byte(kindPerson), byte(schemeTMDB), 1
		mutate(b)
		b[15] = checksum(b)
		return hex.EncodeToString(b)
	}
	cases := map[string]string{
		"unknown":      personID(999999),
		"wrong scheme": forged(func(b []byte) { b[2] = byte(schemeIMDb) }),
		"zero number":  forged(func(b []byte) { b[8] = 0 }),
		"junk season":  forged(func(b []byte) { b[12] = 1 }),
		"content type": forged(func(b []byte) { b[1] = 1 }),
		"bad checksum": personID(evansA)[:31] + "0",
		"truncated":    personID(evansA)[:30],
		"not hex":      strings.Repeat("z", 32),
		"name hash":    userID("person:Chris Evans"),
		"random guid":  "6f1c2d3e4a5b60718293a4b5c6d7e8f9",
		"past int32":   forged(func(b []byte) { b[5] = 1 }),
	}
	for name, id := range cases {
		if rec := f.do(http.MethodGet, "/jellyfin/Items/"+id+"?Fields=MediaSources", ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, rec.Code)
		}
	}
	if f.catalog.playlistCalls != 0 || len(f.catalog.searchSet()) != 0 {
		t.Fatalf("playback work for a bad person id")
	}
	// A failed lookup is not a missing person, and a disabled profile is none.
	f.catalog.personErr = http.ErrHandlerTimeout
	if rec := f.do(http.MethodGet, "/jellyfin/Items/"+personID(evansA), ""); rec.Code != http.StatusBadGateway {
		t.Fatalf("lookup failure: %d", rec.Code)
	}
	f.catalog.personErr = stremio.ErrMetadataDisabled
	if rec := f.do(http.MethodGet, "/jellyfin/Items/"+personID(evansA), ""); rec.Code != http.StatusNotFound {
		t.Fatalf("metadata disabled: %d", rec.Code)
	}
	// A person is not playable, favouritable or playable via PlaybackInfo.
	for _, path := range []string{"/Items/" + personID(evansA) + "/PlaybackInfo", "/UserFavoriteItems/" + personID(evansA), "/Users/u/FavoriteItems/" + personID(evansA), "/UserPlayedItems/" + personID(evansA)} {
		if rec := f.do(http.MethodPost, "/jellyfin"+path, "{}"); rec.Code == http.StatusOK {
			t.Errorf("POST %s answered 200 for a person", path)
		}
	}
	if f.catalog.playlistCalls != 0 || f.play.saves != 0 || f.play.favWrites != 0 {
		t.Fatalf("person reached playback or play state: playlists %d saves %d favs %d", f.catalog.playlistCalls, f.play.saves, f.play.favWrites)
	}
}

// Ids of the other kinds are byte-for-byte what they were before persons.
func TestItemIDsOfOtherKindsUnchanged(t *testing.T) {
	movie, _ := itemIDFor("movie", "tt0111161")
	series, _ := itemIDFor("series", "tt0903747")
	anime, _ := itemIDFor("anime", "kitsu:9")
	for got, want := range map[string]string{
		movie.encode():                "02010100000001b239000000000000a3",
		series.encode():               "0302010000000dca43000000000000d5",
		series.season(1).encode():     "0402010000000dca43000000010000d3",
		series.episode(1, 2).encode(): "0502010000000dca43000000010002cc",
		movie.source(3).encode():      "06010100000001b239000300000000a0",
		anime.encode():                "0303040000000000090000000000004e",
		genreID("movie", "Drama"):     "070163b12989474b64a1b1f8c2035df9",
		viewID("tmdb.trending.movie"): "019fcfa11a92fd342ce550d9edf2bc97",
	} {
		if got != want {
			t.Errorf("id changed: %s, want %s", got, want)
		}
	}
	if kindPerson <= kindGenre {
		t.Fatal("kindPerson must follow the existing kinds")
	}
	for _, raw := range []string{movie.encode(), series.season(2).encode(), series.episode(1, 2).source(1).encode()} {
		if id, err := decodeItemID(raw); err != nil || id.Kind == kindPerson || id.encode() != raw {
			t.Errorf("round trip %s: %+v %v", raw, id, err)
		}
	}
	if id, err := decodeItemID(personID(evansA)); err != nil || id.Kind != kindPerson || id.Number != evansA {
		t.Errorf("person round trip: %+v %v", id, err)
	}
}

// Bulk Ids are sized by the client: a person in them costs no TMDB request,
// whatever the Limit, and the media ids beside it are served as before.
func TestBulkIdsNeverResolvePersons(t *testing.T) {
	f := creditedFixture(testCDNServer().URL)
	movie := mustMovie().encode()
	ids := []string{movie}
	for n := 1; n <= 300; n++ {
		ids = append(ids, personID(n))
	}
	ids = append(ids, personID(evansA), personID(evansB))
	var result queryResult
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items?Limit=1&Ids="+strings.Join(ids, ","), ""), &result)
	if len(result.Items) != 1 || result.Items[0].ID != movie {
		t.Fatalf("mixed ids: %+v", result.Items)
	}
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items?Limit=1&Ids="+strings.Join(ids[1:], ","), ""), &result)
	if len(result.Items) != 0 {
		t.Fatalf("persons only: %+v", result.Items)
	}
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Users/u/Items?Ids="+personID(evansA), ""), &result)
	if f.catalog.personCalls != 0 {
		t.Fatalf("%d person lookups from bulk ids", f.catalog.personCalls)
	}
	// The single-item route still opens the person.
	var item baseItem
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/Items/"+personID(evansA), ""), &item)
	if item.Type != "Person" || f.catalog.personCalls != 1 {
		t.Fatalf("single route: %+v, %d lookups", item, f.catalog.personCalls)
	}
}

// A person's photo resolves from TMDB for a client that sends no tag, on a
// server that never rendered the person or the title: no page was opened
// first, and only a stream may cause the lookup.
func TestColdPersonImageResolution(t *testing.T) {
	cdn := testCDNServer().URL
	path := "/jellyfin/Items/" + personID(evansA) + "/Images/Primary"

	anon := creditedFixture(cdn)
	if rec := anon.do(http.MethodGet, path, "", "X-Nothing", "x"); rec.Code != http.StatusNotFound {
		t.Fatalf("anonymous: %d", rec.Code)
	}
	if anon.catalog.personCalls != 0 {
		t.Fatalf("anonymous request made %d person lookups", anon.catalog.personCalls)
	}

	authed := creditedFixture(cdn)
	rec := authed.do(http.MethodGet, path, "")
	if rec.Code != http.StatusOK || !strings.HasSuffix(rec.Body.String(), "/evans-a.jpg") {
		t.Fatalf("authenticated: %d %q", rec.Code, rec.Body.String())
	}
	if authed.catalog.personCalls != 1 || authed.catalog.metaCalls != 0 {
		t.Fatalf("person lookups %d, metas %d", authed.catalog.personCalls, authed.catalog.metaCalls)
	}

	// A person with no photo, and a kind a person has none of.
	if rec := authed.do(http.MethodGet, "/jellyfin/Items/"+personID(evansB)+"/Images/Primary", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("no photo: %d", rec.Code)
	}
	calls := authed.catalog.personCalls
	if rec := authed.do(http.MethodGet, "/jellyfin/Items/"+personID(evansA)+"/Images/Backdrop", ""); rec.Code != http.StatusNotFound || authed.catalog.personCalls != calls {
		t.Fatalf("backdrop: %d, %d lookups", rec.Code, authed.catalog.personCalls-calls)
	}
}

// representable converts v to int when this architecture's int can hold it. A
// 32-bit int cannot hold the values above MaxInt32, so those cases are skipped
// there; the uint64 decoder cases cover them on every architecture.
func representable(v int64) (int, bool) {
	const maxInt = int64(^uint(0) >> 1)
	if v > maxInt || v < -maxInt-1 {
		return 0, false
	}
	return int(v), true
}

func TestPersonGUIDShapeAndRange(t *testing.T) {
	compact := personID(evansA)
	hyphenated := compact[:8] + "-" + compact[8:12] + "-" + compact[12:16] + "-" + compact[16:20] + "-" + compact[20:]
	for _, raw := range []string{compact, hyphenated, strings.ToUpper(hyphenated)} {
		if id, err := decodeItemID(raw); err != nil || id.Kind != kindPerson || id.Number != evansA {
			t.Errorf("%q: %+v %v", raw, id, err)
		}
	}
	for name, raw := range map[string]string{
		"hyphen after first digit":  compact[:1] + "-" + compact[1:],
		"hyphens at the wrong spot": compact[:6] + "-" + compact[6:12] + "-" + compact[12:16] + "-" + compact[16:20] + "-" + compact[20:],
		"trailing hyphen":           compact + "-",
		"two hyphens":               compact[:8] + "-" + compact[8:16] + "-" + compact[16:],
		"hyphen for a digit":        hyphenated[:35] + "-",
		"truncated canonical":       hyphenated[:35],
		"braces":                    "{" + hyphenated + "}",
		"empty":                     "",
	} {
		if _, err := decodeItemID(raw); err == nil {
			t.Errorf("%s: %q decoded", name, raw)
		}
	}
	// The other kinds keep their tolerance for hyphen placement.
	movie := mustMovie().encode()
	if id, err := decodeItemID(movie[:4] + "-" + movie[4:]); err != nil || id.Kind != kindMovie {
		t.Errorf("movie with stray hyphen: %+v %v", id, err)
	}

	forge := func(n uint64) string {
		b := make([]byte, 16)
		b[0], b[2] = byte(kindPerson), byte(schemeTMDB)
		for i := 0; i < 6; i++ {
			b[8-i] = byte(n >> (8 * i))
		}
		b[15] = checksum(b)
		return hex.EncodeToString(b)
	}
	for _, n := range []uint64{1, 2, math.MaxInt32} {
		if id, err := decodeItemID(forge(n)); err != nil || id.Number != n || id.encode() != forge(n) {
			t.Errorf("%d: %+v %v", n, id, err)
		}
	}
	for _, n := range []uint64{0, math.MaxInt32 + 1, 1<<32 + 5, math.MaxUint32, 1<<48 - 1} {
		if _, err := decodeItemID(forge(n)); err == nil {
			t.Errorf("%d decoded", n)
		}
	}
	// Encoding refuses what it would truncate or alias.
	if personID(1) == "" || personID(math.MaxInt32) == "" {
		t.Error("in-range ids refused")
	}
	for _, v := range []int64{0, -1, math.MaxInt32 + 1, 1<<32 + 5, 1 << 50} {
		n, ok := representable(v)
		if !ok {
			continue
		}
		if got := personID(n); got != "" {
			t.Errorf("personID(%d) = %q", n, got)
		}
	}
}

// A credit whose TMDB id is out of range keeps its name-keyed id rather than
// aliasing another person, and a malformed person id costs no provider call.
func TestOutOfRangeTMDBIDFallsBackToName(t *testing.T) {
	cdn := testCDNServer().URL
	f := creditedFixture(cdn)
	for _, v := range []int64{-1, math.MaxInt32 + 1, 1<<32 + evansA} {
		n, ok := representable(v)
		if !ok {
			continue
		}
		f.catalog.metas["movie/tt0111161"].AppExtras.Cast[0].TMDBID = n
		if p := titlePeople(t, f)[0]; p.ID != userID("person:Chris Evans") {
			t.Fatalf("aliasing id for %d: %+v", v, p)
		}
	}
	compact := personID(evansA)
	for _, raw := range []string{compact[:1] + "-" + compact[1:], compact + "0", "-" + compact[1:]} {
		if rec := f.do(http.MethodGet, "/jellyfin/Items/"+raw+"/Images/Primary", ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", raw, rec.Code)
		}
		if rec := f.do(http.MethodGet, "/jellyfin/Items/"+raw, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", raw, rec.Code)
		}
	}
	if f.catalog.personCalls != 0 {
		t.Fatalf("%d provider calls for malformed ids", f.catalog.personCalls)
	}
}
