package subtitles

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
)

const secret = "KEY-sEcReT-123456"

// stub is a local TLS server standing in for every provider host. The test
// client dials it whatever the hostname, so configured URLs can use public-looking
// names (the static host check rejects IP literals) without touching the network.
// Handlers tell the "hosts" apart by r.Host.
type stub struct {
	srv    *httptest.Server
	client func() *http.Client
	mu     sync.Mutex
	reqs   []*http.Request
}

func newStub(t *testing.T, h http.HandlerFunc) *stub {
	t.Helper()
	s := &stub{}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.mu.Unlock()
		h(w, r)
	}))
	addr := s.srv.Listener.Addr().String()
	s.client = func() *http.Client {
		return &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		}}
	}
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stub) service() *Service { return &Service{HTTPClient: s.client} }

func (s *stub) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.reqs...)
}

func (s *stub) count(pathPart string) int {
	n := 0
	for _, r := range s.requests() {
		if strings.Contains(r.URL.Path, pathPart) {
			n++
		}
	}
	return n
}

func (s *stub) resourceCalls() int { return s.count("/subtitles/") }
func (s *stub) manifestCalls() int { return s.count("/manifest.json") }

func (s *stub) hits(host string) int {
	n := 0
	for _, r := range s.requests() {
		if r.Host == host {
			n++
		}
	}
	return n
}

// fakeNow replaces the package clock for the test and returns the settable time.
func fakeNow(t *testing.T) *time.Time {
	t.Helper()
	cur := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	old := now
	now = func() time.Time { return cur }
	t.Cleanup(func() { now = old })
	return &cur
}

const stringManifest = `{"id":"x","resources":["subtitles"],"types":["movie","series"],"idPrefixes":["tt"]}`

// serve answers manifests with manifest and subtitle requests with body.
func serve(manifest, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(manifest))
			return
		}
		_, _ = w.Write([]byte(body))
	}
}

func prov(name, host string) config.SubtitleProvider {
	return config.SubtitleProvider{Name: name, URL: "https://" + host + "/apikey=" + secret + "/manifest.json?lang=en"}
}

func sub(id, url, lang string) string {
	return fmt.Sprintf(`{"id":%q,"url":%q,"lang":%q}`, id, url, lang)
}

func list(entries ...string) string {
	return `{"subtitles":[` + strings.Join(entries, ",") + `]}`
}

func movie(id string) Request { return Request{Type: "movie", ID: id} }

func oneProv(host string) []config.SubtitleProvider {
	return []config.SubtitleProvider{prov("A", host)}
}

func TestValidateProviders(t *testing.T) {
	ok := config.SubtitleProvider{Name: "A", URL: "https://subs.example.com/apikey=" + secret + "/manifest.json"}
	bad := func(url string) []config.SubtitleProvider { return []config.SubtitleProvider{{Name: "A", URL: url}} }
	cases := []struct {
		name string
		in   []config.SubtitleProvider
		key  string // expected error key; "" = valid
	}{
		{"valid", []config.SubtitleProvider{ok}, ""},
		{"public, no configuration", bad("https://subs.example.com/manifest.json"), ""},
		{"language segment and query", bad("https://subs.example.com/eng,fre/manifest.json?key=" + secret), ""},
		{"none", nil, ""},
		{"http", bad("http://subs.example.com/manifest.json"), "subtitle_providers.0.url"},
		{"stremio scheme", bad("stremio://subs.example.com/manifest.json"), "subtitle_providers.0.url"},
		{"userinfo", bad("https://u:p@subs.example.com/manifest.json"), "subtitle_providers.0.url"},
		{"not a manifest", bad("https://subs.example.com/" + secret), "subtitle_providers.0.url"},
		{"encoded manifest suffix", bad("https://subs.example.com/manifest%2Ejson"), "subtitle_providers.0.url"},
		{"encoded suffix after path", bad("https://subs.example.com/a=1/manifest%2Ejson?x=1"), "subtitle_providers.0.url"},
		{"opaque path token", bad("https://subs.example.com/" + secret + "/manifest.json"), ""},
		{"padded base64 config", bad("https://subs.example.com/eyJhcGlLZXkiOiJhYmMifQ==/manifest.json"), ""},
		{"encoded JSON config", bad("https://subs.example.com/%7B%22key%22%3A%22v%22%7D/manifest.json"), ""},
		{"explicit port", bad("https://subs.example.com:8443/x/manifest.json"), ""},
		{"port 65536", bad("https://subs.example.com:65536/manifest.json"), "subtitle_providers.0.url"},
		{"port 0", bad("https://subs.example.com:0/manifest.json"), "subtitle_providers.0.url"},
		{"empty port", bad("https://subs.example.com:/manifest.json"), "subtitle_providers.0.url"},
		{"non-numeric port", bad("https://subs.example.com:abc/manifest.json"), "subtitle_providers.0.url"},
		{"local name", bad("https://localhost/manifest.json"), ""},
		{"LAN literal", bad("https://192.168.1.5:7000/manifest.json"), ""},
		{"IPv6 literal", bad("https://[fd00::5]/manifest.json"), ""},
		{"dotless name", bad("https://subs/manifest.json"), ""},
		{"host too long", bad("https://" + strings.Repeat("a", 254) + "/manifest.json"), "subtitle_providers.0.url"},
		{"too long", bad("https://subs.example.com/" + strings.Repeat("a", 3000) + "/manifest.json"), "subtitle_providers.0.url"},
		{"fragment", bad("https://subs.example.com/manifest.json#x"), "subtitle_providers.0.url"},
		{"empty url", bad(""), "subtitle_providers.0.url"},
		{"no name", []config.SubtitleProvider{{URL: ok.URL}}, "subtitle_providers.0.name"},
		{"control char name", []config.SubtitleProvider{{Name: "A\x00", URL: ok.URL}}, "subtitle_providers.0.name"},
		{"duplicate url", []config.SubtitleProvider{ok, {Name: "B", URL: ok.URL}}, "subtitle_providers.1.url"},
		{"duplicate name", []config.SubtitleProvider{ok, {Name: "a", URL: "https://other.example.com/manifest.json"}}, "subtitle_providers.1.name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateProviders(tc.in)
			if tc.key == "" {
				if len(errs) != 0 {
					t.Fatalf("unexpected errors: %v", errs)
				}
				return
			}
			if errs[tc.key] == "" {
				t.Fatalf("want an error at %s, got %v", tc.key, errs)
			}
			for _, msg := range errs {
				if strings.Contains(msg, secret) || strings.Contains(msg, "example.com") {
					t.Fatalf("validation message echoes the URL: %q", msg)
				}
			}
		})
	}
}

func TestValidateProvidersMaximum(t *testing.T) {
	var five, six []config.SubtitleProvider
	for i := range 6 {
		p := config.SubtitleProvider{Name: fmt.Sprintf("P%d", i), URL: fmt.Sprintf("https://p%d.example.com/manifest.json", i)}
		if i < 5 {
			five = append(five, p)
		}
		six = append(six, p)
	}
	if errs := ValidateProviders(five); len(errs) != 0 {
		t.Fatalf("five providers rejected: %v", errs)
	}
	if ValidateProviders(six)["subtitle_providers"] == "" {
		t.Fatal("six providers accepted")
	}
}

func TestSafeSubtitleURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://cdn.example.org/a.srt?x=1#f":                        true,
		"https://cdn.example.org:8443/a.srt":                         true,
		"https://cdn.example.org:443/a.srt":                          true,
		"https://cdn.example.org:65536/a.srt":                        false,
		"https://cdn.example.org:0/a.srt":                            false,
		"https://cdn.example.org:99999999999/a.srt":                  false,
		"https://cdn.example.org:/a.srt":                             false,
		"http://cdn.example.org/a.srt":                               false,
		"https://user:pw@cdn.example.org/a":                          false,
		"https:///a.srt":                                             false,
		"https:/file.srt":                                            false,
		"https://:443/a.srt":                                         false,
		"https://:8443/a.srt":                                        false,
		"https://[::1]/a.srt":                                        true,
		"https://nas/a.srt":                                          true,
		"https://cdn.local./a.srt":                                   true, // a self-hosted file is the player's to reach
		"https://192.168.1.5:8443/a.srt":                             true,
		"https://[2001:db8::1]/a.srt":                                true,
		"https://" + strings.Repeat("a", 254) + ".example.org/a.srt": false,
		"javascript:alert(1)":                                        false,
		"https://cdn.example.org/a%zz.srt":                           false,
		"https://cdn.example.org/a.srt?t=%zz":                        false,
		"https://cdn.example.org/a\x00.srt":                          false,
		"https://cdn.example.org/" + strings.Repeat("a", 2048):       false,
		"": false,
	} {
		if got := safeSubtitleURL(raw); got != want {
			t.Errorf("safeSubtitleURL(%.60q) = %v, want %v", raw, got, want)
		}
	}
}

func TestResourceURLKeepsConfigurationAndEncodesExtras(t *testing.T) {
	p, ok := newProvider(config.SubtitleProvider{Name: "A", URL: "https://subs.example.com/en/x=a%2Fb/manifest.json?key=abc&x=1"})
	if !ok {
		t.Fatal("provider rejected")
	}
	extras := encodeExtras(Request{VideoHash: "8E245D9679D31E12", VideoSize: "1234", Filename: "A Movie & Co/2020=x+y.mkv"})
	got := p.resourceURL(Request{Type: "series", ID: "tt0903747:1:1"}, extras)
	want := "https://subs.example.com/en/x=a%2Fb/subtitles/series/tt0903747:1:1/" +
		"videoHash=8e245d9679d31e12&videoSize=1234&filename=A%20Movie%20%26%20Co%2F2020%3Dx%2By.mkv.json?key=abc&x=1"
	if got != want {
		t.Fatalf("resource URL\n got  %s\n want %s", got, want)
	}
	if plain := p.resourceURL(Request{Type: "movie", ID: "tt1"}, ""); plain != "https://subs.example.com/en/x=a%2Fb/subtitles/movie/tt1.json?key=abc&x=1" {
		t.Fatalf("no-extras URL = %s", plain)
	}
	// F8: validation and construction agree on the suffix, so an encoded suffix
	// is rejected rather than half-trimmed into a wrong request URL.
	if _, ok := newProvider(config.SubtitleProvider{Name: "A", URL: "https://subs.example.com/x=1/manifest%2Ejson?k=v"}); ok {
		t.Fatal("encoded manifest suffix accepted")
	}
}

func TestEncodeExtrasDropsInvalidValues(t *testing.T) {
	cases := map[string]Request{
		"":                           {VideoHash: "zz", VideoSize: "-5", Filename: "bad\nname"},
		"videoSize=10":               {VideoHash: "short", VideoSize: "10", Filename: strings.Repeat("x", 256)},
		"videoHash=00000000000000ff": {VideoHash: "00000000000000FF", VideoSize: "0"},
	}
	for want, req := range cases {
		if got := encodeExtras(req); got != want {
			t.Errorf("encodeExtras(%+v) = %q, want %q", req, got, want)
		}
	}
}

// F8: the Stremio manifest rules.
func TestManifestSelection(t *testing.T) {
	cases := []struct {
		name, body, typ, id string
		want                bool
	}{
		{"string resource", stringManifest, "movie", "tt1", true},
		{"string: wrong type", stringManifest, "anime", "tt1", false},
		{"string: wrong prefix", stringManifest, "movie", "kitsu:1:1", false},
		{"string: no prefixes means any id", `{"resources":["subtitles"],"types":["movie"]}`, "movie", "tmdb:1", true},
		{"string: no manifest types matches nothing", `{"resources":["subtitles"],"idPrefixes":["tt"]}`, "movie", "tt1", false},
		{"object with own types and prefixes", `{"resources":[{"name":"subtitles","types":["anime"],"idPrefixes":["kitsu"]}],"types":["movie"],"idPrefixes":["tt"]}`, "anime", "kitsu:1:1", true},
		{"object: manifest scope does not apply", `{"resources":[{"name":"subtitles","types":["anime"],"idPrefixes":["kitsu"]}],"types":["movie"],"idPrefixes":["tt"]}`, "movie", "tt1", false},
		{"object: omitted prefixes match every id", `{"resources":[{"name":"subtitles","types":["movie"]}],"types":["movie"],"idPrefixes":["tt"]}`, "movie", "tmdb:603", true},
		{"object: TMDB episode without inherited restriction", `{"resources":[{"name":"subtitles","types":["series"]}],"types":["series"],"idPrefixes":["tt"]}`, "series", "tmdb:1399:1:2", true},
		{"object: no types matches nothing", `{"resources":[{"name":"subtitles"}],"types":["series"],"idPrefixes":["tt"]}`, "series", "tt1:1:1", false},
		{"mixed manifest", `{"resources":["stream",{"name":"subtitles","types":["anime"]},"subtitles"],"types":["movie"],"idPrefixes":["tt"]}`, "movie", "tt1", true},
		{"mixed manifest: object part", `{"resources":["stream",{"name":"subtitles","types":["anime"]},"subtitles"],"types":["movie"],"idPrefixes":["tt"]}`, "anime", "kitsu:1", true},
		{"mixed manifest: neither", `{"resources":["stream",{"name":"subtitles","types":["anime"]},"subtitles"],"types":["movie"],"idPrefixes":["tt"]}`, "series", "tt1:1:1", false},
		{"no subtitles resource", `{"resources":["stream",{"name":"meta"}],"types":["movie"]}`, "movie", "tt1", false},
		{"explicitly no resources", `{"resources":[],"types":["movie"]}`, "movie", "tt1", false},
		{"unusual type vocabulary", `{"resources":["subtitles"],"types":["movie","series","subtitles"],"idPrefixes":["tt","kitsu"]}`, "movie", "tt1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := parseManifest(strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if got := m.supports(tc.typ, tc.id); got != tc.want {
				t.Fatalf("supports(%s, %s) = %v, want %v", tc.typ, tc.id, got, tc.want)
			}
		})
	}
}

func TestLookupBuildsRequestsAndSendsNothingFromTheClient(t *testing.T) {
	st := newStub(t, serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
	svc := st.service()
	subs := svc.Lookup(t.Context(), oneProv("subs.example.com"), nil,
		Request{Type: "series", ID: "tt0903747:1:2", VideoHash: "8e245d9679d31e12", VideoSize: "999", Filename: "x.mkv"})
	if len(subs) != 1 {
		t.Fatalf("subs = %v", subs)
	}
	var resource *http.Request
	for _, r := range st.requests() {
		for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-For", "X-Real-Ip", "Referer"} {
			if r.Header.Get(h) != "" {
				t.Errorf("request carried %s", h)
			}
		}
		if strings.Contains(r.URL.Path, "/subtitles/") {
			resource = r
		}
	}
	if resource == nil {
		t.Fatal("no subtitle request reached the provider")
	}
	if resource.URL.EscapedPath() != "/apikey="+secret+"/subtitles/series/tt0903747:1:2/videoHash=8e245d9679d31e12&videoSize=999&filename=x.mkv.json" ||
		resource.URL.RawQuery != "lang=en" {
		t.Fatalf("provider saw %s?%s", resource.URL.EscapedPath(), resource.URL.RawQuery)
	}
	if resource.Host != "subs.example.com" {
		t.Fatalf("Host = %q", resource.Host)
	}
}

func TestLookupFiltersAndAggregates(t *testing.T) {
	good := "https://cdn.example.org/a.srt"
	body := list(
		`{"id":"1","url":"`+good+`","lang":"pob","label":"Brazil","SubEncoding":"UTF-8","m":"i","extra":{"x":1}}`,
		sub("2", "http://cdn.example.org/plain.srt", "eng"),             // not https
		sub("3", "https://10.0.0.5/x.srt", "eng"),                       // self-hosted: the player reaches it, or does not
		sub("4", "https://user:pw@cdn.example.org/x.srt", "eng"),        // userinfo
		sub("5", "https://localhost/x.srt", "eng"),                      // self-hosted local name
		sub("5b", "https://printer.local./x.srt", "eng"),                // self-hosted absolute local name
		sub("6", "javascript:alert(1)", "eng"),                          // scheme
		sub("8", "https://cdn.example.org/noLang.srt", ""),              // missing lang
		sub("", "https://cdn.example.org/noID.srt", "eng"),              // missing id
		`{"id":9,"url":"https://cdn.example.org/numID.srt","lang":"x"}`, // wrong type
		`"not an object"`,
		sub("1", "https://cdn.example.org/dupID.srt", "fre"), // same provider id as the first
		sub("11", good, "eng"),                               // same URL as the first
	)
	other := list(sub("1", "https://cdn.example.org/b.srt", "spa"), sub("12", good, "eng"))
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifest.json"):
			_, _ = w.Write([]byte(stringManifest))
		case r.Host == "a.example.com":
			_, _ = w.Write([]byte(body))
		default:
			_, _ = w.Write([]byte(other))
		}
	})
	svc := st.service()
	subs := svc.Lookup(t.Context(), []config.SubtitleProvider{prov("A", "a.example.com"), prov("B", "b.example.com")}, nil, movie("tt1"))

	byURL := map[string]Subtitle{}
	ids := map[string]bool{}
	for _, s := range subs {
		if ids[s.ID] || byURL[s.URL].URL != "" {
			t.Fatalf("duplicate in %v", subs)
		}
		ids[s.ID] = true
		byURL[s.URL] = s
	}
	if len(subs) != 6 {
		t.Fatalf("want 6 subtitles (good, same-id-other-url, other provider, three self-hosted), got %d: %v", len(subs), subs)
	}
	for _, selfHosted := range []string{"https://10.0.0.5/x.srt", "https://localhost/x.srt", "https://printer.local./x.srt"} {
		if byURL[selfHosted].URL == "" {
			t.Errorf("a valid self-hosted subtitle URL was dropped: %s", selfHosted)
		}
	}
	if s := byURL[good]; s.Lang != "pob" || s.ID != localID(good) {
		t.Fatalf("language or derived id wrong: %+v", s)
	}
	for _, s := range subs {
		if strings.Contains(s.ID, ":") {
			t.Fatalf("provider id exposed: %+v", s)
		}
	}
}

// F13: ids are derived from the validated URL, so they are unique however many
// entries share a provider id, and do not depend on provider order or position.
func TestLocalIDsAreDeterministic(t *testing.T) {
	var entries []string
	for i := range maxPerProvider {
		entries = append(entries, sub("same-provider-id", fmt.Sprintf("https://cdn.example.org/%d.srt", i), "eng"))
	}
	st := newStub(t, serve(stringManifest, list(entries...)))
	first := st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
	again := st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
	if len(first) != maxPerProvider || len(again) != maxPerProvider {
		t.Fatalf("got %d and %d subtitles", len(first), len(again))
	}
	seen := map[string]bool{}
	for i, s := range first {
		if seen[s.ID] || s.ID != again[i].ID || len(s.ID) != 32 {
			t.Fatalf("id %q (entry %d) is duplicated or unstable", s.ID, i)
		}
		seen[s.ID] = true
	}

	st2 := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(stringManifest))
			return
		}
		_, _ = w.Write([]byte(list(sub("1", "https://cdn.example.org/"+r.Host+".srt", "eng"))))
	})
	a, b := prov("A", "a.example.com"), prov("B", "b.example.com")
	ab := st2.service().Lookup(t.Context(), []config.SubtitleProvider{a, b}, nil, movie("tt1"))
	ba := st2.service().Lookup(t.Context(), []config.SubtitleProvider{b, a}, nil, movie("tt1"))
	if len(ab) != 2 || len(ba) != 2 || ab[0].ID != ba[1].ID || ab[1].ID != ba[0].ID || ab[0].ID == ab[1].ID {
		t.Fatalf("ids changed with provider order: %v vs %v", ab, ba)
	}
}

func TestLookupFailureIsolation(t *testing.T) {
	good := list(sub("1", "https://cdn.example.org/ok.srt", "eng"))
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(stringManifest))
			return
		}
		switch r.Host {
		case "500.example.com":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "html.example.com":
			_, _ = w.Write([]byte("<html>404</html>"))
		case "slow.example.com":
			<-r.Context().Done()
		case "big.example.com":
			_, _ = w.Write([]byte(`{"subtitles":[],"pad":"` + strings.Repeat("x", maxBody) + `"}`))
		default:
			_, _ = w.Write([]byte(good))
		}
	})
	svc := st.service()
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	providers := []config.SubtitleProvider{
		prov("Five", "500.example.com"), prov("Html", "html.example.com"), prov("Slow", "slow.example.com"),
		prov("Big", "big.example.com"), prov("Good", "good.example.com"),
	}
	start := time.Now()
	subs := svc.Lookup(ctx, providers, nil, movie("tt1"))
	if len(subs) != 1 || subs[0].URL != "https://cdn.example.org/ok.srt" {
		t.Fatalf("partial results lost: %v", subs)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("a slow provider held the lookup past the caller's deadline")
	}

	// Every provider failing is a valid, empty answer.
	all := svc.Lookup(t.Context(), providers[:2], nil, Request{Type: "movie", ID: "tt2"})
	if all == nil || len(all) != 0 {
		t.Fatalf("all-failed lookup = %#v, want empty non-nil", all)
	}
}

func TestLookupHonorsCancellationAndBadRequests(t *testing.T) {
	st := newStub(t, serve(stringManifest, list()))
	svc := st.service()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if subs := svc.Lookup(ctx, oneProv("a.example.com"), nil, movie("tt1")); len(subs) != 0 {
		t.Fatalf("canceled lookup returned %v", subs)
	}
	for _, req := range []Request{{Type: "Movie!", ID: "tt1"}, {Type: "movie", ID: "tt1/../x"}, {Type: "movie", ID: ""}, {Type: "movie", ID: strings.Repeat("t", 65)}} {
		if subs := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, req); len(subs) != 0 {
			t.Fatalf("%+v returned %v", req, subs)
		}
	}
	if n := len(st.requests()); n != 0 {
		t.Fatalf("%d provider requests for canceled or malformed lookups", n)
	}
}

func TestLookupSkipsProvidersThatDoNotCoverTheTitle(t *testing.T) {
	st := newStub(t, serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
	svc := st.service()
	if subs := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, Request{Type: "anime", ID: "kitsu:1:1"}); len(subs) != 0 {
		t.Fatalf("got %v", subs)
	}
	if st.resourceCalls() != 0 {
		t.Fatal("a provider that does not declare the type or id prefix was queried")
	}
}

// F2: redirects stay on the origin that was asked, carry no Referer and no userinfo.
func TestRedirectPolicy(t *testing.T) {
	var mu sync.Mutex
	referers := map[string]string{}
	handler := func(redirect func(r *http.Request) string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			referers[r.Host+r.URL.Path] = r.Header.Get("Referer")
			mu.Unlock()
			if target := redirect(r); target != "" {
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/manifest.json") {
				_, _ = w.Write([]byte(stringManifest))
				return
			}
			_, _ = w.Write([]byte(list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
		}
	}
	isResource := func(r *http.Request) bool {
		return r.Host == "a.example.com" && strings.Contains(r.URL.Path, "/subtitles/")
	}
	cases := []struct {
		name     string
		redirect func(r *http.Request) string
		want     int
	}{
		{"cross-origin manifest redirect", func(r *http.Request) string {
			if r.Host == "a.example.com" && strings.HasSuffix(r.URL.Path, "/manifest.json") {
				return "https://b.example.com" + r.URL.Path
			}
			return ""
		}, 0},
		{"cross-origin lookup redirect", func(r *http.Request) string {
			if isResource(r) {
				return "https://b.example.com" + r.URL.Path
			}
			return ""
		}, 0},
		{"same host other port", func(r *http.Request) string {
			if isResource(r) {
				return "https://a.example.com:8443" + r.URL.Path
			}
			return ""
		}, 0},
		{"userinfo", func(r *http.Request) string {
			if isResource(r) {
				return "https://u:p@a.example.com/other"
			}
			return ""
		}, 0},
		{"http downgrade", func(r *http.Request) string {
			if isResource(r) {
				return "http://a.example.com/other"
			}
			return ""
		}, 0},
		{"same-origin redirect is followed", func(r *http.Request) string {
			if strings.Contains(r.URL.Path, "/subtitles/") && !strings.HasSuffix(r.URL.Path, "/moved.json") {
				return "/moved.json"
			}
			if strings.HasSuffix(r.URL.Path, "/manifest.json") && !strings.HasPrefix(r.URL.Path, "/m2/") {
				return "/m2" + r.URL.Path
			}
			return ""
		}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newStub(t, handler(tc.redirect))
			subs := st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
			if len(subs) != tc.want {
				t.Fatalf("got %d subtitles, want %d", len(subs), tc.want)
			}
			if st.hits("b.example.com") != 0 {
				t.Fatal("a second origin was contacted")
			}
			mu.Lock()
			defer mu.Unlock()
			for k, v := range referers {
				if v != "" {
					t.Errorf("%s received Referer %q", k, v)
				}
			}
		})
	}
	// Hop count: three redirects are followed, a fourth is not.
	for hops, want := range map[int]int{3: 1, 4: 0} {
		st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/manifest.json") {
				_, _ = w.Write([]byte(stringManifest))
				return
			}
			if n := strings.Count(r.URL.Path, "/hop"); n < hops {
				http.Redirect(w, r, r.URL.Path[:strings.Index(r.URL.Path, "/subtitles/")]+"/subtitles/movie/tt1"+strings.Repeat("/hop", n+1)+".json", http.StatusFound)
				return
			}
			_, _ = w.Write([]byte(list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
		})
		if got := len(st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))); got != want {
			t.Errorf("%d redirects: %d subtitles, want %d", hops, got, want)
		}
	}
}

// F2: the copy must not alter the client it was made from.
func TestConfineDoesNotMutateTheSharedClient(t *testing.T) {
	base := &http.Client{}
	confined := confine(base)
	if base.CheckRedirect != nil || confined.CheckRedirect == nil {
		t.Fatal("confine changed the shared client or did not restrict the copy")
	}
}

// F11
func TestRetryAfter(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name, v string
		want    time.Duration
	}{
		{"seconds", "30", 30 * time.Second},
		{"padded", " 45 ", 45 * time.Second},
		{"http date", at.Add(10 * time.Minute).Format(http.TimeFormat), 10 * time.Minute},
		{"http date beyond the cap", at.Add(48 * time.Hour).Format(http.TimeFormat), backoffMax},
		{"http date in the past", at.Add(-time.Hour).Format(http.TimeFormat), time.Second},
		{"zero", "0", time.Second},
		{"negative", "-5", backoffFloor},
		{"negative huge", "-99999999999999999999", backoffFloor},
		{"huge", "99999999999999999999", backoffMax},
		{"huge with a plus", "+99999999999999999999", backoffMax},
		{"huge then junk", "999999999999999999999x", backoffFloor},
		{"max int64", "9223372036854775807", backoffMax},
		{"over the cap", "100000", backoffMax},
		{"invalid", "soon", backoffFloor},
		{"missing", "", backoffFloor},
		{"float", "1.5", backoffFloor},
	}
	for _, tc := range cases {
		if got := retryAfter(tc.v, at); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBackoffExpiryAndBoundedState(t *testing.T) {
	clock := fakeNow(t)
	var s Service
	s.backOff("short", "5")
	if !s.blocked("short") {
		t.Fatal("not blocked after a 429")
	}
	*clock = clock.Add(6 * time.Second)
	if s.blocked("short") || len(s.backoff) != 0 {
		t.Fatal("expired backoff kept")
	}

	// A full table drops the entry closest to expiry and keeps every other provider's backoff.
	for i := range backoffSlots {
		s.backOff(fmt.Sprint("p", i), fmt.Sprint(100+i))
	}
	s.backOff("new", "900")
	if len(s.backoff) != backoffSlots {
		t.Fatalf("state grew to %d", len(s.backoff))
	}
	if s.blocked("p0") {
		t.Fatal("the entry closest to expiry should have been evicted")
	}
	for i := 1; i < backoffSlots; i++ {
		if !s.blocked(fmt.Sprint("p", i)) {
			t.Fatalf("active backoff for p%d was discarded", i)
		}
	}
	if !s.blocked("new") {
		t.Fatal("new backoff missing")
	}
	// Expired entries go before any active one is evicted.
	*clock = clock.Add(105 * time.Second) // p0..p4 have expired
	s.backOff("later", "900")
	if !s.blocked("p19") || !s.blocked("new") || !s.blocked("later") {
		t.Fatal("active entries lost while expired ones were available")
	}
}

// A request queued behind the outbound limit re-checks the backoff when it gets its slot.
func TestQueuedRequestRechecksBackoff(t *testing.T) {
	st := newStub(t, serve(stringManifest, list()))
	svc := st.service()
	svc.semOnce.Do(func() { svc.sem = make(chan struct{}, maxInFlight) })
	for range maxInFlight {
		svc.sem <- struct{}{}
	}
	p, _ := newProvider(prov("A", "a.example.com"))
	done := make(chan error, 1)
	// get has no check before it queues for the outbound slot, so however late this
	// goroutine runs, the only backoff check it can reach is the one after the slot
	// is won, and the slots stay taken until the backoff is installed.
	go func() {
		done <- svc.get(t.Context(), p, p.manifest.String(), maxManifest, func(io.Reader) error { return nil })
	}()
	svc.backOff(p.key, "60") // another lookup got a 429 while this one queued
	for range maxInFlight {
		<-svc.sem
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "backing off") {
		t.Fatalf("the queued lookup went ahead during the backoff: %v", err)
	}
	if n := len(st.requests()); n != 0 {
		t.Fatalf("%d requests sent during a backoff", n)
	}
}

func TestRateLimitBacksOff(t *testing.T) {
	var limited atomic.Bool
	limited.Store(true)
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(stringManifest))
			return
		}
		if limited.Load() {
			w.Header().Set("Retry-After", "120")
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
	})
	svc := st.service()
	svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
	limited.Store(false)
	if subs := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt2")); len(subs) != 0 {
		t.Fatalf("provider queried during back-off: %v", subs)
	}
	if n := st.resourceCalls(); n != 1 {
		t.Fatalf("resource calls = %d, want 1", n)
	}
}

func TestOutboundConcurrencyIsBounded(t *testing.T) {
	var inFlight, peak atomic.Int32
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(stringManifest))
			return
		}
		n := inFlight.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		_, _ = w.Write([]byte(list()))
	})
	svc := st.service()
	var providers []config.SubtitleProvider
	for i := range MaxProviders {
		providers = append(providers, prov(fmt.Sprint("P", i), fmt.Sprintf("p%d.example.com", i)))
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() { svc.Lookup(t.Context(), providers, nil, movie(fmt.Sprintf("tt%d", i))) })
	}
	wg.Wait()
	if p := peak.Load(); p > maxInFlight {
		t.Fatalf("peak concurrent provider requests = %d, bound is %d", p, maxInFlight)
	}
}

// F7: admission bounds active and waiting lookups, honours cancellation and recovers.
func TestAdmit(t *testing.T) {
	var s Service
	var releases []func()
	for range maxActive {
		rel, err := s.Admit(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, rel)
	}

	// Waiters queue up to the bound; a canceled one leaves without taking capacity.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Every wait is bounded, so a regression names the transition it broke.
	waitQueued := func(n int32, what string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); s.waiting.Load() != n; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d queued, want %d", what, s.waiting.Load(), n)
			}
		}
	}
	receive := func(ch <-chan error, what string) error {
		t.Helper()
		select {
		case err := <-ch:
			return err
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out", what)
			return nil
		}
	}
	errs := make(chan error, maxWaiting)
	for range maxWaiting {
		go func() { _, err := s.Admit(ctx); errs <- err }()
	}
	waitQueued(maxWaiting, "filling the queue")
	start := time.Now()
	probe, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if _, err := s.Admit(probe); !errors.Is(err, ErrBusy) || time.Since(start) > time.Second {
		t.Fatalf("beyond the queue: %v after %v, want an immediate ErrBusy", err, time.Since(start))
	}
	cancel()
	for range maxWaiting {
		if err := receive(errs, "canceling the queue"); !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter was admitted or failed oddly: %v", err)
		}
	}
	if s.waiting.Load() != 0 || len(s.admit) != maxActive {
		t.Fatalf("waiting=%d active=%d after cancellation", s.waiting.Load(), len(s.admit))
	}

	// A released slot goes to a waiter, and everything recovers.
	got := make(chan error, 1)
	last, stopLast := context.WithCancel(t.Context())
	defer stopLast()
	go func() {
		rel, err := s.Admit(last)
		if err == nil {
			rel() // before the test is told, so its capacity count cannot see this slot
		}
		got <- err
	}()
	waitQueued(1, "queueing behind a full house")
	releases[0]()
	if err := receive(got, "admitting after a release"); err != nil {
		t.Fatalf("waiter not admitted after a release: %v", err)
	}
	for _, rel := range releases[1:] {
		rel()
	}
	if len(s.admit) != 0 || s.waiting.Load() != 0 {
		t.Fatalf("capacity leaked: active=%d waiting=%d", len(s.admit), s.waiting.Load())
	}
	for range maxActive {
		if _, err := s.Admit(t.Context()); err != nil {
			t.Fatalf("capacity did not recover: %v", err)
		}
	}
}

func TestPublicOnlyAndErrorsCarryNoURL(t *testing.T) {
	// The real guarded client: a local server must be unreachable, and the
	// resulting error must not repeat the URL (and the key in its path).
	local := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) }))
	defer local.Close()
	svc := &Service{}
	p, _ := newProvider(prov("A", "a.example.com"))
	err := svc.get(t.Context(), p, local.URL+"/apikey="+secret+"/manifest.json", maxManifest, func(io.Reader) error { return nil })
	if err == nil {
		t.Fatal("a loopback provider was reachable")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), local.URL) {
		t.Fatalf("error leaks the URL: %v", err)
	}
	if !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("expected the dial guard to refuse, got %v", err)
	}
}

// A self-hosted provider is reached only through the operator's existing
// catalog_source_networks allowlist, read for each request: a listed network is
// dialled (the stub's self-signed certificate is then refused, which is how this
// test tells "reached" from "refused at dial"), an unlisted one is not, and a
// malformed list opens nothing.
func TestSelfHostedProvidersFollowTheNetworkAllowlist(t *testing.T) {
	local := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) }))
	defer local.Close()
	allowed := func(networks ...string) []*net.IPNet {
		return (&config.Config{CatalogSourceNetworks: networks}).CatalogSourceAllowedNetworks()
	}
	reach := func(nets []*net.IPNet) string {
		p, _ := newProvider(prov("A", "a.example.com"))
		p.allowPrivate = nets
		err := (&Service{}).get(t.Context(), p, local.URL+"/apikey="+secret+"/manifest.json", maxManifest, func(io.Reader) error { return nil })
		if err == nil {
			t.Fatal("the stub's certificate was trusted")
		}
		return err.Error()
	}
	const refused, reached = "not a public address", "TLS failure"
	// In order, on one service: each request sees the list it was given, so an edit applies at once and a retraction too.
	for _, tc := range []struct {
		name string
		nets []*net.IPNet
		want string
	}{
		{"no allowlist", allowed(), refused},
		{"the network is added", allowed("127.0.0.0/8"), reached},
		{"it is replaced by another", allowed("10.0.0.0/8"), refused},
		{"it is added back", allowed("127.0.0.0/8"), reached},
		{"the list becomes malformed", allowed("not-a-network"), refused},
		{"a good entry beside a bad one", allowed("127.0.0.0/8", "not-a-network"), refused},
	} {
		if got := reach(tc.nets); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
}

func TestSanitizeStripsURLs(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "https://x.example.com/" + secret, Err: errors.New("boom " + secret)}
	if got := sanitize(err); strings.Contains(got.Error(), secret) {
		t.Fatalf("sanitize kept the URL: %v", got)
	}
}

// B4: a diagnostic is a fixed category and nothing else: the standard library's
// text carries the host name that was looked up, a part of the configuration.
func TestSanitizeReportsFixedCategories(t *testing.T) {
	const token = "tokenhost-9f3a7c"
	dns := &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Name: token + ".example.com", Err: "no such host", IsNotFound: true}}
	wrap := func(err error) error {
		return &url.Error{Op: "Get", URL: "https://" + token + ".example.com/" + secret + "/manifest.json", Err: err}
	}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"DNS failure":            {wrap(dns), "DNS lookup failed"},
		"DNS timeout":            {wrap(&net.OpError{Op: "dial", Err: &net.DNSError{Name: token, Err: "i/o timeout", IsTimeout: true}}), "timed out"},
		"refused connection":     {wrap(&net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(203, 0, 113, 5), Port: 443}, Err: errors.New("connection refused " + token)}), "connection failed"},
		"deadline":               {wrap(context.DeadlineExceeded), "timed out"},
		"cancellation":           {wrap(context.Canceled), "canceled"},
		"certificate for a name": {wrap(&tls.CertificateVerificationError{Err: x509.HostnameError{Host: token + ".example.com", Certificate: &x509.Certificate{}}}), "TLS failure"},
		"unknown authority":      {wrap(x509.UnknownAuthorityError{}), "TLS failure"},
		"not TLS":                {wrap(tls.RecordHeaderError{Msg: token}), "TLS failure"},
		"redirect refused":       {wrap(errRedirect), errRedirect.Error()},
		"anything else":          {errors.New("odd " + token + secret), "request failed"},
		"oversized body":         {errors.Join(errors.New(token), errTooLarge), errTooLarge.Error()},
		"malformed body":         {errors.Join(errors.New(token), errBadResponse), errBadResponse.Error()},
		"a body that failed":     {&net.OpError{Op: "read", Net: "tcp", Err: errors.New("reset by " + token)}, "connection failed"},
	} {
		got := sanitize(tc.err)
		if got == nil || got.Error() != tc.want {
			t.Errorf("%s: sanitize = %v, want %q", name, got, tc.want)
		}
	}
	if sanitize(nil) != nil {
		t.Error("sanitize(nil) must be nil")
	}
}

// B4: a failed lookup logs a category: no host name, path or query of the
// configured URL reaches the log, whatever the transport reported.
func TestLookupLogsOnlyAFailureCategory(t *testing.T) {
	logger.Init("DEBUG")
	t.Cleanup(func() { logger.SetLevel("INFO") })
	const host = "tokenhost-9f3a7c.example.com"
	svc := &Service{HTTPClient: func() *http.Client {
		return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Name: host, Err: "no such host", IsNotFound: true}}
		})}
	}}
	svc.Lookup(t.Context(), []config.SubtitleProvider{{Name: "Hosty", URL: "https://" + host + "/apikey=" + secret + "/manifest.json?token=" + secret}}, nil, movie("tt1"))
	var saw bool
	for _, line := range logger.GetHistory() {
		for _, leak := range []string{host, "tokenhost", secret, "/manifest.json", "apikey"} {
			if strings.Contains(line, leak) {
				t.Fatalf("log line carries %q: %s", leak, line)
			}
		}
		saw = saw || strings.Contains(line, "Hosty") && strings.Contains(line, "DNS lookup failed")
	}
	if !saw {
		t.Fatalf("the failure was not logged with the provider's name and a category: %v", logger.GetHistory())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// F1: any configuration shape a provider uses is accepted, and what we send is
// exactly what the administrator configured.
func TestOpaqueConfigurationIsPreserved(t *testing.T) {
	for name, cfgPath := range map[string]string{
		"opaque token":   "/Ab3dEf9GhIjKlMnOpQr",
		"padded base64":  "/eyJhcGlLZXkiOiJhYmMifQ==",
		"encoded JSON":   "/%7B%22apiKey%22%3A%22abc%22%2C%22l%22%3A%5B%22en%22%5D%7D",
		"several tokens": "/Zm9v/YmFy/lang=eng",
	} {
		t.Run(name, func(t *testing.T) {
			st := newStub(t, serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
			cfg := []config.SubtitleProvider{{Name: "A", URL: "https://a.example.com" + cfgPath + "/manifest.json?x=1"}}
			if subs := st.service().Lookup(t.Context(), cfg, nil, movie("tt1")); len(subs) != 1 {
				t.Fatalf("got %v", subs)
			}
			for _, r := range st.requests() {
				if !strings.HasPrefix(r.URL.EscapedPath(), cfgPath+"/") || r.URL.RawQuery != "x=1" {
					t.Fatalf("provider saw %s?%s, want the configured path %s and query", r.URL.EscapedPath(), r.URL.RawQuery, cfgPath)
				}
			}
		})
	}
}

// F1: nothing in logs or errors carries the provider URL or its configuration.
func TestLookupLogsCarryNoConfiguration(t *testing.T) {
	logger.Init("DEBUG")
	t.Cleanup(func() { logger.SetLevel("INFO") })
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom "+secret, http.StatusInternalServerError)
	})
	svc := st.service()
	bad := config.SubtitleProvider{Name: "Bad", URL: "http://a.example.com/" + secret + "/manifest.json"} // skipped: not https
	svc.Lookup(t.Context(), []config.SubtitleProvider{prov("A", "a.example.com"), bad}, nil, movie("tt1"))
	for _, line := range logger.GetHistory() {
		if strings.Contains(line, secret) {
			t.Fatalf("log line carries the configuration: %s", line)
		}
	}
}

// F4: nothing a provider answered is reused, whatever it allows.
func TestEveryLookupAsksTheProviderAgain(t *testing.T) {
	var version atomic.Int32
	version.Store(1)
	var failing atomic.Bool
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600, s-maxage=3600")
		w.Header().Set("Age", "0")
		if failing.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(stringManifest))
			return
		}
		_, _ = w.Write([]byte(list(sub("1", fmt.Sprintf("https://cdn.example.org/v%d.srt", version.Load()), "eng"))))
	})
	svc := st.service()
	lookup := func() []Subtitle { return svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1")) }

	for range 3 {
		if got := lookup(); len(got) != 1 || got[0].URL != "https://cdn.example.org/v1.srt" {
			t.Fatalf("got %v", got)
		}
	}
	if st.manifestCalls() != 3 || st.resourceCalls() != 3 {
		t.Fatalf("manifest %d, resource %d calls for 3 lookups; want 3 each", st.manifestCalls(), st.resourceCalls())
	}

	// A changed answer is visible at once.
	version.Store(2)
	if got := lookup(); len(got) != 1 || got[0].URL != "https://cdn.example.org/v2.srt" {
		t.Fatalf("changed provider answer not visible: %v", got)
	}

	// A failure is not remembered; a healthy answer follows immediately.
	failing.Store(true)
	if got := lookup(); len(got) != 0 {
		t.Fatalf("failing provider returned %v", got)
	}
	failing.Store(false)
	if got := lookup(); len(got) != 1 {
		t.Fatalf("recovery: %v", got)
	}

	// Removing and re-adding a provider cannot bring back an older answer.
	if got := svc.Lookup(t.Context(), nil, nil, movie("tt1")); len(got) != 0 {
		t.Fatalf("no providers returned %v", got)
	}
	version.Store(3)
	if got := lookup(); len(got) != 1 || got[0].URL != "https://cdn.example.org/v3.srt" {
		t.Fatalf("re-added provider served %v", got)
	}
}

// F4: the service keeps no response state: its fields are the admission and
// outbound limits and the backoff table, nothing else.
func TestServiceKeepsOnlyOperationalState(t *testing.T) {
	want := map[string]bool{"HTTPClient": true, "sem": true, "semOnce": true, "admit": true, "admitOnce": true, "waiting": true, "mu": true, "backoff": true}
	typ := reflect.TypeFor[Service]()
	for i := range typ.NumField() {
		if !want[typ.Field(i).Name] {
			t.Errorf("unexpected Service field %s", typ.Field(i).Name)
		}
	}
	var svc Service
	st := newStub(t, serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
	svc.HTTPClient = st.client
	svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
	if len(svc.backoff) != 0 {
		t.Fatalf("a successful lookup left state behind: %v", svc.backoff)
	}
}

// F9/F6: both documents must be one complete JSON object.
func TestResponseEnvelopes(t *testing.T) {
	entry := sub("1", "https://cdn.example.org/1.srt", "eng")
	good := list(entry)
	pad := func(limit int) string { return strings.Repeat(" ", limit) }
	cases := []struct {
		name, manifest, body string
		ok                   bool
	}{
		{"valid", stringManifest, good, true},
		{"explicit empty arrays", `{"resources":[],"types":[]}`, `{"subtitles":[]}`, true},
		{"unknown fields", `{"resources":["subtitles"],"types":["movie"],"x":{"y":[1,2]},"z":null}`, `{"extra":{"a":[1]},"subtitles":[` + entry + `],"cacheMaxAge":3600,"n":null}`, true},
		{"trailing whitespace", stringManifest + " \n", good + "\n\n", true},
		{"garbage after", stringManifest + " garbage", good + " garbage", false},
		{"another value after", stringManifest + ` {"resources":[]}`, good + ` {"subtitles":[]}`, false},
		{"a second array after", stringManifest + ` []`, good + ` []`, false},
		{"tail beyond the limit", stringManifest + pad(maxManifest), good + pad(maxBody), false},
		{"tail exactly at the limit", stringManifest + pad(maxManifest-len(stringManifest)), good + pad(maxBody-len(good)), true},
		{"one byte over the limit", stringManifest + pad(maxManifest-len(stringManifest)+1), good + pad(maxBody-len(good)+1), false},
		{"null document", `null`, `null`, false},
		{"array document", `[]`, `[]`, false},
		{"not JSON", `<html>`, `<html>`, false},
		{"empty", ``, ``, false},
		{"truncated", `{"resources":["subtitles"]`, `{"subtitles":[` + entry, false},
		{"null list", `{"resources":null,"types":["movie"]}`, `{"subtitles":null}`, false},
		{"missing list", `{"types":["movie"]}`, `{"id":"x"}`, false},
		{"error envelope", `{"error":"quota exceeded"}`, `{"error":"quota exceeded"}`, false},
		{"list of the wrong type", `{"resources":{}}`, `{"subtitles":{}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, merr := parseManifest(&bounded{r: strings.NewReader(tc.manifest), left: maxManifest})
			if (merr == nil) != tc.ok {
				t.Errorf("manifest: err = %v, want ok = %v", merr, tc.ok)
			}
			subs, serr := parseSubtitles(&bounded{r: strings.NewReader(tc.body), left: maxBody})
			if (serr == nil) != tc.ok {
				t.Errorf("subtitles: err = %v, want ok = %v", serr, tc.ok)
			}
			if tc.ok && (m == nil || subs == nil) {
				t.Errorf("a valid answer must not be nil: %v %v", m, subs)
			}
		})
	}
}

func TestMalformedEntriesDoNotDiscardTheList(t *testing.T) {
	st := newStub(t, serve(stringManifest, list(
		`"not an object"`, `5`, `null`, `[]`,
		`{"id":1,"url":"https://cdn.example.org/numID.srt","lang":"eng"}`,
		sub("a", "https://cdn.example.org/a.srt", "eng"),
		`{"id":"b","url":{"x":1},"lang":"eng"}`,
		sub("c", "https://cdn.example.org/c.srt", "fre"),
	)))
	subs := st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
	if len(subs) != 2 || subs[0].Lang != "eng" || subs[1].Lang != "fre" {
		t.Fatalf("got %+v", subs)
	}
}

// F9: a malformed answer is not remembered; the next request is judged afresh.
func TestRecoveryAfterAMalformedResponse(t *testing.T) {
	var bad atomic.Bool
	bad.Store(true)
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if bad.Load() {
			_, _ = w.Write([]byte(`{"subtitles":null}`))
			return
		}
		serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng")))(w, r)
	})
	svc := st.service()
	if got := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1")); len(got) != 0 {
		t.Fatalf("malformed manifest served %v", got)
	}
	bad.Store(false)
	if got := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1")); len(got) != 1 {
		t.Fatalf("no recovery: %v", got)
	}
}

// B5: each required list is read once. A second one would restart the count of
// entries examined, so the bounds could be passed within the size limit.
func TestDuplicateRequiredMembersAreRejected(t *testing.T) {
	nulls := func(n int) string { return strings.TrimSuffix(strings.Repeat("null,", n), ",") }
	entry := sub("1", "https://cdn.example.org/1.srt", "eng")
	for name, doc := range map[string]string{
		"subtitles, together over the examined bound": `{"subtitles":[` + nulls(maxScanned/2+1) + `],"subtitles":[` + nulls(maxScanned/2+1) + `]}`,
		"subtitles, small lists":                      `{"subtitles":[],"subtitles":[]}`,
		"subtitles, a good list and an empty one":     `{"subtitles":[` + entry + `],"subtitles":[]}`,
		"subtitles, separated by another member":      `{"subtitles":[],"x":1,"subtitles":[` + entry + `]}`,
	} {
		if subs, err := parseSubtitles(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: accepted %v", name, subs)
		}
	}
	strs := func(n int) string { return strings.TrimSuffix(strings.Repeat(`"stream",`, n), ",") }
	for name, doc := range map[string]string{
		"resources, together over the bound": `{"resources":[` + strs(maxResources/2+1) + `],"resources":[` + strs(maxResources/2+1) + `]}`,
		"resources, small lists":             `{"resources":["subtitles"],"resources":["subtitles"]}`,
		"resources, empty and not":           `{"resources":[],"resources":["subtitles"]}`,
	} {
		if m, err := parseManifest(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: accepted %+v", name, m)
		}
	}

	// One list at the bounds is fine, and so is an explicit empty one.
	if subs, err := parseSubtitles(strings.NewReader(`{"subtitles":[` + nulls(maxScanned-1) + `,` + entry + `]}`)); err != nil || len(subs) != 1 {
		t.Errorf("one list at the examined bound: %v %v", subs, err)
	}
	if m, err := parseManifest(strings.NewReader(`{"resources":["subtitles",` + strs(maxResources-1) + `]}`)); err != nil || len(m.resources) != 1 {
		t.Errorf("one list at the resource bound: %v %v", m, err)
	}
	if subs, err := parseSubtitles(strings.NewReader(`{"subtitles":[]}`)); err != nil || subs == nil {
		t.Errorf("an explicit empty list: %v %v", subs, err)
	}

	// A provider that answered so is judged afresh by the next lookup.
	var dup atomic.Bool
	dup.Store(true)
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case dup.Load() && strings.HasSuffix(r.URL.Path, "/manifest.json"):
			_, _ = w.Write([]byte(`{"resources":["subtitles"],"resources":["subtitles"],"types":["movie"]}`))
		case dup.Load():
			_, _ = w.Write([]byte(`{"subtitles":[],"subtitles":[]}`))
		default:
			serve(stringManifest, list(entry))(w, r)
		}
	})
	svc := st.service()
	if got := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1")); len(got) != 0 {
		t.Fatalf("a duplicate-member manifest served %v", got)
	}
	dup.Store(false)
	if got := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1")); len(got) != 1 {
		t.Fatalf("no recovery after the rejection: %v", got)
	}
}

// countingReader reports how much of a document the decoder consumed.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// F6: a manifest with a huge number of small declarations is refused as soon as
// a bound is crossed, not after the whole document was decoded into a collection.
func TestDenseManifestIsBoundedWhileDecoding(t *testing.T) {
	const decl = `{"name":"subtitles","types":["movie"],"idPrefixes":["tt"]}`
	cases := map[string]string{
		"declarations":       `{"resources":[` + strings.TrimSuffix(strings.Repeat(decl+",", 5000), ",") + `]}`,
		"resource entries":   `{"resources":[` + strings.TrimSuffix(strings.Repeat(`"stream",`, 40000), ",") + `]}`,
		"types":              `{"resources":["subtitles"],"types":[` + strings.TrimSuffix(strings.Repeat(`"movie",`, 60000), ",") + `]}`,
		"id prefixes":        `{"resources":[{"name":"subtitles","types":["movie"],"idPrefixes":[` + strings.TrimSuffix(strings.Repeat(`"tt",`, 60000), ",") + `]}]}`,
		"long string":        `{"resources":["subtitles"],"types":["` + strings.Repeat("m", maxDeclLen+1) + `"]}`,
		"unused declaration": `{"resources":[` + strings.TrimSuffix(strings.Repeat(`{"name":"meta","types":["movie"]},`, 5000), ",") + `]}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if len(doc) > maxManifest {
				t.Fatalf("fixture is %d bytes, over the manifest limit", len(doc))
			}
			cr := &countingReader{r: strings.NewReader(doc)}
			m, err := parseManifest(cr)
			if err == nil {
				t.Fatalf("accepted: %+v", m)
			}
			if len(doc) > 4096 && cr.n > len(doc)/4 {
				t.Fatalf("read %d of %d bytes before refusing", cr.n, len(doc))
			}
		})
	}
	// Just inside the bounds is fine.
	items := make([]string, maxDeclItems)
	for i := range items {
		items[i] = `"tt"`
	}
	ok := `{"resources":["subtitles"],"types":["movie"],"idPrefixes":[` + strings.Join(items, ",") + `]}`
	if m, err := parseManifest(strings.NewReader(ok)); err != nil || !m.supports("movie", "tt1") {
		t.Fatalf("manifest at the bounds: %v", err)
	}
	decls := strings.TrimSuffix(strings.Repeat(decl+",", maxDecls), ",")
	if m, err := parseManifest(strings.NewReader(`{"resources":[` + decls + `]}`)); err != nil || len(m.resources) != maxDecls {
		t.Fatalf("manifest with %d declarations: %v", maxDecls, err)
	}
}

// F6: a long list is examined and kept only up to the bounds, and a list of
// exactly the limit is returned whole.
func TestSubtitleListIsBounded(t *testing.T) {
	var entries []string
	for i := range maxScanned + 50 {
		entries = append(entries, sub("id", fmt.Sprintf("https://cdn.example.org/%d.srt", i), "eng"))
	}
	st := newStub(t, serve(stringManifest, list(entries...)))
	if n := len(st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))); n != maxPerProvider {
		t.Fatalf("kept %d subtitles, want %d", n, maxPerProvider)
	}
	// Invalid entries use up the scan budget but cannot hide a valid list.
	invalid := make([]string, 0, maxScanned+1)
	for range maxScanned {
		invalid = append(invalid, `{"id":"x"}`)
	}
	st2 := newStub(t, serve(stringManifest, list(append(invalid, sub("late", "https://cdn.example.org/late.srt", "eng"))...)))
	if n := len(st2.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))); n != 0 {
		t.Fatalf("an entry past the scan limit was kept: %d", n)
	}
}

// F6: the id is 128 bits of the URL's hash and holds no longer string.
func TestLocalIDFormat(t *testing.T) {
	id := localID("https://cdn.example.org/1.srt")
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" || id != localID("https://cdn.example.org/1.srt") || id == localID("https://cdn.example.org/2.srt") {
		t.Fatalf("id = %q", id)
	}
}

// F11: overlapping rate limits never shorten one another.
func TestBackoffKeepsTheLongerRestriction(t *testing.T) {
	clock := fakeNow(t)
	var s Service
	s.backOff("p", "600")
	s.backOff("p", "10") // a later, shorter 429 from a request that was already running
	*clock = clock.Add(11 * time.Second)
	if !s.blocked("p") {
		t.Fatal("a shorter Retry-After shortened an active restriction")
	}
	*clock = clock.Add(9 * time.Minute)
	if !s.blocked("p") {
		t.Fatal("restriction ended early")
	}
	*clock = clock.Add(time.Minute)
	if s.blocked("p") {
		t.Fatal("restriction outlived the longest Retry-After")
	}

	// A longer one extends it, whichever order they arrive in.
	s.backOff("q", "10")
	s.backOff("q", "600")
	*clock = clock.Add(5 * time.Minute)
	if !s.blocked("q") {
		t.Fatal("a longer Retry-After did not extend the restriction")
	}

	// A negative value is invalid, not "retry now", and cannot shorten either.
	s.backOff("r", "-5")
	*clock = clock.Add(30 * time.Second)
	if !s.blocked("r") {
		t.Fatal("negative delta-seconds was treated as a short wait")
	}
	s.backOff("r", "5")
	*clock = clock.Add(20 * time.Second)
	if !s.blocked("r") {
		t.Fatal("the default restriction was shortened by 5s")
	}

	// An expired entry is simply replaced.
	*clock = clock.Add(time.Hour)
	s.backOff("p", "5")
	if len(s.backoff) != 1 || !s.blocked("p") {
		t.Fatalf("state after expiry: %v", s.backoff)
	}
}

// F11 end to end: two requests in flight at once get different Retry-After values.
func TestOverlappingRateLimitsEndToEnd(t *testing.T) {
	for _, order := range [][2]string{{"600", "5"}, {"5", "600"}} {
		clock := fakeNow(t)
		var n atomic.Int32
		release := make(chan struct{})
		st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/manifest.json") {
				_, _ = w.Write([]byte(stringManifest))
				return
			}
			i := n.Add(1)
			if i == 2 {
				close(release)
			}
			select {
			case <-release:
			case <-r.Context().Done(): // the other request never came: let the server shut down
				return
			}
			w.Header().Set("Retry-After", order[i-1])
			http.Error(w, "slow down", http.StatusTooManyRequests)
		})
		svc := st.service()
		var wg sync.WaitGroup
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		for _, id := range []string{"tt1", "tt2"} {
			wg.Go(func() { svc.Lookup(ctx, oneProv("a.example.com"), nil, movie(id)) })
		}
		wg.Wait()
		cancel()
		if n.Load() != 2 {
			t.Fatalf("order %v: the two resource requests did not overlap (%d reached the provider)", order, n.Load())
		}
		*clock = clock.Add(2 * time.Minute)
		if got := svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt3")); len(got) != 0 || st.resourceCalls() != 2 {
			t.Fatalf("order %v: provider queried again inside the longer restriction (resource calls %d)", order, st.resourceCalls())
		}
	}
}

// F7: a request that is already canceled never takes capacity.
func TestAdmitRefusesACanceledRequest(t *testing.T) {
	var s Service
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 3 {
		if rel, err := s.Admit(ctx); err == nil {
			rel()
			t.Fatal("a canceled request was admitted")
		}
	}
	if len(s.admit) != 0 || s.waiting.Load() != 0 {
		t.Fatalf("capacity taken: active=%d waiting=%d", len(s.admit), s.waiting.Load())
	}
	// The whole capacity is still there.
	for range maxActive {
		if _, err := s.Admit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// F7: a lookup whose context is already done starts no worker and sends nothing,
// and one canceled while queued for the outbound slot never goes out.
func TestLookupStartsNothingAfterCancellation(t *testing.T) {
	st := newStub(t, serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
	svc := st.service()
	svc.semOnce.Do(func() { svc.sem = make(chan struct{}, maxInFlight) })
	for range maxInFlight {
		svc.sem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan []Subtitle, 1)
	go func() { done <- svc.Lookup(ctx, oneProv("a.example.com"), nil, movie("tt1")) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if got := <-done; len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	for range maxInFlight {
		<-svc.sem
	}
	if n := len(st.requests()); n != 0 {
		t.Fatalf("%d requests after cancellation", n)
	}
}

// CR12: a null (or any non-string) member of a scope list is a malformed manifest,
// not an empty prefix that matches every id.
func TestManifestScopeListsRejectNonStrings(t *testing.T) {
	for name, body := range map[string]string{
		"null prefix, object resource": `{"resources":[{"name":"subtitles","types":["movie"],"idPrefixes":[null,"tt"]}]}`,
		"null prefix, manifest":        `{"resources":["subtitles"],"types":["movie"],"idPrefixes":[null,"tt"]}`,
		"null type":                    `{"resources":[{"name":"subtitles","types":[null],"idPrefixes":["tt"]}]}`,
		"number":                       `{"resources":["subtitles"],"types":["movie"],"idPrefixes":[1]}`,
		"object":                       `{"resources":["subtitles"],"types":["movie"],"idPrefixes":[{}]}`,
		"nested list":                  `{"resources":["subtitles"],"types":["movie"],"idPrefixes":[["tt"]]}`,
	} {
		if _, err := parseManifest(strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A whole-list null, an omitted list and a list of strings keep their meaning.
	for _, tc := range []struct {
		name, body, id string
		want           bool
	}{
		{"strings match their prefix", `{"resources":[{"name":"subtitles","types":["movie"],"idPrefixes":["tt"]}]}`, "tt1", true},
		{"strings do not match another id", `{"resources":[{"name":"subtitles","types":["movie"],"idPrefixes":["tt"]}]}`, "tmdb:603", false},
		{"omitted prefixes match every id", `{"resources":[{"name":"subtitles","types":["movie"]}]}`, "tmdb:603", true},
		{"a null list is an omitted list", `{"resources":[{"name":"subtitles","types":["movie"],"idPrefixes":null}]}`, "tmdb:603", true},
	} {
		m, err := parseManifest(strings.NewReader(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := m.supports("movie", tc.id); got != tc.want {
			t.Errorf("%s: supports = %v, want %v", tc.name, got, tc.want)
		}
	}
	// And a provider with such a manifest is never asked for subtitles.
	st := newStub(t, serve(`{"resources":[{"name":"subtitles","types":["movie"],"idPrefixes":[null,"tt"]}]}`, list(sub("1", "https://cdn.example.org/1.srt", "eng"))))
	if got := st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, Request{Type: "movie", ID: "tmdb:603"}); len(got) != 0 || st.resourceCalls() != 0 {
		t.Fatalf("got %v, %d resource requests", got, st.resourceCalls())
	}
}

// CR10: the name limit counts characters, as the form does, not UTF-8 bytes.
func TestProviderNameLimitCountsCharacters(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{strings.Repeat("a", maxNameLen), true},
		{strings.Repeat("a", maxNameLen+1), false},
		{strings.Repeat("é", maxNameLen), true}, // 80 bytes
		{strings.Repeat("é", maxNameLen+1), false},
		{strings.Repeat("語", maxNameLen), true},
		{strings.Repeat("語", maxNameLen+1), false},
		{"  " + strings.Repeat("é", maxNameLen) + "  ", true}, // trimmed first
		{"bad\x00name", false},
		{"bad\xffname", false},
	} {
		errs := ValidateProviders([]config.SubtitleProvider{{Name: tc.name, URL: "https://subs.example.com/manifest.json"}})
		if ok := len(errs) == 0; ok != tc.ok {
			t.Errorf("%d characters %q: accepted=%v, want %v (%v)", len([]rune(tc.name)), tc.name, ok, tc.ok, errs)
		}
	}
	// Uniqueness is unchanged: the same name in another letter case is a duplicate.
	errs := ValidateProviders([]config.SubtitleProvider{
		{Name: "Éa", URL: "https://a.example.com/manifest.json"}, {Name: "éa", URL: "https://b.example.com/manifest.json"},
	})
	if errs["subtitle_providers.1.name"] == "" {
		t.Errorf("duplicate name accepted: %v", errs)
	}
}

// CR11: an implicit https port and an explicit :443 are one origin, and the
// hostname is compared without regard to case; another port or host is not.
func TestRedirectsStayOnTheEffectiveOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, location string
		follow         bool
	}{
		{"explicit default port", "https://a.example.com:443/next", true},
		{"zero-padded default port", "https://a.example.com:0443/next", true},
		{"zero-padded other port", "https://a.example.com:08443/next", false},
		{"hostname in another case", "https://A.Example.COM/next", true},
		{"explicit port and another case", "https://A.EXAMPLE.com:443/next", true},
		{"the same, relative", "/next", true},
		{"another port", "https://a.example.com:8443/next", false},
		{"another host", "https://b.example.com/next", false},
		{"a subdomain", "https://x.a.example.com/next", false},
		{"plain http", "http://a.example.com/next", false},
		{"userinfo", "https://user:pw@a.example.com/next", false},
	} {
		st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				http.Redirect(w, r, tc.location, http.StatusFound)
				return
			}
			_, _ = w.Write([]byte("{}"))
		})
		p, _ := newProvider(prov("A", "a.example.com"))
		err := st.service().get(t.Context(), p, "https://a.example.com/start", maxManifest, func(io.Reader) error { return nil })
		followed := st.count("/next") == 1
		if followed != tc.follow || (err == nil) != tc.follow {
			t.Errorf("%s: followed=%v err=%v, want followed=%v", tc.name, followed, err, tc.follow)
		}
		if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "example.com")) {
			t.Errorf("%s: error leaks the URL: %v", tc.name, err)
		}
		for _, r := range st.requests() {
			if r.Header.Get("Referer") != "" {
				t.Errorf("%s: a Referer was sent", tc.name)
			}
		}
	}
}

// Returned file URLs are the provider's own: sharing a word with the manifest
// URL (a path segment such as "stremio" or "subtitles") must not drop them.
func TestReturnedURLsSharingWordsWithTheManifestAreKept(t *testing.T) {
	const strem = "https://subs5.strem.io/en/download/subencoding-stremio-utf8/src-api/file/1"
	for _, tc := range []struct{ manifest, file string }{
		{"https://aio.example.com/stremio/0f8b6f2e-1111-2222-3333-444455556666/eyJjb25maWciOnRydWV9/manifest.json", strem},
		{"https://home.example.com/subtitles/manifest.json", "https://home.example.com/subtitles/file/123.srt"},
		{"https://opensubtitles-v3.strem.io/manifest.json", strem},
	} {
		st := newStub(t, serve(stringManifest, list(sub("1", tc.file, "eng"))))
		subs := st.service().Lookup(t.Context(), []config.SubtitleProvider{{Name: "A", URL: tc.manifest}}, nil, movie("tt1"))
		if len(subs) != 1 || subs[0].URL != tc.file {
			t.Errorf("%s: got %v, want %s", tc.manifest, subs, tc.file)
		}
	}
}

// F11: copies of one link must not use up the retained-track limit.
func TestDuplicateLinksDoNotFillTheLimit(t *testing.T) {
	var entries []string
	for range maxPerProvider {
		entries = append(entries, sub("1", "https://cdn.example.org/same.srt", "eng"))
	}
	entries = append(entries, sub("2", "https://cdn.example.org/other.srt", "eng"))
	st := newStub(t, serve(stringManifest, list(entries...)))
	if subs := st.service().Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1")); len(subs) != 2 {
		t.Fatalf("got %d subtitles, want both distinct links: %v", len(subs), subs)
	}
}

// failingStub answers for good.example.com and fails every other host in the given way.
func failingStub(t *testing.T, fail http.HandlerFunc) (*stub, *Service) {
	ok := serve(stringManifest, list(sub("1", "https://cdn.example.org/1.srt", "eng")))
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "good.example.com" {
			ok(w, r)
			return
		}
		fail(w, r)
	})
	svc := st.service()
	svc.HTTPClient = func() *http.Client {
		c := st.client()
		c.Timeout = 500 * time.Millisecond // a provider-side timeout while the lookup's own context is alive
		return c
	}
	return st, svc
}

func hang(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// G2: a provider that times out or drops the connection is left alone briefly.
func TestNetworkFailurePausesTheProvider(t *testing.T) {
	for name, fail := range map[string]http.HandlerFunc{
		"no answer":         hang,
		"closed connection": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"body stalls": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"resources":[`))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := fakeNow(t)
			st, svc := failingStub(t, fail)
			both := []config.SubtitleProvider{prov("Bad", "bad.example.com"), prov("Good", "good.example.com")}
			lookup := func() {
				t.Helper()
				if subs := svc.Lookup(t.Context(), both, nil, movie("tt1")); len(subs) != 1 {
					t.Fatalf("the healthy provider gave %v", subs)
				}
			}
			lookup()
			asked := st.hits("bad.example.com")
			lookup()
			if n := st.hits("bad.example.com"); n != asked {
				t.Fatalf("a failing provider was asked again at once (%d, then %d requests)", asked, n)
			}
			*clock = clock.Add(31 * time.Second)
			lookup()
			if n := st.hits("bad.example.com"); n == asked {
				t.Fatal("the pause did not expire")
			}
		})
	}
}

// G2: only failures that are the provider's own start a pause.
func TestPauseIsOnlyForProviderFailures(t *testing.T) {
	paused := func(svc *Service) int {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return len(svc.backoff)
	}
	full := func(svc *Service) {
		svc.semOnce.Do(func() { svc.sem = make(chan struct{}, maxInFlight) })
		for range maxInFlight {
			svc.sem <- struct{}{}
		}
	}
	t.Run("canceled and expired requests", func(t *testing.T) {
		st := newStub(t, hang)
		svc := st.service()
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(200*time.Millisecond, cancel)
		svc.Lookup(ctx, oneProv("a.example.com"), nil, movie("tt1"))
		expired, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer stop()
		svc.Lookup(expired, oneProv("a.example.com"), nil, movie("tt2"))
		if n := paused(svc); n != 0 {
			t.Fatalf("%d providers paused for the caller's own cancellation or deadline", n)
		}
	})
	t.Run("waiting for an outbound slot", func(t *testing.T) {
		st := newStub(t, hang)
		svc := st.service()
		full(svc)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		svc.Lookup(ctx, oneProv("a.example.com"), nil, movie("tt1"))
		if n := paused(svc); n != 0 || len(st.requests()) != 0 {
			t.Fatalf("paused=%d requests=%d for a lookup that never left the queue", n, len(st.requests()))
		}
	})
	// The provider's budget running out, after a brief wait for a slot and after
	// a long one. A short context stands in for the budget; earlier is what the
	// lookup had already waited, to which this request's own wait is added.
	for _, earlier := range []time.Duration{0, maxQueued} {
		contended := earlier > 0
		t.Run(fmt.Sprint("budget spent, contended ", contended), func(t *testing.T) {
			st := newStub(t, hang)
			svc := st.service()
			p, _ := newProvider(prov("A", "a.example.com"))
			*p.queued = earlier
			full(svc)
			time.AfterFunc(100*time.Millisecond, func() { <-svc.sem })
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			err := svc.get(ctx, p, p.manifest.String(), maxManifest, func(io.Reader) error { return nil })
			var down unreachableError
			if err == nil || errors.As(err, &down) == contended || len(st.requests()) != 1 {
				t.Fatalf("err = %v (attributed %v), %d requests", err, errors.As(err, &down), len(st.requests()))
			}
		})
	}
	t.Run("unsupported title, bad answer and refused address", func(t *testing.T) {
		st := newStub(t, serve(stringManifest, `{"nope":1}`))
		svc := st.service()
		svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("kitsu:1"))
		svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
		guarded := &Service{}
		guarded.Lookup(t.Context(), oneProv("127.0.0.1"), nil, movie("tt1"))
		if n := paused(svc) + paused(guarded); n != 0 {
			t.Fatalf("%d providers paused", n)
		}
	})
	t.Run("a longer rate limit is kept", func(t *testing.T) {
		clock := fakeNow(t)
		var s Service
		s.backOff("p", "600")
		s.pause("p", failurePause)
		*clock = clock.Add(9 * time.Minute)
		if !s.blocked("p") {
			t.Fatal("a network failure shortened a rate limit")
		}
	})
}

// A brief wait for an outbound slot leaves a provider nearly its whole budget,
// so stalling through the rest of it is its own failure. Takes providerTimeout.
func TestBriefQueueWaitStillPausesAStalledProvider(t *testing.T) {
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			_, _ = w.Write([]byte(stringManifest))
			return
		}
		<-r.Context().Done()
	})
	svc := st.service()
	svc.semOnce.Do(func() { svc.sem = make(chan struct{}, maxInFlight) })
	for range maxInFlight {
		svc.sem <- struct{}{}
	}
	time.AfterFunc(50*time.Millisecond, func() {
		for range maxInFlight {
			<-svc.sem
		}
	})
	svc.Lookup(t.Context(), oneProv("a.example.com"), nil, movie("tt1"))
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.backoff) != 1 || st.resourceCalls() != 1 {
		t.Fatalf("paused=%d subtitle requests=%d, want the stalled provider paused", len(svc.backoff), st.resourceCalls())
	}
}

// rows builds n subtitle entries with distinct URLs, numbered from start.
func rows(start, n int, lang func(i int) string) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = sub("1", fmt.Sprintf("https://cdn.example.org/%d.srt", start+i), lang(i))
	}
	return out
}

// kept parses entries and returns the row numbers that survived, and their languages.
func kept(t *testing.T, entries []string) (nums []int, langs map[string]int) {
	t.Helper()
	subs, err := parseSubtitles(strings.NewReader(list(entries...)))
	if err != nil {
		t.Fatal(err)
	}
	langs = map[string]int{}
	for _, s := range subs {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(s.URL, "https://cdn.example.org/"), ".srt"))
		if err != nil || s.ID != localID(s.URL) {
			t.Fatalf("unexpected entry %+v", s)
		}
		nums = append(nums, n)
		langs[s.Lang]++
	}
	return nums, langs
}

func span(from, to int) (out []int) {
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
}

func one(lang string) func(int) string { return func(int) string { return lang } }

// L01: over the limit, every language keeps its first track, the rest of the
// room goes to the earliest tracks, and provider order is unchanged.
func TestTrackLimitKeepsEveryLanguage(t *testing.T) {
	// 297 tracks, 48 languages: 22 fill the first 200 rows, and 26 more, pob
	// among them, appear only after those (first at rows 200-225).
	late := func(i int) string {
		switch {
		case i == 0:
			return "pob"
		case i < 26:
			return fmt.Sprint("late", i)
		}
		return fmt.Sprint("late", 1+i%25)
	}
	got, langs := kept(t, append(rows(0, 200, func(i int) string { return fmt.Sprint("early", i%22) }), rows(200, 97, late)...))
	want := append(span(0, 174), span(200, 226)...) // every first track, then the earliest others
	if len(langs) != 48 || langs["pob"] != 1 || !slices.Equal(got, want) {
		t.Fatalf("%d tracks, %d languages, pob=%d, rows %v", len(got), len(langs), langs["pob"], got)
	}
}

func TestTrackLimitLeavesSmallResponsesAlone(t *testing.T) {
	for _, n := range []int{199, 200} {
		got, _ := kept(t, rows(0, n, func(i int) string { return fmt.Sprint("l", i/50) }))
		if !slices.Equal(got, span(0, n)) {
			t.Fatalf("%d rows: got %v", n, got)
		}
	}
	if got, _ := kept(t, rows(0, 297, one("eng"))); !slices.Equal(got, span(0, 200)) {
		t.Fatalf("one language: got %v", got)
	}
	// Duplicates and malformed entries take no room, even from a late language.
	var noise []string
	for range 150 {
		noise = append(noise, sub("1", "https://cdn.example.org/0.srt", "eng"), `{"id":"x"}`)
	}
	entries := append(append(rows(0, 1, one("eng")), noise...), rows(1, 198, one("eng"))...)
	got, langs := kept(t, append(entries, rows(199, 1, one("pob"))...))
	if !slices.Equal(got, span(0, 200)) || langs["pob"] != 1 {
		t.Fatalf("got %v %v", got, langs)
	}
}

func TestTrackLimitStaysWithinTheScanLimit(t *testing.T) {
	entries := append(rows(0, maxScanned-1, one("eng")), rows(maxScanned-1, 1, one("last"))...)
	_, langs := kept(t, append(entries, rows(maxScanned, 1, one("beyond"))...))
	if langs["last"] != 1 || langs["beyond"] != 0 || langs["eng"] != maxPerProvider-1 {
		t.Fatalf("got %v", langs)
	}
}

func TestTrackLimitWithMoreLanguagesThanRoom(t *testing.T) {
	got, langs := kept(t, rows(0, 250, func(i int) string { return fmt.Sprint("l", i) }))
	if !slices.Equal(got, span(0, 200)) || len(langs) != 200 {
		t.Fatalf("got %d languages, rows %v", len(langs), got)
	}
}

// Selection is per provider; duplicates across providers and ids work as before.
func TestTrackLimitThenCrossProviderDeduplication(t *testing.T) {
	a := list(append(rows(0, 200, one("eng")), rows(200, 1, one("pob"))...)...)
	b := list(append(rows(200, 1, one("pob")), rows(500, 1, one("fre"))...)...)
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifest.json"):
			_, _ = w.Write([]byte(stringManifest))
		case r.Host == "a.example.com":
			_, _ = w.Write([]byte(a))
		default:
			_, _ = w.Write([]byte(b))
		}
	})
	subs := st.service().Lookup(t.Context(), []config.SubtitleProvider{prov("A", "a.example.com"), prov("B", "b.example.com")}, nil, movie("tt1"))
	if len(subs) != maxPerProvider+1 || subs[199].Lang != "pob" || subs[200].Lang != "fre" {
		t.Fatalf("got %d, tail %v", len(subs), subs[max(0, len(subs)-2):])
	}
	for _, s := range subs {
		if s.ID != localID(s.URL) {
			t.Fatalf("id %q is not derived from %q", s.ID, s.URL)
		}
	}
}

// wantGrace is what Lookup gives the other providers once one has answered.
const wantGrace = 2 * time.Second

// hostStub serves each provider host with its own handler.
func hostStub(t *testing.T, hosts map[string]http.HandlerFunc) (*stub, *Service) {
	st := newStub(t, func(w http.ResponseWriter, r *http.Request) { hosts[r.Host](w, r) })
	return st, st.service()
}

// answers serves a valid manifest and the given tracks.
func answers(urls ...string) http.HandlerFunc {
	var entries []string
	for i, u := range urls {
		entries = append(entries, sub(strconv.Itoa(i), u, "eng"))
	}
	return serve(stringManifest, list(entries...))
}

func isManifest(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/manifest.json") }

// onSubtitles runs before ahead of the subtitles request only.
func onSubtitles(before func(*http.Request), h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isManifest(r) {
			before(r)
		}
		h(w, r)
	}
}

// held blocks a server handler until open is closed or its client gives up.
func held(r *http.Request, open <-chan struct{}) {
	select {
	case <-open:
	case <-r.Context().Done():
	}
}

// signalled returns a channel and the idempotent function that closes it.
func signalled() (chan struct{}, func()) {
	ch := make(chan struct{})
	return ch, sync.OnceFunc(func() { close(ch) })
}

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(providerTimeout + 2*time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// windowOpens delivers the time a lookup's grace period starts from, which is
// its graceWindow's first reading of the clock. A pause reads the clock too, so it serves
// only while nothing has been paused yet.
func windowOpens(t *testing.T) <-chan time.Time {
	opened := make(chan time.Time, 1)
	var once sync.Once
	prev := now
	now = func() time.Time {
		at := prev()
		once.Do(func() { opened <- at })
		return at
	}
	t.Cleanup(func() { now = prev }) // before startLookup's, so it runs after the join
	return opened
}

type logHook struct {
	slog.Handler
	on func(provider string) // the provider the record is about
}

func (logHook) Enabled(context.Context, slog.Level) bool { return true }
func (h logHook) Handle(_ context.Context, r slog.Record) error {
	name := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "provider" {
			name = a.Value.String()
		}
		return true
	})
	h.on(name)
	return nil
}

// onLog calls on for every log record; a worker is held for as long as on is.
// Call it before startLookup, so that the logger is restored after the join.
func onLog(t *testing.T, on func(provider string)) {
	old := logger.Log
	logger.Log = slog.New(logHook{slog.Default().Handler(), on})
	t.Cleanup(func() { logger.Log = old })
}

// startLookup runs a lookup in the background. However the test ends, it is
// canceled and joined, or reported as stuck.
func startLookup(t *testing.T, ctx context.Context, svc *Service, providers ...config.SubtitleProvider) <-chan []Subtitle {
	ctx, cancel := context.WithCancel(ctx)
	out, finished := make(chan []Subtitle, 1), make(chan struct{})
	go func() {
		defer close(finished)
		out <- svc.Lookup(ctx, providers, nil, movie("tt1"))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(providerTimeout + 2*time.Second):
			t.Error("the lookup did not stop when canceled")
		}
	})
	return out
}

func timedLookup(ctx context.Context, svc *Service, providers ...config.SubtitleProvider) ([]Subtitle, time.Duration) {
	start := time.Now()
	subs := svc.Lookup(ctx, providers, nil, movie("tt1"))
	return subs, time.Since(start)
}

// pauses returns the paused provider keys and when each pause ends.
func pauses(svc *Service) map[string]time.Time {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	return maps.Clone(svc.backoff)
}

func keyOf(name, host string) string {
	p, _ := newProvider(prov(name, host))
	return p.key
}

func wantAfterGrace(t *testing.T, label string, took, grace time.Duration) {
	t.Helper()
	t.Logf("%s: %v", label, took.Round(time.Millisecond))
	if took < grace || took > grace+1500*time.Millisecond {
		t.Fatalf("%s took %v, want about %v", label, took, grace)
	}
}

// stallBody starts a response body and never finishes it.
func stallBody(w http.ResponseWriter, r *http.Request, start string) {
	_, _ = w.Write([]byte(start))
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

// G7: a hanging provider does not hold back a healthy one, on the first lookup
// or on the first one after a pause has expired, and being cut off is not a failure.
func TestHangingProviderIsCutOffAfterTheGracePeriod(t *testing.T) {
	manifestOK := serve(stringManifest, "")
	for name, stall := range map[string]http.HandlerFunc{
		"manifest never answers": hang,
		"manifest body stalls":   func(w http.ResponseWriter, r *http.Request) { stallBody(w, r, `{"resources":[`) },
		"subtitles never answer": func(w http.ResponseWriter, r *http.Request) {
			if isManifest(r) {
				manifestOK(w, r)
				return
			}
			hang(w, r)
		},
		"subtitle body stalls": func(w http.ResponseWriter, r *http.Request) {
			if isManifest(r) {
				manifestOK(w, r)
				return
			}
			stallBody(w, r, `{"subtitles":[`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := fakeNow(t)
			st, svc := hostStub(t, map[string]http.HandlerFunc{
				"good.example.com": answers("https://cdn.example.org/1.srt"),
				"hang.example.com": stall,
			})
			both := []config.SubtitleProvider{prov("Hang", "hang.example.com"), prov("Good", "good.example.com")}
			wantStalled := 1 // requests the hanging provider gets per lookup
			if strings.HasPrefix(name, "subtitle") {
				wantStalled = 2
			}
			lookup := func(label string) {
				t.Helper()
				asked := st.hits("hang.example.com")
				subs, took := timedLookup(t.Context(), svc, both...)
				wantAfterGrace(t, label, took, wantGrace)
				if n := st.hits("hang.example.com") - asked; n != wantStalled {
					t.Fatalf("the hanging provider got %d requests, want %d", n, wantStalled)
				}
				if len(subs) != 1 || len(pauses(svc)) != 0 || len(svc.sem) != 0 {
					t.Fatalf("got %v, pauses %v, %d slots held", subs, pauses(svc), len(svc.sem))
				}
			}
			lookup("first lookup")

			svc.pause(keyOf("Hang", "hang.example.com"), failurePause)
			asked := st.hits("hang.example.com")
			if _, took := timedLookup(t.Context(), svc, both...); took >= wantGrace || st.hits("hang.example.com") != asked {
				t.Fatalf("paused provider: took %v, asked again %v", took, st.hits("hang.example.com") != asked)
			}
			*clock = clock.Add(failurePause + time.Second)
			lookup("first lookup after the pause")
		})
	}
}

// G7: an answer within the grace period is kept without extending it, and the
// order stays the configured one, not the order of completion.
func TestLaterAnswersJoinWithoutRestartingTheGracePeriod(t *testing.T) {
	const after = 1500 * time.Millisecond // a restarted timer would end at after+wantGrace
	shared := "https://cdn.example.org/shared.srt"
	served, serveNow := signalled()
	var servedAt time.Time
	fast := answers(shared, "https://cdn.example.org/fast.srt")
	_, svc := hostStub(t, map[string]http.HandlerFunc{
		"slow.example.com": onSubtitles(func(r *http.Request) {
			held(r, served)
			time.Sleep(after) // the delay under test
		}, answers("https://cdn.example.org/slow.srt", shared)),
		"fast.example.com": func(w http.ResponseWriter, r *http.Request) {
			if !isManifest(r) {
				servedAt = time.Now()
				defer serveNow()
			}
			fast(w, r)
		},
		"hang.example.com": hang,
	})
	done := startLookup(t, t.Context(), svc, prov("S", "slow.example.com"), prov("F", "fast.example.com"), prov("H", "hang.example.com"))
	await(t, served, "the first answer")
	subs := await(t, done, "the lookup")
	took := time.Since(servedAt)
	t.Logf("two answers and a hang: %v", took.Round(time.Millisecond))
	if took < wantGrace || took > wantGrace+700*time.Millisecond {
		t.Fatalf("returned %v after the first answer, want about %v", took, wantGrace)
	}
	var got []string
	for _, s := range subs {
		got = append(got, strings.TrimPrefix(s.URL, "https://cdn.example.org/"))
	}
	if want := []string{"slow.srt", "shared.srt", "fast.srt"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type closeHook struct {
	io.ReadCloser
	closed func()
}

func (c closeHook) Close() error {
	defer c.closed()
	return c.ReadCloser.Close()
}

// G7: an empty answer, one without a usable track and a failure start nothing.
func TestOnlyUsableTracksStartTheGracePeriod(t *testing.T) {
	open, release := signalled()
	st, svc := hostStub(t, map[string]http.HandlerFunc{
		"empty.example.com":   answers(),
		"invalid.example.com": answers("http://cdn.example.org/plain.srt"),
		"failed.example.com":  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"late.example.com":    onSubtitles(func(r *http.Request) { held(r, open) }, answers("https://cdn.example.org/late.srt")),
	})
	// A provider is done once the client has closed its last response.
	finished := make(chan string, 8)
	svc.HTTPClient = func() *http.Client {
		c := st.client()
		inner := c.Transport
		c.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			resp, err := inner.RoundTrip(r)
			if err == nil && (!isManifest(r) || resp.StatusCode != http.StatusOK) {
				resp.Body = closeHook{resp.Body, func() { finished <- r.URL.Host }}
			}
			return resp, err
		})
		return c
	}
	opened := windowOpens(t)
	done := startLookup(t, t.Context(), svc, prov("E", "empty.example.com"), prov("I", "invalid.example.com"), prov("F", "failed.example.com"), prov("L", "late.example.com"))
	for range 3 {
		await(t, finished, "the other three providers")
	}
	time.Sleep(wantGrace + 500*time.Millisecond) // the delay under test
	select {
	case <-opened:
		t.Fatal("a provider without a usable track started the grace period")
	default:
	}
	release()
	if subs := await(t, done, "the lookup"); len(subs) != 1 {
		t.Fatalf("the late answer was cut off: %v", subs)
	}
}

func TestLookupReturnsAtOnceWhenEveryProviderHasAnswered(t *testing.T) {
	_, svc := hostStub(t, map[string]http.HandlerFunc{
		"a.example.com": answers("https://cdn.example.org/a.srt"),
		"b.example.com": answers("https://cdn.example.org/b.srt"),
	})
	subs, took := timedLookup(t.Context(), svc, prov("A", "a.example.com"), prov("B", "b.example.com"))
	t.Logf("all answered: %v", took.Round(time.Millisecond))
	if len(subs) != 2 || took >= wantGrace {
		t.Fatalf("got %v after %v", subs, took)
	}
}

// Without a usable track the provider deadline and its pause apply as before.
func TestAllHangingProvidersKeepTheProviderTimeout(t *testing.T) {
	_, svc := hostStub(t, map[string]http.HandlerFunc{"a.example.com": hang, "b.example.com": hang})
	subs, took := timedLookup(t.Context(), svc, prov("A", "a.example.com"), prov("B", "b.example.com"))
	wantAfterGrace(t, "all hanging", took, providerTimeout)
	if len(subs) != 0 || len(pauses(svc)) != 2 {
		t.Fatalf("got %v, pauses %v", subs, pauses(svc))
	}
}

func TestCallerEndingDuringTheGracePeriod(t *testing.T) {
	for _, name := range []string{"canceled", "deadline"} {
		t.Run(name, func(t *testing.T) {
			_, svc := hostStub(t, map[string]http.HandlerFunc{
				"good.example.com": answers("https://cdn.example.org/1.srt"),
				"hang.example.com": hang,
			})
			const deadline = 1200 * time.Millisecond
			opened := windowOpens(t)
			start := time.Now()
			ctx, cancel := context.WithCancel(t.Context())
			if name == "deadline" {
				ctx, cancel = context.WithTimeout(t.Context(), deadline)
			}
			defer cancel()
			done := startLookup(t, ctx, svc, prov("G", "good.example.com"), prov("H", "hang.example.com"))
			await(t, opened, "the grace period")
			if ctx.Err() != nil {
				t.Fatal("the caller ended before the grace period was running")
			}
			if name == "canceled" {
				cancel()
			}
			subs := await(t, done, "the lookup")
			took := time.Since(start)
			t.Logf("%s: %v", name, took.Round(time.Millisecond))
			if took >= wantGrace || (name == "deadline" && took < deadline) {
				t.Fatalf("returned after %v", took)
			}
			if len(subs) != 1 || len(pauses(svc)) != 0 {
				t.Fatalf("got %v, pauses %v", subs, pauses(svc))
			}
		})
	}
}

// G7: during a running grace period a genuine failure still pauses, and being
// cut off neither starts a pause nor changes one that already exists.
func TestFailuresDuringTheGracePeriodStillPause(t *testing.T) {
	clock := fakeNow(t)
	open, release := signalled()
	asked, ask := signalled()
	_, svc := hostStub(t, map[string]http.HandlerFunc{
		"good.example.com": answers("https://cdn.example.org/1.srt"),
		"hang.example.com": hang,
		"paused.example.com": func(w http.ResponseWriter, r *http.Request) {
			ask()
			hang(w, r)
		},
		"limit.example.com": func(w http.ResponseWriter, r *http.Request) {
			held(r, open)
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		},
		"drop.example.com": func(_ http.ResponseWriter, r *http.Request) {
			held(r, open)
			panic(http.ErrAbortHandler)
		},
	})
	logged := make(chan string, 8) // a failure is logged after its pause is set
	onLog(t, func(provider string) {
		if provider == "L" || provider == "D" {
			logged <- provider
		}
	})
	opened := windowOpens(t)
	done := startLookup(t, t.Context(), svc, prov("G", "good.example.com"), prov("H", "hang.example.com"),
		prov("P", "paused.example.com"), prov("L", "limit.example.com"), prov("D", "drop.example.com"))
	await(t, opened, "the grace period")
	await(t, asked, "P's request") // paused earlier, P would skip it: not mid-flight
	start := time.Now()
	svc.pause(keyOf("P", "paused.example.com"), 5*time.Second) // as another lookup would, mid-flight
	release()
	failed := []string{await(t, logged, "a failure"), await(t, logged, "the other failure")}
	slices.Sort(failed)
	if !slices.Equal(failed, []string{"D", "L"}) || time.Since(start) >= wantGrace-500*time.Millisecond {
		t.Fatalf("failures %v after %v, want D and L well inside the grace period", failed, time.Since(start))
	}
	await(t, done, "the lookup")
	want := map[string]time.Time{
		keyOf("P", "paused.example.com"): clock.Add(5 * time.Second),
		keyOf("L", "limit.example.com"):  clock.Add(2 * time.Minute),
		keyOf("D", "drop.example.com"):   clock.Add(failurePause),
	}
	if got := pauses(svc); !maps.Equal(got, want) {
		t.Fatalf("pauses = %v, want %v", got, want)
	}
}

// G7: the grace period also ends a provider still waiting for an outbound slot.
// With one slot and three providers, the first subtitles request is answered and
// the next one keeps the slot, so the third provider cannot send its own.
func TestGracePeriodCancelsQueuedRequests(t *testing.T) {
	var asked atomic.Int32
	good := answers("https://cdn.example.org/1.srt")
	only := func(w http.ResponseWriter, r *http.Request) {
		if !isManifest(r) && asked.Add(1) > 1 {
			hang(w, r)
			return
		}
		good(w, r)
	}
	_, svc := hostStub(t, map[string]http.HandlerFunc{"a.example.com": only, "b.example.com": only, "c.example.com": only})
	svc.semOnce.Do(func() { svc.sem = make(chan struct{}, 1) })
	opened := windowOpens(t)
	done := startLookup(t, t.Context(), svc, prov("A", "a.example.com"), prov("B", "b.example.com"), prov("C", "c.example.com"))
	start := await(t, opened, "the grace period") // not time.Now(): the period is already running
	subs := await(t, done, "the lookup")
	wantAfterGrace(t, "queued provider", time.Since(start), wantGrace)
	// Two subtitles requests for three providers: one never got the slot.
	if n := asked.Load(); n != 2 || len(subs) != 1 {
		t.Fatalf("%d subtitles requests, got %v", n, subs)
	}
	if len(pauses(svc)) != 0 || len(svc.sem) != 0 {
		t.Fatalf("pauses %v, %d slots held", pauses(svc), len(svc.sem))
	}
}

func TestConcurrentLookupsWithAHangingProvider(t *testing.T) {
	const lookups = maxInFlight / 2 // hanging requests alone never fill the slots
	all, allHang := signalled()
	var hanging atomic.Int32
	good := answers("https://cdn.example.org/1.srt")
	_, svc := hostStub(t, map[string]http.HandlerFunc{
		// No healthy answer until every lookup's hanging request is in flight.
		"good.example.com": func(w http.ResponseWriter, r *http.Request) {
			held(r, all)
			good(w, r)
		},
		"hang.example.com": func(w http.ResponseWriter, r *http.Request) {
			if hanging.Add(1) == lookups {
				allHang()
			}
			hang(w, r)
		},
	})
	start := time.Now()
	var results []<-chan []Subtitle
	for range lookups {
		results = append(results, startLookup(t, t.Context(), svc, prov("G", "good.example.com"), prov("H", "hang.example.com")))
	}
	await(t, all, "all hanging requests in flight at once")
	for _, done := range results {
		if subs := await(t, done, "a lookup"); len(subs) != 1 {
			t.Errorf("got %v", subs)
		}
	}
	wantAfterGrace(t, "concurrent lookups", time.Since(start), wantGrace)
	if len(svc.sem) != 0 || len(pauses(svc)) != 0 {
		t.Fatalf("slots %d, pauses %v", len(svc.sem), pauses(svc))
	}
}

// roundTrip answers requests in memory, so that a test decides exactly when a
// response or an error is observed.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func memService(f roundTrip) *Service {
	return &Service{HTTPClient: func() *http.Client { return &http.Client{Transport: f} }}
}

func reply(body io.Reader) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body)}, nil
}

// G7-F2: a result's time is read inside the window's lock, so publication order
// is time order; the first one sets the cutoff and nothing moves it.
func TestGraceWindowTimesResultsUnderItsLock(t *testing.T) {
	var ended atomic.Int32
	w := graceWindow{end: func() { ended.Add(1) }}
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var next time.Time
	unlocked := 0
	prev := now
	t.Cleanup(func() { now = prev })
	now = func() time.Time { // called under w.mu, which also guards next
		if w.mu.TryLock() {
			w.mu.Unlock()
			unlocked++
		}
		return next
	}
	defer func() { w.timer.Stop() }()
	for _, tc := range []struct {
		after time.Duration
		want  bool
	}{
		{0, true},
		{gracePeriod - time.Nanosecond, true},
		{gracePeriod, false},
		{gracePeriod + time.Second, false},
		{time.Second, true}, // the later calls moved nothing
	} {
		next = first.Add(tc.after)
		if got := w.accept(); got != tc.want {
			t.Fatalf("ready %v after the first: accepted %v, want %v", tc.after, got, tc.want)
		}
	}
	if unlocked != 0 || !w.cutoff.Equal(first.Add(gracePeriod)) || ended.Load() != 0 {
		t.Fatalf("%d reads outside the lock, cutoff %v, timer fired %d times", unlocked, w.cutoff.Sub(first), ended.Load())
	}

	// Concurrent publications: the clock advances a second per read.
	w.timer.Stop()
	w.cutoff, next, unlocked = time.Time{}, first, 0
	now = func() time.Time {
		if w.mu.TryLock() {
			w.mu.Unlock()
			unlocked++
		}
		next = next.Add(time.Second)
		return next
	}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if w.accept() {
				accepted.Add(1)
			}
		})
	}
	wg.Wait()
	want := int32(gracePeriod / time.Second) // the first and those less than gracePeriod after it
	if unlocked != 0 || !w.cutoff.Equal(first.Add(time.Second+gracePeriod)) || accepted.Load() != want {
		t.Fatalf("%d reads outside the lock, cutoff %v, %d accepted", unlocked, w.cutoff.Sub(first), accepted.Load())
	}
}

// G7-F2: a complete answer that is ready only after the cutoff is not used,
// even though it arrived without an error.
func TestLookupDropsAResultReadyAfterTheCutoff(t *testing.T) {
	svc := memService(func(r *http.Request) (*http.Response, error) {
		if isManifest(r) {
			return reply(strings.NewReader(stringManifest))
		}
		if r.URL.Host == "late.example.com" {
			select {
			case <-r.Context().Done(): // the cutoff has passed
			case <-time.After(providerTimeout):
			}
		}
		return reply(strings.NewReader(list(sub("1", "https://cdn.example.org/"+r.URL.Host+".srt", "eng"))))
	})
	subs, took := timedLookup(t.Context(), svc, prov("G", "good.example.com"), prov("L", "late.example.com"))
	wantAfterGrace(t, "late result", took, wantGrace)
	if len(subs) != 1 || !strings.HasSuffix(subs[0].URL, "/good.example.com.srt") {
		t.Fatalf("got %v", subs)
	}
}

// G7-F1: a provider cut off by the grace period is not logged, even when the
// caller ends before its worker decides, so a blocked log destination cannot
// hold up the answer.
func TestCutOffProvidersAreNotLogged(t *testing.T) {
	for _, later := range []string{"nothing", "caller cancels", "caller deadline"} {
		t.Run(later, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			if later == "caller deadline" {
				ctx, cancel = context.WithTimeout(t.Context(), wantGrace+500*time.Millisecond)
			}
			defer cancel()
			cut, sawCut := signalled()
			ended, end := signalled()
			good := answers("https://cdn.example.org/1.srt")
			svc := memService(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "hang.example.com" {
					w := httptest.NewRecorder()
					good(w, r)
					return w.Result(), nil
				}
				<-r.Context().Done() // the cutoff: nothing else can end this first
				sawCut()
				if later != "nothing" {
					select { // hold the worker until the caller has ended too
					case <-ended:
					case <-time.After(providerTimeout):
					}
				}
				return nil, r.Context().Err()
			})
			open, release := signalled()
			var records atomic.Int32
			onLog(t, func(string) { records.Add(1); <-open })
			start := time.Now()
			done := startLookup(t, ctx, svc, prov("G", "good.example.com"), prov("H", "hang.example.com"))
			t.Cleanup(release) // runs first, so a blocked worker can be joined
			await(t, cut, "the cutoff")
			switch later {
			case "caller cancels":
				cancel()
			case "caller deadline":
				await(t, ctx.Done(), "the deadline")
			}
			if later != "nothing" && ctx.Err() == nil {
				t.Fatal("the caller has not ended")
			}
			end()
			if subs := await(t, done, "the lookup"); len(subs) != 1 {
				t.Fatalf("got %v", subs)
			}
			if later == "nothing" {
				wantAfterGrace(t, "blocked log", time.Since(start), wantGrace)
			}
			if n := records.Load(); n != 0 {
				t.Fatalf("%d log records for a lookup whose only error was the cutoff", n)
			}
		})
	}
}

// G7-F1: what came first decides. A caller that ends before the cutoff, and a
// failure observed before it, are logged as before.
func TestEarlierOutcomesAreStillLogged(t *testing.T) {
	for _, name := range []string{"caller canceled first", "failure observed first"} {
		t.Run(name, func(t *testing.T) {
			good := answers("https://cdn.example.org/1.srt")
			svc := memService(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "other.example.com" {
					w := httptest.NewRecorder()
					good(w, r)
					return w.Result(), nil
				}
				if name == "failure observed first" {
					cut := r.Context().Done()
					return nil, eofThen{func() { // classified only after the cutoff
						select {
						case <-cut:
						case <-time.After(providerTimeout):
						}
					}}
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
			logged := make(chan string, 8)
			onLog(t, func(provider string) { logged <- provider })
			opened := windowOpens(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := startLookup(t, ctx, svc, prov("G", "good.example.com"), prov("O", "other.example.com"))
			await(t, opened, "the grace period")
			if name == "caller canceled first" {
				cancel()
			}
			await(t, done, "the lookup")
			if len(logged) != 1 || <-logged != "O" {
				t.Fatal("the other provider's outcome was not logged once")
			}
			_, paused := pauses(svc)[keyOf("O", "other.example.com")]
			if paused != (name == "failure observed first") {
				t.Fatalf("paused = %v", paused)
			}
		})
	}
}

// eofThen is a truncated-connection error that runs during when the classifier
// inspects it, that is, after it was observed and before the verdict.
type eofThen struct{ during func() }

func (eofThen) Error() string   { return "unexpected EOF" }
func (eofThen) Unwrap() error   { return io.ErrUnexpectedEOF }
func (e eofThen) Timeout() bool { e.during(); return false }
func (eofThen) Temporary() bool { return false }

type errReader func() (int, error)

func (f errReader) Read([]byte) (int, error) { return f() }

// G7-F3: a failure is judged by whether the request was canceled when it was
// observed, not when it is classified.
func TestFailureIsAttributedAsObserved(t *testing.T) {
	closed := &net.OpError{Op: "read", Err: errors.New("use of closed network connection")}
	p, _ := newProvider(prov("A", "a.example.com"))
	get := func(ctx context.Context, svc *Service, decode func(io.Reader) error) error {
		return svc.get(ctx, p, p.manifest.String(), maxBody, decode)
	}
	readAll := func(r io.Reader) error { _, err := io.ReadAll(r); return err }
	for name, tc := range map[string]struct {
		run  func(context.Context, context.CancelFunc) error
		down bool
	}{
		"transport failure, canceled while classifying": {func(ctx context.Context, cancel context.CancelFunc) error {
			svc := memService(func(*http.Request) (*http.Response, error) { return nil, eofThen{cancel} })
			return get(ctx, svc, readAll)
		}, true},
		"body failure, canceled before classifying": {func(ctx context.Context, cancel context.CancelFunc) error {
			svc := memService(func(*http.Request) (*http.Response, error) {
				return reply(errReader(func() (int, error) { return 0, io.ErrUnexpectedEOF }))
			})
			return get(ctx, svc, func(r io.Reader) error {
				err := readAll(r) // observed while live
				cancel()
				return err
			})
		}, true},
		"canceled before the transport error": {func(ctx context.Context, cancel context.CancelFunc) error {
			svc := memService(func(*http.Request) (*http.Response, error) { cancel(); return nil, closed })
			return get(ctx, svc, readAll)
		}, false},
		"canceled before the body error": {func(ctx context.Context, cancel context.CancelFunc) error {
			svc := memService(func(*http.Request) (*http.Response, error) {
				return reply(errReader(func() (int, error) { cancel(); return 0, closed }))
			})
			return get(ctx, svc, readAll)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := tc.run(ctx, cancel)
			if ctx.Err() == nil {
				t.Fatal("the context was never canceled")
			}
			var down unreachableError
			if errors.As(err, &down) != tc.down {
				t.Fatalf("attributed to the provider = %v, want %v (%v)", !tc.down, tc.down, err)
			}
			if !tc.down && !errors.Is(err, errCanceled) {
				t.Fatalf("got %v, want the canceled category", err)
			}
		})
	}
}
