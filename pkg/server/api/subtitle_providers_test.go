package api

import (
	"encoding/json"
	"fmt"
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
// list the server holds now.
func listPatch(s *Server, next []config.SubtitleProvider) map[string]any {
	return map[string]any{"subtitle_providers": next, "subtitle_providers_expect": append([]config.SubtitleProvider{}, s.config.SubtitleProviders...)}
}

func subA() config.SubtitleProvider {
	return config.SubtitleProvider{Name: "A", URL: "https://a.example.com/apikey=KEY-A/manifest.json"}
}

func subB() config.SubtitleProvider {
	return config.SubtitleProvider{Name: "B", URL: "https://b.example.com/apikey=KEY-B/manifest.json"}
}

func TestSubtitleProvidersSavePersistsAndKeepsOthers(t *testing.T) {
	s, path := subtitleSaveServer(t)
	if errs, msg := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{subA(), subB()})); len(errs) != 0 || msg != "" {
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
	if errs, _ := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{subA(), replaced})); len(errs) != 0 {
		t.Fatalf("replace: %v", errs)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{subA(), replaced}) {
		t.Fatalf("after replace: %v", s.config.SubtitleProviders)
	}

	// Removing one keeps the other; removing all turns the feature off.
	if errs, _ := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{replaced})); len(errs) != 0 {
		t.Fatalf("remove: %v", errs)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{replaced}) {
		t.Fatalf("after remove: %v", s.config.SubtitleProviders)
	}
	if errs, _ := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{})); len(errs) != 0 || len(s.config.SubtitleProviders) != 0 {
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
		"private":   {{Name: "X", URL: "https://192.168.0.9/apikey=KEY-X/manifest.json"}},
		"too many":  tooMany,
	} {
		errs, _ := saveSubtitlePatch(t, s, listPatch(s, list))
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
// credential back over a newer one.
func TestSubtitleProvidersSaveRefusesStaleSnapshots(t *testing.T) {
	alpha1 := config.SubtitleProvider{Name: "Alpha", URL: "https://a.example.com/apikey=OLD-KEY/manifest.json"}
	alpha2 := config.SubtitleProvider{Name: "Alpha", URL: "https://a.example.com/apikey=NEW-KEY/manifest.json"}
	beta1 := config.SubtitleProvider{Name: "Beta", URL: "https://b.example.com/apikey=B1-KEY/manifest.json"}
	beta2 := config.SubtitleProvider{Name: "Beta", URL: "https://b.example.com/apikey=B2-KEY/manifest.json"}
	s, path := subtitleSaveServer(t, alpha1, beta1)

	// An admin rotates Alpha's key, from a snapshot that is still current.
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{
		"subtitle_providers":        []config.SubtitleProvider{alpha2, beta1},
		"subtitle_providers_expect": []config.SubtitleProvider{alpha1, beta1},
	}); len(errs) != 0 || msg != "" {
		t.Fatalf("current snapshot refused: %v %q", errs, msg)
	}

	// Another page, still holding the snapshot from before, edits Beta.
	errs, _ := saveSubtitlePatch(t, s, map[string]any{
		"subtitle_providers":        []config.SubtitleProvider{alpha1, beta2},
		"subtitle_providers_expect": []config.SubtitleProvider{alpha1, beta1},
	})
	if errs["subtitle_providers"] == "" {
		t.Fatalf("a stale snapshot was accepted: %v", errs)
	}
	for _, msg := range errs {
		if strings.Contains(msg, "KEY") || strings.Contains(msg, "example.com") {
			t.Fatalf("message echoes the providers: %q", msg)
		}
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{alpha2, beta1}) {
		t.Fatalf("the refused save changed the live list: %v", s.config.SubtitleProviders)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "OLD-KEY") || strings.Contains(string(raw), "B2-KEY") || strings.Contains(string(raw), "subtitle_providers_expect") {
		t.Fatalf("stale or precondition data reached the file: %s", raw)
	}

	// The same edit from a refreshed snapshot goes through, preserving Alpha's new key.
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{
		"subtitle_providers":        []config.SubtitleProvider{alpha2, beta2},
		"subtitle_providers_expect": []config.SubtitleProvider{alpha2, beta1},
	}); len(errs) != 0 || msg != "" {
		t.Fatalf("refreshed snapshot refused: %v %q", errs, msg)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{alpha2, beta2}) {
		t.Fatalf("after the retry: %v", s.config.SubtitleProviders)
	}

}

// B3: the final decoder matches field names without regard to case, so another
// spelling of either key must not get past the precondition and the validation.
func TestSubtitleProvidersRejectOtherSpellingsOfTheirKeys(t *testing.T) {
	alphaOld := config.SubtitleProvider{Name: "Alpha", URL: "https://a.example.com/apikey=OLD-KEY/manifest.json"}
	alphaNew := config.SubtitleProvider{Name: "Alpha", URL: "https://a.example.com/apikey=NEW-KEY/manifest.json"}
	js := func(list ...config.SubtitleProvider) string {
		b, _ := json.Marshal(list)
		return string(b)
	}
	bad := `[{"name":"X","url":"http://x.example.com/apikey=BAD-KEY/manifest.json"}]`
	for name, patch := range map[string]string{
		"upper case, no expectation":        `{"SUBTITLE_PROVIDERS":` + js(alphaOld) + `}`,
		"mixed case, stale expectation":     `{"Subtitle_Providers":` + js(alphaOld) + `,"subtitle_providers_expect":` + js(alphaOld) + `}`,
		"mixed case, invalid list":          `{"Subtitle_providers":` + bad + `}`,
		"long s":                            `{"ſubtitle_providers":` + js(alphaOld) + `}`,
		"expectation in another case":       `{"subtitle_providers":` + js(alphaOld) + `,"Subtitle_Providers_Expect":` + js(alphaNew) + `}`,
		"expectation alone in another case": `{"SUBTITLE_PROVIDERS_EXPECT":` + js(alphaNew) + `,"log_level":"DEBUG"}`,
		"both spellings of the list":        `{"subtitle_providers":` + js(alphaOld) + `,"SUBTITLE_PROVIDERS":` + js(alphaOld) + `,"subtitle_providers_expect":` + js(alphaNew) + `}`,
		"both spellings of the expectation": `{"subtitle_providers":` + js(alphaOld) + `,"subtitle_providers_expect":` + js(alphaNew) + `,"SUBTITLE_PROVIDERS_EXPECT":` + js(alphaOld) + `}`,
	} {
		s, path := subtitleSaveServer(t)
		// An administrator rotates Alpha's key, from a current snapshot.
		if errs, msg := saveSubtitlePatch(t, s, map[string]any{
			"subtitle_providers":        []config.SubtitleProvider{alphaNew},
			"subtitle_providers_expect": []config.SubtitleProvider{},
		}); len(errs) != 0 || msg != "" {
			t.Fatalf("%s: setup: %v %q", name, errs, msg)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, errs, msg := s.applyConfigPatch([]byte(patch))
		if errs["subtitle_providers"] == "" || msg != "" {
			t.Errorf("%s: accepted (%v, %q)", name, errs, msg)
		}
		for _, m := range errs {
			if strings.Contains(m, "KEY") || strings.Contains(m, "example.com") {
				t.Errorf("%s: message echoes a URL: %q", name, m)
			}
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: a refused save changed the file", name)
		}
		if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{alphaNew}) {
			t.Errorf("%s: a refused save changed the live list: %v", name, s.config.SubtitleProviders)
		}
	}

	// The canonical spellings, and other settings in any case the decoder accepts,
	// are unaffected.
	s, _ := subtitleSaveServer(t)
	if errs, msg := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{alphaOld})); len(errs) != 0 || msg != "" {
		t.Fatalf("canonical update: %v %q", errs, msg)
	}
	if _, errs, msg := s.applyConfigPatch([]byte(`{"LOG_LEVEL":"DEBUG"}`)); len(errs) != 0 || msg != "" {
		t.Fatalf("an unrelated setting in another case: %v %q", errs, msg)
	}
}

// R: the expectation is mandatory whenever the list is written, compared exactly
// and never echoes a URL; an explicit [] is the expectation for an empty list.
func TestSubtitleProvidersExpectationIsMandatory(t *testing.T) {
	list := []config.SubtitleProvider{subA()}
	for name, tc := range map[string]struct {
		stored []config.SubtitleProvider
		patch  string // %s is the provider list to write
	}{
		"missing":         {nil, `{"subtitle_providers":%s}`},
		"null":            {nil, `{"subtitle_providers":%s,"subtitle_providers_expect":null}`},
		"not a list":      {nil, `{"subtitle_providers":%s,"subtitle_providers_expect":"x"}`},
		"object":          {nil, `{"subtitle_providers":%s,"subtitle_providers_expect":{}}`},
		"bad entry":       {nil, `{"subtitle_providers":%s,"subtitle_providers_expect":[1]}`},
		"empty vs stored": {list, `{"subtitle_providers":%s,"subtitle_providers_expect":[]}`},
		"missing, stored": {list, `{"subtitle_providers":%s}`},
		"trimmed variant": {list, `{"subtitle_providers":%s,"subtitle_providers_expect":[{"name":"A","url":" https://a.example.com/apikey=KEY-A/manifest.json"}]}`},
	} {
		s, path := subtitleSaveServer(t, tc.stored...)
		body, _ := json.Marshal([]config.SubtitleProvider{subB()})
		_, errs, msg := s.applyConfigPatch([]byte(strings.Replace(tc.patch, "%s", string(body), 1)))
		if errs["subtitle_providers"] == "" || msg != "" {
			t.Errorf("%s: accepted (%v, %q)", name, errs, msg)
		}
		for _, m := range errs {
			if strings.Contains(m, "KEY-") || strings.Contains(m, "example.com") {
				t.Errorf("%s: message echoes a URL: %q", name, m)
			}
		}
		if !reflect.DeepEqual(s.config.SubtitleProviders, tc.stored) {
			t.Errorf("%s: a refused save changed the live list: %v", name, s.config.SubtitleProviders)
		}
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s: a refused save wrote the file", name)
		}
	}

	// An explicit [] matches an empty list, and a matching expectation is accepted.
	empty, _ := subtitleSaveServer(t)
	if errs, msg := saveSubtitlePatch(t, empty, map[string]any{
		"subtitle_providers":        list,
		"subtitle_providers_expect": []config.SubtitleProvider{},
	}); len(errs) != 0 || msg != "" {
		t.Fatalf("empty expectation for an empty list refused: %v %q", errs, msg)
	}
	if errs, msg := saveSubtitlePatch(t, empty, listPatch(empty, []config.SubtitleProvider{subA(), subB()})); len(errs) != 0 || msg != "" {
		t.Fatalf("matching expectation refused: %v %q", errs, msg)
	}

	// Saves that do not write the list need no expectation.
	if errs, _ := saveSubtitlePatch(t, empty, map[string]any{"log_level": "DEBUG"}); len(errs) != 0 {
		t.Fatalf("unrelated save: %v", errs)
	}
}

func TestSubtitleProvidersExpectationIsCacheNeutral(t *testing.T) {
	if cacheClearScopeForPatch([]byte(`{"subtitle_providers":[],"subtitle_providers_expect":[]}`)) != cacheClearNone {
		t.Fatal("the precondition key must not clear caches")
	}
}

// CR3: the patch is read into a map, which keeps only the last of a repeated key;
// a repeated canonical key must be refused before that happens.
func TestSubtitleProvidersRejectRepeatedKeys(t *testing.T) {
	js := func(list ...config.SubtitleProvider) string {
		b, _ := json.Marshal(list)
		return string(b)
	}
	alpha := subA()
	next := config.SubtitleProvider{Name: "A", URL: "https://a.example.com/apikey=KEY-A2/manifest.json"}
	bad := `[{"name":"X","url":"http://x.example.com/apikey=BAD-KEY/manifest.json"}]`
	for name, patch := range map[string]string{
		"the list twice, the last one valid":         `{"subtitle_providers":` + bad + `,"subtitle_providers":` + js(next) + `,"subtitle_providers_expect":` + js(alpha) + `}`,
		"the list twice, both valid":                 `{"subtitle_providers":` + js(next) + `,"subtitle_providers":` + js(next) + `,"subtitle_providers_expect":` + js(alpha) + `}`,
		"the expectation twice, the last one right":  `{"subtitle_providers":` + js(next) + `,"subtitle_providers_expect":` + js() + `,"subtitle_providers_expect":` + js(alpha) + `}`,
		"the expectation twice, the first one right": `{"subtitle_providers_expect":` + js(alpha) + `,"subtitle_providers":` + js(next) + `,"subtitle_providers_expect":` + js(alpha) + `}`,
	} {
		s, path := subtitleSaveServer(t, alpha)
		if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "INFO"}); len(errs) != 0 || msg != "" { // put the file on disk
			t.Fatalf("%s: setup: %v %q", name, errs, msg)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, errs, msg := s.applyConfigPatch([]byte(patch))
		if errs["subtitle_providers"] == "" || msg != "" {
			t.Errorf("%s: accepted (%v, %q)", name, errs, msg)
		}
		for _, m := range errs {
			if strings.Contains(m, "KEY") || strings.Contains(m, "example.com") {
				t.Errorf("%s: message echoes a URL: %q", name, m)
			}
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Errorf("%s: a refused save changed the file", name)
		}
		if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{alpha}) {
			t.Errorf("%s: a refused save changed the live list: %v", name, s.config.SubtitleProviders)
		}
	}
}

// CR4: a replacement row is its own: it must not inherit a field from the row
// that held its place, and above all not that row's URL, which is a credential.
func TestSubtitleProviderReplacementRowsDoNotInheritFields(t *testing.T) {
	url := func(i int) string { return fmt.Sprintf("https://c%d.example.com/apikey=KEY-C%d/manifest.json", i, i) }
	for name, tc := range map[string]struct {
		patch string // the replacement list, as sent
		field string // the field the refusal names
	}{
		"a name and no URL": {`[{"name":"A"},{"name":"B2"}]`, "subtitle_providers.0.url"},
		"a URL and no name": {`[{"url":"` + url(1) + `"},{"name":"B","url":"` + url(2) + `"}]`, "subtitle_providers.0.name"},
		"a null URL":        {`[{"name":"A","url":null}]`, "subtitle_providers.0.url"},
	} {
		s, path := subtitleSaveServer(t, subA(), subB())
		if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "INFO"}); len(errs) != 0 || msg != "" {
			t.Fatalf("%s: setup: %v %q", name, errs, msg)
		}
		before, _ := os.ReadFile(path)
		expect, _ := json.Marshal([]config.SubtitleProvider{subA(), subB()})
		_, errs, msg := s.applyConfigPatch([]byte(`{"subtitle_providers":` + tc.patch + `,"subtitle_providers_expect":` + string(expect) + `}`))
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

	// A complete replacement, an explicit empty list and an unrelated save still work,
	// and the expectation is still required.
	s, _ := subtitleSaveServer(t, subA(), subB())
	full := config.SubtitleProvider{Name: "A", URL: url(3)}
	if errs, msg := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{full, subB()})); len(errs) != 0 || msg != "" {
		t.Fatalf("complete replacement: %v %q", errs, msg)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{full, subB()}) {
		t.Fatalf("after the replacement: %v", s.config.SubtitleProviders)
	}
	if errs, msg := saveSubtitlePatch(t, s, map[string]any{"log_level": "DEBUG"}); len(errs) != 0 || msg != "" {
		t.Fatalf("unrelated save: %v %q", errs, msg)
	}
	if !reflect.DeepEqual(s.config.SubtitleProviders, []config.SubtitleProvider{full, subB()}) {
		t.Fatalf("an unrelated save changed the list: %v", s.config.SubtitleProviders)
	}
	if errs, _ := saveSubtitlePatch(t, s, map[string]any{"subtitle_providers": []config.SubtitleProvider{subA()}}); errs["subtitle_providers"] == "" {
		t.Fatalf("a save without the expectation was accepted: %v", errs)
	}
	if errs, msg := saveSubtitlePatch(t, s, listPatch(s, []config.SubtitleProvider{})); len(errs) != 0 || msg != "" || len(s.config.SubtitleProviders) != 0 {
		t.Fatalf("explicit empty list: %v %q %v", errs, msg, s.config.SubtitleProviders)
	}
}
