package stremio

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/services/metadata/tmdb"
)

// Cast and the displayed crew roles carry their TMDB person ids, distinct for
// two people who share a name, while the Stremio payload stays as it was.
func TestApplyTMDBCreditsCarriesPersonIDs(t *testing.T) {
	var credits tmdb.Credits
	if err := json.Unmarshal([]byte(`{
		"cast":[{"id":11,"name":"Chris Evans","character":"Steve","profile_path":"/a.jpg"},
		        {"id":22,"name":"Chris Evans","character":"Other"}],
		"crew":[{"id":33,"name":"Jo Writer","job":"Screenplay"},
		        {"id":44,"name":"Pat Director","job":"Director"},
		        {"id":55,"name":"Pat Director","job":"Director"},
		        {"id":44,"name":"Pat Director","job":"Director"},
		        {"id":66,"name":"Gaffer","job":"Gaffer"}]}`), &credits); err != nil {
		t.Fatal(err)
	}
	meta := &MetaObject{}
	applyTMDBCredits(meta, &credits)

	if got := meta.AppExtras.Cast; len(got) != 2 || got[0].TMDBID != 11 || got[1].TMDBID != 22 {
		t.Fatalf("cast ids: %+v", got)
	}
	if len(meta.Director) != 2 || meta.DirectorIDs[0] != 44 || meta.DirectorIDs[1] != 55 {
		t.Fatalf("directors %v ids %v: same-name people must stay apart, one person once", meta.Director, meta.DirectorIDs)
	}
	if len(meta.Writer) != 1 || meta.WriterIDs[0] != 33 {
		t.Fatalf("writers %v ids %v", meta.Writer, meta.WriterIDs)
	}
	out, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"name":"Chris Evans","id"`) || strings.Contains(string(out), `"id":11`) || strings.Contains(string(out), "TMDBID") || strings.Contains(string(out), "DirectorIDs") {
		t.Fatalf("person ids leaked into the Stremio payload: %s", out)
	}
}

func TestPersonReadsTMDBAndReportsMissing(t *testing.T) {
	var calls atomic.Int32
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/person/7":
			_, _ = w.Write([]byte(`{"id":7,"name":"Ada","biography":"Bio.","profile_path":"/ada.jpg"}`))
		case "/person/8":
			_, _ = w.Write([]byte(`{"id":8,"name":"Bare"}`))
		case "/person/9":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}, nil, nil)
	stream := &auth.Stream{Username: "test-stream", MetadataProfileName: "Default"}

	p, err := srv.Person(stream, 7)
	if err != nil || p.Name != "Ada" || p.Biography != "Bio." || p.Photo != tmdbProfileURL+"/ada.jpg" {
		t.Fatalf("person: %+v, %v", p, err)
	}
	if _, err := srv.Person(stream, 7); err != nil || calls.Load() != 1 {
		t.Fatalf("second read must come from the TMDB response cache: err=%v calls=%d", err, calls.Load())
	}
	if p, err := srv.Person(stream, 8); err != nil || p.Biography != "" || p.Photo != "" {
		t.Fatalf("bare person: %+v, %v", p, err)
	}
	if _, err := srv.Person(stream, 404); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("unknown person: %v", err)
	}
	if _, err := srv.Person(stream, 9); err == nil || errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("a failed lookup must not read as a missing person: %v", err)
	}
	if _, err := srv.Person(nil, 7); !errors.Is(err, ErrMetadataDisabled) {
		t.Fatalf("no stream: %v", err)
	}
	if _, err := metaTestServer(t, nil, nil, nil).Person(stream, 7); !errors.Is(err, ErrPersonNotFound) {
		t.Fatalf("no TMDB client: %v", err)
	}
}

// Two profiles in different languages share one TMDB client: each reads its
// own biography, and each is cached separately.
func TestPersonCacheSeparatesLanguages(t *testing.T) {
	var englishCalls, germanCalls atomic.Int32
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("language") == "de-DE" {
			germanCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":7,"name":"Ada","biography":"Biografie."}`))
			return
		}
		englishCalls.Add(1)
		_, _ = w.Write([]byte(`{"id":7,"name":"Ada","biography":"Biography."}`))
	}, nil, nil)
	srv.config = &config.Config{MetadataProfiles: []config.MetadataProfileConfig{
		{Name: "English"}, {Name: "German", Language: "de-DE"},
	}}
	english := &auth.Stream{Username: "a", MetadataProfileName: "English"}
	german := &auth.Stream{Username: "b", MetadataProfileName: "German"}

	for range 2 {
		if p, err := srv.Person(english, 7); err != nil || p.Biography != "Biography." {
			t.Fatalf("english: %+v %v", p, err)
		}
		if p, err := srv.Person(german, 7); err != nil || p.Biography != "Biografie." {
			t.Fatalf("german: %+v %v", p, err)
		}
	}
	if englishCalls.Load() != 1 || germanCalls.Load() != 1 {
		t.Fatalf("provider calls: english %d, german %d; want one each", englishCalls.Load(), germanCalls.Load())
	}
}

// A credit id TMDB sends that no person can have (zero, negative, past a
// signed 32-bit int, fractional, not a number) is an absent identity: the
// credit keeps its name, role and photo, takes no other person's id, and
// directors and writers keep their ids aligned with their names. The decode
// must not fail on a 32-bit build, where int is 32 bits wide.
func TestInvalidCreditPersonIDsAreAbsent(t *testing.T) {
	var credits tmdb.Credits
	if err := json.Unmarshal([]byte(`{
		"cast":[
		  {"id":11,"name":"Valid","character":"A","profile_path":"/a.jpg"},
		  {"id":0,"name":"Zero","character":"B","profile_path":"/b.jpg"},
		  {"id":-7,"name":"Negative","character":"C"},
		  {"id":2147483647,"name":"Max","character":"D"},
		  {"id":2147483648,"name":"One Past","character":"E","profile_path":"/e.jpg"},
		  {"id":4294967301,"name":"Wraps To Five","character":"F","profile_path":"/f.jpg"},
		  {"id":1.5,"name":"Fraction","character":"G"},
		  {"id":"12","name":"String","character":"H"},
		  {"id":null,"name":"Null","character":"I"},
		  {"name":"Missing","character":"J"}],
		"crew":[
		  {"id":44,"name":"Dir One","job":"Director"},
		  {"id":4294967301,"name":"Dir Bad","job":"Director"},
		  {"id":45,"name":"Dir Three","job":"Director"},
		  {"id":2147483648,"name":"Writer Bad","job":"Writer"},
		  {"id":33,"name":"Writer Good","job":"Screenplay"},
		  {"id":-1,"name":"Writer Neg","job":"Story"}]}`), &credits); err != nil {
		t.Fatalf("one invalid id must not fail the decode: %v", err)
	}
	meta := &MetaObject{}
	applyTMDBCredits(meta, &credits)

	wantCast := []struct {
		name  string
		id    int
		photo string
	}{
		{"Valid", 11, tmdbProfileURL + "/a.jpg"}, {"Zero", 0, tmdbProfileURL + "/b.jpg"}, {"Negative", 0, ""},
		{"Max", 2147483647, ""}, {"One Past", 0, tmdbProfileURL + "/e.jpg"}, {"Wraps To Five", 0, tmdbProfileURL + "/f.jpg"},
		{"Fraction", 0, ""}, {"String", 0, ""}, {"Null", 0, ""}, {"Missing", 0, ""},
	}
	got := meta.AppExtras.Cast
	if len(got) != len(wantCast) || len(meta.Cast) != len(wantCast) {
		t.Fatalf("cast kept %d of %d: %+v", len(got), len(wantCast), got)
	}
	for i, w := range wantCast {
		if got[i].Name != w.name || got[i].TMDBID != w.id || got[i].Photo != w.photo || meta.Cast[i] != w.name {
			t.Errorf("cast[%d] = %+v, want %+v", i, got[i], w)
		}
	}
	if !slices.Equal(meta.Director, []string{"Dir One", "Dir Bad", "Dir Three"}) || !slices.Equal(meta.DirectorIDs, []int{44, 0, 45}) {
		t.Errorf("directors %v ids %v", meta.Director, meta.DirectorIDs)
	}
	if !slices.Equal(meta.Writer, []string{"Writer Bad", "Writer Good", "Writer Neg"}) || !slices.Equal(meta.WriterIDs, []int{0, 33, 0}) {
		t.Errorf("writers %v ids %v", meta.Writer, meta.WriterIDs)
	}
}

// A title whose credits carry an unusable person id still loads, with every
// credit and photo, as the movie meta resource builds it.
func TestMovieMetaLoadsWithInvalidCreditID(t *testing.T) {
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/find/"):
			_, _ = w.Write([]byte(`{"movie_results": [{"id": 603}]}`))
		case strings.Contains(r.URL.Path, "/movie/603"):
			_, _ = w.Write([]byte(`{"id":603,"title":"The Matrix","imdb_id":"tt0133093","credits":{
				"cast":[{"id":6384,"name":"Keanu Reeves","character":"Neo","profile_path":"/keanu.jpg"},
				        {"id":4294967301,"name":"Carrie-Anne Moss","character":"Trinity","profile_path":"/moss.jpg"}],
				"crew":[{"id":9340,"name":"Lana Wachowski","job":"Director"},
				        {"id":2147483648,"name":"Lilly Wachowski","job":"Director"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}, nil, nil)
	meta, err := srv.buildMeta(context.Background(), &config.MetadataProfileConfig{}, "movie", "tt0133093")
	if err != nil {
		t.Fatalf("buildMeta: %v", err)
	}
	cast := meta.AppExtras.Cast
	if len(cast) != 2 || cast[0].TMDBID != 6384 || cast[1].TMDBID != 0 || cast[1].Name != "Carrie-Anne Moss" || cast[1].Photo != tmdbProfileURL+"/moss.jpg" {
		t.Fatalf("cast %+v", cast)
	}
	if !slices.Equal(meta.Director, []string{"Lana Wachowski", "Lilly Wachowski"}) || !slices.Equal(meta.DirectorIDs, []int{9340, 0}) {
		t.Fatalf("directors %v ids %v", meta.Director, meta.DirectorIDs)
	}
}

// A response that repeats the credits key must not carry the first copy's
// person ids onto the people of the last: they are different credits.
func TestMovieMetaRepeatedCreditsKeysInheritNoIDs(t *testing.T) {
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/find/"):
			_, _ = w.Write([]byte(`{"movie_results": [{"id": 603}]}`))
		case strings.Contains(r.URL.Path, "/movie/603"):
			_, _ = w.Write([]byte(`{"id":603,"title":"The Matrix","imdb_id":"tt0133093",
				"credits":{"cast":[{"id":6384,"name":"Early Actor","character":"Neo"},{"id":530,"name":"Early Two"}],
				           "crew":[{"id":9340,"name":"Early Director","job":"Director"},{"id":9341,"name":"Early Writer","job":"Writer"}]},
				"credits":{"cast":[{"name":"Late Actor","character":"Trinity","profile_path":"/late.jpg"},{"id":null,"name":"Late Two","character":"Morpheus"}],
				           "crew":[{"name":"Late Director","job":"Director"},{"name":"Late Writer","job":"Writer"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}, nil, nil)
	meta, err := srv.buildMeta(context.Background(), &config.MetadataProfileConfig{}, "movie", "tt0133093")
	if err != nil {
		t.Fatalf("buildMeta: %v", err)
	}
	cast := meta.AppExtras.Cast
	if len(cast) != 2 || cast[0].Name != "Late Actor" || cast[0].Character != "Trinity" || cast[0].Photo != tmdbProfileURL+"/late.jpg" || cast[0].TMDBID != 0 ||
		cast[1].Name != "Late Two" || cast[1].Character != "Morpheus" || cast[1].TMDBID != 0 {
		t.Fatalf("cast %+v", cast)
	}
	if !slices.Equal(meta.Director, []string{"Late Director"}) || !slices.Equal(meta.DirectorIDs, []int{0}) ||
		!slices.Equal(meta.Writer, []string{"Late Writer"}) || !slices.Equal(meta.WriterIDs, []int{0}) {
		t.Fatalf("directors %v %v writers %v %v", meta.Director, meta.DirectorIDs, meta.Writer, meta.WriterIDs)
	}
}

// The series meta resource carries person ids the same way, and an unusable
// one leaves the series loading.
func TestSeriesMetaCarriesCreditIDs(t *testing.T) {
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/find/"):
			_, _ = w.Write([]byte(`{"tv_results": [{"id": 1399}]}`))
		case strings.Contains(r.URL.Path, "/tv/1399"):
			_, _ = w.Write([]byte(`{"id":1399,"name":"Game of Thrones","first_air_date":"2011-04-17","external_ids":{"imdb_id":"tt0944947"},
				"credits":{"cast":[{"id":239019,"name":"Kit Harington","character":"Jon","profile_path":"/kit.jpg"},{"id":4294967301,"name":"Emilia Clarke","character":"Daenerys"}],
				           "crew":[{"id":9813,"name":"David Benioff","job":"Writer"},{"id":2147483648,"name":"D. B. Weiss","job":"Writer"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}, nil, nil)
	meta, err := srv.buildMeta(context.Background(), &config.MetadataProfileConfig{}, "series", "tt0944947")
	if err != nil {
		t.Fatalf("buildMeta: %v", err)
	}
	cast := meta.AppExtras.Cast
	if len(cast) != 2 || cast[0].TMDBID != 239019 || cast[0].Photo != tmdbProfileURL+"/kit.jpg" || cast[1].TMDBID != 0 || cast[1].Name != "Emilia Clarke" {
		t.Fatalf("cast %+v", cast)
	}
	if !slices.Equal(meta.Writer, []string{"David Benioff", "D. B. Weiss"}) || !slices.Equal(meta.WriterIDs, []int{9813, 0}) {
		t.Fatalf("writers %v %v", meta.Writer, meta.WriterIDs)
	}
}

// Repeated cast and crew keys inside one credits object, through the real
// movie builder: the people and the director/writer ids are the last arrays'
// alone.
func TestMovieMetaRepeatedCastAndCrewKeysUseTheLast(t *testing.T) {
	srv := metaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/find/"):
			_, _ = w.Write([]byte(`{"movie_results": [{"id": 603}]}`))
		case strings.Contains(r.URL.Path, "/movie/603"):
			_, _ = w.Write([]byte(`{"id":603,"title":"The Matrix","imdb_id":"tt0133093","credits":{
				"cast":[{"id":6384,"name":"Early Actor","character":"Neo","profile_path":"/early.jpg"}],
				"crew":[{"id":9340,"name":"Early Director","job":"Director"},{"id":9341,"name":"Early Writer","job":"Writer"}],
				"cast":[{"name":"Late Actor"},{"id":null,"name":"Late Two","character":"Morpheus"},{"id":4294967301,"name":"Late Three","profile_path":"/three.jpg"}],
				"crew":[{"name":"Late Director","job":"Director"},{"id":55,"name":"Late Writer","job":"Writer"},{"id":2147483648,"name":"Late Screenplay","job":"Screenplay"}]}}`))
		default:
			http.NotFound(w, r)
		}
	}, nil, nil)
	meta, err := srv.buildMeta(context.Background(), &config.MetadataProfileConfig{}, "movie", "tt0133093")
	if err != nil {
		t.Fatalf("buildMeta: %v", err)
	}
	cast := meta.AppExtras.Cast
	if len(cast) != 3 || !slices.Equal(meta.Cast, []string{"Late Actor", "Late Two", "Late Three"}) {
		t.Fatalf("cast %+v / %v", cast, meta.Cast)
	}
	for i, want := range []MetaCastMember{{Name: "Late Actor"}, {Name: "Late Two", Character: "Morpheus"}, {Name: "Late Three", Photo: tmdbProfileURL + "/three.jpg"}} {
		if cast[i] != want {
			t.Errorf("cast[%d] = %+v, want %+v", i, cast[i], want)
		}
	}
	if !slices.Equal(meta.Director, []string{"Late Director"}) || !slices.Equal(meta.DirectorIDs, []int{0}) ||
		!slices.Equal(meta.Writer, []string{"Late Writer", "Late Screenplay"}) || !slices.Equal(meta.WriterIDs, []int{55, 0}) {
		t.Fatalf("directors %v %v writers %v %v", meta.Director, meta.DirectorIDs, meta.Writer, meta.WriterIDs)
	}
}
