package kitsu

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/metacache"
)

// openCacheStore is a persistent response-cache store in a temporary
// directory: on SQLite, or, when STREAMNZB_TEST_POSTGRES_DSN is set, in a
// throwaway schema on that server.
func openCacheStore(t *testing.T) *persistence.MetadataCacheStore {
	t.Helper()
	pg := false
	if base := strings.TrimSpace(os.Getenv("STREAMNZB_TEST_POSTGRES_DSN")); base != "" {
		admin, err := sql.Open("pgx", base)
		if err != nil {
			t.Fatal(err)
		}
		schema := fmt.Sprintf("snzb_kitsu_%d_%d", time.Now().UnixNano(), os.Getpid())
		if _, err := admin.Exec(`CREATE SCHEMA "` + schema + `"`); err != nil {
			admin.Close()
			t.Fatalf("create schema on STREAMNZB_TEST_POSTGRES_DSN: %v", err)
		}
		t.Cleanup(func() {
			_, _ = admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
			admin.Close()
		})
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		persistence.Configure(persistence.Settings{Backend: persistence.BackendPostgres, DSN: base + sep + "search_path=" + schema})
		t.Cleanup(func() { persistence.Configure(persistence.Settings{}) }) // after Close: later tests open SQLite again
		pg = true
	}
	mgr, err := persistence.GetManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	if (mgr.Backend() == persistence.BackendPostgres) != pg {
		t.Fatalf("backend %q, want postgres=%v", mgr.Backend(), pg)
	}
	return mgr.MetadataCacheStore()
}

// record is a Kitsu anime record for id with the given attributes.
func record(id, attributes string) string {
	return `{"data":{"id":"` + id + `","type":"anime","attributes":` + attributes + `}}`
}

// A rating decision reads only complete records of the anime asked for. Null
// is Kitsu's "unrated"; every other way a rating can be missing, damaged or
// another record's is an error, and a label outside Kitsu's enum is returned
// as the answer it is.
func TestAnimeRatingIsReadStrictly(t *testing.T) {
	valid := map[string]Rating{
		record("176", `{"ageRating":"G","nsfw":false}`):                                                         {AgeRating: "G"},
		record("176", `{"ageRating":"PG","nsfw":false,"canonicalTitle":"X"}`):                                   {AgeRating: "PG"},
		record("176", `{"ageRating":"R","nsfw":false}`):                                                         {AgeRating: "R"},
		record("176", `{"ageRating":"R18","nsfw":true}`):                                                        {AgeRating: "R18", Nsfw: true},
		record("176", `{"ageRating":null,"nsfw":false}`):                                                        {Unrated: true},
		record("176", `{"ageRating":null,"nsfw":true}`):                                                         {Unrated: true, Nsfw: true},
		record("176", `{"ageRating":"X","nsfw":false}`):                                                         {AgeRating: "X"},
		record("176", `{"ageRating":"","nsfw":false}`):                                                          {AgeRating: ""},
		`{"data":{"id":"176","type":"anime","attributes":{"ageRating":"G","nsfw":false},"links":{}},"meta":{}}`: {AgeRating: "G"},
	}
	invalid := map[string]string{
		"attributes null":          `{"data":{"id":"176","type":"anime","attributes":null}}`,
		"attributes missing":       `{"data":{"id":"176","type":"anime"}}`,
		"attributes not an object": `{"data":{"id":"176","type":"anime","attributes":[]}}`,
		"data null":                `{"data":null}`,
		"data missing":             `{"errors":[]}`,
		"data a list":              `{"data":[]}`,
		"another record":           record("177", `{"ageRating":"G","nsfw":false}`),
		"numeric id":               `{"data":{"id":176,"type":"anime","attributes":{"ageRating":"G","nsfw":false}}}`,
		"another type":             `{"data":{"id":"176","type":"manga","attributes":{"ageRating":"G","nsfw":false}}}`,
		"no type":                  `{"data":{"id":"176","attributes":{"ageRating":"G","nsfw":false}}}`,
		"rating missing":           record("176", `{"nsfw":false}`),
		"nsfw missing":             record("176", `{"ageRating":"G"}`),
		"nsfw null":                record("176", `{"ageRating":"G","nsfw":null}`),
		"nsfw a string":            record("176", `{"ageRating":"G","nsfw":"false"}`),
		"rating a number":          record("176", `{"ageRating":18,"nsfw":false}`),
		"rating a list":            record("176", `{"ageRating":["R18"],"nsfw":false}`),
		"duplicate rating":         record("176", `{"ageRating":"R18","ageRating":"G","nsfw":false}`),
		"duplicate, other casing":  record("176", `{"ageRating":"R18","agerating":null,"nsfw":false}`),
		"duplicate nsfw":           record("176", `{"ageRating":"G","nsfw":true,"nsfw":false}`),
		"duplicate data":           record("176", `{"ageRating":"G","nsfw":false}`)[:len(record("176", `{"ageRating":"G","nsfw":false}`))-1] + `,"data":null}`,
		"invalid UTF-8 in rating":  record("176", "{\"ageRating\":\"R\xff18\",\"nsfw\":false}"),
		"lone surrogate in rating": record("176", `{"ageRating":"R18\udc00","nsfw":false}`),
		"malformed JSON":           `{"data":{"id":"176",`,
		"trailing garbage":         record("176", `{"ageRating":"G","nsfw":false}`) + `x`,
		"two values":               record("176", `{"ageRating":"G","nsfw":false}`) + `{}`,
		"not an object":            `[]`,
		"empty body":               ``,
	}
	var body atomic.Value
	var status atomic.Int32
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	defer ts.Close()
	store := openCacheStore(t)
	c := NewClientWithCache(ts.Client(), metacache.New(store, "kitsu"))
	c.BaseURL = ts.URL
	status.Store(http.StatusOK)
	ctx := context.Background()

	for name, raw := range invalid {
		body.Store(raw)
		before := calls.Load()
		if got, err := c.GetAnimeRating(ctx, "176"); err == nil {
			t.Errorf("%s: answered %+v", name, got)
		}
		if calls.Load() != before+1 || store.Count() != 0 {
			t.Fatalf("%s: %d requests, %d rows cached", name, calls.Load()-before, store.Count())
		}
	}
	for raw, want := range valid {
		body.Store(raw)
		fresh := NewClient(ts.Client())
		fresh.BaseURL = ts.URL
		if got, err := fresh.GetAnimeRating(ctx, "176"); err != nil || got != want {
			t.Errorf("%s: %+v, %v, want %+v", raw, got, err, want)
		}
	}

	// An incomplete record the lenient meta read cached is not the rating's:
	// the rating asks Kitsu and keeps its answer under its own key, and each
	// read goes on serving its own entry.
	body.Store(invalid["attributes null"])
	if _, err := c.GetAnimeMeta(ctx, "176"); err != nil || store.Count() != 1 {
		t.Fatalf("lenient read: %v, %d rows", err, store.Count())
	}
	body.Store(record("176", `{"ageRating":"R18","nsfw":false}`))
	before := calls.Load()
	if got, err := c.GetAnimeRating(ctx, "176"); err != nil || got.AgeRating != "R18" || calls.Load() != before+1 || store.Count() != 2 {
		t.Fatalf("recovery: %+v, %v, %d requests, %d rows", got, err, calls.Load()-before, store.Count())
	}
	body.Store(invalid["attributes null"])
	if got, err := c.GetAnimeRating(ctx, "176"); err != nil || got.AgeRating != "R18" || calls.Load() != before+1 {
		t.Fatalf("reuse: %+v, %v, %d requests", got, err, calls.Load()-before)
	}
	fresh := NewClientWithCache(ts.Client(), metacache.New(store, "kitsu")) // persistent layer only
	fresh.BaseURL = ts.URL
	if got, err := fresh.GetAnimeRating(ctx, "176"); err != nil || got.AgeRating != "R18" || calls.Load() != before+1 {
		t.Fatalf("persisted rating: %+v, %v", got, err)
	}
	if meta, err := fresh.GetAnimeMeta(ctx, "176"); err != nil || meta.AgeRating != "" || calls.Load() != before+1 {
		t.Fatalf("meta keeps its own entry: %+v, %v", meta, err)
	}

	// An invalid copy in memory only is a miss too.
	mem := metacache.New(nil, "kitsu")
	mem.Put("rating/anime/176", []byte(invalid["rating missing"]), time.Hour)
	memClient := NewClientWithCache(ts.Client(), mem)
	memClient.BaseURL = ts.URL
	body.Store(record("176", `{"ageRating":"PG","nsfw":false}`))
	if got, err := memClient.GetAnimeRating(ctx, "176"); err != nil || got.AgeRating != "PG" || calls.Load() != before+2 {
		t.Fatalf("memory recovery: %+v, %v", got, err)
	}

	// HTTP failures and cancellation are errors.
	for _, code := range []int{http.StatusNotFound, http.StatusInternalServerError, http.StatusTooManyRequests} {
		status.Store(int32(code))
		fresh := NewClient(ts.Client())
		fresh.BaseURL = ts.URL
		if got, err := fresh.GetAnimeRating(ctx, "176"); err == nil {
			t.Errorf("status %d: answered %+v", code, got)
		}
	}
	status.Store(http.StatusOK)
	ended, cancel := context.WithCancel(ctx)
	cancel()
	local := NewClient(ts.Client())
	local.BaseURL = ts.URL
	before = calls.Load()
	if _, err := local.GetAnimeRating(ended, "176"); err == nil || calls.Load() != before {
		t.Fatal("an ended context was answered")
	}
}

// sequenced is a Kitsu stub answering /anime/5 with answers[n] on its nth
// request (counted from 0). A request whose answer is held waits for the
// held channel to close; arrived receives each request's number as it comes.
type sequenced struct {
	answers  []string
	held     map[int]chan struct{}
	arrived  chan int
	requests atomic.Int32
	inflight atomic.Int32
	peak     atomic.Int32
}

func (q *sequenced) client(t *testing.T, cache *metacache.Cache) *Client {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(q.requests.Add(1)) - 1
		in := q.inflight.Add(1)
		defer q.inflight.Add(-1)
		for p := q.peak.Load(); in > p && !q.peak.CompareAndSwap(p, in); p = q.peak.Load() {
		}
		q.arrived <- n
		if ch := q.held[n]; ch != nil {
			<-ch
		}
		_, _ = io.WriteString(w, q.answers[min(n, len(q.answers)-1)])
	}))
	t.Cleanup(ts.Close)
	c := NewClientWithCache(ts.Client(), cache)
	c.BaseURL = ts.URL
	return c
}

// A display read (GetAnimeMeta) of a record, sent before Kitsu re-rated it
// and answered after a rating read stored the new rating, does not replace
// that rating: the rating is cached under its own key, in memory and in the
// database. The display read keeps its own entry, as it always had.
func TestAnimeRatingIsNotReplacedByALateDisplayRead(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		t.Run(fmt.Sprintf("persistent=%v", persistent), func(t *testing.T) {
			var store *persistence.MetadataCacheStore
			if persistent {
				store = openCacheStore(t)
			}
			release := make(chan struct{})
			q := &sequenced{
				answers: []string{record("5", `{"ageRating":"G","nsfw":false}`), record("5", `{"ageRating":"R18","nsfw":true}`)},
				held:    map[int]chan struct{}{0: release},
				arrived: make(chan int, 8),
			}
			c := q.client(t, metacache.New(store, "kitsu"))
			ctx := context.Background()

			display := make(chan *AnimeMeta, 1)
			go func() {
				meta, err := c.GetAnimeMeta(ctx, "5")
				if err != nil {
					t.Error(err)
				}
				display <- meta
			}()
			<-q.arrived // the display read is at Kitsu, answer held
			rating, err := c.GetAnimeRating(ctx, "5")
			<-q.arrived
			if err != nil || rating.AgeRating != "R18" {
				t.Fatalf("rating %+v, %v", rating, err)
			}
			close(release)
			if meta := <-display; meta == nil || meta.AgeRating != "G" {
				t.Fatalf("display read %+v", meta)
			}

			for _, reader := range []*Client{c, NewClientWithCache(nil, metacache.New(store, "kitsu"))} {
				if store == nil && reader != c {
					continue // nothing persists without a store
				}
				rating, err := reader.GetAnimeRating(ctx, "5")
				if err != nil || rating.AgeRating != "R18" || !rating.Nsfw {
					t.Fatalf("rating after the late display read: %+v, %v", rating, err)
				}
			}
			if got := q.requests.Load(); got != 2 {
				t.Fatalf("%d Kitsu requests, want 2 (the rating came from its cache)", got)
			}
			// The display read's own entry is untouched: it still serves G.
			if meta, err := c.GetAnimeMeta(ctx, "5"); err != nil || meta.AgeRating != "G" || q.requests.Load() != 2 {
				t.Fatalf("display entry %+v, %v, %d requests", meta, err, q.requests.Load())
			}
		})
	}
}

// Rating reads of one record never overlap, so an older answer cannot
// replace a newer one: a read that starts while another is at Kitsu waits
// and takes its answer, and what stays cached is the answer of the last
// request Kitsu got.
func TestAnimeRatingReadsOfOneRecordDoNotOverlap(t *testing.T) {
	release := make(chan struct{})
	q := &sequenced{
		answers: []string{record("5", `{"ageRating":"G","nsfw":false}`), record("5", `{"ageRating":"R18","nsfw":true}`)},
		held:    map[int]chan struct{}{0: release},
		arrived: make(chan int, 8),
	}
	c := q.client(t, metacache.New(nil, "kitsu"))
	ctx := context.Background()

	first := make(chan Rating, 1)
	go func() {
		r, err := c.GetAnimeRating(ctx, "5")
		if err != nil {
			t.Error(err)
		}
		first <- r
	}()
	<-q.arrived // the first read is at Kitsu, answer held
	second := make(chan Rating, 1)
	go func() {
		r, err := c.GetAnimeRating(ctx, "5")
		if err != nil {
			t.Error(err)
		}
		second <- r
	}()
	// A second request reaching Kitsu now would overlap the first. Without
	// the exclusion it arrives at once; with it, it never does.
	select {
	case <-q.arrived:
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	a, b := <-first, <-second
	last := q.answers[q.requests.Load()-1]
	want, err := parseRating([]byte(last), "5")
	if err != nil {
		t.Fatal(err)
	}
	cached, err := c.GetAnimeRating(ctx, "5")
	if err != nil || cached != want {
		t.Fatalf("cached rating %+v (%v); the last answer Kitsu gave was %+v", cached, err, want)
	}
	if q.peak.Load() != 1 || q.requests.Load() != 1 || a != b {
		t.Fatalf("peak %d, %d requests, answers %+v and %+v", q.peak.Load(), q.requests.Load(), a, b)
	}
}

// A read that waits for another read of its record ends with its own
// context, and starts nothing.
func TestAnimeRatingWaitEndsWithItsContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	q := &sequenced{
		answers: []string{record("5", `{"ageRating":"G","nsfw":false}`)},
		held:    map[int]chan struct{}{0: release},
		arrived: make(chan int, 8),
	}
	c := q.client(t, metacache.New(nil, "kitsu"))
	go func() { _, _ = c.GetAnimeRating(context.Background(), "5") }()
	<-q.arrived
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.GetAnimeRating(ctx, "5"); err == nil || ctx.Err() == nil {
		t.Fatalf("err %v while another read held the record", err)
	}
	if q.requests.Load() != 1 {
		t.Fatalf("%d requests", q.requests.Load())
	}
}
