package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func animeMappingFixture() []AnimeMapping {
	return []AnimeMapping{
		// Fire Force Season 3 Part 2: a cour that opens on episode 13.
		{KitsuID: 49016, IMDbID: "tt9307686", TVDBID: "355480", TMDBID: "88046",
			Season: 3, HasSeason: true, EpisodeOffset: 12, EntryType: "TV"},
		// A season with no cour offset.
		{KitsuID: 50154, IMDbID: "tt32991344", TVDBID: "451793", TMDBID: "258348",
			Season: 2, HasSeason: true, EntryType: "TV"},
		// An entry spanning the whole series: no season published at all.
		{KitsuID: 486, IMDbID: "tt0168366", TVDBID: "76703", TMDBID: "60572", EntryType: "TV"},
		// Specials: season 0 is published, which is not the same as absent.
		{KitsuID: 1234, TVDBID: "76703", Season: 0, HasSeason: true, EntryType: "SPECIAL"},
	}
}

func TestAnimeMappingStoreReplaceAndLookup(t *testing.T) {
	m := suiteDB(t).open(t)
	defer m.Close()
	store := m.AnimeMappingStore()

	if store.Count() != 0 {
		t.Fatalf("Count() = %d on a fresh database, want 0", store.Count())
	}
	if !store.LastUpdated().IsZero() {
		t.Fatalf("LastUpdated() = %v on a fresh database, want zero", store.LastUpdated())
	}

	imported := time.Now().Truncate(time.Millisecond)
	if err := store.Replace(animeMappingFixture(), imported); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := store.Count(); got != 4 {
		t.Fatalf("Count() = %d, want 4", got)
	}
	if got := store.LastUpdated(); !got.Equal(imported) {
		t.Fatalf("LastUpdated() = %v, want %v", got, imported)
	}

	cour, ok := store.LookupKitsu(49016)
	if !ok {
		t.Fatal("kitsu 49016 did not resolve")
	}
	if cour.IMDbID != "tt9307686" || cour.TVDBID != "355480" || cour.TMDBID != "88046" {
		t.Fatalf("ids = %q/%q/%q", cour.IMDbID, cour.TVDBID, cour.TMDBID)
	}
	if !cour.HasSeason || cour.Season != 3 || cour.EpisodeOffset != 12 {
		t.Fatalf("season = %d (has=%v) offset = %d", cour.Season, cour.HasSeason, cour.EpisodeOffset)
	}
	if byTVDB, ok := store.LookupTVDB("355480"); !ok || byTVDB.KitsuID != 49016 {
		t.Fatalf("tvdb 355480 = %+v (ok=%v), want Kitsu 49016", byTVDB, ok)
	}
	if byTVDB, ok := store.LookupTVDB("76703"); !ok || byTVDB.KitsuID != 486 {
		t.Fatalf("tvdb 76703 = %+v (ok=%v), want series-level Kitsu 486", byTVDB, ok)
	}

	// An absent season must not come back looking like season 0, or a
	// series-spanning entry would be mistaken for specials.
	spanning, ok := store.LookupKitsu(486)
	if !ok || spanning.HasSeason {
		t.Fatalf("kitsu 486 has_season = %v (ok=%v), want false", spanning.HasSeason, ok)
	}
	specials, ok := store.LookupKitsu(1234)
	if !ok || !specials.HasSeason || specials.Season != 0 {
		t.Fatalf("kitsu 1234 season = %d (has=%v), want 0/true", specials.Season, specials.HasSeason)
	}
	// Empty ids round-trip as empty strings, not as a scan failure.
	if specials.IMDbID != "" || specials.TMDBID != "" {
		t.Fatalf("expected empty ids, got %q/%q", specials.IMDbID, specials.TMDBID)
	}

	if _, ok := store.LookupKitsu(999999); ok {
		t.Fatal("expected an unknown id to miss")
	}
	if _, ok := store.LookupKitsu(0); ok {
		t.Fatal("expected a zero id to miss")
	}
}

// The list is a snapshot: entries are retired upstream as well as added, so a
// replace must not leave the previous import behind.
func TestAnimeMappingStoreReplaceIsWholesale(t *testing.T) {
	m := suiteDB(t).open(t)
	defer m.Close()
	store := m.AnimeMappingStore()

	if err := store.Replace(animeMappingFixture(), time.Now()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	next := []AnimeMapping{{KitsuID: 49016, IMDbID: "tt9307686", Season: 4, HasSeason: true}}
	if err := store.Replace(next, time.Now()); err != nil {
		t.Fatalf("Replace (second): %v", err)
	}

	if got := store.Count(); got != 1 {
		t.Fatalf("Count() = %d after replace, want 1", got)
	}
	if _, ok := store.LookupKitsu(486); ok {
		t.Fatal("a retired entry survived the replace")
	}
	updated, ok := store.LookupKitsu(49016)
	if !ok || updated.Season != 4 {
		t.Fatalf("season = %d (ok=%v), want 4", updated.Season, ok)
	}
}

// Mappings must outlive a restart, or every start would re-download the list.
func TestAnimeMappingStoreSurvivesReopen(t *testing.T) {
	db := suiteDB(t)
	m := db.open(t)
	imported := time.Now().Truncate(time.Millisecond)
	if err := m.AnimeMappingStore().Replace(animeMappingFixture(), imported); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	m.Close()

	reopened := db.open(t)
	defer reopened.Close()
	store := reopened.AnimeMappingStore()
	if got := store.Count(); got != 4 {
		t.Fatalf("Count() = %d after reopen, want 4", got)
	}
	if got := store.LastUpdated(); !got.Equal(imported) {
		t.Fatalf("LastUpdated() = %v after reopen, want %v", got, imported)
	}
}

// The real list is ~22k rows, written in chunks. Cross several chunk
// boundaries, including a final partial one, so an off-by-one in the batching
// cannot silently drop rows.
func TestAnimeMappingStoreReplaceSpansChunks(t *testing.T) {
	m := suiteDB(t).open(t)
	defer m.Close()
	store := m.AnimeMappingStore()

	const count = animeMappingInsertChunk*2 + 7
	rows := make([]AnimeMapping, 0, count)
	for i := 1; i <= count; i++ {
		rows = append(rows, AnimeMapping{
			KitsuID: i,
			IMDbID:  "tt" + strconv.Itoa(1000000+i),
			Season:  i % 5,
			// Alternate so the boolean column is exercised in both states.
			HasSeason:     i%2 == 0,
			EpisodeOffset: i % 13,
		})
	}
	if err := store.Replace(rows, time.Now()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := store.Count(); got != count {
		t.Fatalf("Count() = %d, want %d", got, count)
	}
	// Spot-check the first row, the row after a chunk boundary, and the last.
	for _, id := range []int{1, animeMappingInsertChunk + 1, count} {
		got, ok := store.LookupKitsu(id)
		if !ok {
			t.Fatalf("kitsu %d missing", id)
		}
		if got.IMDbID != "tt"+strconv.Itoa(1000000+id) || got.Season != id%5 ||
			got.HasSeason != (id%2 == 0) || got.EpisodeOffset != id%13 {
			t.Fatalf("kitsu %d round-tripped as %+v", id, got)
		}
	}
}

func TestAnimeMappingStoreNilSafe(t *testing.T) {
	var store *AnimeMappingStore
	if _, ok := store.LookupKitsu(49016); ok {
		t.Fatal("nil store must miss")
	}
	if store.Count() != 0 || !store.LastUpdated().IsZero() {
		t.Fatal("nil store must report empty")
	}
	if err := store.Replace(animeMappingFixture(), time.Now()); err != nil {
		t.Fatalf("nil store Replace: %v", err)
	}
}

// LookupIMDb counts the entries of an IMDb id to two and never picks one:
// none, the one, or two of several, ordered by Kitsu id. Before any import,
// and on a database that fails, it is an error rather than a miss.
func TestAnimeMappingStoreLookupIMDb(t *testing.T) {
	m := suiteDB(t).open(t)
	store := m.AnimeMappingStore()
	ctx := context.Background()

	if _, err := store.LookupIMDb(ctx, "tt0245429"); !errors.Is(err, ErrAnimeMappingsNotReady) {
		t.Fatalf("before an import: %v, want ErrAnimeMappingsNotReady", err)
	}
	rows := append(animeMappingFixture(),
		AnimeMapping{KitsuID: 176, IMDbID: "tt0245429", TMDBID: "129", EntryType: "Movie"},
		AnimeMapping{KitsuID: 302, IMDbID: "tt7000002", Season: 2, HasSeason: true},
		AnimeMapping{KitsuID: 300, IMDbID: "tt7000002", Season: 1, HasSeason: true},
		AnimeMapping{KitsuID: 301, IMDbID: "tt7000002", Season: 3, HasSeason: true})
	if err := store.Replace(rows, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		imdb string
		want []int
	}{
		{"tt0245429", []int{176}},
		{" tt0245429 ", []int{176}},
		{"tt7000002", []int{300, 301}}, // two of three, by Kitsu id
		{"tt0000001", nil},
	} {
		got, err := store.LookupIMDb(ctx, c.imdb)
		if err != nil {
			t.Fatalf("%q: %v", c.imdb, err)
		}
		var ids []int
		for _, r := range got {
			ids = append(ids, r.KitsuID)
		}
		if !slices.Equal(ids, c.want) {
			t.Fatalf("%q: %v, want %v", c.imdb, ids, c.want)
		}
	}
	if got, _ := store.LookupIMDb(ctx, "tt0245429"); got[0].TMDBID != "129" || got[0].EntryType != "Movie" {
		t.Fatalf("row read back as %+v", got[0])
	}
	if _, err := store.LookupIMDb(ctx, " "); err == nil {
		t.Fatal("an empty id must be an error")
	}
	// The other lookups still answer.
	if r, ok := store.LookupTVDB("76703"); !ok || r.KitsuID != 486 {
		t.Fatalf("tvdb lookup: %+v %v", r, ok)
	}

	// A replace is what the lookup sees, retired entries gone.
	if err := store.Replace([]AnimeMapping{{KitsuID: 177, IMDbID: "tt0245429"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LookupIMDb(ctx, "tt0245429"); err != nil || len(got) != 1 || got[0].KitsuID != 177 {
		t.Fatalf("after a replace: %+v, %v", got, err)
	}
	if got, err := store.LookupIMDb(ctx, "tt7000002"); err != nil || len(got) != 0 {
		t.Fatalf("a retired id after a replace: %+v, %v", got, err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.LookupIMDb(cancelled, "tt0245429"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled lookup: %v", err)
	}
	m.Close()
	if got, err := store.LookupIMDb(ctx, "tt0245429"); err == nil || errors.Is(err, ErrAnimeMappingsNotReady) {
		t.Fatalf("a closed database: %+v, %v, want a database error", got, err)
	}
	var nilStore *AnimeMappingStore
	if _, err := nilStore.LookupIMDb(ctx, "tt0245429"); !errors.Is(err, ErrAnimeMappingsNotReady) {
		t.Fatalf("nil store: %v", err)
	}
}

// The reverse lookup is served by idx_anime_mappings_imdb on both backends.
func TestAnimeMappingIMDbLookupIsIndexed(t *testing.T) {
	m := openTestManager(t)
	ctx := context.Background()
	conn, err := m.db.pool().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	query := `EXPLAIN QUERY PLAN SELECT ` + animeMappingColumns + ` FROM anime_mappings WHERE imdb_id = 'tt1' ORDER BY kitsu_id LIMIT 2`
	if m.Backend() == BackendPostgres {
		// A tiny table is scanned whatever its indexes; forbid that to see one.
		if _, err := conn.ExecContext(ctx, `SET enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		defer conn.ExecContext(ctx, `RESET enable_seqscan`)
		query = strings.Replace(query, "EXPLAIN QUERY PLAN", "EXPLAIN", 1)
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var plan []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, fmt.Sprint(vals...))
	}
	if !strings.Contains(strings.Join(plan, "\n"), "idx_anime_mappings_imdb") {
		t.Fatalf("%s plan does not use idx_anime_mappings_imdb:\n%s", m.Backend(), strings.Join(plan, "\n"))
	}
}

// A lookup blocked by a lock ends with its context, not with the lock.
// Postgres only: SQLite readers are not blocked by a writer.
func TestAnimeMappingIMDbLookupEndsWithItsContextWhileBlocked(t *testing.T) {
	m := openTestManager(t)
	if m.Backend() != BackendPostgres {
		t.Skip("Postgres only: a SQLite reader does not wait on a writer")
	}
	store := m.AnimeMappingStore()
	if err := store.Replace(animeMappingFixture(), time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := m.db.pool().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE anime_mappings IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = store.LookupIMDb(short, "tt9307686")
	if err == nil || short.Err() == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("blocked lookup: %v after %v (ctx %v)", err, time.Since(start), short.Err())
	}
}
