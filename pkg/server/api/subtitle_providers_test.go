package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"streamnzb/pkg/core/config"
)

// subtitleSaveServer is a Server whose config is saved to a temp file. The
// reload that normally follows a save is held off, so only the save pipeline runs.
func subtitleSaveServer(t *testing.T, providers ...config.SubtitleProvider) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	s := &Server{config: &config.Config{
		AddonBaseURL:      "http://localhost:7000",
		LoadedPath:        path,
		SubtitleProviders: providers,
	}}
	s.reloadActive = true
	return s, path
}

func saveSubtitlePatch(t *testing.T, s *Server, patch map[string]any) (map[string]string, string) {
	t.Helper()
	body, _ := json.Marshal(patch)
	_, fieldErrors, msg := s.applyConfigPatch(body)
	return fieldErrors, msg
}

// listPatch is a whole-list update with the precondition a client must send: the
// listPatch is the whole-list update the settings page sends.
func listPatch(next []config.SubtitleProvider) map[string]any {
	return map[string]any{"subtitle_providers": next}
}

func subA() config.SubtitleProvider {
	return config.SubtitleProvider{Name: "A", URL: "https://a.example.com/apikey=KEY-A/manifest.json"}
}

func subB() config.SubtitleProvider {
	return config.SubtitleProvider{Name: "B", URL: "https://b.example.com/apikey=KEY-B/manifest.json"}
}

func TestSubtitleProvidersSavePersistsAndKeepsOthers(t *testing.T) {
	s, path := subtitleSaveServer(t)
	if errs, msg := saveSubtitlePatch(t, s, listPatch([]config.SubtitleProvider{subA(), subB()})); len(errs) != 0 || msg != "" {
		t.Fatalf("save: %v %q", errs, msg)
	}
	var onDisk config.Config
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &onDisk) != nil {
		t.Fatalf("read back: %v", err)
	}
	if !reflect.DeepEqual(onDisk.SubtitleProviders, []config.SubtitleProvider{subA(), subB()}) {
		t.Fatalf("not persisted: %v", onDisk.SubtitleProviders)
	}

	// An unrelated save carries no subtitle_providers key and must keep both.
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "DEBUG"}); len(errs) != 0 || msg != "" {
		t.Fatalf("unrelated save: %v %q", errs, msg)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{subA(), subB()}) {
		t.Fatalf("an unrelated save changed the providers: %v", s.config.SubtitleProviders)
	}

	// Replacing one provider's URL leaves the other's credential untouched.
	replaced := config.SubtitleProvider{Name: "B", URL: "https://b.example.com/apikey=KEY-B2/manifest.json"}
	if errs, _ := saveSubtitlePatch(t, s, listPatch([]config.SubtitleProvider{subA(), replaced})); len(errs) != 0 {
		t.Fatalf("replace: %v", errs)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{subA(), replaced}) {
		t.Fatalf("after replace: %v", s.config.SubtitleProviders)
	}

	// Removing one keeps the other; removing all turns the feature off.
	if errs, _ := saveSubtitlePatch(t, s, listPatch([]config.SubtitleProvider{replaced})); len(errs) != 0 {
		t.Fatalf("remove: %v", errs)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{replaced}) {
		t.Fatalf("after remove: %v", s.config.SubtitleProviders)
	}
	if errs, _ := saveSubtitlePatch(t, s, listPatch([]config.SubtitleProvider{})); len(errs) != 0 || len(s.config.SubtitleProviders) != 0 {
		t.Fatalf("clearing: %v %v", errs, s.config.SubtitleProviders)
	}
}

func TestSubtitleProvidersSaveRejectsBadListsWithoutEchoingThem(t *testing.T) {
	s, _ := subtitleSaveServer(t, subA())
	tooMany := make([]config.SubtitleProvider, 6)
	for i := range tooMany {
		tooMany[i] = config.SubtitleProvider{Name: string(rune('A' + i)), URL: "https://p" + string(rune('a'+i)) + ".example.com/manifest.json"}
	}
	for name, list := range map[string][]config.SubtitleProvider{
		"http":      {{Name: "X", URL: "http://x.example.com/apikey=KEY-X/manifest.json"}},
		"userinfo":  {{Name: "X", URL: "https://user:pw@x.example.com/apikey=KEY-X/manifest.json"}},
		"duplicate": {subA(), {Name: "Other", URL: subA().URL}},
		"too many":  tooMany,
	} {
		errs, _ := saveSubtitlePatch(t, s, listPatch(list))
		if len(errs) == 0 {
			t.Errorf("%s: accepted", name)
		}
		for _, msg := range errs {
			if strings.Contains(msg, "KEY-") || strings.Contains(msg, "example.com") {
				t.Errorf("%s: message echoes the URL: %q", name, msg)
			}
		}
		if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{subA()}) {
			t.Fatalf("%s: a refused save changed the live providers: %v", name, s.config.SubtitleProviders)
		}
	}
}

// A bad list that arrived outside the UI (a hand-edited file) must not veto
// unrelated saves: validation follows the keys in the patch.
func TestInvalidStoredSubtitleProvidersDoNotBlockOtherSaves(t *testing.T) {
	s, _ := subtitleSaveServer(t, config.SubtitleProvider{Name: "Bad", URL: "http://nope/manifest.json"})
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "DEBUG"}); len(errs) != 0 || msg != "" {
		t.Fatalf("unrelated save refused: %v %q", errs, msg)
	}
}

func TestSubtitleProviderURLsAreRedactedForNonAdmins(t *testing.T) {
	cfg := &config.Config{SubtitleProviders: []config.SubtitleProvider{subA(), subB()}}
	viewer, _ := json.Marshal(redactedConfigForViewer(cfg))
	if strings.Contains(string(viewer), "KEY-") || !strings.Contains(string(viewer), `"name":"A"`) {
		t.Fatalf("viewer config: %s", viewer)
	}
	admin, _ := json.Marshal(configForAdminAPI(cfg))
	if !strings.Contains(string(admin), "KEY-A") || !strings.Contains(string(admin), "KEY-B") {
		t.Fatalf("admin config lost the URLs the settings page needs to resend: %s", admin)
	}
}

func TestSubtitleProvidersSaveKeepsCaches(t *testing.T) {
	if cacheClearScopeForPatch([]byte(`{"subtitle_providers":[]}`)) != cacheClearNone {
		t.Fatal("saving subtitle providers must not clear the search or playlist caches")
	}
}

// F5: a whole-list update built from a stale snapshot must not write an old

// A self-hosted provider is a valid entry: reaching it is the connection-time
// allowlist's decision (catalog_source_networks), not the saved shape's.
func TestSubtitleProvidersSaveAcceptsSelfHostedHosts(t *testing.T) {
	s, _ := subtitleSaveServer(t)
	lan := []config.SubtitleProvider{{Name: "NAS", URL: "https://192.168.0.9:7000/manifest.json"}, {Name: "Local", URL: "https://subs.lan/manifest.json"}}
	if errs, msg := saveSubtitlePatch(t, s, listPatch(lan)); len(errs) != 0 || msg != "" {
		t.Fatalf("self-hosted providers refused: %v %q", errs, msg)
	}
}

// CR4: a replacement row is its own: it must not inherit a field from the row
// that held its place, and above all not that row's URL, which is a credential.
func TestSubtitleProviderReplacementRowsDoNotInheritFields(t *testing.T) {
	for name, tc := range map[string]struct {
		patch string // the replacement list, as sent
		field string // the field the refusal names
	}{
		"a name and no URL": {`[{"name":"A"},{"name":"B2"}]`, "subtitle_providers.0.url"},
		"a URL and no name": {`[{"url":"https://c1.example.com/apikey=KEY-C1/manifest.json"},{"name":"B","url":"https://c2.example.com/manifest.json"}]`, "subtitle_providers.0.name"},
		"a null URL":        {`[{"name":"A","url":null}]`, "subtitle_providers.0.url"},
		"a null name":       {`[{"name":null,"url":"https://c1.example.com/manifest.json"}]`, "subtitle_providers.0.name"},
		"an empty row":      {`[{}]`, "subtitle_providers.0.name"},
	} {
		s, path := subtitleSaveServer(t, subA(), subB())
		if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "INFO"}); len(errs) != 0 || msg != "" {
			t.Fatalf("%s: setup: %v %q", name, errs, msg)
		}
		before, _ := os.ReadFile(path)
		_, errs, msg := s.applyConfigPatch([]byte(`{"subtitle_providers":` + tc.patch + `}`))
		if errs[tc.field] == "" || msg != "" {
			t.Errorf("%s: want a refusal of %s, got (%v, %q)", name, tc.field, errs, msg)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: a refused save changed the file", name)
		}
		if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{subA(), subB()}) {
			t.Errorf("%s: a refused save changed the live list: %v", name, s.config.SubtitleProviders)
		}
	}
}

// B3: the list is decoded by a decoder that matches member names without regard
// to case, and that merges repeated members into the same slice. Only one
// canonical member may carry it, so a replacement row can never inherit a
// field, above all a URL, from another row or another spelling of the list.
func TestSubtitleProvidersRejectAmbiguousKeys(t *testing.T) {
	full := `[{"name":"X","url":"https://x.example.com/apikey=KEY-X/manifest.json"}]`
	for name, patch := range map[string]string{
		"upper case":                       `{"SUBTITLE_PROVIDERS":` + full + `}`,
		"mixed case":                       `{"Subtitle_Providers":` + full + `}`,
		"unicode case fold":                `{"ſubtitle_providers":` + full + `}`,
		"escaped spelling":                 `{"subtitle_providers":` + full + `,"SUBTITLE_PROVIDERS":` + full + `}`,
		"canonical and an alias":           `{"subtitle_providers":` + full + `,"SUBTITLE_PROVIDERS":[{"name":"Y"}]}`,
		"an alias then canonical":          `{"SUBTITLE_PROVIDERS":` + full + `,"subtitle_providers":[{"name":"Y"}]}`,
		"repeated, then a name only":       `{"subtitle_providers":` + full + `,"subtitle_providers":[{"name":"Y"}]}`,
		"repeated, then a URL only":        `{"subtitle_providers":` + full + `,"subtitle_providers":[{"url":"https://y.example.com/manifest.json"}]}`,
		"repeated, both valid":             `{"subtitle_providers":` + full + `,"subtitle_providers":` + full + `}`,
		"repeated, an empty list second":   `{"subtitle_providers":` + full + `,"subtitle_providers":[]}`,
		"repeated beside unrelated keys":   `{"log_level":"DEBUG","subtitle_providers":` + full + `,"subtitle_providers":[{"name":"Y"}]}`,
		"alias alone beside unrelated key": `{"log_level":"DEBUG","Subtitle_providers":` + full + `}`,
	} {
		s, path := subtitleSaveServer(t, subA(), subB())
		if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "INFO"}); len(errs) != 0 || msg != "" {
			t.Fatalf("%s: setup: %v %q", name, errs, msg)
		}
		before, _ := os.ReadFile(path)
		_, errs, msg := s.applyConfigPatch([]byte(patch))
		if errs["subtitle_providers"] == "" || msg != "" {
			t.Errorf("%s: want a refusal of subtitle_providers, got (%v, %q)", name, errs, msg)
		}
		for _, text := range errs {
			if strings.Contains(text, "KEY-") || strings.Contains(text, "example.com") {
				t.Errorf("%s: message echoes a URL: %q", name, text)
			}
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: a refused save changed the file", name)
		}
		if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{subA(), subB()}) {
			t.Errorf("%s: a refused save changed the live list: %v", name, s.config.SubtitleProviders)
		}
	}
}

// The canonical member, once, still saves what it says, and other keys decode as before.
func TestSubtitleProvidersCanonicalMemberStillSaves(t *testing.T) {
	s, _ := subtitleSaveServer(t, subA(), subB())
	next := config.SubtitleProvider{Name: "C", URL: "https://c.example.com/apikey=KEY-C/manifest.json"}
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{"subtitle_providers": []config.SubtitleProvider{next}, "log_level": "DEBUG"}); len(errs) != 0 || msg != "" {
		t.Fatalf("complete replacement: %v %q", errs, msg)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{next}) || s.config.LogLevel != "DEBUG" {
		t.Fatalf("after the replacement: %v %q", s.config.SubtitleProviders, s.config.LogLevel)
	}
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{"subtitle_providers": []config.SubtitleProvider{}}); len(errs) != 0 || msg != "" || len(s.config.SubtitleProviders) != 0 {
		t.Fatalf("explicit empty list: %v %q %v", errs, msg, s.config.SubtitleProviders)
	}
}
