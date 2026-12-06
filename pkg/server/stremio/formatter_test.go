package stremio

import (
	"strings"
	"testing"
	"text/template"

	"github.com/dreulavelle/jhin"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/release"
	"streamnzb/pkg/search/parser"
	"streamnzb/pkg/search/ranking"
	"streamnzb/pkg/search/triage"
)

// renderFormat compiles and executes a template over ctx, failing the test on
// any compile/execute error so cases stay one-liners.
func renderFormat(t *testing.T, text string, ctx FormatContext) string {
	t.Helper()
	tpl, err := template.New("test").Funcs(formatTemplateFuncs).Parse(text)
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	var b strings.Builder
	if err := tpl.Execute(&b, ctx); err != nil {
		t.Fatalf("execute %q: %v", text, err)
	}
	return b.String()
}

func TestFormatTemplateListsRenderWithoutBrackets(t *testing.T) {
	ctx := FormatContext{
		Languages: stringList{"en", "fi"},
		HDR:       stringList{"DV", "HDR10"},
		Seasons:   intList{1, 2, 3},
	}
	cases := map[string]string{
		"{{.Languages}}": "en, fi",
		"{{.HDR}}":       "DV, HDR10",
		"{{.Seasons}}":   "1, 2, 3",
	}
	for text, want := range cases {
		if got := renderFormat(t, text, ctx); got != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
}

func TestFormatTemplateHelpersAcceptAnyValue(t *testing.T) {
	ctx := FormatContext{
		Resolution: "1080p",
		HDR:        stringList{"DV", "HDR10"},
		Languages:  stringList{},
		Group:      " FLUX ",
	}
	cases := map[string]string{
		`{{replace .Resolution "1080p" "HD"}}`: "HD",
		`{{replace .HDR "DV" "DolbyVision"}}`:  "DolbyVision, HDR10",
		`{{.HDR | upper}}`:                     "DV, HDR10",
		`{{.HDR | lower}}`:                     "dv, hdr10",
		`{{.Group | trim}}`:                    "FLUX",
		`{{.Languages | default "none"}}`:      "none",
		`{{.HDR | default "none"}}`:            "DV, HDR10",
		`{{join .HDR "|"}}`:                    "DV|HDR10",
		`{{range .HDR}}[{{.}}]{{end}}`:         "[DV][HDR10]",
	}
	for text, want := range cases {
		if got := renderFormat(t, text, ctx); got != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
}

func TestFormatTemplateExtendedHelpers(t *testing.T) {
	ctx := FormatContext{
		ParsedTitle: "the lord of the rings",
		Resolution:  "2160p",
		Network:     "Netflix",
		Group:       "",
		HDR:         stringList{"HDR10", "DV"},
		Audio:       stringList{"dts", "Atmos", "DDP"},
		Channels:    stringList{"7.1", "5.1"},
		Languages:   stringList{},
		Seasons:     intList{3, 1, 2},
		Score:       2850,
	}
	cases := map[string]string{
		`{{if exists .HDR}}yes{{end}}`:                   "yes",
		`{{if exists .Languages}}yes{{else}}no{{end}}`:   "no",
		`{{if exists .Group}}yes{{else}}no{{end}}`:       "no",
		`{{length .HDR}}`:                                "2",
		`{{length .Resolution}}`:                         "5",
		`{{if gt (length .HDR) 1}}multi{{end}}`:          "multi",
		`{{join (sortAsc .Audio) " · "}}`:                "Atmos · DDP · dts",
		`{{join (sort .Audio) " · "}}`:                   "Atmos · DDP · dts",
		`{{join (sortDesc .Audio) " · "}}`:               "dts · DDP · Atmos",
		`{{sortAsc .Seasons}}`:                           "1, 2, 3",
		`{{sortDesc .Seasons}}`:                          "3, 2, 1",
		`{{first .Audio}}`:                               "dts",
		`{{last .Audio}}`:                                "DDP",
		`{{first .Languages}}`:                           "",
		`{{title .ParsedTitle}}`:                         "The Lord Of The Rings",
		`{{truncate 8 .ParsedTitle}}`:                    "the lord…",
		`{{.ParsedTitle | truncate 80}}`:                 "the lord of the rings",
		`{{translate "0123456789" "₀₁₂₃₄₅₆₇₈₉" .Score}}`: "₂₈₅₀",
		`{{remove "DD" .Audio | trim}}`:                  "dts, Atmos, P",
		`{{smallcaps .Network}}`:                         "ɴᴇᴛꜰʟɪx",
		`{{if contains "DV" .HDR}}dv{{end}}`:             "dv",
		`{{if hasPrefix "2160" .Resolution}}4k{{end}}`:   "4k",
		`{{if hasSuffix "p" .Resolution}}p{{end}}`:       "p",
	}
	for text, want := range cases {
		if got := renderFormat(t, text, ctx); got != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
	// Sorting must never mutate the context's slices.
	if got := ctx.Audio.String(); got != "dts, Atmos, DDP" {
		t.Errorf("sort mutated context list: %q", got)
	}
	if got := ctx.Seasons.String(); got != "3, 1, 2" {
		t.Errorf("sort mutated context int list: %q", got)
	}
}

// union and without are set operations over list entries so a language line
// can add the subtitle tracks that bring a new language without repeating the
// audio ones. Both keep first-seen order and never touch the context slices.
func TestFormatTemplateSetHelpers(t *testing.T) {
	ctx := FormatContext{
		Languages: stringList{"en", "fi"},
		Subtitles: stringList{"fi", "sv", "en", "sv"},
		Group:     "FLUX",
	}
	cases := map[string]string{
		`{{join (union .Languages .Subtitles) " · "}}`:                          "en · fi · sv",
		`{{join (without .Languages .Subtitles) " · "}}`:                        "sv",
		`{{join (without .Subtitles .Languages) " · "}}`:                        "",
		`{{join (union .Subtitles) " · "}}`:                                     "fi · sv · en",
		`{{join (union .Languages .Group) " · "}}`:                              "en · fi",
		`{{if exists (without .Languages .Subtitles)}}extra{{end}}`:             "extra",
		`{{if exists (without .Subtitles .Languages)}}extra{{else}}none{{end}}`: "none",
	}
	for text, want := range cases {
		if got := renderFormat(t, text, ctx); got != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
	if got := ctx.Subtitles.String(); got != "fi, sv, en, sv" {
		t.Errorf("set helper mutated context list: %q", got)
	}
}

// Math helpers take the value last like the string helpers, so they chain:
// subtraction and division read as "sub N from the value", "div the value by
// N". All of them are total — a zero divisor yields 0 and junk coerces to 0 —
// because an execution error would silently swap in the built-in format.
func TestFormatTemplateMathHelpers(t *testing.T) {
	ctx := FormatContext{
		Score:   2850,
		Size:    1_832_627_684,
		Season:  4,
		Bitrate: "not a number",
	}
	cases := map[string]string{
		`{{add 100 .Score}}`:            "2950",
		`{{sub 100 .Score}}`:            "2750",
		`{{mul 2 .Season}}`:             "8",
		`{{div 1000 .Score}}`:           "2",
		`{{mod 1000 .Score}}`:           "850",
		`{{min 3 .Season}}`:             "3",
		`{{max 10 .Season}}`:            "10",
		`{{.Score | div 100 | min 20}}`: "20",
		`{{div 0 .Score}}`:              "0",
		`{{mod 0 .Score}}`:              "0",
		`{{add 1 .Bitrate}}`:            "1",
		// int64 fields coerce like ints: bytes → whole gigabytes.
		`{{div 1000000000 .Size}}`: "1",
	}
	for text, want := range cases {
		if got := renderFormat(t, text, ctx); got != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
}

func TestFormatTemplateRepeatAndStars(t *testing.T) {
	cases := map[string]string{
		`{{repeat "★" 3}}`:                 "★★★",
		`{{repeat "▰" 0}}`:                 "",
		`{{repeat "▰" -2}}`:                "",
		`{{div 1000 .Score | repeat "▰"}}`: "▰▰",
		`{{stars 5 5000 .Score}}`:          "★★★☆☆",
		`{{stars 5 2850 .Score}}`:          "★★★★★",
		`{{stars 5 5000 9999}}`:            "★★★★★",
		`{{stars 5 5000 -200}}`:            "☆☆☆☆☆",
		`{{stars 5 0 .Score}}`:             "☆☆☆☆☆",
		`{{stars 0 5000 .Score}}`:          "",
		`{{stars 10 5000 .Score}}`:         "★★★★★★☆☆☆☆",
		// Scaling against the list's actual winner needs no hand-picked ceiling.
		`{{stars 5 .TopScore .Score}}`:    "★★★☆☆",
		`{{stars 5 .TopScore .TopScore}}`: "★★★★★",
	}
	ctx := FormatContext{Score: 2850, TopScore: 4200}
	for text, want := range cases {
		if got := renderFormat(t, text, ctx); got != want {
			t.Errorf("%s = %q, want %q", text, got, want)
		}
	}
	// A runaway count stays inside the response cap instead of allocating.
	if got := renderFormat(t, `{{repeat "ab" 100000}}`, ctx); len([]rune(got)) > maxFormattedResultRunes {
		t.Errorf("repeat emitted %d runes, cap is %d", len([]rune(got)), maxFormattedResultRunes)
	}
}

// The live render path feeds templates the best score of the list that
// survived filtering, so {{stars 5 .TopScore .Score}} rates against the
// actual winner — the top result always paints full.
func TestBuildStreamsExposesTopScore(t *testing.T) {
	list := &playlistResult{Candidates: []triage.Candidate{
		{Release: &release.Release{Title: "Movie.2160p-GRP"}, Score: 4200},
		{Release: &release.Release{Title: "Movie.1080p-GRP"}, Score: 2850},
	}}
	tpl, err := template.New("desc").Funcs(formatTemplateFuncs).Parse(`{{stars 5 .TopScore .Score}}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	key := StreamSlotKey{StreamID: "Standalone", ContentType: "movie", ID: "tt1"}
	streams := buildStreamsFromPlaylist(list, key, "Standalone", DefaultServiceName, "http://host", true, &resultFormat{description: tpl})
	if len(streams) != 2 {
		t.Fatalf("got %d streams, want 2", len(streams))
	}
	if streams[0].Description != "★★★★★" {
		t.Errorf("top result = %q, want all filled", streams[0].Description)
	}
	if streams[1].Description != "★★★☆☆" {
		t.Errorf("runner-up = %q, want ★★★☆☆", streams[1].Description)
	}
}

// The preview's canned scores were never paid the resolution ladder, so the
// resolution-free rating previews exactly like the plain one.
func TestRenderFormatPreviewScoreWithoutResolution(t *testing.T) {
	plain := RenderFormatPreview("", `{{stars 5 .TopScore .Score}}`)
	adjusted := RenderFormatPreview("", `{{stars 5 .TopScoreWithoutResolution .ScoreWithoutResolution}}`)
	if adjusted.DescriptionError != "" {
		t.Fatalf("preview failed: %s", adjusted.DescriptionError)
	}
	for i, sample := range adjusted.Samples {
		if sample.Description != plain.Samples[i].Description {
			t.Errorf("%s previews %q, want %q", sample.Label, sample.Description, plain.Samples[i].Description)
		}
	}
}

func TestRenderResultTemplateDropsBlankLines(t *testing.T) {
	// Conditionals on their own lines (issue #187): a false conditional must
	// not leave an empty line behind, and trailing spaces from end-of-line
	// conditionals must not survive.
	cases := []struct {
		text string
		ctx  FormatContext
		want string
	}{
		{
			text: "{{.ReleaseTitle}}\n{{if .HDR}}▶︎ ({{join .HDR \"/\"}}){{end}}\n{{if .Audio}}♫ {{join .Audio \" · \"}}{{end}}\n{{.Indexer}}",
			ctx:  FormatContext{ReleaseTitle: "Some.Release", Indexer: "Indexer"},
			want: "Some.Release\nIndexer",
		},
		{
			text: "{{.ReleaseTitle}}\n{{if .HDR}}▶︎ ({{join .HDR \"/\"}}){{end}}\n{{if .Audio}}♫ {{join .Audio \" · \"}}{{end}}",
			ctx:  FormatContext{ReleaseTitle: "Some.Release", HDR: stringList{"DV", "HDR10"}, Audio: stringList{"DDP", "Atmos"}},
			want: "Some.Release\n▶︎ (DV/HDR10)\n♫ DDP · Atmos",
		},
		{
			text: "{{if .Quality}}📡 {{.Quality}} {{end}}\n{{.Indexer}}",
			ctx:  FormatContext{Quality: "WEB-DL", Indexer: "Indexer"},
			want: "📡 WEB-DL\nIndexer",
		},
	}
	for _, c := range cases {
		tpl, err := template.New("test").Funcs(formatTemplateFuncs).Parse(c.text)
		if err != nil {
			t.Fatalf("parse %q: %v", c.text, err)
		}
		if got := renderResultTemplate(tpl, c.ctx, "fallback"); got != c.want {
			t.Errorf("renderResultTemplate(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func TestFormatTemplateConditionals(t *testing.T) {
	cases := []struct {
		text string
		ctx  FormatContext
		want string
	}{
		{`{{if .Avail}}✅ Verified{{else}}⚡ StreamNZB{{end}}`, FormatContext{Avail: true}, "✅ Verified"},
		{`{{if .Avail}}✅ Verified{{else}}⚡ StreamNZB{{end}}`, FormatContext{}, "⚡ StreamNZB"},
		{`{{if not .Avail}}⚡ StreamNZB{{end}}`, FormatContext{}, "⚡ StreamNZB"},
		{`{{if .Library}}library{{end}}`, FormatContext{Library: true}, "library"},
		{`{{if .Size}}{{size .Size}}{{end}}`, FormatContext{}, ""},
		{`{{if .Size}}{{size .Size}}{{end}}`, FormatContext{Size: 2_000_000_000}, "2.00 GB"},
		{`{{if .HDR}}yes{{end}}`, FormatContext{HDR: stringList{"DV"}}, "yes"},
		{`{{if .HDR}}yes{{end}}`, FormatContext{}, ""},
	}
	for _, c := range cases {
		if got := renderFormat(t, c.text, c.ctx); got != c.want {
			t.Errorf("%s over %+v = %q, want %q", c.text, c.ctx, got, c.want)
		}
	}
}

// Release titles almost never spell out a bitrate, so {{.Bitrate}} estimates
// one: from the indexer-reported file duration when there is one, else from
// the requested title's metadata runtime — judging packs per episode and
// staying silent when the episode count is unknown.
func TestFormatContextEstimatesBitrate(t *testing.T) {
	metaFor := func(res *jhin.Result) *parser.ParsedRelease {
		return parser.FromResult("x", res)
	}
	cases := []struct {
		name    string
		cand    triage.Candidate
		runtime float64
		want    string
	}{
		{
			name: "indexer-reported duration",
			cand: triage.Candidate{Release: &release.Release{Title: "Movie 2160p", Size: 15_000_000_000, Duration: 6000}},
			want: "20.0 Mbps",
		},
		{
			name:    "metadata runtime for a movie",
			cand:    triage.Candidate{Release: &release.Release{Title: "Movie 2160p", Size: 9_000_000_000}, Verdict: triage.Verdict{Kind: ranking.KindMovie}},
			runtime: 3600,
			want:    "20.0 Mbps",
		},
		{
			name: "multi-episode release judged per episode",
			cand: triage.Candidate{
				Release:  &release.Release{Title: "Show S01E01-E02", Size: 4_500_000_000},
				Metadata: metaFor(&jhin.Result{Seasons: []int{1}, Episodes: []int{1, 2}}),
				Verdict:  triage.Verdict{Kind: ranking.KindSeries},
			},
			runtime: 1800,
			want:    "10.0 Mbps",
		},
		{
			name: "season pack of unknown episode count stays silent",
			cand: triage.Candidate{
				Release:  &release.Release{Title: "Show S01", Size: 40_000_000_000},
				Metadata: metaFor(&jhin.Result{Seasons: []int{1}}),
				Verdict:  triage.Verdict{Kind: ranking.KindSeries},
			},
			runtime: 1800,
			want:    "",
		},
		{
			name: "probed library duration and media file size beat the estimate",
			cand: triage.Candidate{
				Release: &release.Release{
					Title: "Movie 2160p", Size: 10_000_000_000, IsLibrary: true,
					SourceIndexer: &persistence.LibraryItem{MediaFileSize: 9_000_000_000},
				},
				Verdict: triage.Verdict{Kind: ranking.KindMovie, Probed: &release.MediaCaps{DurationSeconds: 3600}},
			},
			runtime: 7200, // the metadata runtime would halve it; the measurement wins
			want:    "20.0 Mbps",
		},
		{
			name: "bitrate parsed from the title wins",
			cand: triage.Candidate{
				Release:  &release.Release{Title: "Movie", Size: 15_000_000_000, Duration: 6000},
				Metadata: metaFor(&jhin.Result{Bitrate: "448kbps"}),
			},
			want: "448kbps",
		},
		{
			name: "no duration and no runtime says nothing",
			cand: triage.Candidate{Release: &release.Release{Title: "Movie 2160p", Size: 9_000_000_000}},
			want: "",
		},
	}
	for _, c := range cases {
		ctx := newFormatContext(c.cand, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, c.runtime)
		if ctx.Bitrate != c.want {
			t.Errorf("%s: Bitrate = %q, want %q", c.name, ctx.Bitrate, c.want)
		}
	}
}

// A probed library release fills {{.Duration}} from the container's own
// duration; an indexer-reported one (e.g. Easynews) still wins when present.
func TestFormatContextProbedDurationFillsDuration(t *testing.T) {
	probed := triage.Verdict{Probed: &release.MediaCaps{DurationSeconds: 6900}}
	cand := triage.Candidate{
		Release: &release.Release{Title: "Movie 2160p", Size: 9_000_000_000, IsLibrary: true},
		Verdict: probed,
	}
	if ctx := newFormatContext(cand, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0); ctx.Duration != "1h 55m" {
		t.Errorf("Duration = %q, want %q", ctx.Duration, "1h 55m")
	}

	cand.Release.Duration = 7200
	if ctx := newFormatContext(cand, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0); ctx.Duration != "2h 0m" {
		t.Errorf("Duration with an indexer-reported runtime = %q, want %q", ctx.Duration, "2h 0m")
	}
}

func TestFormatContextExposesMergedCopies(t *testing.T) {
	rel := &release.Release{
		Title:      "Movie.2160p.Remux-GRP",
		DetailsURL: "https://geek.invalid/1",
		Indexer:    "NZBGeek",
		Variants: []*release.Release{
			{Title: "Movie.2160p.Remux-GRP", DetailsURL: "https://slug.invalid/2", Indexer: "DrunkenSlug"},
		},
	}
	ctx := newFormatContext(triage.Candidate{Release: rel}, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0)

	if got := renderFormat(t, "{{.Variants}}", ctx); got != "2" {
		t.Errorf("{{.Variants}} = %q, want %q", got, "2")
	}
	if got := renderFormat(t, "{{.VariantIndexers}}", ctx); got != "NZBGeek, DrunkenSlug" {
		t.Errorf("{{.VariantIndexers}} = %q, want the playing copy first", got)
	}
	// A lone release still reads as one copy, so {{if gt .Variants 1}} is the
	// natural guard rather than a zero check.
	lone := newFormatContext(triage.Candidate{Release: &release.Release{Title: rel.Title, Indexer: "NZBGeek"}}, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0)
	if got := renderFormat(t, "{{.Variants}}", lone); got != "1" {
		t.Errorf("{{.Variants}} for a single copy = %q, want %q", got, "1")
	}
}

// Every normalized field jhin's parser sets has to be reachable from a
// template. The six flags below were missing, and a template author's only
// sign of that is a field that silently renders empty — {{.DualAudio}} on a
// dual-audio release read the same as on a release without it.
func TestFormatContextExposesParserFlags(t *testing.T) {
	cand := triage.Candidate{Release: &release.Release{
		Title: "[Group] Show - 01 (1080p) [Dual Audio] [Eng Subs] [Sample]",
	}}
	ctx := newFormatContext(cand, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Show", "", false, 0)

	if got := renderFormat(t, "{{.DualAudio}}", ctx); got != "true" {
		t.Errorf("{{.DualAudio}} = %q, want %q", got, "true")
	}
	if got := renderFormat(t, "{{.Extras}}", ctx); got != "Sample" {
		t.Errorf("{{.Extras}} = %q, want %q", got, "Sample")
	}

	trash := newFormatContext(
		triage.Candidate{Release: &release.Release{Title: "Movie.2020.1080p.CAM.x264-TRASH"}},
		1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0)
	if got := renderFormat(t, "{{.Trash}}", trash); got != "true" {
		t.Errorf("{{.Trash}} on a CAM = %q, want %q", got, "true")
	}

	// The remaining three have no fixture that sets them, so assert they
	// render as a readable false rather than failing to resolve — a template
	// naming a field that does not exist is an execute error, not a blank.
	for _, field := range []string{"{{.Adult}}", "{{.Convert}}", "{{.Torrent}}"} {
		if got := renderFormat(t, field, ctx); got != "false" {
			t.Errorf("%s = %q, want %q", field, got, "false")
		}
	}
	if got := renderFormat(t, "{{.ParsedSize}}", ctx); got != "" {
		t.Errorf("{{.ParsedSize}} with no size token = %q, want empty", got)
	}
}

// Subtitle-language identity: the name's claim, the file's tracks and the
// merge of everything are three different answers, and a template could only
// reach the last two. Telling "the name says Arabic subs" from "the file has
// Arabic subs" is what a badge about trusting the name needs.
func TestFormatContextSeparatesParsedLanguagesFromTheMerge(t *testing.T) {
	rel := &release.Release{
		Title: "Movie.2020.1080p.BluRay.x264.German.English.Arabic.Subs-GRP",
		// The indexer tags a subtitle language the name never mentions.
		Subtitles: []string{"fr"},
	}
	cand := triage.Candidate{Release: rel}
	cand.Verdict.Probed = &release.MediaCaps{
		TracksProbed:      true,
		SubtitleLanguages: []string{"es"},
		AudioLanguages:    []string{"de"},
	}
	ctx := newFormatContext(cand, 1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0)

	// The name spells out Arabic subs, and jhin folds them into the languages
	// as well — so the two parsed lists are what tells them apart.
	if got := renderFormat(t, "{{.ParsedSubtitles}}", ctx); got != "ar" {
		t.Errorf("{{.ParsedSubtitles}} = %q, want %q", got, "ar")
	}
	if got := renderFormat(t, `{{join (without .ParsedSubtitles .ParsedLanguages) ","}}`, ctx); got != "en,de" {
		t.Errorf("languages the name claims as spoken = %q, want %q", got, "en,de")
	}

	// The merged list still carries every source, which existing templates
	// depend on.
	for _, want := range []string{"ar", "fr", "es"} {
		if got := renderFormat(t, "{{.Subtitles}}", ctx); !strings.Contains(got, want) {
			t.Errorf("{{.Subtitles}} = %q, want it to include %q", got, want)
		}
	}

	// A probe that read the audio tracks is what makes the languages
	// measured; the name alone leaves them inferred.
	if got := renderFormat(t, "{{.LanguageSource}}", ctx); got != "measured" {
		t.Errorf("{{.LanguageSource}} with probed tracks = %q, want %q", got, "measured")
	}
	named := newFormatContext(triage.Candidate{Release: &release.Release{Title: rel.Title}},
		1, 1, 0, 0, DefaultServiceName, "Standalone", "Movie", "", false, 0)
	if got := renderFormat(t, "{{.LanguageSource}}", named); got != "inferred" {
		t.Errorf("{{.LanguageSource}} from the name alone = %q, want %q", got, "inferred")
	}
}

// A Jellyfin media-source name is the stream's whole result format: the name
// and description templates, each as the Stremio card renders them, joined by
// one newline. Every case runs through playlistViewOf, the one place the label
// is built.
func TestPlaylistEntryDisplayTitleFollowsTheResultFormat(t *testing.T) {
	long := strings.Repeat("ä", maxFormattedResultRunes+200)
	// Compiles, fails at execute time.
	broken := `{{slice "a" 5}}`
	empty := `{{if false}}x{{end}}`
	for _, tc := range []struct{ name, nameTpl, descTpl, want string }{
		{"name and description", "NAME-A\nNAME-B", "DESC-C\nDESC-D", "NAME-A\nNAME-B\nDESC-C\nDESC-D"},
		{"multiline name only", "NAME-A\nNAME-B", "", "NAME-A\nNAME-B"},
		{"description only", "", "DESC-C\nDESC-D", "DESC-C\nDESC-D"},
		{"no custom format", "", "", ""},
		{"both render empty", empty, empty, ""},
		{"empty name keeps the description", empty, "DESC-C", "DESC-C"},
		{"name execution failure keeps the description", broken, "DESC-C", "DESC-C"},
		{"description execution failure keeps the name", "NAME-A", broken, "NAME-A"},
		{"both fail", broken, broken, ""},
		{"unicode survives", "★★★★☆ 🇩🇪 ä", "💾 4K · 🎧 DDP5.1", "★★★★☆ 🇩🇪 ä\n💾 4K · 🎧 DDP5.1"},
		{"blank lines collapse per template", "A\n\n\nB", "C\n  \nD", "A\nB\nC\nD"},
		{"each template keeps its own cap", long, long, strings.Repeat("ä", maxFormattedResultRunes) + "\n" + strings.Repeat("ä", maxFormattedResultRunes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{}
			stream := &auth.Stream{Username: "living-room", ResultNameTemplate: tc.nameTpl, ResultDescriptionTemplate: tc.descTpl}
			list := &playlistResult{Candidates: []triage.Candidate{{Release: &release.Release{Title: "Movie.2160p-GRP", Size: 9_000_000_000}, Score: 100}}}
			view := s.playlistViewOf(list, StreamSlotKey{StreamID: "living-room", ContentType: "movie", ID: "tt1"}, stream)
			if len(view.Entries) != 1 {
				t.Fatalf("entries: %+v", view.Entries)
			}
			if got := view.Entries[0].DisplayTitle; got != tc.want {
				t.Fatalf("DisplayTitle = %q, want %q", got, tc.want)
			}
			if view.Entries[0].Title != "Movie.2160p-GRP" {
				t.Fatalf("raw title must stay the release's: %q", view.Entries[0].Title)
			}
		})
	}
}
