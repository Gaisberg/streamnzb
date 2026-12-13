package stremio

import (
	"encoding/json"
	"errors"
	"net/http"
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
