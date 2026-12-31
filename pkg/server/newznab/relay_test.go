package newznab

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/indexer"
	nzbclient "streamnzb/pkg/indexer/newznab"
)

const feedHead = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel>`
const feedTail = `</channel></rss>`

// relayEndpoint serves the endpoint over one fake indexer per handler, wired
// like the real stack: client, query cache, aggregator.
func relayEndpoint(t *testing.T, handlers ...http.HandlerFunc) *Server {
	t.Helper()
	cfg := &config.Config{AddonBaseURL: "http://streamnzb.test"}
	cache := indexer.NewQueryCache()
	var indexers []indexer.Indexer
	for i, handler := range handlers {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		// Named after the test: indexer health is process-wide.
		ic := config.IndexerConfig{Name: fmt.Sprintf("%s-%d", t.Name(), i), URL: server.URL, APIKey: testUpstreamKey}
		cfg.Indexers = append(cfg.Indexers, ic)
		indexers = append(indexers, indexer.NewCachedIndexer(nzbclient.NewClient(ic, nil), cache, time.Minute))
	}
	agg := indexer.NewAggregator(indexers...)
	return New(Options{
		Indexer:    func() indexer.Indexer { return agg },
		Config:     func() *config.Config { return cfg },
		APIKey:     func() string { return testToken },
		GrabSecret: func() string { return "grab-secret" },
	})
}

func ask(t *testing.T, srv *Server, query string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, srv, APIPath+"?apikey="+testToken+"&"+query)
}

// follow requests a download link handed out in a feed.
func follow(t *testing.T, srv *Server, link string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, srv, strings.TrimPrefix(link, "http://streamnzb.test"))
}

// pagedIndexer holds count releases, one per interval, and never serves more
// than pageMax at once.
func pagedIndexer(name string, count, pageMax int, newest time.Time, interval time.Duration, hits *int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			*hits++
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		limit = min(limit, pageMax)
		fmt.Fprintf(w, feedHead+`<newznab:response offset="%d" total="%d"/>`, offset, count)
		for i := offset; i < min(offset+limit, count); i++ {
			fmt.Fprintf(w, `<item><title>%s-%d</title><guid>%s%d</guid><link>http://%s/api?t=get&amp;id=%d</link><pubDate>%s</pubDate></item>`,
				name, i, name, i, r.Host, i, newest.Add(-time.Duration(i)*interval).Format(time.RFC1123Z))
		}
		fmt.Fprint(w, feedTail)
	}
}

// Every indexer gets the caller's limit and offset, and nothing it answers is
// cut: what one page left out, no later page would bring back.
func TestPagingReachesEveryResult(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	var hits int
	srv := relayEndpoint(t,
		pagedIndexer("a", 250, 100, now, time.Minute, &hits),
		pagedIndexer("b", 250, 100, now, 7*time.Minute, nil),
		pagedIndexer("c", 130, 100, now, 3*time.Minute, nil),
	)

	const all = 250 + 250 + 130
	seen := make(map[string]bool)
	for page, want := range []int{300, 230, 100, 0} {
		parsed := parseFeed(t, ask(t, srv, fmt.Sprintf("t=search&limit=100&offset=%d", page*100)).Body.Bytes())
		if got := len(parsed.Channel.Items); got != want {
			t.Errorf("page %d has %d results, want %d", page, got, want)
		}
		if got := parsed.Channel.Response.Total; got != all {
			t.Errorf("page %d says total = %d, want %d", page, got, all)
		}
		var previous time.Time
		for _, item := range parsed.Channel.Items {
			seen[item.Title] = true
			date, err := time.Parse(time.RFC1123Z, item.PubDate)
			if err != nil {
				t.Fatal(err)
			}
			if !previous.IsZero() && date.After(previous) {
				t.Errorf("%s is newer than the result before it", item.Title)
			}
			previous = date
		}
	}
	if len(seen) != all {
		t.Errorf("a client paging to the end got %d results, want %d", len(seen), all)
	}
	if hits != 4 {
		t.Errorf("an indexer was asked %d times for 4 pages, want once each", hits)
	}
}

func TestSearchFailuresAreReported(t *testing.T) {
	refuse := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	empty := func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, feedHead+feedTail) }
	badKey := refuse(200, `<error code="100" description="Incorrect user credentials"/>`)
	cases := []struct {
		name       string
		handlers   []http.HandlerFunc
		status     int
		code       int
		retryAfter bool
		// again is the status of a repeat request, when the first one left the
		// indexer in a cooldown that now answers for it.
		again int
	}{
		{"rate limited", []http.HandlerFunc{refuse(429, "")}, 429, errRequestLimit, true, 429},
		{"limit reached document", []http.HandlerFunc{refuse(200, `<error code="500" description="Request limit reached"/>`)}, 429, errRequestLimit, true, 429},
		{"broken", []http.HandlerFunc{refuse(500, "")}, 502, errUnknownError, false, 429},
		{"wrong URL", []http.HandlerFunc{refuse(404, "")}, 502, errUnknownError, false, 502},
		{"no such function", []http.HandlerFunc{refuse(200, `<error code="202" description="No such function"/>`)}, 400, errNoSuchFunction, false, 400},
		{"no such function as a 404", []http.HandlerFunc{refuse(404, `<error code="202" description="No such function"/>`)}, 400, errNoSuchFunction, false, 400},
		{"our key rejected", []http.HandlerFunc{badKey}, 502, errUnknownError, false, 502},
		{"mixed", []http.HandlerFunc{refuse(429, ""), refuse(500, "")}, 502, errUnknownError, false, 429},
		{"one still answers", []http.HandlerFunc{refuse(429, ""), empty}, 200, 0, false, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := relayEndpoint(t, tc.handlers...)
			rec := ask(t, srv, "t=search&q=x")
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if got := rec.Header().Get("Retry-After") != ""; got != tc.retryAfter {
				t.Errorf("Retry-After present = %v, want %v", got, tc.retryAfter)
			}
			if tc.code != 0 {
				var doc errorDocument
				if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				if doc.Code != tc.code {
					t.Errorf("code = %d, want %d", doc.Code, tc.code)
				}
			}
			// The repeat meets the cooldown or the health verdict the first one
			// left, and must not turn into an empty result.
			if rec := ask(t, srv, "t=search&q=x"); rec.Code != tc.again {
				t.Errorf("repeat status = %d, want %d", rec.Code, tc.again)
			}
		})
	}
}

func TestGrabFailuresAreRelayed(t *testing.T) {
	cases := []struct {
		upstream   int
		body       string
		want, code int
	}{
		{404, "", 404, errNoSuchItem},
		{410, "", 410, errNoSuchItem},
		{429, "", 429, errDownloadLimit},
		{500, "", 502, errUnknownError},
		{200, `<error code="300" description="No such item"/>`, 404, errNoSuchItem},
		{200, `<error code="501" description="Download limit reached"/>`, 429, errDownloadLimit},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d %s", tc.upstream, tc.body), func(t *testing.T) {
			srv := relayEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/dl" {
					w.WriteHeader(tc.upstream)
					fmt.Fprint(w, tc.body)
					return
				}
				fmt.Fprintf(w, feedHead+`<item><title>x</title><guid>1</guid><link>http://%s/dl</link></item>`+feedTail, r.Host)
			})
			link := parseFeed(t, ask(t, srv, "t=search&q=x").Body.Bytes()).Channel.Items[0].Link
			rec := follow(t, srv, link)
			var doc errorDocument
			if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.want || doc.Code != tc.code {
				t.Errorf("got %d/%d, want %d/%d", rec.Code, doc.Code, tc.want, tc.code)
			}
		})
	}
}

func TestUnknownParametersAreForwarded(t *testing.T) {
	var asked url.Values
	srv := relayEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query()
		fmt.Fprint(w, feedHead+feedTail)
	})
	ask(t, srv, "t=tvsearch&q=x&language=fr&anidbid=9&sort=size_desc&password=1&publisher=p&o=json&r=caller")
	for name, want := range map[string]string{
		"language": "fr", "sort": "size_desc", "password": "1", "publisher": "p",
		"o": "xml", "r": "", "apikey": testUpstreamKey,
		// An id is the exception: this indexer does not claim it.
		"anidbid": "",
	} {
		if got := asked.Get(name); got != want {
			t.Errorf("upstream %s = %q, want %q", name, got, want)
		}
	}
}

// An id-only query goes only to indexers that know the id; the others would
// answer it with their latest listing.
func TestUnsupportedIDIsNotForwardedAlone(t *testing.T) {
	asked := false
	srv := relayEndpoint(t, func(w http.ResponseWriter, _ *http.Request) {
		asked = true
		fmt.Fprint(w, feedHead+feedTail)
	})
	if rec := ask(t, srv, "t=tvsearch&anidbid=9"); rec.Code != http.StatusOK || asked {
		t.Errorf("status = %d, asked = %v; want an empty feed without asking", rec.Code, asked)
	}
}

func TestFeedKeepsWhatTheIndexerSaid(t *testing.T) {
	srv := relayEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, feedHead+`
<item><title>Page guid</title><guid isPermaLink="true">https://idx.test/details/abc</guid>
 <link>http://%[1]s/api?t=get&amp;id=abc&amp;apikey=%[2]s</link>
 <category>TV &gt; HD</category><category>5040</category><author>joe</author><source url="https://src.test/">Src</source>
 <language>Italian</language><language>Spanish</language>
 <description>see http://%[1]s/api?apikey=%[2]s</description>
 <newznab:attr name="language" value="French"/><newznab:attr name="language" value="German"/></item>
<item><title>Link guid</title><guid isPermaLink="true">http://%[1]s/api?t=get&amp;id=def&amp;apikey=%[2]s</guid>
 <link>http://%[1]s/api?t=get&amp;id=def&amp;apikey=%[2]s</link></item>`+feedTail, r.Host, testUpstreamKey)
	})
	body := ask(t, srv, "t=search&q=x").Body.String()
	if strings.Contains(body, testUpstreamKey) {
		t.Fatalf("response leaks the indexer API key:\n%s", body)
	}
	for _, want := range []string{
		`<guid isPermaLink="true">https://idx.test/details/abc</guid>`,
		`<category>TV &gt; HD</category>`, `<category>5040</category>`,
		`<author>joe</author>`, `<source url="https://src.test/">Src</source>`,
		`<language>Italian</language>`, `<language>Spanish</language>`,
		`name="language" value="French"`, `name="language" value="German"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("feed lacks %s:\n%s", want, body)
		}
	}
	first := parseFeed(t, []byte(body)).Channel.Items[1].GUID
	second := parseFeed(t, ask(t, srv, "t=search&q=x").Body.Bytes()).Channel.Items[1].GUID
	if first == "" || first != second || strings.Contains(first, "://") {
		t.Errorf("replaced guid = %q then %q, want one stable opaque id", first, second)
	}

	var doc struct {
		Channel struct {
			Item []struct {
				Category any `json:"category"`
			} `json:"item"`
		} `json:"channel"`
	}
	if err := json.Unmarshal(ask(t, srv, "t=search&q=x&o=json").Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if got, ok := doc.Channel.Item[0].Category.([]any); !ok || len(got) != 2 {
		t.Errorf("JSON category = %v, want both", doc.Channel.Item[0].Category)
	}
}

func TestGrabRelaysTheIndexersHeaders(t *testing.T) {
	srv := relayEndpoint(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl" {
			w.Header().Set("X-DNZB-Category", "TV > HD")
			w.Header().Set("X-DNZB-MoreInfo", "https://tvdb.test/1")
			w.Header().Set("X-DNZB-Failure", "https://idx.test/failure?id=1&rsstoken=secret")
			w.Header().Set("Set-Cookie", "session=1")
			w.Header().Set("Content-Disposition", `attachment; filename="Original.Name.nzb"`)
			fmt.Fprint(w, testNZB)
			return
		}
		fmt.Fprintf(w, feedHead+`<item><title>Other title</title><guid>1</guid><link>http://%s/dl</link></item>`+feedTail, r.Host)
	})
	link := parseFeed(t, ask(t, srv, "t=search&q=x").Body.Bytes()).Channel.Items[0].Link
	header := follow(t, srv, link).Header()
	for name, want := range map[string]string{
		"X-DNZB-Category": "TV > HD", "X-DNZB-MoreInfo": "https://tvdb.test/1",
		"X-DNZB-Failure": "", "Set-Cookie": "",
		"Content-Disposition": `attachment; filename="Original.Name.nzb"`,
	} {
		if got := header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// itemIndexer knows one release and calls the NFO function what nntmux does.
func itemIndexer(known string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch function := query.Get("t"); {
		case function == "search":
			fmt.Fprintf(w, feedHead+`<item><title>%[2]s</title><guid>https://idx.test/details/%[2]s</guid><link>http://%[1]s/getnzb/%[2]s.nzb?apikey=%[3]s</link></item>`+feedTail, r.Host, known, testUpstreamKey)
		case function == "getnfo":
			fmt.Fprint(w, `<error code="202" description="No such function"/>`)
		case query.Get("id") != known:
			fmt.Fprint(w, `<error code="300" description="No such item"/>`)
		case function == "details":
			fmt.Fprintf(w, feedHead+`<item><title>%[2]s</title><guid>%[2]s</guid><link>http://%[1]s/getnzb/%[2]s.nzb?apikey=%[3]s</link><newznab:attr name="language" value="French"/><newznab:attr name="subs" value="English"/></item>`+feedTail, r.Host, known, testUpstreamKey)
		case function == "info" && query.Get("raw") == "1":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<script>Audio: French, English</script> "+query.Get("apikey"))
		case function == "comments":
			fmt.Fprint(w, feedHead+`<item><title>nice</title><description>good audio</description></item>`+feedTail)
		}
	}
}

func TestItemFunctions(t *testing.T) {
	srv := relayEndpoint(t, itemIndexer("aaa"), itemIndexer("bbb"))
	items := parseFeed(t, ask(t, srv, "t=search&q=x").Body.Bytes()).Channel.Items
	sealed := ""
	for _, item := range items {
		if item.Title == "bbb" {
			link, err := url.Parse(item.Link)
			if err != nil {
				t.Fatal(err)
			}
			sealed = link.Query().Get("id")
		}
	}

	for name, id := range map[string]string{"id from a download link": sealed, "the indexer's own guid": "bbb"} {
		t.Run(name, func(t *testing.T) {
			rec := ask(t, srv, "t=details&id="+url.QueryEscape(id))
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), testUpstreamKey) {
				t.Fatalf("details = %d: %s", rec.Code, rec.Body.String())
			}
			item := parseFeed(t, rec.Body.Bytes()).Channel.Items[0]
			if item.Title != "bbb" || item.GetAttribute("language") != "French" || item.GetAttribute("subs") != "English" {
				t.Errorf("details item = %+v", item)
			}
			if !strings.HasPrefix(item.Link, "http://streamnzb.test"+APIPath) {
				t.Errorf("details link = %q, want it rewritten", item.Link)
			}

			rec = ask(t, srv, "t=getnfo&raw=1&id="+url.QueryEscape(id))
			if got := rec.Body.String(); rec.Code != http.StatusOK || got != "<script>Audio: French, English</script> REDACTED" {
				t.Errorf("nfo = %d %q", rec.Code, got)
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
				t.Errorf("nfo content type = %q, want upstream HTML kept inert", got)
			}

			rec = ask(t, srv, "t=comments&id="+url.QueryEscape(id))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "good audio") {
				t.Errorf("comments = %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	for query, want := range map[string]int{
		"t=details&id=zzz": http.StatusNotFound,
		"t=getnfo&id=zzz":  http.StatusNotFound,
		"t=comments":       http.StatusBadRequest,
	} {
		if rec := ask(t, srv, query); rec.Code != want {
			t.Errorf("%s = %d, want %d", query, rec.Code, want)
		}
	}
}

// An indexer may answer an id it does not know with an empty feed. That must
// not stand in for the one that has the release.
func TestItemFunctionsLookPastEmptyFeeds(t *testing.T) {
	empty := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("o") == "json" {
			fmt.Fprint(w, `{"channel":{"item":[]}}`)
			return
		}
		fmt.Fprint(w, feedHead+feedTail)
	}
	srv := relayEndpoint(t, empty, itemIndexer("bbb"))
	for query, want := range map[string]string{
		"t=details&id=bbb":         "French",
		"t=comments&id=bbb":        "good audio",
		"t=comments&id=bbb&o=json": "good audio",
	} {
		if rec := ask(t, srv, query); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s = %d: %s", query, rec.Code, rec.Body.String())
		}
	}

	alone := relayEndpoint(t, empty)
	if rec := ask(t, alone, "t=details&id=bbb"); rec.Code != http.StatusNotFound {
		t.Errorf("details nobody has = %d, want 404", rec.Code)
	}
	if rec := ask(t, alone, "t=comments&id=bbb"); rec.Code != http.StatusOK {
		t.Errorf("comments nobody made = %d, want an empty feed", rec.Code)
	}
}

func TestUpstreamID(t *testing.T) {
	cases := map[string]indexer.Item{
		"id parameter":              {Link: "https://idx.test/api?t=get&id=abc", GUID: "https://idx.test/details/other"},
		"id parameter with suffix":  {Link: "https://idx.test/getnzb?id=abc.nzb&r=token"},
		"guid attribute":            {Link: "https://idx.test/getnzb/x.nzb", Attributes: []indexer.Attribute{{Name: "guid", Value: "abc"}}},
		"opaque guid":               {Link: "https://idx.test/getnzb/x.nzb", GUID: "abc"},
		"details page":              {Link: "https://idx.test/dl", GUID: "https://idx.test/details/abc"},
		"details page by parameter": {Link: "https://idx.test/dl", GUID: "https://idx.test/view.php?guid=abc"},
		"download path":             {Link: "https://idx.test/getnzb/abc.nzb?r=token"},
	}
	for name, item := range cases {
		if got := upstreamID(&item); got != "abc" {
			t.Errorf("%s: id = %q, want abc", name, got)
		}
	}
}

func TestDetailsLinkFallsBackToTheGUID(t *testing.T) {
	item := indexer.Item{Comments: "https://idx.test/comments?r=token", GUID: "https://idx.test/details/abc"}
	if got := detailsLink(&item, redactor{}); got != item.GUID {
		t.Errorf("link = %q, want the guid page", got)
	}
	item.GUID = "https://idx.test/details/abc?apikey=k"
	if got := detailsLink(&item, redactor{}); got != "" {
		t.Errorf("link = %q, want none that exposes the account", got)
	}
}

func TestAPILimitsNeedEveryIndexerBounded(t *testing.T) {
	bounded := nzbclient.NewClient(config.IndexerConfig{Name: "a", APIHitsDay: 100, DownloadsDay: 10}, nil)
	halfBounded := nzbclient.NewClient(config.IndexerConfig{Name: "b", APIHitsDay: 50}, nil)
	unbounded := nzbclient.NewClient(config.IndexerConfig{Name: "c"}, nil)

	got := apiLimits([]indexer.Indexer{bounded, halfBounded})
	if got == nil || got.APIMax != "150" || got.GrabMax != "" {
		t.Errorf("limits = %+v, want 150 API hits and no grab maximum", got)
	}
	if got := apiLimits([]indexer.Indexer{bounded, unbounded}); got != nil {
		t.Errorf("limits = %+v, want none", got)
	}
}
