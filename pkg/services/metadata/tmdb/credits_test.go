package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A credit id outside what a person can have decodes as absent, never as an
// error: one odd id must not fail the credits payload, on 32-bit builds too.
func TestCreditPersonIDDecoding(t *testing.T) {
	cases := map[string]PersonID{
		`1`: 1, `11`: 11, `2147483647`: 2147483647,
		`0`: 0, `-5`: 0, `2147483648`: 0, `4294967301`: 0, `99999999999999999999`: 0,
		`1.5`: 0, `"12"`: 0, `null`: 0, `true`: 0, `{}`: 0,
	}
	for raw, want := range cases {
		var credits Credits
		if err := json.Unmarshal([]byte(`{"cast":[{"id":`+raw+`,"name":"N","profile_path":"/p.jpg"}],"crew":[{"id":`+raw+`,"name":"C","job":"Director"}]}`), &credits); err != nil {
			t.Errorf("%s: decode failed: %v", raw, err)
			continue
		}
		if credits.Cast[0].ID != want || credits.Crew[0].ID != want || credits.Cast[0].Name != "N" || credits.Cast[0].ProfilePath != "/p.jpg" {
			t.Errorf("%s: cast %+v crew %+v, want id %d", raw, credits.Cast[0], credits.Crew[0], want)
		}
	}
	var credits Credits
	if err := json.Unmarshal([]byte(`{"cast":[{"name":"No id"}]}`), &credits); err != nil || credits.Cast[0].ID != 0 {
		t.Errorf("absent id: %+v %v", credits.Cast, err)
	}
}

// Decoding again into a Credits that already holds people must not let their
// ids survive on credits whose payload names none: Go reuses the elements of
// an existing slice, and an omitted id never reaches PersonID's decoder.
func TestCreditsReuseKeepsNoStaleIDs(t *testing.T) {
	var credits Credits
	if err := json.Unmarshal([]byte(`{"cast":[{"id":11,"name":"First","character":"A","profile_path":"/a.jpg"},{"id":12,"name":"Second","character":"B"}],"crew":[{"id":44,"name":"Boss","job":"Director"},{"id":45,"name":"Pen","job":"Writer"}]}`), &credits); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"cast":[{"name":"Other","character":"X","profile_path":"/x.jpg"},{"id":null,"name":"Another","character":"Y"}],"crew":[{"name":"Newcomer","job":"Director"},{"id":-1,"name":"Scribe","job":"Writer"}]}`), &credits); err != nil {
		t.Fatal(err)
	}
	if len(credits.Cast) != 2 || len(credits.Crew) != 2 {
		t.Fatalf("lengths: %+v", credits)
	}
	cast, crew := credits.Cast, credits.Crew
	if cast[0].Name != "Other" || cast[0].Character != "X" || cast[0].ProfilePath != "/x.jpg" || cast[0].ID != 0 ||
		cast[1].Name != "Another" || cast[1].Character != "Y" || cast[1].ProfilePath != "" || cast[1].ID != 0 {
		t.Errorf("cast %+v", cast)
	}
	if crew[0].Name != "Newcomer" || crew[0].Job != "Director" || crew[0].ID != 0 ||
		crew[1].Name != "Scribe" || crew[1].Job != "Writer" || crew[1].ID != 0 {
		t.Errorf("crew %+v", crew)
	}
}

// Valid, omitted, null, oversized and negative ids stay with their own names,
// in order, in one payload.
func TestCreditsMixedIdentitiesStayWithTheirNames(t *testing.T) {
	var credits Credits
	if err := json.Unmarshal([]byte(`{
		"cast":[{"id":7,"name":"Seven"},{"name":"Omitted"},{"id":null,"name":"Null"},{"id":4294967301,"name":"Huge"},{"id":-3,"name":"Negative"},{"id":2147483647,"name":"Max"}],
		"crew":[{"id":8,"name":"Eight","job":"Director"},{"name":"NoId","job":"Writer"},{"id":2147483648,"name":"Huge","job":"Director"},{"id":9,"name":"Nine","job":"Story"}]}`), &credits); err != nil {
		t.Fatal(err)
	}
	wantCast := []PersonID{7, 0, 0, 0, 0, 2147483647}
	names := []string{"Seven", "Omitted", "Null", "Huge", "Negative", "Max"}
	for i := range wantCast {
		if credits.Cast[i].Name != names[i] || credits.Cast[i].ID != wantCast[i] {
			t.Errorf("cast[%d] = %+v", i, credits.Cast[i])
		}
	}
	wantCrew := []PersonID{8, 0, 0, 9}
	crewNames := []string{"Eight", "NoId", "Huge", "Nine"}
	for i := range wantCrew {
		if credits.Crew[i].Name != crewNames[i] || credits.Crew[i].ID != wantCrew[i] {
			t.Errorf("crew[%d] = %+v", i, credits.Crew[i])
		}
	}
}

// Repeated cast or crew keys inside one credits object: the last occurrence
// replaces the earlier array completely, so nothing of an earlier person
// (id, character, photo, job) survives on a later one.
func TestCreditsRepeatedKeysReplaceEarlierArrays(t *testing.T) {
	var credits Credits
	if err := json.Unmarshal([]byte(`{
		"cast":[{"id":11,"name":"Old Actor","character":"Old Role","profile_path":"/old.jpg","order":3},{"id":12,"name":"Old Two","character":"Old Role Two"}],
		"crew":[{"id":44,"name":"Old Director","job":"Director","department":"Directing"},{"id":45,"name":"Old Writer","job":"Writer"}],
		"cast":[{"name":"New Actor"}],
		"crew":[{"name":"New Writer","job":"Screenplay"},{"name":"New Director"}]}`), &credits); err != nil {
		t.Fatal(err)
	}
	if len(credits.Cast) != 1 || credits.Cast[0].Name != "New Actor" || credits.Cast[0].ID != 0 ||
		credits.Cast[0].Character != "" || credits.Cast[0].ProfilePath != "" || credits.Cast[0].Order != 0 {
		t.Errorf("cast %+v", credits.Cast)
	}
	if len(credits.Crew) != 2 || credits.Crew[0].Name != "New Writer" || credits.Crew[0].Job != "Screenplay" || credits.Crew[0].ID != 0 ||
		credits.Crew[1].Name != "New Director" || credits.Crew[1].Job != "" || credits.Crew[1].ID != 0 {
		t.Errorf("crew %+v", credits.Crew)
	}
}

// Repeats beside every kind of id, and a later empty or null array.
func TestCreditsRepeatedKeysCombined(t *testing.T) {
	decode := func(raw string) Credits {
		t.Helper()
		var c Credits
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		return c
	}
	c := decode(`{"cast":[{"id":1,"name":"A","character":"x"}],
		"cast":[{"id":7,"name":"Valid"},{"name":"Omitted"},{"id":null,"name":"Null"},{"id":4294967301,"name":"Huge"},{"id":-3,"name":"Neg"}],
		"crew":[{"id":2,"name":"B","job":"Director"}],
		"crew":[{"id":8,"name":"Dir","job":"Director"},{"name":"NoId","job":"Writer"},{"id":2147483648,"name":"Huge","job":"Writer"}]}`)
	wantCast := map[string]PersonID{"Valid": 7, "Omitted": 0, "Null": 0, "Huge": 0, "Neg": 0}
	if len(c.Cast) != len(wantCast) {
		t.Fatalf("cast %+v", c.Cast)
	}
	for _, m := range c.Cast {
		if id, ok := wantCast[m.Name]; !ok || m.ID != id || m.Character != "" {
			t.Errorf("cast %+v", m)
		}
	}
	if len(c.Crew) != 3 || c.Crew[0].ID != 8 || c.Crew[1].ID != 0 || c.Crew[2].ID != 0 || c.Crew[1].Name != "NoId" {
		t.Errorf("crew %+v", c.Crew)
	}

	for name, raw := range map[string]string{
		"empty array last": `{"cast":[{"id":1,"name":"A"}],"cast":[],"crew":[{"id":2,"name":"B"}],"crew":[]}`,
		"null array last":  `{"cast":[{"id":1,"name":"A"}],"cast":null,"crew":[{"id":2,"name":"B"}],"crew":null}`,
		"absent":           `{}`,
	} {
		got := decode(raw)
		if len(got.Cast) != 0 || len(got.Crew) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// An absent array leaves the other alone.
	if got := decode(`{"crew":[{"id":2,"name":"B","job":"Director"}]}`); len(got.Cast) != 0 || len(got.Crew) != 1 || got.Crew[0].ID != 2 {
		t.Errorf("crew only: %+v", got)
	}
}

// A person's combined credits decode as listing rows, keep the display
// language in the request, and are served from the response cache after the
// first read; a missing person is ErrNotFound.
func TestGetPersonCredits(t *testing.T) {
	var calls atomic.Int32
	var langs []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		langs = append(langs, r.URL.Query().Get("language"))
		if r.URL.Path != "/person/7/combined_credits" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"id":7,"cast":[{"id":603,"media_type":"movie","title":"The Matrix","popularity":12.5,"adult":false,"release_date":"1999-03-30"}],"crew":[{"id":1396,"media_type":"tv","name":"Breaking Bad","popularity":3,"adult":true}]}`))
	}))
	defer ts.Close()
	c := NewClient("key")
	c.BaseURL = ts.URL

	got, err := c.GetPersonCredits(context.Background(), 7, "de-DE")
	if err != nil || len(got.Cast) != 1 || len(got.Crew) != 1 {
		t.Fatalf("credits: %+v, %v", got, err)
	}
	if m := got.Cast[0]; m.ID != 603 || m.MediaType != "movie" || m.Title != "The Matrix" || m.Popularity != 12.5 || m.ReleaseDate != "1999-03-30" {
		t.Fatalf("cast row: %+v", m)
	}
	if s := got.Crew[0]; s.ID != 1396 || s.MediaType != "tv" || s.Name != "Breaking Bad" || !s.Adult {
		t.Fatalf("crew row: %+v", s)
	}
	if _, err := c.GetPersonCredits(context.Background(), 7, "de-DE"); err != nil || calls.Load() != 1 {
		t.Fatalf("second read: err %v, %d requests", err, calls.Load())
	}
	if _, err := c.GetPersonCredits(context.Background(), 7, ""); err != nil || calls.Load() != 2 || langs[0] != "de-DE" || langs[1] != "" {
		t.Fatalf("another language is its own cache entry: err %v, languages %q", err, langs)
	}
	if _, err := c.GetPersonCredits(context.Background(), 8, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown person: %v", err)
	}
}

// The context-aware reads make no request once their context is done, even
// for an answer the cache holds, and a request in flight is ended by it; the
// plain reads are unchanged.
func TestContextAwareReadsHonourCancellation(t *testing.T) {
	var calls atomic.Int32
	arrived := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/movie/9/external_ids" {
			close(arrived)
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{"id":1,"imdb_id":"tt0000009","results":[],"genres":[{"id":1,"name":"G"}],"cast":[],"crew":[]}`))
	}))
	defer ts.Close()
	c := NewClient("key")
	c.BaseURL = ts.URL

	// Warm one entry of each kind, then ask with a context that is done.
	if _, err := c.GetExternalIDsVerifiedCtx(context.Background(), 1, "movie"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FetchMovieCertifications(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FetchTVCertifications(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GenreListVerifiedCtx(context.Background(), "movie", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetPersonCredits(context.Background(), 1, ""); err != nil {
		t.Fatal(err)
	}
	warm := calls.Load()
	done, stop := context.WithCancel(context.Background())
	stop()
	reads := map[string]func() error{
		"external ids":  func() error { _, err := c.GetExternalIDsVerifiedCtx(done, 1, "movie"); return err },
		"movie ratings": func() error { _, err := c.FetchMovieCertifications(done, 1); return err },
		"tv ratings":    func() error { _, err := c.FetchTVCertifications(done, 1); return err },
		"genres":        func() error { _, err := c.GenreListVerifiedCtx(done, "movie", ""); return err },
		"credits":       func() error { _, err := c.GetPersonCredits(done, 1, ""); return err },
		"uncached":      func() error { _, err := c.GetExternalIDsVerifiedCtx(done, 2, "movie"); return err },
	}
	for name, read := range reads {
		if err := read(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err %v, want context.Canceled", name, err)
		}
	}
	if calls.Load() != warm {
		t.Fatalf("%d requests with a done context", calls.Load()-warm)
	}
	// The plain form is unchanged: its own path-only cache entry, then cached.
	for range 2 {
		if got, err := c.GetExternalIDs(1, "movie"); err != nil || got.IMDbID != "tt0000009" || calls.Load() != warm+1 {
			t.Fatalf("plain read: %+v, %v, %d new requests", got, err, calls.Load()-warm)
		}
	}

	// A request in flight ends with its context.
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := c.GetExternalIDsVerifiedCtx(ctx, 9, "movie"); result <- err }()
	<-arrived
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("in flight: %v", err)
	}
}
