package pkg_test

// This test is the package-layering diagram in
// .claude/skills/streamnzb-dev/SKILL.md, made executable. A diagram nobody
// checks drifts until it describes nothing, so the diagram is now whatever this
// table says, and the build fails when an import contradicts it.
//
// When it fails:
//   - "has no tier": a new package. Decide where it belongs and add it to
//     tiers, then add it to the diagram in SKILL.md.
//   - "imports upward": the logic is in the wrong layer. Move it down, or
//     pass the dependency in as an interface or callback. Raising the
//     importer's tier to make the error go away is a design change: do it
//     only deliberately, and record it in debt if it is not where the
//     package ought to live.
//   - "debt ... no longer exists": someone paid the debt. Delete the entry and
//     lower the package's tier to the intended one if nothing else holds it up.

import (
	"go/build"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const module = "streamnzb/"

// A package may import packages in its own tier or below, never above.
const (
	tierFoundation    = 0 // primitives, config, persistence, logging, parsing: no outbound IO of their own
	tierAdapters      = 1 // one external system each: NNTP, indexers, metadata APIs, ffprobe
	tierPipeline      = 2 // media pipeline over adapters, and pure search logic (triage/rules/ranking)
	tierOrchestration = 3 // sessions, playback, searching, query building, auth
	tierComposition   = 4 // wiring of services from config, below any protocol
	tierServer        = 5 // HTTP protocol packages
	tierCmd           = 6 // the composition root binary
)

var tiers = map[string]int{
	"pkg/core/config":                     tierFoundation,
	"pkg/core/env":                        tierFoundation,
	"pkg/core/health":                     tierFoundation,
	"pkg/core/httpx":                      tierFoundation,
	"pkg/core/language":                   tierFoundation,
	"pkg/core/logger":                     tierFoundation,
	"pkg/core/metrics":                    tierFoundation,
	"pkg/core/paths":                      tierFoundation,
	"pkg/core/persistence":                tierFoundation,
	"pkg/release":                         tierFoundation,
	"pkg/search/parser":                   tierFoundation,
	"pkg/search/diag":                     tierFoundation,
	"pkg/media/decode":                    tierFoundation,
	"pkg/media/ebml":                      tierFoundation,
	"pkg/media/fileutil":                  tierFoundation,
	"pkg/media/par2":                      tierFoundation,
	"pkg/media/nzb":                       tierFoundation,
	"pkg/media/rar":                       tierFoundation,
	"pkg/media/seek":                      tierFoundation,
	"pkg/indexer/httpproxy":               tierFoundation,
	"pkg/services/useragent":              tierFoundation,
	"pkg/services/metadata/certification": tierFoundation,

	"pkg/usenet/nntp":                  tierAdapters,
	"pkg/usenet/nntp/proxy":            tierAdapters,
	"pkg/usenet/pool":                  tierAdapters,
	"pkg/usenet/speedtest":             tierAdapters,
	"pkg/usenet/validation":            tierAdapters,
	"pkg/indexer":                      tierAdapters,
	"pkg/indexer/easynews":             tierAdapters,
	"pkg/indexer/newznab":              tierAdapters,
	"pkg/media/ffprobe":                tierAdapters,
	"pkg/services/metadata/animelists": tierAdapters,
	"pkg/services/metadata/cinemeta":   tierAdapters,
	"pkg/services/metadata/kitsu":      tierAdapters,
	"pkg/services/metadata/mdblist":    tierAdapters,
	"pkg/services/metadata/metacache":  tierAdapters,
	"pkg/services/metadata/scrobble":   tierAdapters,
	"pkg/services/metadata/seadex":     tierAdapters,
	"pkg/services/metadata/simkl":      tierAdapters,
	"pkg/services/metadata/tmdb":       tierAdapters,
	"pkg/services/metadata/tvdb":       tierAdapters,
	"pkg/services/metadata/tvmaze":     tierAdapters,
	"pkg/services/subtitles":           tierAdapters,

	"pkg/media/loader":   tierPipeline,
	"pkg/media/unpack":   tierPipeline,
	"pkg/search/triage":  tierPipeline,
	"pkg/search/rules":   tierPipeline,
	"pkg/search/ranking": tierPipeline,

	"pkg/session":           tierOrchestration,
	"pkg/playback":          tierOrchestration,
	"pkg/search":            tierOrchestration,
	"pkg/search/query":      tierOrchestration,
	"pkg/auth":              tierOrchestration,
	"pkg/services/availnzb": tierOrchestration,

	"pkg/initialization": tierComposition,
	"pkg/core/app":       tierComposition,

	"pkg/server/api":      tierServer,
	"pkg/server/jellyfin": tierServer,
	"pkg/server/nfs":      tierServer,
	"pkg/server/sabnzbd":  tierServer,
	"pkg/server/newznab":  tierServer,
	"pkg/server/stremio":  tierServer,
	"pkg/server/web":      tierServer,

	"cmd/streamnzb": tierCmd,
}

// debt lists imports the tiers above permit but the design does not want.
// Each one holds a package above where it belongs, or couples packages that
// should not know each other. The list may only shrink: a new entry needs the
// same justification as a new upward import.
var debt = []struct{ from, to, why string }{
	{"pkg/search/query", "pkg/session",
		"only for the session.AvailReportMeta value type; move it to pkg/release and query loses its last orchestration dependency"},
	{"pkg/services/availnzb", "pkg/session",
		"the reporter takes *session.Session; take the fields it reads instead and availnzb drops to tierAdapters with the other API clients"},
	{"pkg/server/jellyfin", "pkg/server/stremio",
		"jellyfin reuses stremio's catalog/meta/playback types and logic; that logic belongs in a shared package below tierServer"},
	{"pkg/server/api", "pkg/server/stremio",
		"same as jellyfin: the admin API reaches into the Stremio server for catalogs, playback and format validation"},
	{"pkg/server/sabnzbd", "pkg/server/stremio",
		"library ingest (IngestRequest, ErrIngestRejected) lives on the Stremio server; it belongs in a service below tierServer that both use"},
}

// misplaced lists packages whose directory implies a different tier than
// they occupy. pkg/core/* is otherwise foundation only.
var misplaced = map[string]string{
	"pkg/core/app": "composition, not core: it imports indexer, triage and availnzb; move to pkg/app",
}

func TestPackageLayering(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	imports := internalImports(t, root)

	var pkgs []string
	for p := range imports {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)

	for _, p := range pkgs {
		tier, ok := tiers[p]
		if !ok {
			t.Errorf("%s has no tier: add it to tiers in pkg/architecture_test.go and to the diagram in SKILL.md", p)
			continue
		}
		if strings.HasPrefix(p, "pkg/core/") && tier != tierFoundation && misplaced[p] == "" {
			t.Errorf("%s is under pkg/core but in tier %d; pkg/core is foundation only", p, tier)
		}
		for _, imp := range imports[p] {
			it, ok := tiers[imp]
			if !ok {
				continue // reported when imp itself is visited
			}
			if it > tier {
				t.Errorf("%s (tier %d) imports upward into %s (tier %d)", p, tier, imp, it)
			}
		}
	}

	for _, d := range debt {
		if !contains(imports[d.from], d.to) {
			t.Errorf("debt %s -> %s no longer exists: delete the entry and lower %s's tier if possible", d.from, d.to, d.from)
		}
	}
	for p := range tiers {
		if _, ok := imports[p]; !ok {
			t.Errorf("tiers lists %s, which no longer exists", p)
		}
	}
	for p := range misplaced {
		if _, ok := imports[p]; !ok {
			t.Errorf("misplaced lists %s, which no longer exists", p)
		}
	}
}

// internalImports maps every non-test package under pkg/ and cmd/ to the
// in-module packages it imports. Test files are excluded: a test may reach
// anywhere to build fixtures.
func internalImports(t *testing.T, root string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, top := range []string{"pkg", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if name := d.Name(); name == "testdata" || strings.HasPrefix(name, ".") || name == "static" {
				return filepath.SkipDir
			}
			bp, err := build.ImportDir(path, 0)
			if err != nil {
				if _, ok := err.(*build.NoGoError); ok {
					return nil
				}
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if rel == "pkg" {
				return nil // this test's own directory
			}
			var deps []string
			for _, imp := range bp.Imports {
				if strings.HasPrefix(imp, module) {
					deps = append(deps, strings.TrimPrefix(imp, module))
				}
			}
			out[rel] = deps
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
