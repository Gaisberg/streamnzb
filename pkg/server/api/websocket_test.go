package api

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dreulavelle/jhin/rank"

	"streamnzb/pkg/core/config"
)

// A profile whose pattern cannot compile would be skipped by the ranking
// reload — its streams would silently stop filtering — so the save must be
// rejected instead.
func TestValidateConfigRejectsUncompilableFilterProfile(t *testing.T) {
	s := &Server{}

	spec := rank.Default()
	spec.Require = []string{"("}
	cfg := &config.Config{
		FilterProfiles: []config.FilterProfileConfig{{Name: "Broken", Ranking: &spec}},
	}

	errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateFilterProfiles: true})
	if got := errs["filter_profiles.0.ranking"]; got == "" {
		t.Fatalf("expected a compile error for the broken pattern, got %#v", errs)
	}
}

func TestValidateConfigRejectsMalformedExternalCatalogURLWithoutPanicking(t *testing.T) {
	s := &Server{}
	cfg := &config.Config{MetadataProfiles: []config.MetadataProfileConfig{{
		Name: "Default",
		ExternalCatalogs: []config.ExternalCatalogConfig{{
			ID:          "external.bad-url",
			Name:        "Broken source",
			Kind:        "mdblist",
			ManifestURL: "https://exa mple.com/lists/owner/slug",
			RemoteType:  "movie",
			RemoteID:    "owner/slug",
		}},
	}}}
	err := s.validateConfig(cfg)
	if got := err["metadata_profiles.0.external_catalogs.0.manifest_url"]; got == "" {
		t.Fatalf("malformed external URL was not rejected: %#v", err)
	}
}

// The source priority lists let a profile put Cinemeta anywhere in the movie
// or series order; the config save must accept it exactly like every other
// recognized source, including as the only source.
func TestValidateConfigAcceptsCinemetaInSourceOrders(t *testing.T) {
	s := &Server{}
	cfg := &config.Config{MetadataProfiles: []config.MetadataProfileConfig{{
		Name:          "Default",
		MovieSources:  []string{"cinemeta"},
		SeriesSources: []string{"tvdb", "cinemeta", "tmdb"},
		AnimeSources:  []string{"tvdb", "kitsu"},
	}}}
	errs := s.validateConfig(cfg)
	for _, key := range []string{"metadata_profiles.0.movie_sources", "metadata_profiles.0.series_sources", "metadata_profiles.0.anime_sources"} {
		if got := errs[key]; got != "" {
			t.Fatalf("%s: unexpected error %q", key, got)
		}
	}
}

// An unknown entry is reported rather than dropped: a typo would otherwise
// shorten the fallback chain with nothing to show for it.
func TestValidateConfigRejectsUnknownMetadataSources(t *testing.T) {
	s := &Server{}
	cfg := &config.Config{MetadataProfiles: []config.MetadataProfileConfig{{
		Name:          "Default",
		MovieSources:  []string{"tmdb", "netflix"},
		SeriesSources: []string{"disney+"},
		// Cinemeta cannot serve anime, so it is not a valid entry here even
		// though it is valid for the other two media types.
		AnimeSources: []string{"kitsu", "cinemeta"},
	}}}
	errs := s.validateConfig(cfg)
	for _, key := range []string{"metadata_profiles.0.movie_sources", "metadata_profiles.0.series_sources", "metadata_profiles.0.anime_sources"} {
		if got := errs[key]; got == "" {
			t.Fatalf("%s: expected an error for the unknown source, got none: %#v", key, errs)
		}
	}
}

// Both characters are structural in "/catalog/{type}/{id}/{extra}.json":
// parseCatalogPath splits on "/" and recognizes the optional extra segment by
// the "=" in it, so an id carrying either is parsed as something other than an
// id and the catalog becomes unreachable.
func TestValidateConfigRejectsStructuralCharactersInExternalCatalogID(t *testing.T) {
	for _, id := range []string{"external.has/slash", "external.has=equals"} {
		t.Run(id, func(t *testing.T) {
			s := &Server{}
			cfg := &config.Config{MetadataProfiles: []config.MetadataProfileConfig{{
				Name: "Default",
				ExternalCatalogs: []config.ExternalCatalogConfig{{
					ID:          id,
					Name:        "Source",
					ManifestURL: "https://example.com/manifest.json",
					RemoteType:  "movie",
					RemoteID:    "top",
				}},
			}}}
			if got := s.validateConfig(cfg)["metadata_profiles.0.external_catalogs.0.id"]; got == "" {
				t.Fatalf("%q was accepted as a catalog id", id)
			}
		})
	}
}

// The LAN allowlist is what makes a self-hosted catalog source reachable, so a
// typo in it has to be reported rather than silently leaving the source
// unreachable — and a catch-all has to be refused rather than quietly turning
// the SSRF guard off.
func TestValidateConfigChecksCatalogSourceNetworks(t *testing.T) {
	s := &Server{}
	if got := s.validateConfig(&config.Config{CatalogSourceNetworks: []string{"192.168.1.0/24", "10.0.0.7"}})["catalog_source_networks"]; got != "" {
		t.Fatalf("a valid allowlist was rejected: %q", got)
	}
	for _, entries := range [][]string{{"my-nas.local"}, {"0.0.0.0/0"}, {"192.168.1.0/24", " "}} {
		if got := s.validateConfig(&config.Config{CatalogSourceNetworks: entries})["catalog_source_networks"]; got == "" {
			t.Fatalf("%v was accepted", entries)
		}
	}
}

// catalog_source_networks is redacted from /api/config and has no dashboard
// control, so a bad value can only have come from CATALOG_SOURCE_NETWORKS or a
// hand-edited file — and the dashboard can neither display an error for it nor
// clear it. Validating it on every save would therefore reject every unrelated
// setting change with an error nothing in the UI can act on, locking the whole
// settings page until someone edits the file by hand.
func TestValidateConfigWithPlanIgnoresUneditedBadCatalogSourceNetworks(t *testing.T) {
	s := &Server{}
	cfg := &config.Config{
		KeepLogFiles:          7,
		CatalogSourceNetworks: []string{"my-nas.lan"},
	}
	// A patch that does not mention the field at all: the save must go through.
	plan := configValidationPlan{validateKeepLogFiles: true}
	if got := s.validateConfigWithPlan(cfg, plan)["catalog_source_networks"]; got != "" {
		t.Fatalf("an unedited bad allowlist blocked an unrelated save: %q", got)
	}
	// Editing the field itself must still report the problem.
	plan.validateCatalogSourceNetworks = true
	if got := s.validateConfigWithPlan(cfg, plan)["catalog_source_networks"]; got == "" {
		t.Fatal("editing the allowlist must report a bad entry")
	}
}

// NormalizeSources stores exactly the order that runs, so the editor never
// shows a source order the meta builders would not walk — and a profile saved
// by a build that still had the primary/backup pair stays saveable, with the
// fallback that pair implied preserved as a second entry.
func TestNormalizeSourcesWritesTheEffectiveOrder(t *testing.T) {
	profile := config.MetadataProfileConfig{
		Name: "Default",
		// Collapses to ["cinemeta"], which is not the movie default, so the
		// order survives normalization and proves the dropping happened.
		MovieSources:  []string{"cinemeta", "netflix", "cinemeta"},
		SeriesSources: nil,
	}
	profile.NormalizeSources()
	if !slices.Equal(profile.MovieSources, []string{"cinemeta"}) {
		t.Fatalf("unknown and repeated entries survived: %v", profile.MovieSources)
	}
	if profile.SeriesSources != nil {
		t.Fatalf("an order matching the default must stay unset, so the profile follows the default: %v", profile.SeriesSources)
	}

	legacy := config.MetadataProfileConfig{Name: "Default", SeriesSource: "tmdb"}
	legacy.NormalizeSources()
	if !slices.Equal(legacy.SeriesSources, []string{"tmdb", "tvdb"}) {
		t.Fatalf("the legacy pair's implicit fallback was lost: %v", legacy.SeriesSources)
	}
	errs := (&Server{}).validateConfig(&config.Config{MetadataProfiles: []config.MetadataProfileConfig{legacy}})
	if got := errs["metadata_profiles.0.series_sources"]; got != "" {
		t.Fatalf("a normalized legacy profile must validate cleanly, got %q", got)
	}
}

// NZB limits must be non-negative, and min size must not exceed max size —
// including when the contradiction only appears after a kind entry merges
// over the default entry.
func TestValidateConfigRejectsBadProfileLimits(t *testing.T) {
	s := &Server{}

	tests := []struct {
		name    string
		limits  map[string]*config.LimitsConfig
		errPath string
	}{
		{
			"negative size",
			map[string]*config.LimitsConfig{"default": {MaxSizeGB: -1}},
			"filter_profiles.0.limits.default",
		},
		{
			"negative age",
			map[string]*config.LimitsConfig{"movie": {MaxAgeDays: -1}},
			"filter_profiles.0.limits.movie",
		},
		{
			"min above max in one entry",
			map[string]*config.LimitsConfig{"default": {MinSizeGB: 10, MaxSizeGB: 5}},
			"filter_profiles.0.limits.default",
		},
		{
			"min above max across the merge",
			map[string]*config.LimitsConfig{"default": {MinSizeGB: 10}, "series": {MaxSizeGB: 5}},
			"filter_profiles.0.limits.series",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{
				FilterProfiles: []config.FilterProfileConfig{{Name: "Limits", Limits: tt.limits}},
			}
			errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateFilterProfiles: true})
			if got := errs[tt.errPath]; got == "" {
				t.Fatalf("expected an error at %s, got %#v", tt.errPath, errs)
			}
		})
	}

	// A valid spread passes.
	cfg := &config.Config{
		FilterProfiles: []config.FilterProfileConfig{{Name: "Limits", Limits: map[string]*config.LimitsConfig{
			"default": {MinSizeGB: 1, MaxSizeGB: 30, MaxAgeDays: 1200, MinGrabs: 3},
			"series":  {MaxSizeGB: 5},
		}}},
	}
	if errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateFilterProfiles: true}); len(errs) > 0 {
		t.Fatalf("expected no errors for valid limits, got %#v", errs)
	}
}

// A define library is data for profiles to reference: define-only, one
// namespace across every library, self-contained, and compiled as strictly as
// a profile's own rules.
func TestValidateConfigDefineLibraries(t *testing.T) {
	s := &Server{}
	define := func(name, when string) config.RuleConfig {
		return config.RuleConfig{Name: name, When: when, Action: config.RuleActionDefine}
	}
	plan := configValidationPlan{validateDefineLibraries: true, validateFilterProfiles: true}

	t.Run("a profile referencing a library define is valid", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{{Name: "Tiers", Rules: []config.RuleConfig{define("T1", `group == "GRP"`)}}},
			FilterProfiles:  []config.FilterProfileConfig{{Name: "Mine", Rules: []config.RuleConfig{{Name: "Bonus", When: `matched("T1")`, Points: 500}}}},
		}
		if errs := s.validateConfigWithPlan(cfg, plan); len(errs) > 0 {
			t.Fatalf("expected no errors, got %#v", errs)
		}
	})

	t.Run("only define rules are allowed", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{{Name: "Tiers", Rules: []config.RuleConfig{
				{Name: "Sneaky", When: "true", Action: config.RuleActionScore, Points: 500},
			}}},
		}
		errs := s.validateConfigWithPlan(cfg, plan)
		if got := errs["define_libraries.0.rules"]; !strings.Contains(got, "only contain define rules") {
			t.Fatalf("expected the define-only refusal, got %#v", errs)
		}
	})

	t.Run("define names are one namespace across libraries", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{
				{Name: "A", Rules: []config.RuleConfig{define("T1", "true")}},
				{Name: "B", Rules: []config.RuleConfig{define("t1", "true")}},
			},
		}
		errs := s.validateConfigWithPlan(cfg, plan)
		if got := errs["define_libraries.1.rules"]; !strings.Contains(got, `already in library "A"`) {
			t.Fatalf("expected the cross-library collision, got %#v", errs)
		}
	})

	t.Run("a broken define fails the library, not the profiles", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{{Name: "Tiers", Rules: []config.RuleConfig{define("Broken", "group ==")}}},
		}
		errs := s.validateConfigWithPlan(cfg, plan)
		if errs["define_libraries.0.rules"] == "" {
			t.Fatalf("expected a compile error on the library, got %#v", errs)
		}
	})

	t.Run("a library must be self-contained", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{{Name: "Tiers", Rules: []config.RuleConfig{define("Leans", `matched("Profile rule")`)}}},
			FilterProfiles:  []config.FilterProfileConfig{{Name: "Mine", Rules: []config.RuleConfig{{Name: "Profile rule", When: "true", Points: 1}}}},
		}
		errs := s.validateConfigWithPlan(cfg, plan)
		if got := errs["define_libraries.0.rules"]; !strings.Contains(got, `matched("Profile rule") names no rule`) {
			t.Fatalf("expected the self-containment refusal, got %#v", errs)
		}
	})

	t.Run("removing a referenced define breaks the profile save", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{{Name: "Tiers"}},
			FilterProfiles:  []config.FilterProfileConfig{{Name: "Mine", Rules: []config.RuleConfig{{Name: "Bonus", When: `matched("T1")`, Points: 500}}}},
		}
		errs := s.validateConfigWithPlan(cfg, plan)
		if got := errs["filter_profiles.0.ranking"]; !strings.Contains(got, `matched("T1") names no rule`) {
			t.Fatalf("expected the profile to stop compiling, got %#v", errs)
		}
	})

	t.Run("the source snapshot must be a define code", func(t *testing.T) {
		cfg := &config.Config{
			DefineLibraries: []config.DefineLibraryConfig{{
				Name:   "Tiers",
				Source: &config.ProfileSourceConfig{URL: "https://example.com/lib.txt", Code: "SNZBP1:abc"},
			}},
		}
		errs := s.validateConfigWithPlan(cfg, plan)
		if got := errs["define_libraries.0.source"]; !strings.Contains(got, "SNZBD1:") {
			t.Fatalf("expected the prefix refusal, got %#v", errs)
		}
	})
}

// A define_libraries patch revalidates the filter profiles too: a library
// edit can rename or remove a define a profile references.
func TestDefineLibraryPatchRevalidatesProfiles(t *testing.T) {
	body := []byte(`{"define_libraries": []}`)
	plan := validationPlanFromPatch(body, &config.Config{}, &config.Config{})
	if !plan.validateDefineLibraries || !plan.validateFilterProfiles {
		t.Fatalf("plan = %+v, want define libraries and filter profiles validated", plan)
	}
}

func TestValidateConfigRejectsUnresolvedProwlarrIndexerPlaceholder(t *testing.T) {
	enabled := true
	s := &Server{}

	errs := s.validateConfig(&config.Config{
		KeepLogFiles: 9,
		Indexers: []config.IndexerConfig{{
			Enabled: &enabled,
			Name:    "Prowlarr",
			URL:     "http://[::1",
			APIPath: "{indexer_id}/api",
			Type:    "aggregator",
		}},
	})

	if got := errs["indexers.0.api_path"]; got == "" {
		t.Fatalf("expected api_path validation error, got %#v", errs)
	}
	if got := errs["indexers.0.url"]; got != "" {
		t.Fatalf("expected placeholder validation to stop ping before url validation, got url error %q", got)
	}
}

func TestValidateConfigWithPlanIgnoresUnchangedInvalidProviderDuringEdit(t *testing.T) {
	enabled := true
	disabled := false
	s := &Server{}

	current := &config.Config{
		Providers: []config.Provider{
			{Enabled: &enabled},
			{Enabled: &disabled, Host: "provider.example"},
		},
	}
	next := &config.Config{
		Providers: []config.Provider{
			{Enabled: &enabled},
			{Enabled: &disabled, Host: "provider.example", Name: "Updated"},
		},
	}
	body, err := json.Marshal(map[string]interface{}{"providers": next.Providers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if got := errs["providers.0.host"]; got != "" {
		t.Fatalf("expected unchanged invalid provider to be ignored during unrelated edit, got %q", got)
	}
}

// Reordering providers rewrites their priority and nothing else. Every entry
// still points at a server it pointed at before, so none may be dialed: one
// provider that is down would otherwise refuse the whole reorder. The enabled
// provider has no host, so a dial attempt surfaces as a host error.
func TestValidateConfigProviderReorderDoesNotDial(t *testing.T) {
	enabled := true
	disabled := false
	s := &Server{}

	broken := config.Provider{Enabled: &enabled, Name: "Broken"}
	other := config.Provider{Enabled: &disabled, Name: "Other", Host: "provider.example"}
	current := &config.Config{Providers: []config.Provider{broken, other}}
	next := &config.Config{Providers: []config.Provider{other, broken}}

	body, err := json.Marshal(map[string]interface{}{"providers": next.Providers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	for key, msg := range errs {
		t.Errorf("reorder must not validate unchanged providers, got %s: %q", key, msg)
	}
}

// A disabled provider is never dialed, so one saved while disabled was never
// checked; switching it on must be, or a provider whose credentials are
// already rejected is "enabled successfully". The provider has no host, so a
// dial attempt surfaces as a host error.
func TestValidateConfigProviderEnableDials(t *testing.T) {
	enabled, disabled := true, false
	s := &Server{}
	current := &config.Config{Providers: []config.Provider{{Enabled: &disabled, Name: "Broken", Connections: 10}}}
	next := &config.Config{Providers: []config.Provider{{Enabled: &enabled, Name: "Broken", Connections: 10}}}

	body, err := json.Marshal(map[string]interface{}{"providers": next.Providers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if errs["providers.0.host"] == "" {
		t.Fatalf("enabling a provider must validate it, got %v", errs)
	}

	// Switching it off again needs no dial.
	body, _ = json.Marshal(map[string]interface{}{"providers": current.Providers})
	if errs := s.validateConfigWithPlan(current, validationPlanFromPatch(body, next, current)); len(errs) != 0 {
		t.Fatalf("disabling must not validate, got %v", errs)
	}
}

// Same for indexers: a reorder changes no indexer, so none is pinged and one
// that is down cannot refuse it. The URL is unroutable, so a ping would fail.
func TestValidateConfigIndexerReorderDoesNotPing(t *testing.T) {
	s := &Server{}
	broken := config.IndexerConfig{Name: "Broken", URL: "http://127.0.0.1:1", APIKey: "k", TimeoutSeconds: 1}
	other := config.IndexerConfig{Name: "Other", URL: "http://127.0.0.1:2", APIKey: "k", TimeoutSeconds: 1}
	current := &config.Config{Indexers: []config.IndexerConfig{broken, other}}
	next := &config.Config{Indexers: []config.IndexerConfig{other, broken}}

	body, err := json.Marshal(map[string]interface{}{"indexers": next.Indexers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	for key, msg := range errs {
		t.Errorf("reorder must not validate unchanged indexers, got %s: %q", key, msg)
	}
}

// The provider expiry is a note for the UI. Editing only it must not dial the
// provider (a connection counted against the account, and a failed save while
// the server is down), but a malformed date is still refused. The provider has
// no host, so any dial attempt would surface as providers.0.host.
func TestValidateConfigProviderSubscriptionExpiryEditDoesNotDial(t *testing.T) {
	enabled := true
	s := &Server{}
	provider := func(expiry string) config.Provider {
		return config.Provider{Enabled: &enabled, Name: "Paid", SubscriptionExpiresAt: expiry}
	}
	current := &config.Config{Providers: []config.Provider{provider("2027-03-15")}}

	for _, tc := range []struct {
		expiry  string
		wantErr bool
	}{
		{"2028-03-15", false},
		{"", false},
		{"15/03/2028", true},
	} {
		next := &config.Config{Providers: []config.Provider{provider(tc.expiry)}}
		body, err := json.Marshal(map[string]interface{}{"providers": next.Providers})
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
		if got := errs["providers.0.subscription_expires_at"]; (got != "") != tc.wantErr {
			t.Fatalf("expiry %q: error = %q, want error %v", tc.expiry, got, tc.wantErr)
		}
		if got := errs["providers.0.host"]; got != "" {
			t.Fatalf("expiry %q: provider was validated by dial: %q", tc.expiry, got)
		}
	}
}

func TestValidateConfigWithPlanAllowsProviderDeleteDespiteOtherInvalidProvider(t *testing.T) {
	enabled := true
	disabled := false
	s := &Server{}

	current := &config.Config{
		Providers: []config.Provider{
			{Enabled: &enabled},
			{Enabled: &disabled, Host: "provider.example"},
		},
	}
	next := &config.Config{
		Providers: []config.Provider{
			{Enabled: &enabled},
		},
	}
	body, err := json.Marshal(map[string]interface{}{"providers": next.Providers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if got := errs["providers.0.host"]; got != "" {
		t.Fatalf("expected provider delete to skip unrelated provider validation, got %q", got)
	}
}

func TestValidateConfigWithPlanIgnoresUnchangedInvalidIndexerDuringEdit(t *testing.T) {
	enabled := true
	disabled := false
	s := &Server{}

	current := &config.Config{
		KeepLogFiles: 9,
		Indexers: []config.IndexerConfig{
			{Enabled: &enabled, Name: "Broken", Type: "aggregator"},
			{Enabled: &disabled, Name: "Valid", URL: "https://indexer.example"},
		},
	}
	next := &config.Config{
		KeepLogFiles: 9,
		Indexers: []config.IndexerConfig{
			{Enabled: &enabled, Name: "Broken", Type: "aggregator"},
			{Enabled: &disabled, Name: "Updated", URL: "https://indexer.example"},
		},
	}
	body, err := json.Marshal(map[string]interface{}{"indexers": next.Indexers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if got := errs["indexers.0.url"]; got != "" {
		t.Fatalf("expected unchanged invalid indexer to be ignored during unrelated edit, got %q", got)
	}
}

func TestValidateConfigWithPlanAllowsIndexerDeleteDespiteOtherInvalidIndexer(t *testing.T) {
	enabled := true
	disabled := false
	s := &Server{}

	current := &config.Config{
		KeepLogFiles: 9,
		Indexers: []config.IndexerConfig{
			{Enabled: &enabled, Name: "Broken", Type: "aggregator"},
			{Enabled: &disabled, Name: "Valid", URL: "https://indexer.example"},
		},
	}
	next := &config.Config{
		KeepLogFiles: 9,
		Indexers: []config.IndexerConfig{
			{Enabled: &enabled, Name: "Broken", Type: "aggregator"},
		},
	}
	body, err := json.Marshal(map[string]interface{}{"indexers": next.Indexers})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
	if got := errs["indexers.0.url"]; got != "" {
		t.Fatalf("expected indexer delete to skip unrelated indexer validation, got %q", got)
	}
}

func TestValidateConfigRejectsOutOfRangePlaybackStartupTimeout(t *testing.T) {
	s := &Server{}

	errs := s.validateConfig(&config.Config{
		KeepLogFiles:                  9,
		NZBHistoryRetentionDays:       90,
		PlaybackStartupTimeoutSeconds: 0,
	})

	if got := errs["playback_startup_timeout_seconds"]; got == "" {
		t.Fatalf("expected playback startup timeout validation error, got %#v", errs)
	}
}

func TestValidateConfigRejectsInvalidGlobalIndexerProxyURL(t *testing.T) {
	s := &Server{}

	errs := s.validateConfig(&config.Config{
		KeepLogFiles:                  9,
		NZBHistoryRetentionDays:       90,
		PlaybackStartupTimeoutSeconds: 5,
		IndexerProxyURL:               "socks5://127.0.0.1:1080",
	})

	if got := errs["indexer_proxy_url"]; got == "" {
		t.Fatalf("expected global indexer proxy validation error, got %#v", errs)
	}
}

func TestValidateConfigRejectsUnreachableGlobalIndexerProxyURL(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	s := &Server{}
	enabled := true
	errs := s.validateConfig(&config.Config{
		KeepLogFiles:                  9,
		NZBHistoryRetentionDays:       90,
		PlaybackStartupTimeoutSeconds: 5,
		IndexerProxyURL:               "http://" + addr,
		Indexers: []config.IndexerConfig{{
			Enabled: &enabled,
			Name:    "BrokenIndexer",
			URL:     "http://example.invalid",
			APIPath: "/api",
			APIKey:  "abc",
			Type:    "newznab",
		}},
	})

	if got := errs["indexer_proxy_url"]; got == "" {
		t.Fatalf("expected global indexer proxy reachability error, got %#v", errs)
	}
}

// A plan is valid when every attempt in it is. There are no cross-field rules
// left, so the checks are per attempt and name the attempt that failed.
func TestValidateConfigWithPlanChecksEveryAttempt(t *testing.T) {
	s := &Server{}

	cfg := &config.Config{
		MovieSearchQueries: []config.SearchQueryConfig{
			config.DefaultMoviePlan("MovieQuery01"),
			{Name: "Empty"},
			{Name: "BadTarget", Attempts: []config.SearchAttempt{{Address: "id", Target: "episode"}}},
		},
		SeriesSearchQueries: []config.SearchQueryConfig{
			config.DefaultTVPlan("TVQuery01"),
			{Name: "AbsoluteByID", Attempts: []config.SearchAttempt{{Address: "id", Target: "absolute"}}},
			{Name: "BadStop", Attempts: []config.SearchAttempt{{Address: "id", Target: "episode"}}, Stop: "sometimes"},
			{Name: "NoThreshold", Attempts: []config.SearchAttempt{{Address: "id", Target: "episode"}}, Stop: "enough_hits"},
			{Name: "Threshold", Attempts: []config.SearchAttempt{{Address: "id", Target: "episode"}}, Stop: "enough_hits", MinHits: 10},
		},
	}

	errs := s.validateConfigWithPlan(cfg, configValidationPlan{
		validateMovieSearchQueries:  true,
		validateSeriesSearchQueries: true,
	})
	for _, ok := range []string{"movie_search_queries.0", "series_search_queries.0"} {
		for field := range errs {
			if strings.HasPrefix(field, ok+".") {
				t.Errorf("expected the stock plan to validate, got %s = %q", field, errs[field])
			}
		}
	}
	if errs["movie_search_queries.1.attempts"] == "" {
		t.Error("expected a plan with no attempts to be rejected")
	}
	if errs["movie_search_queries.2.attempts.0.target"] == "" {
		t.Error("expected a movie attempt with a target to be rejected")
	}
	if errs["series_search_queries.1.attempts.0.target"] == "" {
		t.Error("expected an absolute episode number addressed by id to be rejected")
	}
	if errs["series_search_queries.2.stop"] == "" {
		t.Error("expected an unknown stop rule to be rejected")
	}
	if errs["series_search_queries.3.min_hits"] == "" {
		t.Error("expected an enough_hits plan without a threshold to be rejected")
	}
	for field := range errs {
		if strings.HasPrefix(field, "series_search_queries.4.") {
			t.Errorf("expected an enough_hits plan with a threshold to validate, got %s = %q", field, errs[field])
		}
	}
}

func TestValidateConfigWithPlanGlobalProxyPassesWhenAnyIndexerReachable(t *testing.T) {
	enabled := true
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "ok.indexer" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	s := &Server{}
	cfg := &config.Config{
		IndexerProxyURL: proxy.URL,
		Indexers: []config.IndexerConfig{
			{
				Enabled: &enabled,
				Name:    "Failing",
				URL:     "http://fail.indexer",
				APIPath: "/api",
				APIKey:  "abc",
				Type:    "newznab",
			},
			{
				Enabled: &enabled,
				Name:    "Healthy",
				URL:     "http://ok.indexer",
				APIPath: "/api",
				APIKey:  "abc",
				Type:    "newznab",
			},
		},
	}

	errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateIndexerProxyURL: true})
	if got := errs["indexer_proxy_url"]; got != "" {
		t.Fatalf("expected global proxy verification to pass when one indexer is reachable, got %q", got)
	}
}

func TestValidateConfigWithPlanGlobalProxyFailsWhenNoIndexerReachable(t *testing.T) {
	enabled := true
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	s := &Server{}
	cfg := &config.Config{
		IndexerProxyURL: proxy.URL,
		Indexers: []config.IndexerConfig{{
			Enabled: &enabled,
			Name:    "Failing",
			URL:     "http://fail.indexer",
			APIPath: "/api",
			APIKey:  "abc",
			Type:    "newznab",
		}},
	}

	errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateIndexerProxyURL: true})
	got := errs["indexer_proxy_url"]
	if got == "" {
		t.Fatalf("expected global proxy verification error, got %#v", errs)
	}
	if !strings.Contains(got, "could not reach any enabled indexer") {
		t.Fatalf("expected aggregate global proxy error, got %q", got)
	}
}

func TestValidateConfigWithPlanIndexerProxyChecksIndexerConnection(t *testing.T) {
	enabled := true
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()

	s := &Server{}
	cfg := &config.Config{
		Indexers: []config.IndexerConfig{{
			Enabled:  &enabled,
			Name:     "Failing",
			URL:      "http://blocked.indexer",
			APIPath:  "/api",
			APIKey:   "abc",
			Type:     "newznab",
			ProxyURL: proxy.URL,
		}},
	}

	errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateIndexers: true})
	if got := errs["indexers.0.url"]; got == "" {
		t.Fatalf("expected indexer connectivity error, got %#v", errs)
	}
	if got := errs["indexers.0.proxy_url"]; got != "" {
		t.Fatalf("expected no standalone proxy reachability error, got %q", got)
	}
}

func TestValidateConfigRejectsMalformedIndexerSubscriptionExpiry(t *testing.T) {
	disabled := false
	s := &Server{}
	cfg := &config.Config{
		Indexers: []config.IndexerConfig{
			{Enabled: &disabled, Name: "Bad", URL: "https://a.example", SubscriptionExpiresAt: "15/03/2027"},
			{Enabled: &disabled, Name: "Good", URL: "https://b.example", SubscriptionExpiresAt: "2027-03-15"},
			{Enabled: &disabled, Name: "None", URL: "https://c.example"},
		},
	}

	errs := s.validateConfigWithPlan(cfg, configValidationPlan{validateIndexers: true})
	if got := errs["indexers.0.subscription_expires_at"]; got == "" {
		t.Fatalf("expected a malformed expiry to be rejected even on a disabled indexer, got %#v", errs)
	}
	if got := errs["indexers.1.subscription_expires_at"]; got != "" {
		t.Fatalf("expected a valid expiry to pass, got %q", got)
	}
	if got := errs["indexers.2.subscription_expires_at"]; got != "" {
		t.Fatalf("expected an absent expiry to pass, got %q", got)
	}
}

// The expiry is a note for the UI. Editing only it must not spend an API hit
// on a ping, nor fail the save because the indexer is down right now — but a
// malformed date is still refused.
func TestValidateConfigSubscriptionExpiryEditDoesNotPingIndexer(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	enabled := true
	s := &Server{}
	indexer := func(expiry string) config.IndexerConfig {
		return config.IndexerConfig{Enabled: &enabled, Name: "Paid", URL: server.URL, APIKey: "k", SubscriptionExpiresAt: expiry}
	}
	current := &config.Config{Indexers: []config.IndexerConfig{indexer("2027-03-15")}}

	for _, tc := range []struct {
		expiry  string
		wantErr bool
	}{
		{"2028-03-15", false},
		{"", false},
		{"15/03/2028", true},
	} {
		next := &config.Config{Indexers: []config.IndexerConfig{indexer(tc.expiry)}}
		body, err := json.Marshal(map[string]interface{}{"indexers": next.Indexers})
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		errs := s.validateConfigWithPlan(next, validationPlanFromPatch(body, current, next))
		if got := errs["indexers.0.subscription_expires_at"]; (got != "") != tc.wantErr {
			t.Fatalf("expiry %q: error = %q, want error %v", tc.expiry, got, tc.wantErr)
		}
		if len(errs) > 1 || (len(errs) == 1 && !tc.wantErr) {
			t.Fatalf("expiry %q: unexpected errors %#v", tc.expiry, errs)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("indexer was pinged %d times for expiry-only edits", got)
	}
}

func TestValidateConfigTMDBAndTVDBAPIKeys(t *testing.T) {
	// 1. Setup mock TMDB server
	tmdbMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/configuration" {
			authHeader := r.Header.Get("Authorization")
			if strings.Contains(authHeader, "correct_tmdb_key") {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"images":{}}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tmdbMock.Close()

	// 2. Setup mock TVDB server
	tvdbMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				if body["apikey"] == "correct_tvdb_key" {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"status":"success","data":{"token":"test_token"}}`))
					return
				}
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"failure","data":{}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tvdbMock.Close()

	// Set env overrides
	t.Setenv("STREAMNZB_TMDB_BASE_URL", tmdbMock.URL)
	t.Setenv("STREAMNZB_TVDB_BASE_URL", tvdbMock.URL)

	s := &Server{}

	// Test 1: Valid keys pass validation
	cfgValid := &config.Config{
		TMDBAPIKey: "correct_tmdb_key",
		TVDBAPIKey: "correct_tvdb_key",
	}
	errs := s.validateConfigWithPlan(cfgValid, configValidationPlan{
		validateTMDBAPIKey: true,
		validateTVDBAPIKey: true,
	})
	if len(errs) > 0 {
		t.Fatalf("expected valid TMDB/TVDB keys to pass, got errors: %#v", errs)
	}

	// Test 2: Invalid keys fail validation
	cfgInvalid := &config.Config{
		TMDBAPIKey: "wrong_tmdb_key",
		TVDBAPIKey: "wrong_tvdb_key",
	}
	errs = s.validateConfigWithPlan(cfgInvalid, configValidationPlan{
		validateTMDBAPIKey: true,
		validateTVDBAPIKey: true,
	})
	if errs["tmdb_api_key"] == "" {
		t.Error("expected tmdb_api_key error, got none")
	}
	if errs["tvdb_api_key"] == "" {
		t.Error("expected tvdb_api_key error, got none")
	}

	// Test 3: Empty keys are skipped/pass validation
	cfgEmpty := &config.Config{
		TMDBAPIKey: "",
		TVDBAPIKey: "",
	}
	errs = s.validateConfigWithPlan(cfgEmpty, configValidationPlan{
		validateTMDBAPIKey: true,
		validateTVDBAPIKey: true,
	})
	if len(errs) > 0 {
		t.Fatalf("expected empty keys to pass, got errors: %#v", errs)
	}
}

// Deleting a rule has to survive the save. The save path unmarshals the patch
// over the current config, and encoding/json keeps what the patch does not
// mention, so without clearPatchedFilterProfiles the deleted rule would come
// straight back.
func TestClearPatchedFilterProfilesDropsDeletedRule(t *testing.T) {
	profile := config.DefaultFilterProfile()
	profile.Rules = []config.RuleConfig{
		{Name: "Keep", When: "dolbyVision", Points: 100},
		{Name: "Delete me", When: "seasonPack", Points: 200},
	}
	current := &config.Config{FilterProfiles: []config.FilterProfileConfig{profile}}
	currentJSON, err := json.Marshal(current)
	if err != nil {
		t.Fatalf("marshal current: %v", err)
	}

	// The UI sends the profile back with the second rule gone.
	body, err := json.Marshal(map[string]any{
		"filter_profiles": []map[string]any{{
			"name":   profile.Name,
			"preset": profile.Preset,
			"rules": []map[string]any{
				{"name": "Keep", "when": "dolbyVision", "points": 100},
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	var newCfg config.Config
	if err := json.Unmarshal(currentJSON, &newCfg); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	clearPatchedFilterProfiles(body, &newCfg)
	if err := json.Unmarshal(body, &newCfg); err != nil {
		t.Fatalf("apply patch: %v", err)
	}

	if len(newCfg.FilterProfiles) != 1 {
		t.Fatalf("expected 1 filter profile, got %d", len(newCfg.FilterProfiles))
	}
	rules := newCfg.FilterProfiles[0].Rules
	if len(rules) != 1 || rules[0].Name != "Keep" {
		t.Fatalf("rules = %+v, want only the kept one", rules)
	}
}

// A save that does not mention filter profiles must leave them untouched.
func TestClearPatchedFilterProfilesLeavesUnrelatedPatchAlone(t *testing.T) {
	cfg := &config.Config{FilterProfiles: []config.FilterProfileConfig{config.DefaultFilterProfile()}}
	clearPatchedFilterProfiles([]byte(`{"keep_log_files":9}`), cfg)
	if len(cfg.FilterProfiles) != 1 {
		t.Fatalf("expected filter profiles preserved, got %d", len(cfg.FilterProfiles))
	}
}

func TestValidateConfigChecksCollections(t *testing.T) {
	s := &Server{}
	validate := func(collections ...config.CatalogCollection) map[string]string {
		return s.validateConfig(&config.Config{MetadataProfiles: []config.MetadataProfileConfig{{Name: "Default", Collections: collections}}})
	}
	valid := config.CatalogCollection{
		ID: "a", Name: "Films", Shape: "landscape", Poster: "https://img.test/p.png", Background: "http://nas.lan/b.jpg",
		// A catalog the profile has since dropped keeps its place.
		Catalogs: []string{"tmdb.popular.movie", "external.gone"},
	}
	for key, msg := range validate(valid) {
		if strings.Contains(key, "collections") {
			t.Fatalf("valid collection refused: %s: %s", key, msg)
		}
	}
	errs := validate(valid,
		config.CatalogCollection{ID: "a", Name: "Same id"},
		config.CatalogCollection{Name: " ", Shape: "round", Poster: "tile.png", Background: "ftp://img.test/b.jpg", Logo: "javascript:alert(1)"},
	)
	for _, key := range []string{"1.id", "2.id", "2.name", "2.shape", "2.poster", "2.background", "2.logo"} {
		if errs["metadata_profiles.0.collections."+key] == "" {
			t.Errorf("%s was accepted: %#v", key, errs)
		}
	}
}
