package tvdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/services/metadata/metacache"
)

// newStubClient builds a client against a stub API. The login endpoint is
// stubbed so ensureToken succeeds; the data dir feeds the process-wide
// persistence singleton (never closed here — see newBadReleaseTestServer for
// the same pattern).
func newStubClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	logger.Init("ERROR")
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status": "success", "data": {"token": "test-token"}}`))
	})
	mux.Handle("/", handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	dir, err := os.MkdirTemp("", "tvdb_test")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	client := NewClient("test-key", dir)
	client.BaseURL = server.URL
	return client
}

func TestGetSeriesExtended(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/series/73739/extended" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status": "success", "data": {
			"id": 73739, "name": "Lost", "overview": "Stranded on an island.",
			"image": "https://artworks.thetvdb.com/poster.jpg",
			"firstAired": "2004-09-22", "year": "2004",
			"status": {"name": "Ended"}, "averageRuntime": 45,
			"genres": [{"name": "Drama"}],
			"artworks": [
				{"image": "https://artworks.thetvdb.com/banner.jpg", "type": 1, "score": 900},
				{"image": "https://artworks.thetvdb.com/fanart-bad.jpg", "type": 3, "score": 5},
				{"image": "https://artworks.thetvdb.com/fanart.jpg", "type": 3, "score": 100},
				{"image": "https://artworks.thetvdb.com/fanart-unscored.jpg", "type": 3}
			],
			"characters": [
				{"name": "Jack Shephard", "personName": "Matthew Fox", "peopleType": "Actor", "personImgURL": "https://artworks.thetvdb.com/fox.jpg"},
				{"name": "Kate Austen", "personName": "Evangeline Lilly", "peopleType": "Actor"},
				{"name": "", "personName": "J.J. Abrams", "peopleType": "Creator"}
			]
		}}`))
	})

	ext, err := client.GetSeriesExtended("73739")
	if err != nil {
		t.Fatalf("GetSeriesExtended: %v", err)
	}
	if ext.Name != "Lost" || ext.Image != "https://artworks.thetvdb.com/poster.jpg" {
		t.Fatalf("ext = %+v", ext)
	}
	if ext.Background() != "https://artworks.thetvdb.com/fanart.jpg" {
		t.Fatalf("Background() = %q, want the highest-scored type-3 artwork", ext.Background())
	}
	members := ext.CastMembers(10)
	if len(members) != 2 || members[0].Name != "Matthew Fox" || members[0].Character != "Jack Shephard" ||
		members[0].Photo != "https://artworks.thetvdb.com/fox.jpg" || members[1].Photo != "" {
		t.Fatalf("CastMembers() = %+v", members)
	}
	if ext.AverageRuntime != 45 || ext.Year != "2004" {
		t.Fatalf("runtime/year = %d/%q", ext.AverageRuntime, ext.Year)
	}
}

// TestDisplayLanguageTranslations covers the whole localization path: the
// TMDB-style tag converts to TVDB's ISO 639-3 code, series name/overview and
// episode text overlay from the translation endpoints, and untranslated
// fields keep the default-language record.
func TestDisplayLanguageTranslations(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/series/73739/extended":
			_, _ = w.Write([]byte(`{"status": "success", "data": {
				"id": 73739, "name": "Lost", "overview": "Stranded on an island."
			}}`))
		case "/series/73739/translations/deu":
			_, _ = w.Write([]byte(`{"status": "success", "data": {
				"name": "Lost (DE)", "overview": ""
			}}`))
		case "/series/73739/episodes/default":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 1, "number": 1, "name": "Pilot (1)", "overview": "The crash."},
				{"seasonNumber": 1, "number": 2, "name": "Pilot (2)"}
			]}, "links": {"next": null}}`))
		case "/series/73739/episodes/default/deu":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 1, "number": 1, "name": "Pilot (1, DE)", "overview": "Der Absturz."},
				{"seasonNumber": 1, "number": 2, "name": ""}
			]}, "links": {"next": null}}`))
		default:
			http.NotFound(w, r)
		}
	})
	lang3 := LanguageToISO3("de-DE")
	if lang3 != "deu" {
		t.Fatalf("LanguageToISO3(de-DE) = %q, want deu", lang3)
	}

	ext, err := client.GetSeriesExtendedTranslated("73739", lang3)
	if err != nil {
		t.Fatalf("GetSeriesExtendedTranslated: %v", err)
	}
	// Translated name wins; the empty translated overview keeps the default.
	if ext.Name != "Lost (DE)" || ext.Overview != "Stranded on an island." {
		t.Fatalf("translated ext = %q / %q", ext.Name, ext.Overview)
	}
	// The raw translation is exposed so callers can tell a real translation
	// from the overlaid fallback (the anime description path needs this).
	if name, overview := client.SeriesTranslation("73739", lang3); name != "Lost (DE)" || overview != "" {
		t.Fatalf("SeriesTranslation = %q / %q", name, overview)
	}

	episodes, err := client.GetSeriesEpisodesTranslated("73739", lang3)
	if err != nil {
		t.Fatalf("GetSeriesEpisodesTranslated: %v", err)
	}
	if episodes[0].Name != "Pilot (1, DE)" || episodes[0].Overview != "Der Absturz." {
		t.Fatalf("episode 1 = %+v, want the German overlay", episodes[0])
	}
	if episodes[1].Name != "Pilot (2)" {
		t.Fatalf("episode 2 = %+v, want the default name kept", episodes[1])
	}
}

// TestDisplayLanguageMissingTranslationFallsBack pins fail-open behavior: a
// 404 translation keeps the default record, English included: it is asked
// for once and the miss is cached.
func TestDisplayLanguageMissingTranslationFallsBack(t *testing.T) {
	var translationHits atomic.Int64
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/series/73739/extended":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"id": 73739, "name": "Lost"}}`))
		case strings.HasPrefix(r.URL.Path, "/series/73739/translations/"):
			translationHits.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})

	fin := LanguageToISO3("fi-FI")
	ext, err := client.GetSeriesExtendedTranslated("73739", fin)
	if err != nil || ext.Name != "Lost" {
		t.Fatalf("ext = %+v, err = %v, want the default record", ext, err)
	}
	if translationHits.Load() != 1 {
		t.Fatalf("translation hits = %d, want 1", translationHits.Load())
	}

	// The 404 is a cached answer: repeat requests must not re-ask TVDB.
	if _, err := client.GetSeriesExtendedTranslated("73739", fin); err != nil {
		t.Fatalf("second GetSeriesExtendedTranslated: %v", err)
	}
	if name, overview := client.SeriesTranslation("73739", fin); name != "" || overview != "" {
		t.Fatalf("SeriesTranslation = %q / %q, want empty", name, overview)
	}
	if translationHits.Load() != 1 {
		t.Fatalf("translation hits after repeat = %d, want still 1 (404 cached)", translationHits.Load())
	}

	// English (any region) asks for the eng translation once; its 404 is
	// cached like any other language's.
	if got := LanguageToISO3("en-GB"); got != EnglishISO3 {
		t.Fatalf("LanguageToISO3(en-GB) = %q, want %q", got, EnglishISO3)
	}
	if _, err := client.GetSeriesExtendedTranslated("73739", LanguageToISO3("en-GB")); err != nil {
		t.Fatalf("english GetSeriesExtendedTranslated: %v", err)
	}
	if _, err := client.GetSeriesExtendedTranslated("73739", LanguageToISO3("en-GB")); err != nil {
		t.Fatalf("second english GetSeriesExtendedTranslated: %v", err)
	}
	if translationHits.Load() != 2 {
		t.Fatalf("translation hits after en-GB = %d, want 2 (one eng lookup, then cached)", translationHits.Load())
	}
}

// TestEnglishDisplayLanguageRequestsEnglishTranslation pins the fix for
// non-English-origin series: TVDB's default record is the original language,
// so English (or an unset language) must ask for the eng translation for the
// series and its episodes, while other languages keep addressing their own.
func TestEnglishDisplayLanguageRequestsEnglishTranslation(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/series/383275/extended":
			_, _ = w.Write([]byte(`{"status": "success", "data": {
				"id": 383275, "name": "오징어 게임", "overview": "빚에 쫓기는 사람들."
			}}`))
		case "/series/383275/translations/eng":
			_, _ = w.Write([]byte(`{"status": "success", "data": {
				"name": "Squid Game", "overview": "Hundreds of cash-strapped players."
			}}`))
		case "/series/383275/translations/deu":
			_, _ = w.Write([]byte(`{"status": "success", "data": {
				"name": "Squid Game (DE)", "overview": ""
			}}`))
		case "/series/383275/episodes/default":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 1, "number": 1, "name": "무궁화 꽃이 피던 날", "overview": "첫 번째 게임."}
			]}, "links": {"next": null}}`))
		case "/series/383275/episodes/default/eng":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 1, "number": 1, "name": "Red Light, Green Light", "overview": "The first game."}
			]}, "links": {"next": null}}`))
		default:
			http.NotFound(w, r)
		}
	})

	for _, tag := range []string{"", "en", "en-US", "??"} {
		lang3 := LanguageToISO3(tag)
		if lang3 != "eng" {
			t.Fatalf("LanguageToISO3(%q) = %q, want %q", tag, lang3, "eng")
		}
		ext, err := client.GetSeriesExtendedTranslated("383275", lang3)
		if err != nil {
			t.Fatalf("GetSeriesExtendedTranslated(%q): %v", tag, err)
		}
		if ext.Name != "Squid Game" || ext.Overview != "Hundreds of cash-strapped players." {
			t.Fatalf("language %q: ext = %q / %q, want the English translation", tag, ext.Name, ext.Overview)
		}
		episodes, err := client.GetSeriesEpisodesTranslated("383275", lang3)
		if err != nil {
			t.Fatalf("GetSeriesEpisodesTranslated(%q): %v", tag, err)
		}
		if len(episodes) != 1 || episodes[0].Name != "Red Light, Green Light" || episodes[0].Overview != "The first game." {
			t.Fatalf("language %q: episodes = %+v, want the English overlay", tag, episodes)
		}
	}

	// Other languages still address their own translation; a missing
	// German overview keeps the default record's, not English.
	if lang3 := LanguageToISO3("de-DE"); lang3 != "deu" {
		t.Fatalf("LanguageToISO3(de-DE) = %q, want deu", lang3)
	}
	ext, err := client.GetSeriesExtendedTranslated("383275", "deu")
	if err != nil {
		t.Fatalf("german GetSeriesExtendedTranslated: %v", err)
	}
	if ext.Name != "Squid Game (DE)" || ext.Overview != "빚에 쫓기는 사람들." {
		t.Fatalf("german ext = %q / %q", ext.Name, ext.Overview)
	}

	// The untranslated getter is unchanged: "" means the raw default record.
	raw, err := client.GetSeriesExtended("383275")
	if err != nil || raw.Name != "오징어 게임" {
		t.Fatalf("GetSeriesExtended = %+v, err = %v, want the default record", raw, err)
	}
}

func TestGetSeriesEpisodesPaginates(t *testing.T) {
	var pageHits atomic.Int64
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/series/73739/episodes/default" {
			http.NotFound(w, r)
			return
		}
		pageHits.Add(1)
		switch r.URL.Query().Get("page") {
		case "0":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 1, "number": 1, "name": "Pilot (1)", "aired": "2004-09-22", "image": "https://img/e1.jpg"},
				{"seasonNumber": 0, "number": 1, "name": "Special", "aired": "2005-01-01"}
			]}, "links": {"next": "/series/73739/episodes/default?page=1"}}`))
		case "1":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 1, "number": 2, "name": "Pilot (2)", "aired": "2004-09-29"}
			]}, "links": {"next": null}}`))
		default:
			http.NotFound(w, r)
		}
	})

	episodes, err := client.GetSeriesEpisodes("73739")
	if err != nil {
		t.Fatalf("GetSeriesEpisodes: %v", err)
	}
	if len(episodes) != 3 {
		t.Fatalf("episodes = %d, want 3 across two pages", len(episodes))
	}
	if episodes[2].Name != "Pilot (2)" {
		t.Fatalf("last episode = %+v", episodes[2])
	}
	if got := pageHits.Load(); got != 2 {
		t.Fatalf("page hits = %d, want 2", got)
	}

	// Second call is fully served from the cache.
	if _, err := client.GetSeriesEpisodes("73739"); err != nil {
		t.Fatalf("cached GetSeriesEpisodes: %v", err)
	}
	if got := pageHits.Load(); got != 2 {
		t.Fatalf("page hits after cached call = %d, want 2", got)
	}
}

func TestExtendedSharedCacheAcrossInstances(t *testing.T) {
	var hits atomic.Int64
	var client *Client
	client = newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"status": "success", "data": {"id": 73739, "name": "Lost"}}`))
	})
	shared := metacache.New(nil, "tvdb")
	client.cache = shared

	if _, err := client.GetSeriesExtended("73739"); err != nil {
		t.Fatalf("first client: %v", err)
	}

	rebuilt := NewClientWithCache("test-key", client.dataDir, shared)
	rebuilt.BaseURL = client.BaseURL
	ext, err := rebuilt.GetSeriesExtended("73739")
	if err != nil {
		t.Fatalf("rebuilt client: %v", err)
	}
	if ext.Name != "Lost" {
		t.Fatalf("ext = %+v", ext)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (rebuilt client must reuse the shared cache)", got)
	}
}

func TestExtendedErrorsWithoutAPIKey(t *testing.T) {
	client := NewClient("", "")
	if _, err := client.GetSeriesExtended("73739"); err == nil {
		t.Fatal("expected error without API key")
	}
	if _, err := client.GetSeriesEpisodes("73739"); err == nil {
		t.Fatal("expected error without API key")
	}
	var nilClient *Client
	if _, err := nilClient.GetSeriesExtended("73739"); err == nil {
		t.Fatal("nil client must error, not panic")
	}
}

// A remote id that TVDB matches only as a movie must not resolve. Movie ids
// share numbers with unrelated series (movie 276 is Spirited Away, series 276
// is Soccer Aid), and every caller reads the result as a series id.
func TestResolveTVDBIDIgnoresMovieOnlyMatches(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/search/remoteid/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status": "success", "data": [
			{"movie": {"id": 276, "name": "Spirited Away"}}
		]}`))
	})

	if id, err := client.ResolveTVDBID("tt0245429"); err == nil {
		t.Fatalf("ResolveTVDBID = %q, want an error for a movie-only match", id)
	}
}

func TestResolveTVDBIDPicksSeriesOverMovie(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/search/remoteid/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status": "success", "data": [
			{"movie": {"id": 900}},
			{"series": {"id": 355480}}
		]}`))
	})

	id, err := client.ResolveTVDBID("tt9307686")
	if err != nil {
		t.Fatalf("ResolveTVDBID: %v", err)
	}
	if id != "355480" {
		t.Fatalf("ResolveTVDBID = %q, want the series id 355480", id)
	}
}

func TestSearchSeriesUsesSeriesEndpointAndNormalizesIDs(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("query") != "Solo Leveling" || r.URL.Query().Get("type") != "series" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":[
			{"objectID":"series-447898","name":"Solo Leveling","image_url":"https://art.test/solo.jpg"},
			{"tvdb_id":"451793","name_translated":"Solo Leveling: Arise"}
		]}`))
	})

	results, err := client.SearchSeries("Solo Leveling")
	if err != nil {
		t.Fatalf("SearchSeries: %v", err)
	}
	if len(results) != 2 || results[0].SeriesID() != "447898" || results[0].Title() != "Solo Leveling" || results[1].SeriesID() != "451793" || results[1].Title() != "Solo Leveling: Arise" {
		t.Fatalf("results = %+v", results)
	}
}

// TestSearchResultTitleFallsBackToRawTitle covers a result shape that carries
// only TVDB search's own "title" field, with neither name_translated nor
// name set — Title() must not skip straight past it to an empty string.
func TestSearchResultTitleFallsBackToRawTitle(t *testing.T) {
	cases := []struct {
		name   string
		result SearchResult
		want   string
	}{
		{"name_translated wins", SearchResult{NameTranslated: "Translated", RawTitle: "Raw", Name: "Plain"}, "Translated"},
		{"raw title used when no translation", SearchResult{RawTitle: "Raw Title", Name: "Plain"}, "Raw Title"},
		{"name is the last resort", SearchResult{Name: "Plain"}, "Plain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.result.Title(); got != tc.want {
				t.Fatalf("Title() = %q, want %q", got, tc.want)
			}
		})
	}
}

// A key TVDB will not accept comes back as a bare 401. The message is what the
// settings UI shows, so it has to say what to do about it.
func TestLoginRejectedKeyExplains401(t *testing.T) {
	logger.Init("ERROR")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	client := NewClient("rejected-key", t.TempDir())
	client.BaseURL = server.URL
	err := client.Ping()
	if err == nil {
		t.Fatal("expected a 401 to fail the ping")
	}
	if !strings.Contains(err.Error(), "built-in") {
		t.Errorf("error = %q, want it to point at the built-in key", err)
	}
}

func TestCredentialFingerprint(t *testing.T) {
	if credentialFingerprint("key") != credentialFingerprint("  key  ") {
		t.Error("fingerprint must ignore surrounding whitespace")
	}
	if credentialFingerprint("key") == credentialFingerprint("other") {
		t.Error("a changed key must change the fingerprint")
	}
	if credentialFingerprint("") != "" {
		t.Error("an empty key has nothing to fingerprint")
	}
}

// The persisted token is trusted for 25 days, so it has to be pinned to the key
// that minted it. Without that, replacing the API key kept authenticating as the
// old one until the stored token finally aged out — the new key looked like it
// had no effect.
func TestEnsureTokenRefreshesWhenKeyChanged(t *testing.T) {
	logger.Init("ERROR")
	var logins atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logins.Add(1)
		_, _ = w.Write([]byte(`{"status": "success", "data": {"token": "fresh-token"}}`))
	}))
	t.Cleanup(server.Close)

	// Not t.TempDir(): the persistence singleton keeps streamnzb.db open for the
	// life of the process, and its cleanup would fail the test on Windows.
	dir, err := os.MkdirTemp("", "tvdb_token_test")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	manager, err := persistence.GetManager(dir)
	if err != nil {
		t.Fatalf("state manager: %v", err)
	}
	// A token from the key the user just replaced, still well inside its life.
	if err := manager.Set(stateKey, tokenState{
		Token:       "stale-token",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		Fingerprint: credentialFingerprint("old-key"),
	}); err != nil {
		t.Fatalf("seed token: %v", err)
	}

	client := NewClient("new-key", dir)
	client.BaseURL = server.URL
	token, err := client.ensureToken(context.Background())
	if err != nil {
		t.Fatalf("ensureToken: %v", err)
	}
	if token != "fresh-token" {
		t.Errorf("token = %q, want the token minted for the new key", token)
	}

	// The same key reuses what was just persisted rather than logging in on
	// every rebuild of the client.
	rebuilt := NewClient("new-key", dir)
	rebuilt.BaseURL = server.URL
	if token, err = rebuilt.ensureToken(context.Background()); err != nil {
		t.Fatalf("ensureToken on rebuilt client: %v", err)
	}
	if token != "fresh-token" {
		t.Errorf("rebuilt token = %q, want the persisted one", token)
	}
	if got := logins.Load(); got != 1 {
		t.Errorf("logins = %d, want 1 (an unchanged key must reuse the stored token)", got)
	}
}

// The air-date lookup asks TVDB for one episode (#382). Jimmy Kimmel Live
// S24E2524 sits past the 3,000 episodes the full-list walk reaches, so it is
// only found by the server-side season/episode filter — and the walk must not
// run at all.
func TestGetSeriesEpisodeFiltersServerSide(t *testing.T) {
	var hits atomic.Int64
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/series/71998/episodes/default" || q.Get("page") != "0" || q.Get("season") == "" || q.Get("episodeNumber") == "" {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		switch q.Get("season") + "x" + q.Get("episodeNumber") {
		case "24x2524":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
				{"seasonNumber": 24, "number": 2524, "name": "Dave Grohl, Connie Britton", "aired": "2026-10-26"}
			]}, "links": {"next": null}}`))
		case "24x9999":
			_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": []}, "links": {"next": null}}`))
		default:
			http.NotFound(w, r)
		}
	})

	ep, ok, err := client.GetSeriesEpisode("71998", 24, 2524)
	if err != nil || !ok || ep.Aired != "2026-10-26" {
		t.Fatalf("GetSeriesEpisode = %+v, %v, %v; want S24E2524 aired 2026-10-26", ep, ok, err)
	}
	if _, _, err := client.GetSeriesEpisode("71998", 24, 2524); err != nil {
		t.Fatalf("cached GetSeriesEpisode: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (the second call is served from the cache)", got)
	}

	// No such episode, whether TVDB answers with an empty list or a 404, is
	// an answer rather than an error — and the 404 is cached like one.
	for _, number := range []int{9999, 8888, 8888} {
		if _, ok, err := client.GetSeriesEpisode("71998", 24, number); ok || err != nil {
			t.Fatalf("S24E%d: ok=%v err=%v, want not found without error", number, ok, err)
		}
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("upstream hits = %d, want 3 (the repeated 404 is cached)", got)
	}
}

// The filter is verified, not trusted: an answer holding other episodes —
// an API that ignored the filter and served the first page — yields nothing,
// never the wrong episode's date. A failing API is an error, not an absence.
func TestGetSeriesEpisodeNeverReturnsAnotherEpisode(t *testing.T) {
	client := newStubClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("season") == "1" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"status": "success", "data": {"episodes": [
			{"seasonNumber": 1, "number": 1, "aired": "2003-01-26"},
			{"seasonNumber": 24, "number": 2525, "aired": "2026-10-27"}
		]}, "links": {"next": "/series/71998/episodes/default?page=1"}}`))
	})

	if _, ok, err := client.GetSeriesEpisode("71998", 24, 2524); ok || err != nil {
		t.Fatalf("ok=%v err=%v, want not found: no returned episode is S24E2524", ok, err)
	}
	if _, ok, err := client.GetSeriesEpisode("71998", 1, 2); ok || err == nil {
		t.Fatalf("ok=%v err=%v, want an error from a failing API", ok, err)
	}
	if _, _, err := NewClient("", t.TempDir()).GetSeriesEpisode("71998", 24, 2524); err == nil {
		t.Fatal("a client without an API key must error, not report the episode absent")
	}
}
