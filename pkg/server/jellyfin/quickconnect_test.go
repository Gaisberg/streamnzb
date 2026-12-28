package jellyfin

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
)

// A Quick Connect client has no token yet, so it sends only the client
// description, as the Jellyfin apps do.
func quickConnectHeader(deviceID string) []string {
	return []string{"Authorization", `MediaBrowser Client="Android TV", Device="Shield, living room", DeviceId="` + deviceID + `", Version="0.18.1"`}
}

func quickConnectFixture() (*fixture, *auth.QuickConnect) {
	f := newFixture()
	qc := &auth.QuickConnect{}
	f.server.opts.QuickConnect = qc
	return f, qc
}

func (f *fixture) initiate(t *testing.T, deviceID string) quickConnectResult {
	t.Helper()
	var res quickConnectResult
	decodeInto(t, f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader(deviceID)...), &res)
	return res
}

// The dashboard shows what the pending request holds, so an encoded header has
// to arrive there decoded.
func TestQuickConnectShowsDecodedDeviceDetails(t *testing.T) {
	f, qc := quickConnectFixture()
	var res quickConnectResult
	decodeInto(t, f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", "Authorization",
		`MediaBrowser Client="Jellyfin+Android+TV", Device="Living+Room+%E6%B0%B4%E6%AF%8D", DeviceId="tv%3D1", Version="0.18.1"`), &res)
	pending, ok := qc.Pending(res.Code)
	want := auth.QuickConnectDevice{Client: "Jellyfin Android TV", Device: "Living Room 水母", DeviceID: "tv=1", Version: "0.18.1"}
	if !ok || pending.Device != want {
		t.Fatalf("pending %+v, want %+v", pending.Device, want)
	}
}

// approve is the dashboard's half: it looks the code up and approves it for
// the token, as the API handler does.
func approve(t *testing.T, qc *auth.QuickConnect, code, token string) {
	t.Helper()
	pending, ok := qc.Pending(code)
	if !ok {
		t.Fatalf("no pending request for %s", code)
	}
	if _, err := qc.Approve(code, pending.ID, token); err != nil {
		t.Fatalf("approve: %v", err)
	}
}

func (f *fixture) redeem(secret string, headers ...string) *httptest.ResponseRecorder {
	if len(headers) == 0 {
		headers = quickConnectHeader("tv-signin")
	}
	return f.do(http.MethodPost, "/jellyfin/Users/AuthenticateWithQuickConnect", `{"Secret":"`+secret+`"}`, headers...)
}

func TestQuickConnectFlow(t *testing.T) {
	f, qc := quickConnectFixture()

	var enabled bool
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/QuickConnect/Enabled", "", "X-None", ""), &enabled)
	if !enabled {
		t.Fatal("Quick Connect reported disabled")
	}

	// Initiate takes no credentials and answers Jellyfin's QuickConnectResult.
	rec := f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader("tv-init")...)
	var started quickConnectResult
	decodeInto(t, rec, &started)
	if len(started.Code) != 6 || len(started.Secret) != 64 || started.Authenticated {
		t.Fatalf("initiated: %+v", started)
	}
	if started.DeviceID != "tv-init" || started.DeviceName != "Shield, living room" || started.AppName != "Android TV" || started.AppVersion != "0.18.1" || started.DateAdded == "" {
		t.Fatalf("device not carried through: %+v", started)
	}
	obj := objectOf(t, rec.Body.Bytes(), "Initiate")
	for _, field := range []string{"Authenticated", "Secret", "Code", "DeviceId", "DeviceName", "AppName", "AppVersion", "DateAdded"} {
		if v, ok := obj[field]; !ok || v == nil {
			t.Errorf("QuickConnectResult.%s missing or null", field)
		}
	}

	// Polling before approval says so, and trying to sign in then neither
	// succeeds nor spends the request.
	var polled quickConnectResult
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/QuickConnect/Connect?secret="+started.Secret, "", "X-None", ""), &polled)
	if polled.Authenticated || polled.Code != started.Code || polled.Secret != started.Secret {
		t.Fatalf("poll before approval: %+v", polled)
	}
	if rec := f.redeem(started.Secret); rec.Code != http.StatusNotFound {
		t.Fatalf("sign-in before approval: %d", rec.Code)
	}

	approve(t, qc, started.Code, testToken)

	poll := f.do(http.MethodGet, "/jellyfin/emby/QuickConnect/Connect?Secret="+started.Secret, "", "X-None", "")
	decodeInto(t, poll, &polled)
	if !polled.Authenticated {
		t.Fatalf("poll after approval: %+v", polled)
	}
	// The poll is open to anyone holding the secret and must never carry the
	// stream's credential.
	if strings.Contains(poll.Body.String(), testToken) {
		t.Fatalf("the poll leaked the stream token: %s", poll.Body.String())
	}

	// The sign-in may use another device id than the initiation did: the
	// Android TV app does.
	var result authenticationResult
	decodeInto(t, f.redeem(started.Secret, quickConnectHeader("tv-other-id")...), &result)
	if result.AccessToken != testToken || result.User.Name != "living-room" || result.User.ID != userID("living-room") || result.ServerID != "srv-0001" {
		t.Fatalf("sign-in result: %+v", result)
	}
	if result.User.Policy.IsAdministrator || result.SessionInfo.Client != "Android TV" || result.SessionInfo.DeviceID != "tv-other-id" || result.SessionInfo.UserName != "living-room" {
		t.Fatalf("session: %+v", result)
	}
	// The token it hands out works like any other.
	if rec := f.do(http.MethodGet, "/jellyfin/Users/Me", "", "X-Emby-Token", result.AccessToken); rec.Code != http.StatusOK {
		t.Fatalf("issued token refused: %d", rec.Code)
	}

	// One use only: a replay and a poll find nothing.
	if rec := f.redeem(started.Secret); rec.Code != http.StatusNotFound {
		t.Fatalf("replay: %d", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/jellyfin/QuickConnect/Connect?secret="+started.Secret, "", "X-None", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("poll after sign-in: %d", rec.Code)
	}
}

func TestQuickConnectUnknownSecrets(t *testing.T) {
	f, _ := quickConnectFixture()
	started := f.initiate(t, "tv-1")
	for _, secret := range []string{"", "nope", started.Code, started.Secret[:63]} {
		if rec := f.do(http.MethodGet, "/jellyfin/QuickConnect/Connect?secret="+secret, "", "X-None", ""); rec.Code != http.StatusNotFound {
			t.Errorf("poll with %q: %d", secret, rec.Code)
		}
		if rec := f.redeem(secret); rec.Code != http.StatusNotFound {
			t.Errorf("sign-in with %q: %d", secret, rec.Code)
		}
	}
	if rec := f.do(http.MethodPost, "/jellyfin/Users/AuthenticateWithQuickConnect", `not json`, quickConnectHeader("x")...); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed body: %d", rec.Code)
	}
}

// What the admin approved is a stream token, and it is checked again at
// sign-in. The admin's own token never signs a client in, and neither does a
// token no stream has.
func TestQuickConnectRefusesAdminAndUnknownTokens(t *testing.T) {
	f, qc := quickConnectFixture()
	for name, token := range map[string]string{"admin token": testAdminToken, "no such stream": "tok-nobody"} {
		started := f.initiate(t, "tv-1")
		approve(t, qc, started.Code, token)
		if rec := f.redeem(started.Secret); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d: %s", name, rec.Code, rec.Body.String())
		}
	}
}

// realStreams is the production stream manager over a config with one stream.
func realStreams(t *testing.T) *auth.StreamManager {
	t.Helper()
	cfg := &config.Config{
		AdminUsername: "admin",
		AdminToken:    testAdminToken,
		LoadedPath:    filepath.Join(t.TempDir(), "config.json"),
		Streams:       map[string]*config.StreamEntry{"living-room": {Username: "living-room", Token: testToken}},
	}
	sm, err := auth.NewStreamManagerFromConfig(cfg, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	// The manager is a process-wide singleton; bind it to this test's config.
	sm.SetConfig(cfg, func() error { return nil })
	return sm
}

// A sign-in belongs to the stream and credential the admin approved, not to a
// name: it survives what leaves the token alone and fails what does not.
func TestQuickConnectFollowsTheApprovedStreamsCredential(t *testing.T) {
	tokenOf := func(sm *auth.StreamManager, name string) string {
		for _, st := range sm.GetAllStreams() {
			if st.Username == name {
				return st.Token
			}
		}
		t.Fatalf("no stream %q", name)
		return ""
	}
	for _, tc := range []struct {
		name   string
		change func(sm *auth.StreamManager)
		want   int
		user   string
	}{
		{"unchanged", func(*auth.StreamManager) {}, http.StatusOK, "living-room"},
		{"renamed", func(sm *auth.StreamManager) {
			if err := sm.RenameStream("living-room", "den", "admin"); err != nil {
				t.Fatal(err)
			}
		}, http.StatusOK, "den"},
		{"token regenerated", func(sm *auth.StreamManager) {
			if _, err := sm.RegenerateToken("living-room"); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized, ""},
		{"deleted", func(sm *auth.StreamManager) {
			if err := sm.DeleteStream("living-room"); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized, ""},
		{"deleted and recreated under the same name", func(sm *auth.StreamManager) {
			if err := sm.DeleteStream("living-room"); err != nil {
				t.Fatal(err)
			}
			if _, err := sm.CreateStream("living-room", "", "admin"); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sm := realStreams(t)
			f, qc := quickConnectFixture()
			f.server.opts.Streams = sm

			started := f.initiate(t, "tv-1")
			approve(t, qc, started.Code, tokenOf(sm, "living-room"))
			approvedToken := tokenOf(sm, "living-room")
			tc.change(sm)

			rec := f.redeem(started.Secret)
			if rec.Code != tc.want {
				t.Fatalf("sign-in: %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusOK {
				var result authenticationResult
				decodeInto(t, rec, &result)
				if result.User.Name != tc.user || result.AccessToken != approvedToken {
					t.Fatalf("result: user %q token %q", result.User.Name, result.AccessToken)
				}
			}
			// Either way the request is spent.
			if rec := f.redeem(started.Secret); rec.Code != http.StatusNotFound {
				t.Fatalf("replay: %d", rec.Code)
			}
		})
	}
}

type failingQuickConnect struct{ err error }

func (q failingQuickConnect) Initiate(auth.QuickConnectDevice, string) (string, auth.QuickConnectRequest, error) {
	return "", auth.QuickConnectRequest{}, q.err
}
func (failingQuickConnect) Status(string) (auth.QuickConnectRequest, bool) {
	return auth.QuickConnectRequest{}, false
}
func (failingQuickConnect) Redeem(string) (string, bool) { return "", false }

func TestQuickConnectInitiateFailures(t *testing.T) {
	f := newFixture()
	f.server.opts.QuickConnect = failingQuickConnect{err: auth.ErrQuickConnectRate}
	rec := f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader("tv")...)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limited: %d %v", rec.Code, rec.Header())
	}
	f.server.opts.QuickConnect = failingQuickConnect{err: auth.ErrQuickConnectFull}
	if rec := f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader("tv")...); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("full: %d", rec.Code)
	}
}

// The limit is on the address the connection came from. A forwarded header is
// the client's own word, so varying it buys nothing.
func TestQuickConnectInitiateLimitIgnoresForwardedHeaders(t *testing.T) {
	f, _ := quickConnectFixture()
	for i := 0; ; i++ {
		spoofed := append(quickConnectHeader("tv"), "X-Forwarded-For", "203.0.113."+strings.Repeat("1", i%3+1), "X-Real-IP", "198.51.100."+strings.Repeat("2", i%3+1))
		rec := f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", spoofed...)
		if rec.Code == http.StatusTooManyRequests {
			if i != 10 {
				t.Fatalf("limited after %d requests, want 10", i)
			}
			return
		}
		if rec.Code != http.StatusOK || i > 10 {
			t.Fatalf("request %d: %d", i, rec.Code)
		}
	}
}

func TestQuickConnectOffAndUnservedRoutes(t *testing.T) {
	f := newFixture() // no Quick Connect wired
	var enabled bool
	decodeInto(t, f.do(http.MethodGet, "/jellyfin/QuickConnect/Enabled", "", "X-None", ""), &enabled)
	if enabled {
		t.Fatal("Quick Connect reported enabled without a store")
	}
	if rec := f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader("tv")...); rec.Code != http.StatusUnauthorized {
		t.Fatalf("initiate while off: %d", rec.Code)
	}

	// Only the POST Initiate and the client-side routes exist; the in-client
	// Authorize and a GET Initiate are not served, and fall to the sign-in
	// requirement like any other unknown route.
	f, _ = quickConnectFixture()
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/jellyfin/QuickConnect/Initiate"},
		{http.MethodPost, "/jellyfin/QuickConnect/Authorize?code=123456"},
		{http.MethodPost, "/jellyfin/QuickConnect/Connect?secret=x"},
		{http.MethodGet, "/jellyfin/Users/AuthenticateWithQuickConnect"},
	} {
		if rec := f.do(c.method, c.path, "", "X-None", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
}

func TestRedactedQueryMasksQuickConnectSecret(t *testing.T) {
	got := redactedQuery(map[string][]string{"secret": {"s3cr3t"}, "Secret": {"s3cr3t"}, "x": {"1"}})
	if strings.Contains(got, "s3cr3t") || !strings.Contains(got, "x=1") {
		t.Fatalf("query rendered as %q", got)
	}
}

// Nothing a Quick Connect request carries reaches the log: not the code, not
// the secret the client polls with, not the token it ends up with. The logger
// is replaced by one that records every attribute as given, before the
// logger's own sanitising, so this tests what the handlers pass to it.
func TestQuickConnectLogsNoCredentials(t *testing.T) {
	var buf bytes.Buffer
	previous := logger.Log
	logger.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey { // digits that could spell a code by chance
				return slog.Attr{}
			}
			return a
		},
	}))
	t.Cleanup(func() { logger.Log = previous })

	f, qc := quickConnectFixture()
	started := f.initiate(t, "tv-1")
	f.do(http.MethodGet, "/jellyfin/QuickConnect/Connect?secret="+started.Secret, "", "X-None", "")
	f.redeem(started.Secret) // refused: not approved yet
	approve(t, qc, started.Code, testToken)
	f.do(http.MethodGet, "/jellyfin/QuickConnect/Connect?secret="+started.Secret, "", "X-None", "")
	if rec := f.redeem(started.Secret); rec.Code != http.StatusOK {
		t.Fatalf("sign-in: %d", rec.Code)
	}
	f.redeem(started.Secret) // refused: replay

	logged := buf.String()
	if !strings.Contains(logged, "Quick Connect") || !strings.Contains(logged, "secret=REDACTED") {
		t.Fatalf("the flow logged nothing to check:\n%s", logged)
	}
	for name, credential := range map[string]string{"code": started.Code, "secret": started.Secret, "token": testToken} {
		if strings.Contains(logged, credential) {
			t.Errorf("the %s %q reached the log:\n%s", name, credential, logged)
		}
	}
}

// Every Quick Connect answer is either a secret, a credential, or a verdict
// that changes when the admin approves, so none of them, failures included, may
// be kept by a cache between the client and here.
func TestQuickConnectAnswersAreNotCached(t *testing.T) {
	f, qc := quickConnectFixture()
	noStore := func(name string, rec *httptest.ResponseRecorder, status int) {
		t.Helper()
		if rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d, Cache-Control %q", name, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	poll := func(secret string) *httptest.ResponseRecorder {
		return f.do(http.MethodGet, "/jellyfin/QuickConnect/Connect?secret="+secret, "", "X-None", "")
	}

	rec := f.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader("tv")...)
	noStore("initiate", rec, http.StatusOK)
	var started quickConnectResult
	decodeInto(t, rec, &started)
	noStore("poll, pending", poll(started.Secret), http.StatusOK)
	noStore("poll, unknown", poll("nope"), http.StatusNotFound)
	noStore("sign-in, unapproved", f.redeem(started.Secret), http.StatusNotFound)
	approve(t, qc, started.Code, testToken)
	noStore("poll, approved", poll(started.Secret), http.StatusOK)
	noStore("sign-in", f.redeem(started.Secret), http.StatusOK)
	noStore("sign-in, replay", f.redeem(started.Secret), http.StatusNotFound)

	off := newFixture()
	noStore("initiate, off", off.do(http.MethodPost, "/jellyfin/QuickConnect/Initiate", "", quickConnectHeader("tv")...), http.StatusUnauthorized)
}

// Renaming a stream rewrites it in place, so a sign-in that reads its name
// once for the user and again for the session can describe two streams. Both
// come from one copy, which also keeps the race detector quiet.
func TestQuickConnectSignInNamesOneStreamWhileItIsRenamed(t *testing.T) {
	sm := realStreams(t)
	f, qc := quickConnectFixture()
	f.server.opts.Streams = sm

	stop := make(chan struct{})
	var renames sync.WaitGroup
	renames.Go(func() {
		names := [2]string{"living-room", "den"}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = sm.RenameStream(names[i%2], names[(i+1)%2], "admin")
		}
	})
	defer func() { close(stop); renames.Wait() }()

	for i := range 40 {
		secret, req, err := qc.Initiate(auth.QuickConnectDevice{Client: "Android TV", DeviceID: "tv"}, fmt.Sprint("src", i))
		if err != nil {
			t.Fatal(err)
		}
		approve(t, qc, req.Code, testToken)
		var result authenticationResult
		decodeInto(t, f.redeem(secret), &result)
		name := result.User.Name
		if name != "living-room" && name != "den" {
			t.Fatalf("signed in as %q", name)
		}
		if result.SessionInfo.UserName != name || result.User.ID != userID(name) || result.SessionInfo.UserID != userID(name) {
			t.Fatalf("user and session describe different streams: user %q (%s), session %q (%s)",
				name, result.User.ID, result.SessionInfo.UserName, result.SessionInfo.UserID)
		}
		if result.AccessToken != testToken {
			t.Fatalf("access token %q", result.AccessToken)
		}
	}
}

// adminNamedStreams is a deployment whose stream carries the admin's name, which
// the stream manager forbids creating but a hand-edited config can hold.
type adminNamedStreams struct{ fakeStreams }

func (adminNamedStreams) GetAllStreams() []auth.Stream {
	return []auth.Stream{{Username: "Admin", Token: testToken}}
}

func TestQuickConnectNeverSignsInAStreamNamedLikeTheAdmin(t *testing.T) {
	f, qc := quickConnectFixture()
	f.server.opts.Streams = adminNamedStreams{}
	started := f.initiate(t, "tv")
	approve(t, qc, started.Code, testToken)
	if rec := f.redeem(started.Secret); rec.Code != http.StatusUnauthorized {
		t.Fatalf("sign-in as the admin's name: %d", rec.Code)
	}
}

// A hand-edited config can give a regular stream the admin's token. The stream
// manager answers that token as the admin, so Quick Connect must not hand it to
// the client under the stream's name.
func TestQuickConnectNeverReturnsTheAdminToken(t *testing.T) {
	cfg := &config.Config{
		AdminUsername: "admin",
		AdminToken:    testAdminToken,
		LoadedPath:    filepath.Join(t.TempDir(), "config.json"),
		Streams:       map[string]*config.StreamEntry{"kitchen": {Username: "kitchen", Token: testAdminToken}},
	}
	sm, err := auth.NewStreamManagerFromConfig(cfg, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	sm.SetConfig(cfg, func() error { return nil })

	f, qc := quickConnectFixture()
	f.server.opts.Streams = sm
	started := f.initiate(t, "tv")
	approve(t, qc, started.Code, testAdminToken)
	rec := f.redeem(started.Secret)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sign-in with the admin's token under a stream's name: %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), testAdminToken) || rec.Body.Len() != 0 {
		t.Fatalf("rejection carried a body: %q", rec.Body.String())
	}
}
