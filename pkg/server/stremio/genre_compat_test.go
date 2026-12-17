package stremio_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The ordinary Jellyfin genre routes (/Genres, /Genres/{name}, /Items/Filters
// and Filters2) read TMDB's genre list as they always did: the entries that
// are genres are kept, whatever else the answer holds, and an answer that is
// not a list is no genres, not an error. Only a person's filmography, which
// names its rows with them, insists on a well-formed list (see
// TestJellyfinFilmographyGenreListMustBeValid). The expectations below are the
// answers of the code this change started from: the test is written to run
// unchanged against it.
func TestOrdinaryJellyfinGenresKeepTheValidEntries(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string
	}{
		{"a valid entry and one without a name", `{"genres":[{"id":28,"name":"Action"},{"id":99}]}`, []string{"Action"}},
		{"a null entry", `{"genres":[null,{"id":18,"name":"Drama"}]}`, []string{"Drama"}},
		{"a name that is not text", `{"genres":[{"id":28,"name":"Action"},{"id":99,"name":7}]}`, nil},
		{"an empty list", `{"genres":[]}`, nil},
		{"an object without genres", `{}`, nil},
		{"null genres", `{"genres":null}`, nil},
		{"null", `null`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newE2E(t)
			e.genres.Store(c.body)
			named := func(path string) []string {
				rec := e.do(http.MethodGet, path)
				if rec.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
				}
				return namesIn(rec.Body.String())
			}
			unique := func(names []string) []string {
				slices.Sort(names)
				return slices.Compact(names)
			}
			want := c.want
			if got := unique(named("/jellyfin/Genres")); !slices.Equal(got, want) {
				t.Fatalf("/Genres lists %v, want %v", got, want)
			}
			for _, path := range []string{"/jellyfin/Items/Filters", "/jellyfin/Items/Filters2"} {
				if names := unique(named(path)); !slices.Equal(names, want) {
					t.Errorf("%s lists %v, want %v", path, names, want)
				}
			}
			for _, name := range c.want {
				if rec := e.do(http.MethodGet, "/jellyfin/Genres/"+name); rec.Code != http.StatusOK {
					t.Errorf("/Genres/%s: %d", name, rec.Code)
				}
			}
			if rec := e.do(http.MethodGet, "/jellyfin/Genres/Nameless"); rec.Code != http.StatusNotFound {
				t.Errorf("/Genres/Nameless: %d", rec.Code)
			}
		})
	}
}

// namesIn picks every "Name":"..." out of a Jellyfin answer, whichever shape
// (items, name/id pairs, a bare list under "Genres") holds them.
func namesIn(body string) []string {
	var out []string
	for _, key := range []string{`"Name":"`} {
		for rest := body; ; {
			_, after, ok := strings.Cut(rest, key)
			if !ok {
				break
			}
			name, tail, _ := strings.Cut(after, `"`)
			out = append(out, name)
			rest = tail
		}
	}
	if _, after, ok := strings.Cut(body, `"Genres":[`); ok && !strings.HasPrefix(after, "{") {
		list, _, _ := strings.Cut(after, "]")
		for _, part := range strings.Split(list, ",") {
			if part = strings.Trim(part, `"`); part != "" && !strings.Contains(part, "{") {
				out = append(out, part)
			}
		}
	}
	return out
}
