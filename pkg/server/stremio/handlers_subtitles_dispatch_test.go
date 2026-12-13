package stremio

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
)

// subtitleDispatch serves the subtitle fixture through SetupRoutes with a real
// stream manager, so requests go through token authentication, token stripping
// and route dispatch exactly as in production.
func subtitleDispatch(t *testing.T) (*Server, http.Handler, *subtitleProvider) {
	t.Helper()
	srv, provider, _ := subtitleServer(t)
	srv.manifest = NewManifest("1.0.0")
	srv.config.AdminToken = "admin-token-0123456789"
	srv.config.Streams = map[string]*config.StreamEntry{
		"open": {Username: "open", Token: "tok-open", MetadataProfileName: "Default"},
		"kids": {Username: "kids", Token: "tok-kids", MetadataProfileName: "Kids"},
		"bare": {Username: "bare", Token: "tok-bare"}, // no metadata profile bound
	}
	sm, err := auth.NewStreamManagerFromConfig(srv.config, nil)
	if err != nil {
		t.Fatal(err)
	}
	sm.SetConfig(srv.config, nil) // the manager is process-wide: re-sync it to this fixture
	srv.streamManager = sm
	mux := http.NewServeMux()
	srv.SetupRoutes(mux)
	return srv, mux, provider
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func manifestResources(t *testing.T, h http.Handler, token string) []string {
	t.Helper()
	rec := get(h, "/"+token+"/manifest.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest status %d", rec.Code)
	}
	var m struct {
		Resources []string `json:"resources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m.Resources
}

func TestSubtitlesDispatchAuthenticated(t *testing.T) {
	_, h, provider := subtitleDispatch(t)

	// Encoded extras survive token stripping and dispatch, and reach the provider as sent.
	rec := get(h, "/tok-open/subtitles/movie/tt0000603/videoHash=8e245d9679d31e12&filename=a%2Fb%26c%20d.mkv.json")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"subtitles":[{`) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	assertNoStore(t, rec, "authenticated success")
	reqs := provider.resourceRequests()
	if len(reqs) != 1 || !strings.HasSuffix(reqs[0].URL.EscapedPath(), "/subtitles/movie/tt0000603/videoHash=8e245d9679d31e12&filename=a%2Fb%26c%20d.mkv.json") {
		t.Fatalf("provider saw %v", reqs)
	}

	// The admin token is accepted like any stream token.
	if rec := get(h, "/admin-token-0123456789/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
		t.Fatalf("admin token: status %d", rec.Code)
	}
	// A stream with no metadata profile is not capped.
	if rec := get(h, "/tok-bare/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
		t.Fatalf("unbound stream: status %d", rec.Code)
	}
}

func TestSubtitlesDispatchRejectsBadTokens(t *testing.T) {
	_, h, provider := subtitleDispatch(t)
	for _, target := range []string{
		"/wrong-token/subtitles/movie/tt0000603.json",
		"/tok-open-x/subtitles/movie/tt0000603.json",
		"/TOK-OPEN/subtitles/movie/tt0000603.json",
	} {
		rec := get(h, target)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", target, rec.Code)
		}
		assertNoStore(t, rec, target)
	}
	// With no token the first segment is read as one, and "subtitles" is not valid.
	if rec := get(h, "/subtitles/movie/tt0000603.json"); rec.Code == http.StatusOK {
		t.Errorf("tokenless request served: %s", rec.Body.String())
	}
	if provider.calls() != 0 {
		t.Fatalf("%d provider calls for unauthenticated requests", provider.calls())
	}
}

func TestSubtitlesDispatchDeniedRequestsReachNoProvider(t *testing.T) {
	_, h, provider := subtitleDispatch(t)
	// An authorized stream is served first: nothing it was given is kept for the next.
	if rec := get(h, "/tok-open/subtitles/movie/tt0000604.json"); rec.Code != http.StatusOK {
		t.Fatalf("priming: %d", rec.Code)
	}
	before := provider.calls()
	rec := get(h, "/tok-kids/subtitles/movie/tt0000604.json")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("over-cap: status %d, want 404", rec.Code)
	}
	assertNoStore(t, rec, "denied")
	if provider.calls() != before {
		t.Fatal("a denied request reached a provider")
	}
	if rec := get(h, "/tok-kids/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
		t.Fatalf("within cap: status %d", rec.Code)
	}
}

func TestSubtitlesDispatchWithoutProviders(t *testing.T) {
	srv, h, provider := subtitleDispatch(t)
	srv.mu.Lock()
	srv.config.SubtitleProviders = nil
	srv.mu.Unlock()
	rec := get(h, "/tok-open/subtitles/movie/tt0000603.json")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	assertNoStore(t, rec, "providers disabled")
	if provider.calls() != 0 {
		t.Fatal("a provider was contacted")
	}
}

// Subtitles are advertised exactly while providers are configured, and reloading
// the configuration changes that; everything else in the manifest is untouched.
func TestSubtitlesManifestFollowsConfigReload(t *testing.T) {
	srv, h, provider := subtitleDispatch(t)
	reload := func(providers []config.SubtitleProvider) {
		cfg := *srv.config // a reload swaps the whole config
		cfg.SubtitleProviders = providers
		srv.Reload(&ServerOptions{Config: &cfg, StreamManager: srv.streamManager, TMDBClient: srv.tmdbClient, TVDBClient: srv.tvdbClient})
	}
	has := func(rs []string) bool {
		for _, r := range rs {
			if r == "subtitles" {
				return true
			}
		}
		return false
	}
	providers := append([]config.SubtitleProvider(nil), srv.config.SubtitleProviders...)

	withOpt := manifestResources(t, h, "tok-open")
	withBare := manifestResources(t, h, "tok-bare")
	if !has(withOpt) || !has(withBare) {
		t.Fatalf("configured providers not advertised: %v / %v", withOpt, withBare)
	}

	if rec := get(h, "/tok-open/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK {
		t.Fatalf("configured provider: status %d", rec.Code)
	}
	reload(nil)
	before := provider.calls()
	if rec := get(h, "/tok-open/subtitles/movie/tt0000603.json"); rec.Code != http.StatusNotFound || provider.calls() != before {
		t.Fatalf("removed providers: status %d, %d provider calls", rec.Code, provider.calls()-before)
	}
	withoutOpt := manifestResources(t, h, "tok-open")
	withoutBare := manifestResources(t, h, "tok-bare")
	if has(withoutOpt) || has(withoutBare) {
		t.Fatalf("removed providers still advertised: %v / %v", withoutOpt, withoutBare)
	}
	// An unbound stream keeps the baseline manifest, and the only difference with
	// providers is the one optional resource.
	if strings.Join(withoutBare, ",") != "stream" || strings.Join(withBare, ",") != "stream,subtitles" {
		t.Fatalf("unbound stream resources: %v then %v", withoutBare, withBare)
	}
	if strings.Join(withOpt, ",") != strings.Join(append(append([]string(nil), withoutOpt...), "subtitles"), ",") {
		t.Fatalf("bound stream resources: %v vs %v", withOpt, withoutOpt)
	}

	reload(providers)
	if !has(manifestResources(t, h, "tok-open")) {
		t.Fatal("re-added providers not advertised")
	}
	if rec := get(h, "/tok-open/subtitles/movie/tt0000603.json"); rec.Code != http.StatusOK || provider.calls() != before+2 {
		t.Fatalf("re-added providers: status %d, %d new provider calls, want a fresh manifest and lookup", rec.Code, provider.calls()-before)
	}
}
